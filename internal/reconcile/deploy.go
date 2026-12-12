package reconcile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/spec"
)

// stepError is a failed step of a deployment or teardown.
type stepError struct {
	what     string
	err      error
	retry    bool // the cause is outside the commit: try it again by itself
	internal bool // about the host, not the commit: details only go to the log
}

func (e *stepError) Error() string { return e.what + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// public is what the pull request may show.
func (e *stepError) public() string {
	if e.internal {
		return e.what + ": see previewd's log"
	}
	return e.Error()
}

// deploy brings up the commit p was claimed for and reports the outcome.
func (r *Reconciler) deploy(ctx context.Context, p spec.Preview, pr spec.PullRequest) error {
	r.comment(ctx, &p, fmt.Sprintf("⏳ Deploying a preview of `%s`…", short(p.HeadSHA)))

	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.slots }()

	if step := r.bringUp(ctx, &p); step != nil {
		return r.fail(ctx, p, pr, step)
	}
	p.Status = spec.StatusReady
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return err
	}
	r.comment(ctx, &p, r.readyBody(p, pr))
	r.log.Info("deployed", "pr", p.Ref.String(), "sha", short(p.HeadSHA), "url", p.URL)
	return nil
}

// bringUp downloads, builds, starts and routes p.HeadSHA. It updates p with
// what was achieved, also when a later step fails. The sources are only
// needed while building and are removed again.
func (r *Reconciler) bringUp(ctx context.Context, p *spec.Preview) *stepError {
	ctx, cancel := context.WithTimeout(ctx, r.o.DeployTimeout)
	defer cancel()

	dir := filepath.Join(r.o.WorkDir, p.Ref.Project())
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			r.log.Warn("remove sources", "pr", p.Ref.String(), "err", err)
		}
	}()
	if err := r.download(ctx, *p, dir); err != nil {
		// A commit that was typed may not exist. The head of a pull request
		// does, although GitHub may need a moment to serve it.
		missing := p.ApprovedSHA != "" && errors.Is(err, github.ErrNotFound)
		return &stepError{what: "download failed", err: err, retry: !missing && !errors.Is(err, github.ErrRejected)}
	}
	cfg, err := spec.LoadConfig(dir)
	if err != nil {
		return &stepError{what: "invalid " + spec.ConfigPath, err: err}
	}
	runInit := cfg.Init != nil && !p.Initialized
	upstream, err := r.o.Backend.Up(ctx, backend.UpRequest{Ref: p.Ref, Dir: dir, Config: cfg, RunInit: runInit})
	if err != nil {
		return &stepError{what: "deploy failed", err: err}
	}
	// Remember the seeding even when previewd is being stopped right now,
	// or the next start would seed the same volumes again.
	p.Upstream = upstream
	p.Initialized = p.Initialized || runInit
	stored, err := r.o.Store.Put(context.WithoutCancel(ctx), *p)
	if err != nil {
		return &stepError{what: "saving the preview failed", err: err, retry: true, internal: true}
	}
	*p = stored
	if err := r.o.Proxy.AddRoute(ctx, p.Host, upstream); err != nil {
		return &stepError{what: "routing failed", err: err, retry: true, internal: true}
	}
	return nil
}

// download fetches the sources into dir, replacing leftovers of a crash.
func (r *Reconciler) download(ctx context.Context, p spec.Preview, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return r.o.GitHub.Download(ctx, p.Ref.Repo, p.HeadSHA, dir)
}

// fail records a failed step on the preview and in the comment. pr is empty
// when the preview is being deleted.
func (r *Reconciler) fail(ctx context.Context, p spec.Preview, pr spec.PullRequest, step *stepError) error {
	p.Status, p.Error, p.Retry = spec.StatusFailed, r.redact(step.public()), step.retry
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return errors.Join(step, err)
	}
	r.comment(ctx, &p, r.failedBody(p, pr))
	return step
}
