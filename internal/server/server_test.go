package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	secret  = []byte("s3cret")
	discard = slog.New(slog.DiscardHandler)
)

func TestWebhook(t *testing.T) {
	const payload = `{"action": "labeled", "label": {"name": "preview"},
		"repository": {"name": "app", "owner": {"login": "acme"}},
		"pull_request": {"number": 7, "state": "open", "labels": [{"name": "preview"}]}}`
	for name, tt := range map[string]struct {
		event, body string
		badSig      bool
		status      int
		handled     bool
	}{
		"pull request":    {"pull_request", payload, false, http.StatusAccepted, true},
		"ping":            {"ping", `{}`, false, http.StatusNoContent, false},
		"wrong signature": {"pull_request", payload, true, http.StatusUnauthorized, false},
		"bad payload":     {"pull_request", `{`, false, http.StatusBadRequest, false},
		"too large":       {"pull_request", strings.Repeat(" ", maxWebhook+1), false, http.StatusRequestEntityTooLarge, false},
	} {
		var got []spec.Event
		h := Public(secret, emptyStore{}, func(ev spec.Event) { got = append(got, ev) }, discard)
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(tt.body))
		if tt.badSig {
			mac.Write([]byte("x"))
		}
		r := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(tt.body))
		r.Header.Set("X-GitHub-Event", tt.event)
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.status || (len(got) == 1) != tt.handled {
			t.Errorf("%s: status %d, want %d; handled %v", name, w.Code, tt.status, got)
		}
		if tt.handled && got[0].PR.Ref.String() != "acme/app#7" {
			t.Errorf("%s: event %+v", name, got[0])
		}
	}
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

type emptyStore struct{}

func (emptyStore) List(context.Context) ([]spec.Preview, error) { return nil, nil }
func (emptyStore) ByHost(context.Context, string) (spec.Preview, error) {
	return spec.Preview{}, store.ErrNotFound
}

type brokenStore struct{}

func (brokenStore) List(context.Context) ([]spec.Preview, error) { return nil, errors.New("disk") }
func (brokenStore) ByHost(context.Context, string) (spec.Preview, error) {
	return spec.Preview{}, errors.New("disk")
}

func public(st Store) http.Handler { return Public(secret, st, func(spec.Event) {}, discard) }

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

func TestPublic(t *testing.T) {
	h := public(openStore(t, spec.StatusReady, ""))
	for path, want := range map[string]int{
		"/healthz":                           http.StatusOK,
		"/caddy-ask?domain=PR-7.example.com": http.StatusOK,
		"/caddy-ask?domain=evil.example.com": http.StatusNotFound,
		"/caddy-ask":                         http.StatusNotFound,
		"/api/previews":                      http.StatusNotFound,
		"/webhook":                           http.StatusNotFound,
		"/":                                  http.StatusNotFound,
	} {
		if w := get(h, path); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
	if w := get(h, "/"); !strings.Contains(w.Body.String(), `"example.com"`) {
		t.Errorf("the answer does not name the host: %q", w.Body)
	}
}

func TestInternal(t *testing.T) {
	if w := get(Internal(emptyStore{}, discard), "/api/previews"); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty list: %q", w.Body)
	}
	h := Internal(openStore(t, spec.StatusReady, ""), discard)
	if w := get(h, "/api/previews"); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"repo":"acme/app","number":7,"sha":"abc","status":"ready","url":"https://pr-7.example.com"`) {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/webhook": http.StatusNotFound} {
		if w := get(h, path); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}

func TestStoreErrors(t *testing.T) {
	for path, h := range map[string]http.Handler{
		"/api/previews":       Internal(brokenStore{}, discard),
		"/":                   public(brokenStore{}),
		"/caddy-ask?domain=x": public(askOnly{}),
	} {
		if w := get(h, path); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "disk") {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
}

// askOnly fails for every host but the one of the request itself.
type askOnly struct{ brokenStore }

func (askOnly) ByHost(ctx context.Context, host string) (spec.Preview, error) {
	if host == "example.com" {
		return spec.Preview{}, store.ErrNotFound
	}
	return brokenStore{}.ByHost(ctx, host)
}
