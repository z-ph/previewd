package reconcile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	backendfake "github.com/z-ph/previewd/internal/backend/fake"
	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

var (
	repo = spec.Repo{Owner: "acme", Name: "app"}
	ref  = spec.PRRef{Repo: repo, Number: 1}
	sha1 = strings.Repeat("a", 40)
	sha2 = strings.Repeat("b", 40)
	ctx  = context.Background()
)

const composeFile = `
services: {web: {image: nginx}}
x-preview:
  expose: {service: web, port: 80}
`

const composeWithInit = composeFile + `  init: {service: web, command: seed}
`

// fakeGitHub is GitHub as reconcile sees it. Every download has the same
// compose file.
type fakeGitHub struct {
	mu       sync.Mutex
	prs      map[spec.PRRef]spec.PullRequest
	compose  string
	comments []string // every write, oldest first
	gate     chan struct{}
	active   int
	maxSeen  int

	// writers may approve. Everybody else has no write access.
	writers map[string]bool

	getErr, listErr, writeErr, downloadErr, commentErr error
}

func (g *fakeGitHub) CanWrite(_ context.Context, _ spec.Repo, user string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.writers[user], g.writeErr
}

// approved is a request with a comment by maintainer that approves sha.
func approved(sha string) request { return request{approvals: []approval{{"maintainer", sha}}} }

func (g *fakeGitHub) set(pr spec.PullRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prs[pr.Ref] = pr
}

func (g *fakeGitHub) PullRequest(_ context.Context, ref spec.PRRef) (spec.PullRequest, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pr, ok := g.prs[ref]
	if g.getErr != nil || !ok {
		return pr, errors.Join(errors.New("get failed"), g.getErr)
	}
	return pr, nil
}

func (g *fakeGitHub) ListLabeled(_ context.Context, repo spec.Repo, label string) ([]spec.PullRequest, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []spec.PullRequest
	for _, pr := range g.prs {
		if pr.Ref.Repo == repo && pr.Wanted(label) {
			out = append(out, pr)
		}
	}
	return out, g.listErr
}

func (g *fakeGitHub) Download(ctx context.Context, _ spec.Repo, _, dest string) error {
	g.mu.Lock()
	g.active++
	g.maxSeen = max(g.maxSeen, g.active)
	gate, err, file := g.gate, g.downloadErr, g.compose
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.active--
		g.mu.Unlock()
	}()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	if err := os.Mkdir(dest, 0o755); err != nil {
		return err
	}
	if file == "" {
		return nil
	}
	if err := os.Mkdir(filepath.Join(dest, ".preview"), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dest, ".preview", "compose.yml"), []byte(file), 0o644)
}

func (g *fakeGitHub) UpsertComment(_ context.Context, _ spec.PRRef, id int64, body string) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.commentErr != nil {
		return 0, g.commentErr
	}
	g.comments = append(g.comments, body)
	if id == 0 {
		id = 77
	}
	return id, nil
}

func (g *fakeGitHub) last() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.comments) == 0 {
		return ""
	}
	return g.comments[len(g.comments)-1]
}

type world struct {
	t       *testing.T
	gh      *fakeGitHub
	store   *store.Store
	backend *backendfake.Backend
	r       *Reconciler
	opts    Options
}

func newWorld(t *testing.T, change func(*Options)) *world {
	t.Helper()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w := &world{
		t: t, store: st, backend: &backendfake.Backend{},
		gh: &fakeGitHub{writers: map[string]bool{"maintainer": true}, prs: map[spec.PRRef]spec.PullRequest{}, compose: composeFile},
	}
	w.opts = Options{GitHub: w.gh, Store: st, Backend: w.backend,
		Repos: []spec.Repo{repo}, Domain: "example.com", WorkDir: filepath.Join(t.TempDir(), "work")}
	if change != nil {
		change(&w.opts)
	}
	w.restart()
	return w
}

// restart replaces the reconciler, as a restarted previewd would.
func (w *world) restart() {
	w.t.Helper()
	r, err := New(w.opts)
	if err != nil {
		w.t.Fatal(err)
	}
	w.r = r
}

func labeled(ref spec.PRRef, sha string) spec.PullRequest {
	return spec.PullRequest{Ref: ref, HeadSHA: sha, HeadRepo: ref.Repo, Open: true, Labels: []string{"preview"}}
}

func forked(sha string) spec.PullRequest {
	pr := labeled(ref, sha)
	pr.HeadRepo = spec.Repo{Owner: "mallory", Name: "app"}
	return pr
}

func (w *world) sync(req request) error { return w.r.sync(ctx, ref, req) }

func (w *world) mustSync(req request) {
	w.t.Helper()
	if err := w.sync(req); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) preview() spec.Preview {
	w.t.Helper()
	p, err := w.store.Get(ctx, ref)
	if err != nil {
		w.t.Fatal(err)
	}
	return p
}

func (w *world) wantStatus(s spec.Status) spec.Preview {
	w.t.Helper()
	p := w.preview()
	if p.Status != s {
		w.t.Fatalf("status = %s (%s), want %s", p.Status, p.Error, s)
	}
	return p
}

func (w *world) wantComment(parts ...string) {
	w.t.Helper()
	for _, part := range parts {
		if !strings.Contains(w.gh.last(), part) {
			w.t.Errorf("comment %q does not contain %q", w.gh.last(), part)
		}
	}
}

func (w *world) wantGone() {
	w.t.Helper()
	if _, err := w.store.Get(ctx, ref); !errors.Is(err, store.ErrNotFound) {
		w.t.Errorf("row still there: %v", err)
	}
	if _, ok := w.backend.Get(ref); ok {
		w.t.Error("backend still runs the preview")
	}
}

// served returns the upstream of every host that previewd forwards.
func (w *world) served() map[string]string {
	w.t.Helper()
	previews, err := w.store.List(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range previews {
		if p.Upstream != "" {
			out[p.Host] = p.Upstream
		}
	}
	return out
}

func (w *world) ups() int {
	p, _ := w.backend.Get(ref)
	return p.Ups
}

func TestNewValidates(t *testing.T) {
	w := newWorld(t, nil)
	for name, change := range map[string]func(*Options){
		"store":   func(o *Options) { o.Store = nil },
		"repos":   func(o *Options) { o.Repos = nil },
		"domain":  func(o *Options) { o.Domain = "" },
		"workdir": func(o *Options) { o.WorkDir = "relative" },
	} {
		o := w.opts
		change(&o)
		if _, err := New(o); err == nil {
			t.Errorf("missing %s accepted", name)
		}
	}
}

func TestLifecycle(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.compose = composeWithInit
	host := ref.Host("example.com")

	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	p := w.wantStatus(spec.StatusReady)
	if p.HeadSHA != sha1 || p.URL != "https://"+host || p.CommentID != 77 || !p.Initialized {
		t.Fatalf("preview %+v", p)
	}
	if b, _ := w.backend.Get(ref); p.Host != host || p.Upstream == "" || p.Upstream != b.Upstream {
		t.Fatalf("host %q, upstream %q, want %q", p.Host, p.Upstream, b.Upstream)
	}
	w.wantComment("ready", p.URL, short(sha1))
	if entries, _ := os.ReadDir(w.opts.WorkDir); len(entries) != 0 {
		t.Errorf("sources left behind: %v", entries)
	}

	// A push updates in place and does not seed again.
	w.gh.set(labeled(ref, sha2))
	w.mustSync(request{})
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha2 {
		t.Fatalf("preview %+v", p)
	}
	if b, _ := w.backend.Get(ref); b.Ups != 2 || b.Inits != 1 {
		t.Fatalf("ups %d, inits %d", b.Ups, b.Inits)
	}

	// Nothing changed: no deploy, no comment edit.
	edits := len(w.gh.comments)
	w.mustSync(request{})
	if w.ups() != 2 || len(w.gh.comments) != edits {
		t.Errorf("idle pass: ups %d, comment edits %d -> %d", w.ups(), edits, len(w.gh.comments))
	}

	pr := labeled(ref, sha2)
	pr.Labels = nil
	w.gh.set(pr)
	w.mustSync(request{})
	w.wantGone()
	w.wantComment("deleted")
}

func TestClosedAndNeverWanted(t *testing.T) {
	w := newWorld(t, nil)
	pr := labeled(ref, sha1)
	pr.Open = false
	w.gh.set(pr)
	w.mustSync(request{})
	if len(w.backend.Calls()) != 0 || len(w.gh.comments) != 0 {
		t.Fatalf("touched a pull request without a preview: %v %v", w.backend.Calls(), w.gh.comments)
	}
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	w.gh.set(pr)
	w.mustSync(request{})
	w.wantGone()
}

func TestDownloadFailureRetries(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.gh.downloadErr = errors.New("TLS handshake timeout")
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusFailed)
	w.wantComment("download failed: TLS handshake timeout", "tries again by itself")
	w.gh.downloadErr = nil
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

func TestPermanentFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		breakIt func(*world)
		want    string
	}{
		"rejected archive": {func(w *world) { w.gh.downloadErr = fmt.Errorf("extract: %w", github.ErrRejected) }, "download failed"},
		"no compose file":  {func(w *world) { w.gh.compose = "" }, "invalid .preview/compose.yml"},
		"build":            {func(w *world) { w.backend.UpErr = errors.New("exit status 1") }, "deploy failed: exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, nil)
			w.gh.set(labeled(ref, sha1))
			tt.breakIt(w)
			if err := w.sync(request{}); err == nil {
				t.Fatal("no error")
			}
			w.wantStatus(spec.StatusFailed)
			w.wantComment(tt.want, "Push a fix")
			w.gh.compose, w.gh.downloadErr, w.backend.UpErr = composeFile, nil, nil

			w.mustSync(request{})
			w.wantStatus(spec.StatusFailed) // same commit: not tried again
			w.mustSync(request{retry: true})
			w.wantStatus(spec.StatusReady) // label re-added
		})
	}
}

func TestFailedUpdateKeepsOldVersion(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	w.gh.set(labeled(ref, sha2))
	w.backend.UpErr = errors.New("boom")
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusFailed)
	if len(w.served()) != 1 {
		t.Error("the running version is not served any more")
	}
}

func TestNotRunning(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})

	w.backend.StatusErr = errors.New("cannot connect to docker")
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	if p := w.wantStatus(spec.StatusReady); w.ups() != 1 {
		t.Fatalf("redeployed while docker was unreachable: %+v", p)
	}
	w.backend.StatusErr = nil
	stop := func() {
		if err := w.backend.Down(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	w.mustSync(request{})
	if w.ups() != 1 {
		t.Error("not redeployed")
	}
	w.wantStatus(spec.StatusReady)

	// It stops again: report it instead of rebuilding on every pass.
	stop()
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusFailed)
	w.wantComment("stopped running: no running containers", "Push a fix")
	w.mustSync(request{})
	if w.ups() != 0 {
		t.Error("rebuilt a commit that keeps stopping")
	}
	w.mustSync(request{retry: true})
	w.wantStatus(spec.StatusReady)
	w.restart() // a new process may revive it again
	stop()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

func TestStoppedNamesServices(t *testing.T) {
	st := backend.Status{Services: []backend.ServiceState{{Service: "web", State: "exited"}, {Service: "db", State: "running"},
		{Service: "migrate", State: "exited", Done: true}, {Service: "job", State: "restarting"}}}
	if got, want := stopped(st), `service "web" is exited, service "job" is restarting`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// previewd is stopped after the init hook ran but before the preview is
// ready: the next start must not seed the same volumes again.
func TestSeedingIsRememberedOnShutdown(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.compose = composeWithInit
	w.gh.set(labeled(ref, sha1))
	stop, cancel := context.WithCancel(ctx)
	w.opts.Backend = stopAfterUp{w.backend, cancel}
	w.restart()
	if err := w.r.sync(stop, ref, request{}); err == nil {
		t.Fatal("no error")
	}
	w.opts.Backend = w.backend
	w.restart()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
	if b, _ := w.backend.Get(ref); b.Ups != 2 || b.Inits != 1 {
		t.Errorf("ups %d, inits %d", b.Ups, b.Inits)
	}
}

type stopAfterUp struct {
	*backendfake.Backend
	stop context.CancelFunc
}

func (b stopAfterUp) Up(ctx context.Context, req backend.UpRequest) (string, error) {
	defer b.stop()
	return b.Backend.Up(ctx, req)
}

func TestInterruptedDeployResumes(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	stop, cancel := context.WithCancel(ctx)
	w.gh.gate = make(chan struct{})
	done := make(chan error)
	go func() { done <- w.r.sync(stop, ref, request{}) }()
	waitFor(t, func() bool { w.gh.mu.Lock(); defer w.gh.mu.Unlock(); return w.gh.active == 1 })
	cancel()
	if err := <-done; err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusDeploying)

	w.gh.gate = nil
	if err := os.MkdirAll(filepath.Join(w.opts.WorkDir, ref.Project(), "junk"), 0o700); err != nil { // crash leftovers
		t.Fatal(err)
	}
	w.restart()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

func TestDeployTimeout(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.DeployTimeout = 20 * time.Millisecond })
	w.gh.set(labeled(ref, sha1))
	w.gh.gate = make(chan struct{})
	if err := w.sync(request{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	w.wantStatus(spec.StatusFailed)
}

func TestForks(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(forked(sha1))
	w.mustSync(approved(sha1))
	w.wantStatus(spec.StatusBlocked)
	w.wantComment("disabled for pull requests from forks")

	w = newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.compose = composeWithInit
	w.gh.set(forked(sha1))
	w.mustSync(request{})
	w.wantStatus(spec.StatusBlocked)
	w.wantComment("approval", "\n/preview "+sha1+"\n")
	w.mustSync(request{retry: true}) // the label approves nothing
	w.mustSync(request{approvals: []approval{{"mallory", sha1}}})
	w.wantStatus(spec.StatusBlocked)
	if len(w.backend.Calls()) != 0 {
		t.Fatalf("ran unapproved code: %v", w.backend.Calls())
	}

	w.mustSync(approved(sha1))
	if strings.Contains(w.gh.last(), "approve") {
		t.Errorf("asks to approve an approved commit: %q", w.gh.last())
	}
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha1 {
		t.Fatalf("preview %+v", p)
	}
	// A push after the approval is announced but not deployed.
	w.gh.set(forked(sha2))
	w.mustSync(request{})
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha1 || w.ups() != 1 {
		t.Fatalf("deployed an unapproved commit: %+v", p)
	}
	w.wantComment(short(sha1), "not approved", "\n/preview "+sha2+"\n")
	// Somebody else's comment does not cancel the maintainer's.
	w.mustSync(request{approvals: []approval{{"maintainer", sha2}, {"mallory", sha1}}})
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha2 {
		t.Fatalf("preview %+v", p)
	}

	// Forks get disabled: everything is released, and a later preview is
	// seeded again because its volumes are new.
	w.opts.AllowForks = false
	w.restart()
	w.mustSync(request{})
	if p := w.wantStatus(spec.StatusBlocked); p.Host != "" || p.Initialized {
		t.Fatalf("preview %+v", p)
	}
	if _, ok := w.backend.Get(ref); ok || len(w.served()) != 0 {
		t.Fatal("resources not released")
	}
	w.opts.AllowForks = true
	w.restart()
	w.mustSync(request{})
	if b, _ := w.backend.Get(ref); b.Inits != 1 {
		t.Errorf("new volumes not seeded")
	}
}

func TestApprovalSurvivesGitHubOutage(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(forked(sha1))
	w.gh.getErr = errors.New("502")
	if err := w.sync(approved(sha2)); err == nil {
		t.Fatal("no error")
	}
	w.gh.getErr, w.gh.writeErr = nil, errors.New("502")
	w.mustSync(approved(sha1)) // replaces the approval of sha2
	w.wantStatus(spec.StatusBlocked)
	w.gh.writeErr = nil
	w.mustSync(request{})
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha1 || len(w.r.kept) != 0 {
		t.Fatalf("preview %+v, kept %v", p, w.r.kept)
	}
}

// Adding a label takes less access than approving, so it must not bring back
// an approval that was withdrawn by removing the label.
func TestWithdrawnApprovalStaysWithdrawn(t *testing.T) {
	label, unlabel := event(forked(sha1), "labeled", "preview", true), event(forked(sha1), "unlabeled", "preview", true)
	for name, withdraw := range map[string]func(*world){
		"label back before the next pass": func(w *world) {
			w.r.HandleEvent(unlabel)
			w.r.HandleEvent(label)
			w.mustSync(w.r.queue.jobs[ref].req)
		},
		"GitHub is down meanwhile": func(w *world) {
			w.gh.getErr = errors.New("502")
			if err := w.sync(request{revoke: true}); err == nil {
				t.Error("no error")
			}
			if len(w.served()) != 0 {
				t.Error("still served")
			}
			w.gh.getErr = nil
			w.mustSync(request{retry: true})
		},
		"the store fails meanwhile": func(w *world) {
			down, cancel := context.WithCancel(ctx)
			cancel()
			if err := w.r.sync(down, ref, request{revoke: true}); err == nil {
				t.Error("no error")
			}
			w.mustSync(request{retry: true})
		},
		"deleting fails": func(w *world) {
			w.gh.set(spec.PullRequest{Ref: ref, Open: true, HeadSHA: sha1})
			w.backend.DownErr = errors.New("boom")
			if err := w.sync(request{}); err == nil { // a pass without the webhook
				t.Error("no error")
			}
			if len(w.served()) != 0 {
				t.Error("still served")
			}
			w.backend.DownErr = nil
			w.gh.set(forked(sha1))
			w.mustSync(request{retry: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, func(o *Options) { o.AllowForks = true })
			w.gh.set(forked(sha1))
			w.mustSync(approved(sha1))
			w.wantStatus(spec.StatusReady)
			withdraw(w)
			w.wantStatus(spec.StatusBlocked)
			if _, ok := w.backend.Get(ref); ok {
				t.Error("still running")
			}
			w.mustSync(approved(sha1))
			w.wantStatus(spec.StatusReady)
		})
	}
}

func TestRequestSurvivesStoreFailure(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(forked(sha1))
	down, cancel := context.WithCancel(ctx)
	cancel() // the store refuses a cancelled context
	if err := w.r.sync(down, ref, approved(sha1)); err == nil {
		t.Fatal("no error")
	}
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

// A typo in an approval must not download forever. The head of a pull request
// exists, so that is worth another attempt.
func TestMissingCommit(t *testing.T) {
	missing := fmt.Errorf("download: %w", github.ErrNotFound)
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.downloadErr = missing
	w.gh.set(forked(sha1))
	if err := w.sync(approved(sha2)); err == nil {
		t.Fatal("no error")
	}
	if p := w.wantStatus(spec.StatusFailed); p.Retry {
		t.Error("retries a commit that does not exist")
	}
	w.wantComment("can try this commit again by commenting `/preview "+sha2+"`", "\n/preview "+sha1+"\n")

	w = newWorld(t, nil)
	w.gh.downloadErr = missing
	w.gh.set(labeled(ref, sha1))
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	if p := w.wantStatus(spec.StatusFailed); !p.Retry {
		t.Error("gives up on the head commit")
	}
}

// The approved commit runs, also when the fork has moved on in between.
func TestApprovalIsForOneCommit(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(forked(sha2))
	w.mustSync(approved(sha1))
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha1 {
		t.Fatalf("preview %+v", p)
	}
	w.wantComment("not approved", "\n/preview "+sha2+"\n")
}

// Removing the label would discard the approval, so the way to try again is
// to approve again.
func TestFailedForkIsRetriedByApproval(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(forked(sha1))
	w.backend.UpErr = errors.New("boom")
	if err := w.sync(approved(sha1)); err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusFailed)
	w.wantComment("by commenting `/preview " + sha1 + "`")
	w.backend.UpErr = nil
	w.mustSync(request{})
	w.wantStatus(spec.StatusFailed)
	w.mustSync(approved(sha1))
	w.wantStatus(spec.StatusReady)
}

func TestApprovalMeansNothingWithoutFork(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(labeled(ref, sha2))
	w.mustSync(approved(sha1))
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha2 || p.ApprovedSHA != "" {
		t.Fatalf("preview %+v", p)
	}
}

// killedInDown stops previewd while it deletes a preview.
type killedInDown struct {
	*backendfake.Backend
	stop context.CancelFunc
}

func (b killedInDown) Down(ctx context.Context, _ spec.PRRef) error {
	b.stop()
	return ctx.Err()
}

// previewd may stop between the steps of blocking a preview. If the commit is
// wanted again afterwards, it must be deployed again and not look ready.
func TestInterruptedBlock(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(forked(sha1))
	w.mustSync(approved(sha1))
	stop, cancel := context.WithCancel(ctx)
	w.opts.AllowForks, w.opts.Backend = false, killedInDown{w.backend, cancel}
	w.restart()
	if err := w.r.sync(stop, ref, request{}); err == nil {
		t.Fatal("no error")
	}
	w.opts.AllowForks, w.opts.Backend = true, w.backend
	w.restart()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
	if len(w.served()) != 1 {
		t.Error("ready but not served")
	}
}

func TestDeleteFailureRetries(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.AllowForks = true })
	w.gh.set(forked(sha1))
	w.mustSync(approved(sha1))
	w.backend.DownErr = errors.New("boom")

	w.opts.AllowForks = false
	w.restart()
	if err := w.sync(request{}); err == nil { // block
		t.Fatal("no error")
	}
	if len(w.served()) != 0 {
		t.Error("a blocked preview is still served")
	}
	w.gh.set(spec.PullRequest{Ref: ref})
	if err := w.sync(request{}); err == nil { // teardown
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusFailed)
	w.wantComment("delete failed: see previewd's log", "tries again by itself")
	if strings.Contains(w.gh.last(), "boom") {
		t.Error("comment shows details about the host")
	}
	w.backend.DownErr = nil
	w.mustSync(request{})
	w.wantGone()
}

func TestLimit(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.MaxPreviews = 1 })
	other := spec.PRRef{Repo: repo, Number: 2}
	w.gh.set(labeled(other, sha1))
	if err := w.r.sync(ctx, other, request{}); err != nil {
		t.Fatal(err)
	}
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	w.wantStatus(spec.StatusBlocked)
	w.wantComment("limit of 1 previews")
	w.gh.set(labeled(other, sha2)) // an existing preview may still update
	if err := w.r.sync(ctx, other, request{}); err != nil {
		t.Fatal(err)
	}
	w.gh.set(spec.PullRequest{Ref: other})
	if err := w.r.sync(ctx, other, request{}); err != nil {
		t.Fatal(err)
	}
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

func TestRepoNoLongerServed(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	w.opts.Repos = []spec.Repo{{Owner: "acme", Name: "other"}}
	w.restart()
	w.gh.getErr = errors.New("no access")
	w.mustSync(request{})
	w.wantGone()
	w.mustSync(request{}) // already gone
}

func TestGitHubErrorKeepsPreview(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	w.gh.getErr = errors.New("502")
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusReady)
}

func TestCommentFailureIsRetried(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.commentErr = errors.New("rate limited")
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	if p := w.wantStatus(spec.StatusReady); p.CommentID != 0 {
		t.Fatalf("comment id %d", p.CommentID)
	}
	w.gh.commentErr = nil
	w.mustSync(request{})
	w.wantComment("ready")
	if w.preview().CommentID != 77 {
		t.Error("comment id not stored")
	}
}

func TestClosedStore(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.store.Close()
	if err := w.sync(request{}); err == nil {
		t.Error("no error")
	}
	w.r.resync(ctx) // logs, does not panic
}
