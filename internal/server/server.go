// Package server exposes previewd over HTTP. Public serves what GitHub
// calls; Internal serves Caddy and operators and lists private repository
// names, so it belongs on a network previews and the internet cannot reach.
//
// May import anything below it, never cmd.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/spec"
)

// maxWebhook bounds a webhook body. GitHub sends at most 25 MB; pull request
// events stay far below this.
const maxWebhook = 5 << 20

// Public returns POST /webhook and GET /healthz. Verified pull request
// events go to handle, which must not block.
func Public(secret []byte, handle func(spec.Event), log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("POST /webhook", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhook))
		if err != nil {
			status := http.StatusBadRequest
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			http.Error(w, http.StatusText(status), status)
			return
		}
		ev, ok, err := github.ParseWebhook(r.Header, body, secret)
		switch {
		case errors.Is(err, github.ErrSignature):
			log.Warn("webhook rejected", "err", err)
			http.Error(w, "signature mismatch", http.StatusUnauthorized)
		case err != nil:
			log.Warn("webhook rejected", "err", err)
			http.Error(w, "bad payload", http.StatusBadRequest)
		case !ok:
			w.WriteHeader(http.StatusNoContent)
		default:
			handle(ev)
			w.WriteHeader(http.StatusAccepted)
		}
	})
	return mux
}

// Store is what Internal reads (implemented by store.Store).
type Store interface {
	List(ctx context.Context) ([]spec.Preview, error)
	HasHost(ctx context.Context, host string) (bool, error)
}

type previewJSON struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	SHA       string    `json:"sha"`
	Status    string    `json:"status"`
	URL       string    `json:"url,omitempty"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Internal returns GET /internal/caddy-ask (Caddy's on-demand TLS
// permission endpoint: 200 only for hosts of existing previews),
// GET /api/previews and GET /healthz.
func Internal(store Store, log *slog.Logger) http.Handler {
	fail := func(w http.ResponseWriter, r *http.Request, err error) {
		log.Error("internal API", "path", r.URL.Path, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /internal/caddy-ask", func(w http.ResponseWriter, r *http.Request) {
		known, err := store.HasHost(r.Context(), r.URL.Query().Get("domain"))
		if err != nil {
			fail(w, r, err)
			return
		}
		if !known {
			http.Error(w, "unknown host", http.StatusNotFound)
		}
	})
	mux.HandleFunc("GET /api/previews", func(w http.ResponseWriter, r *http.Request) {
		previews, err := store.List(r.Context())
		if err != nil {
			fail(w, r, err)
			return
		}
		out := make([]previewJSON, 0, len(previews))
		for _, p := range previews {
			out = append(out, previewJSON{
				Repo: p.Ref.Repo.String(), Number: p.Ref.Number, SHA: p.HeadSHA, Status: string(p.Status),
				URL: p.URL, Error: p.Error, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(out); err != nil {
			log.Warn("write response", "path", r.URL.Path, "err", err)
		}
	})
	return mux
}

func healthz(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") }
