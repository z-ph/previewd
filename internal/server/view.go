package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/reconcile"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// Viewer tells the console what there is (implemented by
// reconcile.Reconciler). Logs and Usage return store.ErrNotFound for services
// that do not exist.
type Viewer interface {
	Views(ctx context.Context) ([]reconcile.View, error)
	Logs(ctx context.Context, ref spec.PRRef, service string, w io.Writer) error
	Usage(ctx context.Context, ref spec.PRRef, service string) (backend.Usage, error)
}

type overviewJSON struct {
	Version     string        `json:"version"`
	Domain      string        `json:"domain"`
	MaxPreviews int           `json:"maxPreviews"`
	DiskFree    uint64        `json:"diskFree,omitempty"` // bytes
	Previews    []previewJSON `json:"previews"`
}

type previewJSON struct {
	Repo      string        `json:"repo"`
	Number    int           `json:"number"`
	Status    string        `json:"status"`
	SHA       string        `json:"sha"`
	URL       string        `json:"url,omitempty"` // empty while it holds no resources
	Error     string        `json:"error,omitempty"`
	PushedAt  time.Time     `json:"pushedAt,omitzero"`
	ExpiresAt time.Time     `json:"expiresAt,omitzero"`
	Expose    *exposeJSON   `json:"expose,omitempty"`
	Services  []serviceJSON `json:"services"`
}

type exposeJSON struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
}

type serviceJSON struct {
	Name       string    `json:"name"`
	State      string    `json:"state"` // of the container, empty without one
	Health     string    `json:"health,omitempty"`
	Done       bool      `json:"done,omitempty"`
	ExitCode   int       `json:"exitCode,omitempty"`
	Image      string    `json:"image,omitempty"`
	Dockerfile string    `json:"dockerfile,omitempty"`
	StartedAt  time.Time `json:"startedAt,omitzero"`
	Restarts   int       `json:"restarts,omitempty"`
	DependsOn  []string  `json:"dependsOn,omitempty"`
	Volumes    []string  `json:"volumes,omitempty"`
}

type usageJSON struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// overview serves everything that the map shows.
func overview(v Viewer, info Info, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		views, err := v.Views(r.Context())
		if err != nil {
			fail(w, r, log, err)
			return
		}
		out := overviewJSON{Version: info.Version, Domain: info.Domain, MaxPreviews: info.MaxPreviews, Previews: []previewJSON{}}
		if info.Disk != nil {
			if out.DiskFree, err = info.Disk(); err != nil {
				log.Warn("free disk space", "err", err)
			}
		}
		for _, p := range views {
			out.Previews = append(out.Previews, toJSON(p))
		}
		writeJSON(w, r, log, http.StatusOK, out)
	}
}

func toJSON(p reconcile.View) previewJSON {
	out := previewJSON{
		Repo: p.Ref.Repo.String(), Number: p.Ref.Number, Status: string(p.Status), SHA: p.HeadSHA, URL: p.URL,
		Error: p.Error, PushedAt: p.PushedAt, ExpiresAt: p.ExpiresAt, Services: []serviceJSON{},
	}
	if e := p.Detail.Expose; e.Service != "" {
		out.Expose = &exposeJSON{Service: e.Service, Port: e.Port}
	}
	for _, s := range p.Detail.Services {
		out.Services = append(out.Services, serviceJSON{
			Name: s.Service, State: s.State, Health: s.Health, Done: s.Done, ExitCode: s.ExitCode,
			Image: s.Image, Dockerfile: s.Dockerfile, StartedAt: s.StartedAt, Restarts: s.Restarts,
			DependsOn: s.DependsOn, Volumes: s.Volumes,
		})
	}
	return out
}

func usage(v Viewer, log *slog.Logger) func(http.ResponseWriter, *http.Request, spec.PRRef) {
	return func(w http.ResponseWriter, r *http.Request, ref spec.PRRef) {
		u, err := v.Usage(r.Context(), ref, r.PathValue("service"))
		switch {
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "no such service", http.StatusNotFound)
		case err != nil:
			fail(w, r, log, err)
		default:
			writeJSON(w, r, log, http.StatusOK, usageJSON{CPU: u.CPU, Memory: u.Memory})
		}
	}
}

// logs streams a service's log as plain text. While the service runs, it goes
// on until the client leaves.
func logs(v Viewer, log *slog.Logger) func(http.ResponseWriter, *http.Request, spec.PRRef) {
	return func(w http.ResponseWriter, r *http.Request, ref spec.PRRef) {
		// Otherwise the server takes the client for gone after ReadTimeout.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Accel-Buffering", "no") // nginx would hold lines back
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		out := &stream{w: w, rc: http.NewResponseController(w), failed: cancel}
		err := v.Logs(ctx, ref, r.PathValue("service"), out)
		// The end of the response needs to be sent, too.
		_ = out.rc.SetWriteDeadline(time.Now().Add(time.Minute))
		switch {
		case err == nil || ctx.Err() != nil:
		case out.started:
			log.Warn("stream logs", "path", r.URL.Path, "err", err)
			panic(http.ErrAbortHandler) // the client must not take this for the end
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "no such service", http.StatusNotFound)
		default:
			fail(w, r, log, err)
		}
	}
}

// stream passes on what is written at once. docker's output and errors arrive
// from two goroutines.
type stream struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	failed  func() // called when the client does not take what is written
}

func (s *stream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = true
	// The deadline of the server counts from the request.
	_ = s.rc.SetWriteDeadline(time.Now().Add(time.Minute))
	n, err := s.w.Write(p)
	if err == nil {
		err = s.rc.Flush()
	}
	if err != nil {
		s.failed()
	}
	return n, err
}
