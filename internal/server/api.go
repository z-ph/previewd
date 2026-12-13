package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/z-ph/previewd/internal/reconcile"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

const (
	maxArchive  = 512 << 20
	pushTimeout = 15 * time.Minute // for receiving the archive
)

// Deployer changes previews (implemented by reconcile.Reconciler). Push and
// Delete return before the work is done; State tells how it goes.
type Deployer interface {
	Push(ref spec.PRRef, sha string, archive io.Reader) error
	Delete(ref spec.PRRef) error
	State(ctx context.Context, ref spec.PRRef) (spec.Preview, error)
}

// stateJSON is what every successful call returns. Status is one of those of
// spec.Status, or "none" if there is no preview.
type stateJSON struct {
	Status string `json:"status"`
	SHA    string `json:"sha,omitempty"`
	URL    string `json:"url,omitempty"`
	Error  string `json:"error,omitempty"`
}

// api serves /api/previews/{owner}/{repo}/{number} to clients that have the
// token: PUT with ?sha=<commit> and a gzipped tarball with one top-level
// directory deploys it, DELETE deletes the preview, GET returns its state.
//
// The other paths are for the console, see view.go.
func api(token string, d App, info Info, log *slog.Logger) http.Handler {
	const path = "/api/previews/{owner}/{repo}/{number}"
	state := func(w http.ResponseWriter, r *http.Request, ref spec.PRRef, status int) {
		p, err := d.State(r.Context(), ref)
		out := stateJSON{Status: string(p.Status), SHA: p.HeadSHA, URL: p.URL, Error: p.Error}
		if errors.Is(err, store.ErrNotFound) {
			out = stateJSON{Status: "none"}
		} else if err != nil {
			fail(w, r, log, err)
			return
		}
		writeJSON(w, r, log, status, out)
	}

	mux := http.NewServeMux()
	handle := func(method, path string, h func(http.ResponseWriter, *http.Request, spec.PRRef)) {
		mux.HandleFunc(method+" "+path, func(w http.ResponseWriter, r *http.Request) {
			ref, err := spec.ParsePRRef(r.PathValue("owner") + "/" + r.PathValue("repo") + "#" + r.PathValue("number"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			h(w, r, ref)
		})
	}
	handle(http.MethodGet, path, func(w http.ResponseWriter, r *http.Request, ref spec.PRRef) {
		state(w, r, ref, http.StatusOK)
	})
	handle(http.MethodDelete, path, func(w http.ResponseWriter, r *http.Request, ref spec.PRRef) {
		if err := d.Delete(ref); err != nil {
			refuse(w, r, log, err)
			return
		}
		log.Info("delete requested", "pr", ref.String())
		state(w, r, ref, http.StatusAccepted)
	})
	handle(http.MethodPut, path, func(w http.ResponseWriter, r *http.Request, ref spec.PRRef) {
		sha := r.URL.Query().Get("sha")
		if !spec.ValidCommit(sha) {
			http.Error(w, "sha must be a complete commit id", http.StatusBadRequest)
			return
		}
		if r.ContentLength > maxArchive {
			refuse(w, r, log, &http.MaxBytesError{Limit: maxArchive})
			return
		}
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(pushTimeout))
		_ = rc.SetWriteDeadline(time.Now().Add(pushTimeout + time.Minute))
		if err := d.Push(ref, sha, http.MaxBytesReader(w, r.Body, maxArchive)); err != nil {
			refuse(w, r, log, err)
			return
		}
		log.Info("pushed", "pr", ref.String(), "sha", sha)
		state(w, r, ref, http.StatusAccepted)
	})
	mux.HandleFunc("GET /api/overview", overview(d, info, log))
	handle(http.MethodGet, path+"/services/{service}/logs", logs(d, log))
	handle(http.MethodGet, path+"/services/{service}/usage", usage(d, log))
	return authorized(token, mux, log)
}

func writeJSON(w http.ResponseWriter, r *http.Request, log *slog.Logger, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Warn("write response", "path", r.URL.Path, "err", err)
	}
}

// authorized passes on requests that carry the token.
func authorized(token string, next http.Handler, log *slog.Logger) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Comparing hashes takes the same time for tokens of any length.
		got := sha256.Sum256([]byte(sent))
		if !ok || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			log.Warn("request without the right token", "path", r.URL.Path)
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "previewd: wrong token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// refuse answers a request that was not accepted.
func refuse(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		http.Error(w, "the source archive is too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, reconcile.ErrStopping):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, io.ErrUnexpectedEOF):
		http.Error(w, "the source archive is incomplete", http.StatusBadRequest)
	default:
		fail(w, r, log, err)
	}
}
