// Package reconcile drives previews from desired state (the newest source
// archive a client pushed, or no preview) to actual state (store + backend).
// The store also says which container serves which host.
//
// Work is queued per pull request, one worker each, so every
// read-modify-write of a preview row is serialised. Requests only enqueue.
// They may get lost when previewd stops, or when the store fails: State then
// shows that nothing happened, and the client asks again. What a worker has
// started is in the store, and a periodic pass finishes it.
//
// Orchestration layer: may import spec and the adapter packages, never server
// or cmd.
package reconcile

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/source"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// ErrStopping is returned for requests that arrive while previewd stops.
var ErrStopping = errors.New("previewd is stopping")

// Store is what reconcile needs from persistence (implemented by store.Store).
type Store interface {
	Get(ctx context.Context, ref spec.PRRef) (spec.Preview, error)
	Put(ctx context.Context, p spec.Preview) (spec.Preview, error)
	Delete(ctx context.Context, ref spec.PRRef) error
	List(ctx context.Context) ([]spec.Preview, error)
}

// Options configures a Reconciler.
type Options struct {
	Store   Store
	Sources *source.Dir
	Backend backend.Backend

	// Domain previews live under (pr-<n>-<repo>-<hash>.<Domain>). Required.
	Domain string
	// WorkDir holds sources while they are being built. Required.
	WorkDir string
	// MaxPreviews caps previews that hold resources. Default 20.
	MaxPreviews int
	// MaxDeploys caps simultaneous builds. Default 2.
	MaxDeploys int
	// Expire is how long a preview stays after its last push. Clients delete
	// previews, but nothing else tells when one fails to. Default 7 days.
	Expire time.Duration
	// DeployTimeout bounds one deployment, so that a build that hangs does
	// not hold its slot forever. Default 30 minutes.
	DeployTimeout time.Duration
	// Interval between passes over all previews. Default 5 minutes.
	Interval time.Duration
	// Redact lists host paths removed from errors before they are stored
	// and sent to clients. WorkDir is always removed.
	Redact []string
	// Now is the clock. Default time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// Reconciler keeps previews in line with what clients asked for.
type Reconciler struct {
	o     Options
	log   *slog.Logger
	queue *queue
	slots chan struct{} // held while deploying
	admit sync.Mutex    // serialises counting previews and claiming a place

	revivedMu sync.Mutex
	revived   map[spec.PRRef]bool // redeployed because its containers stopped
}

// New validates o and returns a Reconciler. Call Run to start it.
func New(o Options) (*Reconciler, error) {
	switch {
	case o.Store == nil || o.Sources == nil || o.Backend == nil:
		return nil, errors.New("reconcile: Store, Sources and Backend are required")
	case o.Domain == "":
		return nil, errors.New("reconcile: Domain is required")
	case !filepath.IsAbs(o.WorkDir):
		return nil, errors.New("reconcile: WorkDir must be an absolute path")
	}
	if o.MaxPreviews <= 0 {
		o.MaxPreviews = 20
	}
	if o.MaxDeploys <= 0 {
		o.MaxDeploys = 2
	}
	if o.Expire <= 0 {
		o.Expire = 7 * 24 * time.Hour
	}
	if o.DeployTimeout <= 0 {
		o.DeployTimeout = 30 * time.Minute
	}
	if o.Interval <= 0 {
		o.Interval = 5 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	r := &Reconciler{
		o:       o,
		log:     o.Logger,
		slots:   make(chan struct{}, o.MaxDeploys),
		revived: map[spec.PRRef]bool{},
	}
	r.queue = newQueue(func(ctx context.Context, ref spec.PRRef, req request) {
		if err := r.sync(ctx, ref, req); err != nil {
			r.log.Warn("sync", "pr", ref.String(), "err", err)
		}
		r.discard(req)
	})
	return r, nil
}

// Run looks at every stored preview at once and then every Interval. It
// returns when ctx is done and all workers have stopped.
func (r *Reconciler) Run(ctx context.Context) {
	r.deleteOrphans(ctx)
	r.queue.open(ctx)
	defer func() {
		for _, req := range r.queue.close() {
			r.discard(req)
		}
	}()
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

// deleteOrphans deletes sources without a preview: previewd died, or the store
// failed, after they were kept. No worker may run yet.
func (r *Reconciler) deleteOrphans(ctx context.Context) {
	previews, err := r.o.Store.List(ctx)
	if err == nil {
		refs := make([]spec.PRRef, len(previews))
		for i, p := range previews {
			refs[i] = p.Ref
		}
		err = r.o.Sources.DeleteExcept(refs)
	}
	if err != nil {
		r.log.Warn("delete orphaned sources", "err", err)
	}
}

// resync queues every stored preview: some expired, were interrupted or
// stopped running.
func (r *Reconciler) resync(ctx context.Context) {
	previews, err := r.o.Store.List(ctx)
	if err != nil {
		r.log.Warn("list previews", "err", err)
		return
	}
	for _, p := range previews {
		_ = r.add(p.Ref, request{}) // fails only while stopping
	}
}

// Push reads a source archive and queues its deployment as commit sha of ref.
// It replaces requests that no worker has started. The caller bounds the size
// of archive.
func (r *Reconciler) Push(ref spec.PRRef, sha string, archive io.Reader) error {
	a, err := r.o.Sources.Receive(archive)
	if err != nil {
		return err
	}
	return r.add(ref, request{push: &push{sha: sha, archive: a, at: r.o.Now()}})
}

// Delete queues the deletion of ref's preview.
func (r *Reconciler) Delete(ref spec.PRRef) error { return r.add(ref, request{remove: true}) }

func (r *Reconciler) add(ref spec.PRRef, req request) error {
	replaced, ok := r.queue.add(ref, req)
	r.discard(replaced)
	if !ok {
		r.discard(req)
		return ErrStopping
	}
	return nil
}

// discard deletes the archive of a request that is done or will not be.
func (r *Reconciler) discard(req request) {
	if req.push == nil {
		return
	}
	if err := r.o.Sources.Discard(req.push.archive); err != nil {
		r.log.Warn("remove upload", "err", err)
	}
}

// State returns ref's preview as it will be once the newest request is done:
// deploying or deleting until then. It returns store.ErrNotFound if there is
// none.
func (r *Reconciler) State(ctx context.Context, ref spec.PRRef) (spec.Preview, error) {
	// Before the store: a request that ends in between is in the row.
	req := r.queue.newest(ref)
	p, err := r.o.Store.Get(ctx, ref)
	if err != nil && (req.empty() || !errors.Is(err, store.ErrNotFound)) {
		return p, err
	}
	p.Ref = ref
	switch {
	case req.push != nil:
		p.HeadSHA, p.Status, p.Error = req.push.sha, spec.StatusDeploying, ""
	case req.remove: // without a row, too: a push may be about to write one
		p.Status = spec.StatusDeleting
	}
	return p, nil
}
