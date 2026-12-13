// Package server exposes previewd over HTTP, behind a reverse proxy that ends
// TLS: the previews, and the API that clients push sources to.
//
// May import anything below it, never cmd.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// Store finds previews by host (implemented by store.Store).
type Store interface {
	// ByHost returns store.ErrNotFound if no preview has the host.
	ByHost(ctx context.Context, host string) (spec.Preview, error)
}

// New forwards requests for the host of a preview to that preview. On any
// other host it returns the API, GET /healthz and GET /caddy-ask.
//
// /caddy-ask is for a Caddy that gets certificates on demand: it answers 200
// only for hosts of existing previews. Anybody may ask, because visiting the
// host tells the same.
func New(token string, st Store, d Deployer, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/", api(token, d, log))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /caddy-ask", func(w http.ResponseWriter, r *http.Request) {
		_, err := st.ByHost(r.Context(), r.URL.Query().Get("domain"))
		switch {
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "unknown host", http.StatusNotFound)
		case err != nil:
			fail(w, r, log, err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Names the host: a proxy that does not pass it on is easy to miss.
		http.Error(w, fmt.Sprintf("previewd: nothing here. There is no preview with the host %q.", r.Host), http.StatusNotFound)
	})
	return previews(st, mux, log)
}

func fail(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	log.Error("request failed", "path", r.URL.Path, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
