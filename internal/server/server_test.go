package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

var (
	token   = strings.Repeat("t", 32)
	discard = slog.New(slog.DiscardHandler)
)

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

type brokenStore struct{}

func (brokenStore) ByHost(context.Context, string) (spec.Preview, error) {
	return spec.Preview{}, errors.New("disk")
}

func public(st Store) http.Handler { return New(token, st, nil, Info{}, discard) }

// openStore returns a store with one preview at pr-7.example.com.
func openStore(t *testing.T, status spec.Status, upstream string) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Put(t.Context(), spec.Preview{
		Ref: spec.PRRef{Repo: spec.Repo{Owner: "acme", Name: "app"}, Number: 7}, HeadSHA: "abc",
		Status: status, Host: "pr-7.example.com", URL: "https://pr-7.example.com", Upstream: upstream,
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRoutes(t *testing.T) {
	h := public(openStore(t, spec.StatusReady, ""))
	for path, want := range map[string]int{
		"/healthz":                           http.StatusOK,
		"/caddy-ask?domain=PR-7.example.com": http.StatusOK,
		"/caddy-ask?domain=evil.example.com": http.StatusNotFound,
		"/caddy-ask":                         http.StatusNotFound,
		"/api/previews/acme/app/7":           http.StatusUnauthorized,
		"/api/overview":                      http.StatusUnauthorized,
		"/":                                  http.StatusOK,
		"/console/app.js":                    http.StatusOK,
		"/console/style.css":                 http.StatusOK,
		"/console/":                          http.StatusNotFound,
		"/other":                             http.StatusNotFound,
	} {
		if w := get(h, path); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
	if w := get(h, "/"); !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("the console has no strict policy: %v", w.Header())
	}
	// Nobody should mistake the console for a preview that has gone.
	for _, url := range []string{"http://example.com/other", "http://pr-8-app-1234.example.com/"} {
		if w := get(h, url); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "example.com") {
			t.Errorf("%s: the answer does not name the host: %d %q", url, w.Code, w.Body)
		}
	}
}

func TestStoreErrors(t *testing.T) {
	for path, h := range map[string]http.Handler{
		"/":                   public(brokenStore{}),
		"/caddy-ask?domain=x": public(askOnly{}),
	} {
		if w := get(h, path); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "disk") {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
}

// askOnly fails for every host but the one of the request itself.
type askOnly struct{}

func (askOnly) ByHost(ctx context.Context, host string) (spec.Preview, error) {
	if host == "example.com" {
		return spec.Preview{}, store.ErrNotFound
	}
	return brokenStore{}.ByHost(ctx, host)
}
