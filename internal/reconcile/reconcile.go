// Package reconcile drives previews from desired state (open pull requests
// carrying the preview label, in allowed repositories) to actual state
// (store + backend + proxy).
//
// Work is queued per pull request: one worker per pull request at a time,
// so every read-modify-write of a preview row is serialised, and requests
// that arrive while a worker runs are coalesced into one more pass. Webhooks
// only enqueue; each pass re-reads the pull request from the API, so it is
// level-triggered and idempotent. A periodic full pass repairs anything a
// lost webhook, a crash or a restarted proxy left behind.
//
// Orchestration layer: may import spec and the adapter packages, never server
// or cmd.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/proxy"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// GitHub is what reconcile needs from GitHub (implemented by github.Client).
type GitHub interface {
	PullRequest(ctx context.Context, ref spec.PRRef) (spec.PullRequest, error)
	ListLabeled(ctx context.Context, repo spec.Repo, label string) ([]spec.PullRequest, error)
	Download(ctx context.Context, repo spec.Repo, sha, dest string) error
	UpsertComment(ctx context.Context, ref spec.PRRef, id int64, body string) (int64, error)
	RemoveLabel(ctx context.Context, ref spec.PRRef, label string) error
}

// Store is what reconcile needs from persistence (implemented by store.Store).
type Store interface {
	Get(ctx context.Context, ref spec.PRRef) (spec.Preview, error)
	Put(ctx context.Context, p spec.Preview) (spec.Preview, error)
	Delete(ctx context.Context, ref spec.PRRef) error
	List(ctx context.Context) ([]spec.Preview, error)
}

// Options configures a Reconciler.
type Options struct {
	GitHub  GitHub
	Store   Store
	Backend backend.Backend
	Proxy   proxy.Proxy

	// Repos lists the repositories previewd serves. Events and pull
	// requests of other repositories are ignored, and their previews torn
	// down. Required.
	Repos []spec.Repo
	// Domain previews live under (pr-<n>-<repo>-<hash>.<Domain>). Required.
	Domain string
	// Label that opts a pull request in. Default "preview".
	Label string
	// AllowForks deploys pull requests from forks, but only the head commit
	// a maintainer approved by adding the label. Default false: never.
	AllowForks bool
	// WorkDir holds source checkouts, <WorkDir>/<project>/<sha>. Required.
	WorkDir string
	// MaxPreviews caps previews that hold resources. Default 20.
	MaxPreviews int
	// MaxConcurrentDeploys caps simultaneous downloads/builds. Default 2.
	MaxConcurrentDeploys int
	// Interval between full passes. Default 5 minutes.
	Interval time.Duration
	// Redact lists strings (host paths) removed from errors before they are
	// shown in pull request comments.
	Redact []string
	Logger *slog.Logger
	Now    func() time.Time
}

// Reconciler keeps previews in line with pull requests.
type Reconciler struct {
	o   Options
	log *slog.Logger
	sem chan struct{}

	mu   sync.Mutex
	base context.Context // set by Run; workers stop with it
	jobs map[spec.PRRef]*job
	wg   sync.WaitGroup
}

type job struct {
	running bool
	dirty   bool
	approve string // fork head sha approved by a labeled event
}

// New validates o and returns a Reconciler. Call Run to start it.
func New(o Options) (*Reconciler, error) {
	switch {
	case o.GitHub == nil || o.Store == nil || o.Backend == nil || o.Proxy == nil:
		return nil, errors.New("reconcile: GitHub, Store, Backend and Proxy are required")
	case len(o.Repos) == 0:
		return nil, errors.New("reconcile: at least one repository is required")
	case o.Domain == "":
		return nil, errors.New("reconcile: Domain is required")
	case o.WorkDir == "" || !filepath.IsAbs(o.WorkDir):
		return nil, errors.New("reconcile: WorkDir must be an absolute path")
	}
	if o.Label == "" {
		o.Label = "preview"
	}
	if o.MaxPreviews <= 0 {
		o.MaxPreviews = 20
	}
	if o.MaxConcurrentDeploys <= 0 {
		o.MaxConcurrentDeploys = 2
	}
	if o.Interval <= 0 {
		o.Interval = 5 * time.Minute
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Reconciler{
		o:    o,
		log:  o.Logger,
		sem:  make(chan struct{}, o.MaxConcurrentDeploys),
		jobs: map[spec.PRRef]*job{},
	}, nil
}

// Run starts workers for queued pull requests, runs a full pass at once and
// then every Interval, and returns when ctx is done and all workers have
// stopped.
func (r *Reconciler) Run(ctx context.Context) {
	r.mu.Lock()
	r.base = ctx
	for ref, j := range r.jobs {
		if !j.running {
			j.running = true
			r.start(ref)
		}
	}
	r.mu.Unlock()

	t := time.NewTicker(r.o.Interval)
	defer t.Stop()
	for {
		r.Resync(ctx)
		select {
		case <-ctx.Done():
			r.wg.Wait()
			return
		case <-t.C:
		}
	}
}

func (r *Reconciler) allowed(repo spec.Repo) bool {
	for _, a := range r.o.Repos {
		if strings.EqualFold(a.String(), repo.String()) {
			return true
		}
	}
	return false
}

// HandleEvent queues the pull request of a webhook event. A labeled event on
// a fork pull request records its head commit as approved.
func (r *Reconciler) HandleEvent(ev spec.Event) {
	ref := ev.PR.Ref
	if !r.allowed(ref.Repo) {
		r.log.Info("ignoring event of repository not in the allowlist", "pr", ref.String(), "delivery", ev.DeliveryID)
		return
	}
	approve := ""
	if ev.Action == "labeled" && strings.EqualFold(ev.Label, r.o.Label) && ev.PR.FromFork() {
		approve = ev.PR.HeadSHA
	}
	r.log.Info("event", "pr", ref.String(), "action", ev.Action, "delivery", ev.DeliveryID)
	r.enqueue(ref, approve)
}

// Destroy removes the preview label from the pull request (so the next pass
// agrees) and queues the teardown.
func (r *Reconciler) Destroy(ctx context.Context, ref spec.PRRef) error {
	if !r.allowed(ref.Repo) {
		return fmt.Errorf("%v is not in the repository allowlist", ref.Repo)
	}
	if err := r.o.GitHub.RemoveLabel(ctx, ref, r.o.Label); err != nil {
		return err
	}
	r.enqueue(ref, "")
	return nil
}

// Resync queues every labeled pull request of the allowed repositories and
// every stored preview. Previews of a repository whose listing failed are
// left alone (an API outage must not delete previews).
func (r *Reconciler) Resync(ctx context.Context) {
	failed := map[string]bool{}
	for _, repo := range r.o.Repos {
		prs, err := r.o.GitHub.ListLabeled(ctx, repo, r.o.Label)
		if err != nil {
			r.log.Warn("list labeled pull requests", "repo", repo.String(), "err", err)
			failed[strings.ToLower(repo.String())] = true
			continue
		}
		for _, pr := range prs {
			r.enqueue(pr.Ref, "")
		}
	}
	rows, err := r.o.Store.List(ctx)
	if err != nil {
		r.log.Warn("list previews", "err", err)
		return
	}
	for _, p := range rows {
		if !failed[strings.ToLower(p.Ref.Repo.String())] {
			r.enqueue(p.Ref, "")
		}
	}
}

func (r *Reconciler) enqueue(ref spec.PRRef, approve string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.jobs[ref]
	if j == nil {
		j = &job{}
		r.jobs[ref] = j
	}
	if approve != "" {
		j.approve = approve
	}
	if j.running {
		j.dirty = true
		return
	}
	if r.base == nil {
		return // started by Run
	}
	j.running = true
	r.start(ref)
}

// start runs a worker for ref; r.mu is held.
func (r *Reconciler) start(ref spec.PRRef) {
	ctx := r.base
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for {
			r.mu.Lock()
			j := r.jobs[ref]
			approve := j.approve
			j.approve, j.dirty = "", false
			r.mu.Unlock()

			if ctx.Err() == nil {
				if err := r.Sync(ctx, ref, approve); err != nil {
					r.log.Warn("sync", "pr", ref.String(), "err", err)
				}
			}

			r.mu.Lock()
			if !j.dirty || ctx.Err() != nil {
				delete(r.jobs, ref)
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
		}
	}()
}

// Sync brings one pull request's preview in line with GitHub. approve, when
// set, is a fork head commit a maintainer just approved. Callers must not
// run Sync concurrently for the same pull request; the queue guarantees it.
func (r *Reconciler) Sync(ctx context.Context, ref spec.PRRef, approve string) error {
	p, err := r.o.Store.Get(ctx, ref)
	exists := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	p.Ref = ref
	if approve != "" {
		p.ApprovedSHA = approve
	}

	pr, err := r.o.GitHub.PullRequest(ctx, ref)
	switch {
	case errors.Is(err, github.ErrNotFound):
		pr = spec.PullRequest{Ref: ref} // deleted or inaccessible: not wanted
	case err != nil:
		return err
	}

	if !r.allowed(ref.Repo) || !pr.Wanted(r.o.Label) {
		if !exists {
			return nil
		}
		return r.teardown(ctx, p)
	}

	sha, reason := r.target(pr, p)
	if reason == "" && !occupies(p) {
		n, err := r.occupied(ctx)
		if err != nil {
			return err
		}
		if n >= r.o.MaxPreviews {
			reason = fmt.Sprintf("the limit of %d previews is reached; it will deploy when another preview is removed", r.o.MaxPreviews)
		}
	}
	if reason != "" {
		return r.block(ctx, p, exists, reason)
	}

	switch {
	case p.Status == spec.StatusReady && p.HeadSHA == sha:
		st, err := r.o.Backend.Status(ctx, ref)
		if err == nil && st.Running() {
			// Healthy. Re-adding the route repairs a restarted proxy.
			if err := r.o.Proxy.AddRoute(ctx, p.Host, upstreamHint(p)); err != nil {
				return err
			}
			if pr.FromFork() && pr.HeadSHA != sha {
				r.comment(ctx, &p, r.readyBody(p, pr))
			}
			return nil
		}
		r.log.Info("preview not running, redeploying", "pr", ref.String(), "err", err)
	case p.Status == spec.StatusFailed && p.HeadSHA == sha && approve == "":
		return nil // already failed on this commit; a new push or label retries
	}
	return r.deploy(ctx, p, pr, sha)
}

// target picks the commit to deploy, or a reason not to deploy.
func (r *Reconciler) target(pr spec.PullRequest, p spec.Preview) (sha, reason string) {
	if !pr.FromFork() {
		return pr.HeadSHA, ""
	}
	if !r.o.AllowForks {
		return "", "previews are disabled for pull requests from forks"
	}
	if p.ApprovedSHA == "" {
		return "", fmt.Sprintf("commits from forks need a maintainer's approval: remove and re-add the `%s` label to approve `%s`",
			sanitizeInline(r.o.Label), short(pr.HeadSHA))
	}
	return p.ApprovedSHA, ""
}

// occupies reports whether a preview holds (or is acquiring) resources.
func occupies(p spec.Preview) bool { return p.Host != "" }

func (r *Reconciler) occupied(ctx context.Context) (int, error) {
	rows, err := r.o.Store.List(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range rows {
		if occupies(p) {
			n++
		}
	}
	return n, nil
}

// block records that a wanted preview is not deployed, releasing anything
// it held.
func (r *Reconciler) block(ctx context.Context, p spec.Preview, exists bool, reason string) error {
	if exists && p.Status == spec.StatusBlocked && p.Error == reason && !occupies(p) {
		return nil // nothing new to say
	}
	if occupies(p) {
		if err := r.release(ctx, p); err != nil {
			return r.fail(ctx, p, "delete failed", err)
		}
		p.Host, p.URL = "", ""
	}
	p.Status, p.Error = spec.StatusBlocked, reason
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return err
	}
	r.comment(ctx, &p, "⏸️ Preview not deployed: "+reason+".")
	return nil
}

func (r *Reconciler) deploy(ctx context.Context, p spec.Preview, pr spec.PullRequest, sha string) error {
	ref := p.Ref
	p.HeadSHA, p.Status, p.Error = sha, spec.StatusDeploying, ""
	p.Host = ref.Host(r.o.Domain)
	p.URL = "https://" + p.Host
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return err
	}
	r.comment(ctx, &p, fmt.Sprintf("⏳ Deploying preview of `%s`…", short(sha)))

	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.sem }()

	projectDir := filepath.Join(r.o.WorkDir, ref.Project())
	dir := filepath.Join(projectDir, sha)
	if err := r.checkout(ctx, ref.Repo, sha, dir); err != nil {
		return r.fail(ctx, p, "download failed", err)
	}
	cfg, err := spec.LoadConfig(dir)
	if err != nil {
		os.RemoveAll(dir)
		return r.fail(ctx, p, "invalid "+spec.ConfigPath, err)
	}
	runInit := cfg.Init != nil && !p.Initialized
	upstream, err := r.o.Backend.Up(ctx, backend.UpRequest{Ref: ref, Dir: dir, Config: cfg, RunInit: runInit})
	if err != nil {
		return r.fail(ctx, p, "deploy failed", err)
	}
	if runInit {
		p.Initialized = true
	}
	if err := r.o.Proxy.AddRoute(ctx, p.Host, upstream); err != nil {
		return r.fail(ctx, p, "routing failed", err)
	}
	p.Status = spec.StatusReady
	if p, err = r.o.Store.Put(ctx, p); err != nil {
		return err
	}
	r.comment(ctx, &p, r.readyBody(p, pr))
	r.pruneCheckouts(projectDir, sha)
	r.log.Info("deployed", "pr", ref.String(), "sha", short(sha), "url", p.URL)
	return nil
}

// checkout downloads sha into dir unless a complete checkout exists. It
// extracts into a temporary sibling and renames, so dir is never partial.
func (r *Reconciler) checkout(ctx context.Context, repo spec.Repo, sha, dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	tmp := dir + ".partial"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := r.o.GitHub.Download(ctx, repo, sha, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, dir)
}

// pruneCheckouts removes every checkout of the project except keep.
func (r *Reconciler) pruneCheckouts(projectDir, keep string) {
	entries, err := os.ReadDir(projectDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() != keep {
			if err := os.RemoveAll(filepath.Join(projectDir, e.Name())); err != nil {
				r.log.Warn("prune checkout", "dir", e.Name(), "err", err)
			}
		}
	}
}

// fail records a failed step on the preview and in the comment.
func (r *Reconciler) fail(ctx context.Context, p spec.Preview, what string, cause error) error {
	p.Status = spec.StatusFailed
	p.Error = what + ": " + r.redact(cause.Error())
	stored, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return errors.Join(cause, err)
	}
	r.comment(ctx, &stored, r.failedBody(stored))
	return fmt.Errorf("%s: %w", what, cause)
}

// release stops the preview and removes its route and checkouts.
func (r *Reconciler) release(ctx context.Context, p spec.Preview) error {
	if err := r.o.Backend.Down(ctx, p.Ref); err != nil {
		return err
	}
	if p.Host != "" {
		if err := r.o.Proxy.RemoveRoute(ctx, p.Host); err != nil {
			return err
		}
	}
	return os.RemoveAll(filepath.Join(r.o.WorkDir, p.Ref.Project()))
}

func (r *Reconciler) teardown(ctx context.Context, p spec.Preview) error {
	p.Status = spec.StatusDeleting
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return err
	}
	if err := r.release(ctx, p); err != nil {
		return r.fail(ctx, p, "delete failed", err)
	}
	if p.CommentID != 0 {
		r.comment(ctx, &p, "🗑️ Preview deleted.")
	}
	if err := r.o.Store.Delete(ctx, p.Ref); err != nil {
		return err
	}
	r.log.Info("deleted", "pr", p.Ref.String())
	return nil
}

// comment writes body as previewd's comment and remembers its id. Failures
// are logged, not returned: the preview itself is fine.
func (r *Reconciler) comment(ctx context.Context, p *spec.Preview, body string) {
	body += "\n\n<sub>previewd · " + r.o.Now().UTC().Format("2006-01-02 15:04 UTC") + "</sub>"
	id, err := r.o.GitHub.UpsertComment(ctx, p.Ref, p.CommentID, body)
	if err != nil {
		r.log.Warn("comment", "pr", p.Ref.String(), "err", err)
		return
	}
	if id == p.CommentID {
		return
	}
	p.CommentID = id
	stored, err := r.o.Store.Put(ctx, *p)
	if err != nil {
		r.log.Warn("store comment id", "pr", p.Ref.String(), "err", err)
		return
	}
	*p = stored
}

// upstreamHint is only used to refresh an existing route; the compose
// backend's upstream is deterministic, so recompute it from the project.
func upstreamHint(p spec.Preview) string { return p.UpstreamAddr }
