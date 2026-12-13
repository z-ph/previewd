// Package fake is an in-memory backend.Backend for tests.
package fake

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
)

// Preview is what the fake remembers about one running preview.
type Preview struct {
	Dir      string
	Upstream string
	Ups      int // successful Up calls
	Inits    int // Up calls that ran the init hook
}

// Backend is a fake backend.Backend. Set the *Err fields to make the next
// calls fail. The zero value is ready to use.
type Backend struct {
	mu       sync.Mutex
	previews map[spec.PRRef]*Preview
	calls    []string

	UpErr, DownErr, LogsErr, StatusErr error
}

var _ backend.Backend = (*Backend)(nil)

func (b *Backend) record(format string, args ...any) {
	b.calls = append(b.calls, fmt.Sprintf(format, args...))
}

// Up implements backend.Backend. The upstream is "<project>:<port>".
func (b *Backend) Up(_ context.Context, req backend.UpRequest) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("up %v init=%v", req.Ref, req.RunInit)
	if b.UpErr != nil {
		return "", b.UpErr
	}
	if b.previews == nil {
		b.previews = map[spec.PRRef]*Preview{}
	}
	p := b.previews[req.Ref]
	if p == nil {
		p = &Preview{}
		b.previews[req.Ref] = p
	}
	p.Dir = req.Dir
	if req.Config != nil {
		p.Upstream = fmt.Sprintf("%s:%d", req.Ref.Project(), req.Config.Expose.Port)
	}
	p.Ups++
	if req.RunInit {
		p.Inits++
	}
	return p.Upstream, nil
}

// Down implements backend.Backend.
func (b *Backend) Down(_ context.Context, ref spec.PRRef) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("down %v", ref)
	if b.DownErr != nil {
		return b.DownErr
	}
	delete(b.previews, ref)
	return nil
}

// Logs implements backend.Backend; it writes one line naming the preview.
func (b *Backend) Logs(_ context.Context, ref spec.PRRef, _ backend.LogsOptions, w io.Writer) error {
	b.mu.Lock()
	err := b.LogsErr
	b.record("logs %v", ref)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "logs of %v\n", ref)
	return err
}

// Status implements backend.Backend: one running service per preview.
func (b *Backend) Status(_ context.Context, ref spec.PRRef) (backend.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("status %v", ref)
	if b.StatusErr != nil {
		return backend.Status{}, b.StatusErr
	}
	if _, ok := b.previews[ref]; !ok {
		return backend.Status{}, nil
	}
	return backend.Status{Services: []backend.ServiceState{{Service: "app", State: "running"}}}, nil
}

// Inspect implements backend.Backend: every preview has the running service
// "app" on port 80.
func (b *Backend) Inspect(_ context.Context, refs []spec.PRRef) (map[spec.PRRef]backend.Detail, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.StatusErr != nil {
		return nil, b.StatusErr
	}
	out := map[spec.PRRef]backend.Detail{}
	for _, ref := range refs {
		if _, ok := b.previews[ref]; ok {
			out[ref] = backend.Detail{
				Expose:   spec.Endpoint{Service: "app", Port: 80},
				Services: []backend.Service{{ServiceState: backend.ServiceState{Service: "app", State: "running"}}},
			}
		}
	}
	return out, nil
}

// Usage implements backend.Backend.
func (b *Backend) Usage(context.Context, spec.PRRef, string) (backend.Usage, error) {
	return backend.Usage{CPU: "1.00%", Memory: "10MiB / 1GiB"}, nil
}

// Get returns a copy of the preview for ref.
func (b *Backend) Get(ref spec.PRRef) (Preview, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.previews[ref]
	if !ok {
		return Preview{}, false
	}
	return *p, true
}

// Calls returns the calls made so far, e.g. "up o/r#1 init=true".
func (b *Backend) Calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}
