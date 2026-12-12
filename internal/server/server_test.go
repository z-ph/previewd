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
		h := Public(secret, func(ev spec.Event) { got = append(got, ev) }, discard)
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

func TestPublicHidesInternal(t *testing.T) {
	h := Public(secret, func(spec.Event) {}, discard)
	if w := get(h, "/healthz"); w.Code != http.StatusOK {
		t.Errorf("healthz: %d", w.Code)
	}
	for _, path := range []string{"/api/previews", "/internal/caddy-ask?domain=x", "/"} {
		if w := get(h, path); w.Code != http.StatusNotFound {
			t.Errorf("%s is public: %d", path, w.Code)
		}
	}
	if w := get(h, "/webhook"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /webhook: %d", w.Code)
	}
}

func TestInternal(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := Internal(st, discard)
	if w := get(h, "/api/previews"); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty list: %q", w.Body)
	}
	if _, err := st.Put(ctx, spec.Preview{
		Ref: spec.PRRef{Repo: spec.Repo{Owner: "acme", Name: "app"}, Number: 7}, HeadSHA: "abc",
		Status: spec.StatusReady, Host: "pr-7.example.com", URL: "https://pr-7.example.com",
	}); err != nil {
		t.Fatal(err)
	}
	if w := get(h, "/api/previews"); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"repo":"acme/app","number":7,"sha":"abc","status":"ready","url":"https://pr-7.example.com"`) {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	for path, want := range map[string]int{
		"/healthz": http.StatusOK,
		"/internal/caddy-ask?domain=PR-7.example.com": http.StatusOK,
		"/internal/caddy-ask?domain=evil.example.com": http.StatusNotFound,
		"/internal/caddy-ask":                         http.StatusNotFound,
		"/webhook":                                    http.StatusNotFound,
	} {
		if w := get(h, path); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}

type brokenStore struct{}

func (brokenStore) List(context.Context) ([]spec.Preview, error) { return nil, errors.New("disk") }
func (brokenStore) HasHost(context.Context, string) (bool, error) {
	return true, errors.New("disk")
}

func TestInternalStoreErrors(t *testing.T) {
	h := Internal(brokenStore{}, discard)
	for _, path := range []string{"/api/previews", "/internal/caddy-ask?domain=x"} {
		if w := get(h, path); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "disk") {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
}
