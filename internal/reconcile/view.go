package reconcile

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// View is a preview with everything there is to show about it.
type View struct {
	spec.Preview
	Detail    backend.Detail
	ExpiresAt time.Time
}

// Views returns all previews, each in the state that State reports.
func (r *Reconciler) Views(ctx context.Context) ([]View, error) {
	stored, err := r.o.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]View, 0, len(stored))
	refs := make([]spec.PRRef, 0, len(stored))
	for _, p := range stored {
		p, err := r.State(ctx, p.Ref)
		if errors.Is(err, store.ErrNotFound) {
			continue // deleted in the meantime
		}
		if err != nil {
			return nil, err
		}
		views = append(views, View{Preview: p, ExpiresAt: p.PushedAt.Add(r.o.Expire)})
		refs = append(refs, p.Ref)
	}
	details, err := r.o.Backend.Inspect(ctx, refs)
	if err != nil {
		return nil, err
	}
	for i := range views {
		views[i].Detail = details[views[i].Ref]
	}
	return views, nil
}

// Logs writes the last lines of a service's log to w. If the service is
// running, new ones follow until ctx is done. It returns store.ErrNotFound if
// there is no such service. Otherwise it writes at once, if only nothing:
// readers can tell a quiet service from one that does not answer.
func (r *Reconciler) Logs(ctx context.Context, ref spec.PRRef, service string, w io.Writer) error {
	s, err := r.service(ctx, ref, service)
	if err != nil {
		return err
	}
	if _, err := w.Write(nil); err != nil {
		return err
	}
	opts := backend.LogsOptions{Service: service, Tail: 200, Follow: s.State == "running", Bare: true}
	return r.o.Backend.Logs(ctx, ref, opts, w)
}

// Usage measures what a service uses. It returns store.ErrNotFound if there is
// no such service.
func (r *Reconciler) Usage(ctx context.Context, ref spec.PRRef, service string) (backend.Usage, error) {
	if _, err := r.service(ctx, ref, service); err != nil {
		return backend.Usage{}, err
	}
	return r.o.Backend.Usage(ctx, ref, service)
}

// service returns a service of a preview, or store.ErrNotFound.
func (r *Reconciler) service(ctx context.Context, ref spec.PRRef, name string) (backend.Service, error) {
	if _, err := r.o.Store.Get(ctx, ref); err != nil {
		return backend.Service{}, err
	}
	details, err := r.o.Backend.Inspect(ctx, []spec.PRRef{ref})
	if err != nil {
		return backend.Service{}, err
	}
	for _, s := range details[ref].Services {
		if s.Service == name {
			return s, nil
		}
	}
	return backend.Service{}, store.ErrNotFound
}
