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

// sync brings one pull request's preview in line with GitHub. The queue
// guarantees that it does not run concurrently for the same pull request.
func (r *Reconciler) sync(ctx context.Context, ref spec.PRRef, req request) error {
	p, err := r.o.Store.Get(ctx, ref)
	exists := err == nil
	if errors.Is(err, store.ErrNotFound) {
		p = spec.Preview{Ref: ref, Status: spec.StatusBlocked}
	} else if err != nil {
		return err
	}

	if _, ok := r.served(ref.Repo); !ok {
		if !exists {
			return nil
		}
		return r.teardown(ctx, p)
	}

	// Persist the request before anything can fail: it is not repeated.
	if req.approve != "" || (req.retry && exists) {
		p.Retry = true
		if req.approve != "" {
			p.ApprovedSHA = req.approve
		}
		if p, err = r.o.Store.Put(ctx, p); err != nil {
			return err
		}
		exists = true
	}

	pr, err := r.o.GitHub.PullRequest(ctx, ref)
	if err != nil {
		return err
	}
	if !pr.Wanted(r.o.Label) {
		if !exists {
			return nil
		}
		return r.teardown(ctx, p)
	}
	sha, reason := r.target(pr, p)
	if reason != "" {
		return r.block(ctx, p, reason)
	}
	if p.HeadSHA == sha {
		done, err := r.settled(ctx, &p, pr)
		if done || err != nil {
			return err
		}
	}
	p, full, err := r.claim(ctx, p, sha)
	if err != nil {
		return err
	}
	if full {
		return r.block(ctx, p, fmt.Sprintf("the limit of %d previews is reached. It deploys when another preview is removed", r.o.MaxPreviews))
	}
	return r.deploy(ctx, p, pr)
}

// target picks the commit to deploy, or a reason not to deploy.
func (r *Reconciler) target(pr spec.PullRequest, p spec.Preview) (sha, reason string) {
	switch {
	case !pr.FromFork():
		return pr.HeadSHA, ""
	case !r.o.AllowForks:
		return "", "previews are disabled for pull requests from forks"
	case p.ApprovedSHA == "":
		return "", fmt.Sprintf("commits from forks need a maintainer's approval. Remove and re-add the `%s` label to approve `%s`",
			r.o.Label, short(pr.HeadSHA))
	}
	return p.ApprovedSHA, ""
}

// settled reports whether the commit p already holds needs no deployment:
// it runs, or it failed and nothing asked for another attempt.
func (r *Reconciler) settled(ctx context.Context, p *spec.Preview, pr spec.PullRequest) (bool, error) {
	switch p.Status {
	case spec.StatusReady:
		st, err := r.o.Backend.Status(ctx, p.Ref)
		if err != nil {
			return false, err // cannot tell; do not redeploy on a docker hiccup
		}
		if !st.Running() {
			// A host restart is repaired by deploying again. A commit that
			// keeps stopping is broken; do not rebuild it on every pass.
			if r.revive(*p) {
				r.log.Info("preview is not running, redeploying", "pr", p.Ref.String())
				return false, nil
			}
			return true, r.fail(ctx, *p, &stepError{what: "the preview stopped running", err: errors.New(stopped(st))})
		}
		if err := r.restoreRoute(ctx, *p); err != nil {
			return false, err
		}
		r.comment(ctx, p, r.readyBody(*p, pr))
		return true, nil
	case spec.StatusFailed:
		if p.Retry {
			return false, nil
		}
		// An earlier commit may still be running behind the same host.
		if err := r.restoreRoute(ctx, *p); err != nil {
			return false, err
		}
		r.comment(ctx, p, r.failedBody(*p))
		return true, nil
	}
	return false, nil
}

// revive reports whether p's commit may be deployed again because it
// stopped: once, until previewd restarts.
func (r *Reconciler) revive(p spec.Preview) bool {
	r.memoryMu.Lock()
	defer r.memoryMu.Unlock()
	if r.revived[p.Ref] == p.HeadSHA {
		return false
	}
	r.revived[p.Ref] = p.HeadSHA
	return true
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

// restoreRoute re-adds the route, which a restarted proxy has forgotten.
func (r *Reconciler) restoreRoute(ctx context.Context, p spec.Preview) error {
	if p.Upstream == "" {
		return nil
	}
	return r.o.Proxy.AddRoute(ctx, p.Host, p.Upstream)
}

// occupies reports whether a preview holds, or is acquiring, resources.
func occupies(p spec.Preview) bool { return p.Host != "" }

// claim records that sha is being deployed, unless p would be one preview
// too many.
func (r *Reconciler) claim(ctx context.Context, p spec.Preview, sha string) (_ spec.Preview, full bool, err error) {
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
	p.HeadSHA, p.Status, p.Error, p.Retry = sha, spec.StatusDeploying, "", false
	p.Host = p.Ref.Host(r.o.Domain)
	p.URL = "https://" + p.Host
	p, err = r.o.Store.Put(ctx, p)
	return p, false, err
}

// block records why a wanted preview is not deployed, releasing anything it
// held.
func (r *Reconciler) block(ctx context.Context, p spec.Preview, reason string) error {
	if occupies(p) {
		if err := r.release(ctx, p); err != nil {
			return r.fail(ctx, p, &stepError{what: "delete failed", err: err, retry: true, internal: true})
		}
		p.HeadSHA, p.Host, p.URL, p.Upstream, p.Initialized = "", "", "", "", false
	}
	if p.Status != spec.StatusBlocked || p.Error != reason {
		p.Status, p.Error = spec.StatusBlocked, reason
		var err error
		if p, err = r.o.Store.Put(ctx, p); err != nil {
			return err
		}
	}
	r.comment(ctx, &p, blockedBody(p))
	return nil
}

// teardown removes a preview that is no longer wanted.
func (r *Reconciler) teardown(ctx context.Context, p spec.Preview) error {
	p.Status = spec.StatusDeleting
	p, err := r.o.Store.Put(ctx, p)
	if err != nil {
		return err
	}
	if err := r.release(ctx, p); err != nil {
		return r.fail(ctx, p, &stepError{what: "delete failed", err: err, retry: true, internal: true})
	}
	if p.CommentID != 0 {
		r.comment(ctx, &p, deletedBody)
	}
	if err := r.o.Store.Delete(ctx, p.Ref); err != nil {
		return err
	}
	r.forget(p.Ref)
	r.log.Info("deleted", "pr", p.Ref.String())
	return nil
}

// release removes the route, containers, volumes and images of a preview.
func (r *Reconciler) release(ctx context.Context, p spec.Preview) error {
	if p.Host != "" {
		if err := r.o.Proxy.RemoveRoute(ctx, p.Host); err != nil {
			return err
		}
	}
	return r.o.Backend.Down(ctx, p.Ref)
}
