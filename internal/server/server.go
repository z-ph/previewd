// Package server exposes previewd over HTTP. Public serves the previews and
// what GitHub calls, behind a reverse proxy that ends TLS. Internal lists
// private repository names, so it belongs on an address that previews and the
// internet cannot reach.
//
// May import anything below it, never cmd.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// maxWebhook bounds a webhook body, which is read before its signature can be
// checked. Pull request events stay far below this.
const maxWebhook = 1 << 20

// Store is what the handlers read (implemented by store.Store).
type Store interface {
	List(ctx context.Context) ([]spec.Preview, error)
	// ByHost returns store.ErrNotFound if no preview has the host.
	ByHost(ctx context.Context, host string) (spec.Preview, error)
}

// Public forwards requests for the host of a preview to that preview. On any
// other host it returns POST /webhook, GET /healthz and GET /caddy-ask.
// Verified pull request events go to handle, which must not block.
//
// /caddy-ask is for a Caddy that gets certificates on demand: it answers 200
// only for hosts of existing previews. Anybody may ask, because visiting the
// host tells the same.
func Public(secret []byte, st Store, handle func(spec.Event), log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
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
	return previews(st, mux, log)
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

// Internal returns GET /api/previews and GET /healthz.
func Internal(st Store, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /api/previews", func(w http.ResponseWriter, r *http.Request) {
		previews, err := st.List(r.Context())
		if err != nil {
			fail(w, r, log, err)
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

func fail(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	log.Error("request failed", "path", r.URL.Path, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func healthz(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") }
