package reconcile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/source"
	"github.com/z-ph/previewd/internal/spec"
)

// stepError is a failed step of a deployment.
type stepError struct {
	what     string
	err      error
	internal bool // about the host, not the commit: details only go to the log
}

func (e *stepError) Error() string { return e.what + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// public is what clients may see.
func (e *stepError) public() string {
	if e.internal {
		return e.what + ": see previewd's log"
	}
	return e.Error()
}

// deploy brings up the commit that p holds and records the outcome.
func (r *Reconciler) deploy(ctx context.Context, p spec.Preview) error {
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.slots }()

	if step := r.bringUp(ctx, &p); step != nil {
		return r.fail(ctx, p, step)
	}
	p.Status = spec.StatusReady
	if _, err := r.o.Store.Put(ctx, p); err != nil {
		return err
	}
	r.log.Info("deployed", "pr", p.Ref.String(), "sha", p.HeadSHA, "url", p.URL)
	return nil
}

// bringUp unpacks, builds and starts p.HeadSHA. It updates p with what was
// achieved, also when a later step fails.
func (r *Reconciler) bringUp(ctx context.Context, p *spec.Preview) *stepError {
	ctx, cancel := context.WithTimeout(ctx, r.o.DeployTimeout)
	defer cancel()

	dir := filepath.Join(r.o.WorkDir, p.Ref.Project())
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			r.log.Warn("remove sources", "pr", p.Ref.String(), "err", err)
		}
	}()
	if err := r.unpack(*p, dir); err != nil {
		known := errors.Is(err, source.ErrRejected) || errors.Is(err, source.ErrMissing)
		return &stepError{what: "reading the sources failed", err: err, internal: !known}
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
		return &stepError{what: "saving the preview failed", err: err, internal: true}
	}
	*p = stored
	return nil
}

// unpack puts the sources into dir, replacing leftovers of a crash.
func (r *Reconciler) unpack(p spec.Preview, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return r.o.Sources.Extract(p.Ref, p.HeadSHA, dir)
}

// fail records a failed step on the preview.
func (r *Reconciler) fail(ctx context.Context, p spec.Preview, step *stepError) error {
	p.Status, p.Error = spec.StatusFailed, r.redact(step.public())
	if _, err := r.o.Store.Put(ctx, p); err != nil {
		return errors.Join(step, err)
	}
	return step
}

// redact removes host paths from an error.
func (r *Reconciler) redact(s string) string {
	for _, path := range append([]string{r.o.WorkDir}, r.o.Redact...) {
		if path != "" {
			s = strings.ReplaceAll(s, path, "…")
		}
	}
	return s
}
