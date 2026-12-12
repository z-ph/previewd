// Package backend defines the Backend extension point that runs a preview.
// Each implementation lives in its own subpackage (compose, fake, ...).
//
// Adapter layer: backend and its subpackages may import spec and backend only.
package backend

import (
	"context"
	"io"

	"github.com/z-ph/previewd/internal/spec"
)

// Backend runs previews. Implementations must be safe for concurrent use on
// different pull requests; callers serialise calls for the same pull request.
type Backend interface {
	// Up builds and starts (or updates in place) the preview described by
	// req and waits until it is healthy. It returns the upstream address
	// ("host:port") the proxy should route the preview host to.
	Up(ctx context.Context, req UpRequest) (upstream string, err error)
	// Down stops the preview and removes its containers, volumes and built
	// images. Calling Down for a preview that does not exist is not an error.
	Down(ctx context.Context, ref spec.PRRef) error
	// Logs writes the preview's logs to w.
	Logs(ctx context.Context, ref spec.PRRef, opts LogsOptions, w io.Writer) error
	// Status reports the state of the preview's services. A preview that
	// does not exist has no services.
	Status(ctx context.Context, ref spec.PRRef) (Status, error)
}

// UpRequest describes one deployment.
type UpRequest struct {
	Ref    spec.PRRef
	Dir    string       // repository checkout at the commit to deploy
	Config *spec.Config // parsed Dir/.preview/compose.yml
	// RunInit runs Config.Init after the services are up. The caller sets it
	// on the first successful deployment only, so seeded data survives
	// updates.
	RunInit bool
}

// LogsOptions selects which logs to write.
type LogsOptions struct {
	Service string // empty for all services
	Tail    int    // lines per service; 0 for all
	Follow  bool
}

// ServiceState is the state of one service container.
type ServiceState struct {
	Service string
	State   string // e.g. running, exited, restarting
	Health  string // healthy, unhealthy, starting, or empty without a healthcheck
	Done    bool   // a one-shot service (a migration, say) that finished as intended
}

// Status is the state of all containers of a preview.
type Status struct {
	Services []ServiceState
}

// Running reports whether the preview has running containers and no service
// has stopped. Health does not count: Up has seen every service healthy, and
// a check that fails for a moment is no reason to act.
func (s Status) Running() bool {
	running := false
	for _, svc := range s.Services {
		switch {
		case svc.State == "running":
			running = true
		case !svc.Done:
			return false
		}
	}
	return running
}
