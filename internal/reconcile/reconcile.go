// Package reconcile drives previews from desired state (open pull requests
// carrying the preview label, in allowed repositories) to actual state
// (store + backend + proxy).
//
// Work is queued per pull request, one worker each, so every
// read-modify-write of a preview row is serialised. Webhooks only enqueue;
// each pass re-reads the pull request from the API, so it is level-triggered
// and idempotent. A periodic full pass repairs whatever a lost webhook, a
// crash or a restarted proxy left behind.
//
// Orchestration layer: may import spec and the adapter packages, never server
// or cmd.
package reconcile

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/proxy"
	"github.com/z-ph/previewd/internal/spec"
)

// GitHub is what reconcile needs from GitHub (implemented by github.Client).
type GitHub interface {
	PullRequest(ctx context.Context, ref spec.PRRef) (spec.PullRequest, error)
	ListLabeled(ctx context.Context, repo spec.Repo, label string) ([]spec.PullRequest, error)
	CanWrite(ctx context.Context, repo spec.Repo, user string) (bool, error)
	Download(ctx context.Context, repo spec.Repo, sha, dest string) error
	UpsertComment(ctx context.Context, ref spec.PRRef, id int64, body string) (int64, error)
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

	// Repos lists the repositories previewd serves. Events of other
	// repositories are ignored, and their previews torn down. Required.
	Repos []spec.Repo
	// Domain previews live under (pr-<n>-<repo>-<hash>.<Domain>). Required.
	Domain string
	// Label that opts a pull request in. Default "preview".
	Label string
	// AllowForks deploys pull requests from forks, but only commits that
	// somebody with write access approved. Default false: never.
	AllowForks bool
	// WorkDir holds sources while they are being built. Required.
	WorkDir string
	// MaxPreviews caps previews that hold resources. Default 20.
	MaxPreviews int
	// MaxDeploys caps simultaneous downloads and builds. Default 2.
	MaxDeploys int
	// DeployTimeout bounds one deployment, so that a build that hangs does
	// not hold its slot forever. Default 30 minutes.
	DeployTimeout time.Duration
	// Interval between full passes. Default 5 minutes.
	Interval time.Duration
	// Redact lists host paths removed from errors before they are stored
	// and shown on pull requests. WorkDir is always removed.
	Redact []string
	Logger *slog.Logger
}

// Reconciler keeps previews in line with pull requests.
type Reconciler struct {
	o     Options
	log   *slog.Logger
	queue *queue
	slots chan struct{} // held while deploying
	admit sync.Mutex    // serialises counting previews and claiming a place

	memoryMu sync.Mutex
	said     map[spec.PRRef]string  // last comment written, to skip no-op edits
	revived  map[spec.PRRef]string  // commit redeployed because its containers stopped
	kept     map[spec.PRRef]request // requests that failed before they took effect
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
	case !filepath.IsAbs(o.WorkDir):
		return nil, errors.New("reconcile: WorkDir must be an absolute path")
	}
	if o.Label == "" {
		o.Label = "preview"
	}
	if o.MaxPreviews <= 0 {
		o.MaxPreviews = 20
	}
	if o.MaxDeploys <= 0 {
		o.MaxDeploys = 2
	}
	if o.DeployTimeout <= 0 {
		o.DeployTimeout = 30 * time.Minute
	}
	if o.Interval <= 0 {
		o.Interval = 5 * time.Minute
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	r := &Reconciler{
		o:       o,
		log:     o.Logger,
		slots:   make(chan struct{}, o.MaxDeploys),
		said:    map[spec.PRRef]string{},
		revived: map[spec.PRRef]string{},
		kept:    map[spec.PRRef]request{},
	}
	r.queue = newQueue(func(ctx context.Context, ref spec.PRRef, req request) {
		if err := r.sync(ctx, ref, req); err != nil {
			r.log.Warn("sync", "pr", ref.String(), "err", err)
		}
	})
	return r, nil
}

// Run makes a full pass at once and then every Interval. It returns when ctx
// is done and all workers have stopped.
func (r *Reconciler) Run(ctx context.Context) {
	r.queue.open(ctx)
	defer r.queue.close()
	t := time.NewTicker(r.o.Interval)
	defer t.Stop()
	for {
		r.resync(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// HandleEvent queues the pull request of a webhook event. Adding the preview
// label retries a failed commit. Removing it, or closing the pull request,
// withdraws the approval even if the label is back before the next pass: it
// takes less access to add a label than to approve.
func (r *Reconciler) HandleEvent(ev spec.Event) {
	repo, ok := r.served(ev.PR.Ref.Repo)
	if !ok {
		r.log.Info("ignoring event of a repository that is not served", "pr", ev.PR.Ref.String(), "delivery", ev.DeliveryID)
		return
	}
	ours := strings.EqualFold(ev.Label, r.o.Label)
	if !ev.PR.HasLabel(r.o.Label) && !ours {
		return // an unlabeled pull request has no preview
	}
	req := request{
		retry:  ev.Action == "labeled" && ours,
		revoke: ev.Action == "unlabeled" && ours || ev.Action == "closed",
	}
	if ev.Approve != "" {
		// While forks are disabled nothing is approved, so enabling them
		// later does not deploy commits nobody meant to run.
		if !r.o.AllowForks || !ev.SenderIsUser {
			return
		}
		req.approvals = []approval{{by: ev.Sender, sha: ev.Approve}}
	}
	ref := spec.PRRef{Repo: repo, Number: ev.PR.Ref.Number}
	r.log.Info("event", "pr", ref.String(), "action", ev.Action, "sender", ev.Sender, "delivery", ev.DeliveryID)
	r.queue.add(ref, req)
}

// served returns repo as configured, so that differing case in webhooks
// cannot create a second identity for a pull request.
func (r *Reconciler) served(repo spec.Repo) (spec.Repo, bool) {
	for _, s := range r.o.Repos {
		if strings.EqualFold(s.String(), repo.String()) {
			return s, true
		}
	}
	return spec.Repo{}, false
}

// resync queues every labeled pull request of the served repositories and
// every stored preview. Previews of a repository whose listing failed are
// left alone: an API outage must not touch them.
func (r *Reconciler) resync(ctx context.Context) {
	failed := map[spec.Repo]bool{}
	for _, repo := range r.o.Repos {
		prs, err := r.o.GitHub.ListLabeled(ctx, repo, r.o.Label)
		if err != nil {
			r.log.Warn("list labeled pull requests", "repo", repo.String(), "err", err)
			failed[repo] = true
			continue
		}
		for _, pr := range prs {
			r.queue.add(pr.Ref, request{})
		}
	}
	previews, err := r.o.Store.List(ctx)
	if err != nil {
		r.log.Warn("list previews", "err", err)
		return
	}
	for _, p := range previews {
		if !failed[p.Ref.Repo] {
			r.queue.add(p.Ref, request{})
		}
	}
}
