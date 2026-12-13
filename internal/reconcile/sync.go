package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// sync does what req asks for, or looks after the preview when it asks for
// nothing. The queue guarantees that it does not run concurrently for the
// same pull request.
func (r *Reconciler) sync(ctx context.Context, ref spec.PRRef, req request) error {
	p, err := r.o.Store.Get(ctx, ref)
	exists := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	switch {
	case exists && (req.remove || p.Status == spec.StatusDeleting || req.push == nil && r.expired(p)):
		if err := r.teardown(ctx, p); err != nil {
			return err
		}
		exists, p = false, spec.Preview{}
	case exists && req.push == nil:
		return r.maintain(ctx, p)
	}
	if req.push == nil {
		// Without a row there may be sources of a push that was cancelled.
		return r.o.Sources.Delete(ref)
	}
	r.setRevived(ref, false)
	if exists && p.Status == spec.StatusReady && p.HeadSHA == req.push.sha {
		// It runs already, but it is wanted for longer.
		p.PushedAt = req.push.at
		if p, err = r.o.Store.Put(ctx, p); err != nil {
			return err
		}
		return r.maintain(ctx, p)
	}
	p.Ref = ref
	return r.accept(ctx, p, *req.push)
}

// expired reports whether nobody pushed to p for too long.
func (r *Reconciler) expired(p spec.Preview) bool {
	return r.o.Now().Sub(p.PushedAt) > r.o.Expire
}

// accept makes the pushed commit the one that p holds, and deploys it.
func (r *Reconciler) accept(ctx context.Context, p spec.Preview, in push) error {
	p.HeadSHA, p.PushedAt = in.sha, in.at
	if err := r.o.Sources.Keep(p.Ref, in.sha, in.archive); err != nil {
		return r.fail(ctx, p, &stepError{what: "storing the sources failed", err: err, internal: true})
	}
	p, full, err := r.claim(ctx, p)
	if err != nil {
		return err
	}
	if full {
		if err := r.o.Sources.Delete(p.Ref); err != nil {
			r.log.Warn("delete sources", "pr", p.Ref.String(), "err", err)
		}
		return r.fail(ctx, p, &stepError{what: "not deployed",
			err: fmt.Errorf("the limit of %d previews is reached. Delete another preview, then try again", r.o.MaxPreviews)})
	}
	if err := r.o.Sources.Prune(p.Ref, p.HeadSHA); err != nil {
		r.log.Warn("delete replaced sources", "pr", p.Ref.String(), "err", err)
	}
	return r.deploy(ctx, p)
}

// maintain repairs a preview that nobody asked to change.
func (r *Reconciler) maintain(ctx context.Context, p spec.Preview) error {
	switch p.Status {
	case spec.StatusDeploying:
		r.log.Info("resuming an interrupted deployment", "pr", p.Ref.String())
		return r.deploy(ctx, p)
	case spec.StatusReady:
		st, err := r.o.Backend.Status(ctx, p.Ref)
		if err != nil || st.Running() {
			return err // cannot tell; do not redeploy on a docker hiccup
		}
		// A host restart is repaired by deploying again. A commit that keeps
		// stopping is broken; do not rebuild it on every pass.
		if r.setRevived(p.Ref, true) {
			return r.fail(ctx, p, &stepError{what: "the preview stopped running", err: errors.New(stopped(st))})
		}
		r.log.Info("preview is not running, redeploying", "pr", p.Ref.String())
		return r.deploy(ctx, p)
	}
	return nil
}

// setRevived records whether ref was deployed again because it stopped, and
// returns what was recorded before. A restart of previewd forgets it.
func (r *Reconciler) setRevived(ref spec.PRRef, revived bool) (before bool) {
	r.revivedMu.Lock()
	defer r.revivedMu.Unlock()
	before = r.revived[ref]
	if revived {
		r.revived[ref] = true
	} else {
		delete(r.revived, ref)
	}
	return before
}

// stopped names the services that should be running but are not.
func stopped(st backend.Status) string {
	var out []string
	for _, s := range st.Services {
		if s.State != "running" && !s.Done {
			out = append(out, fmt.Sprintf("service %q is %s", s.Service, s.State))
		}
	}
	if len(out) == 0 {
		return "no running containers"
	}
	return strings.Join(out, ", ")
}

// occupies reports whether a preview holds, or is acquiring, resources.
func occupies(p spec.Preview) bool { return p.Host != "" }

// claim records that p is being deployed, unless it would be one preview too
// many.
func (r *Reconciler) claim(ctx context.Context, p spec.Preview) (_ spec.Preview, full bool, err error) {
	r.admit.Lock()
	defer r.admit.Unlock()
	if !occupies(p) {
		previews, err := r.o.Store.List(ctx)
		if err != nil {
			return p, false, err
		}
		n := 0
		for _, other := range previews {
			if occupies(other) {
				n++
			}
		}
		if n >= r.o.MaxPreviews {
			return p, true, nil
		}
	}
	p.Status, p.Error = spec.StatusDeploying, ""
	p.Host = p.Ref.Host(r.o.Domain)
	p.URL = "https://" + p.Host
	p, err = r.o.Store.Put(ctx, p)
	return p, false, err
}

// teardown removes a preview. If it fails, the next pass tries again.
func (r *Reconciler) teardown(ctx context.Context, p spec.Preview) error {
	// Without an upstream the preview is not served any more, even if
	// deleting it fails.
	p.Status, p.Upstream = spec.StatusDeleting, ""
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return err
	}
	if err := r.o.Backend.Down(ctx, p.Ref); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	if err := r.o.Sources.Delete(p.Ref); err != nil {
		return fmt.Errorf("delete sources: %w", err)
	}
	if err := r.o.Store.Delete(ctx, p.Ref); err != nil {
		return err
	}
	r.setRevived(p.Ref, false)
	r.log.Info("deleted", "pr", p.Ref.String())
	return nil
}
