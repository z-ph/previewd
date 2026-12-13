package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/z-ph/previewd/internal/reconcile"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// fakeDeployer records calls and has at most one preview.
type fakeDeployer struct {
	calls   []string
	preview *spec.Preview
	err     error
}

func (f *fakeDeployer) Push(ref spec.PRRef, sha string, archive io.Reader) error {
	b, err := io.ReadAll(archive)
	if err = errors.Join(f.err, err); err != nil {
		return err
	}
	f.calls = append(f.calls, "push "+ref.String()+" "+string(b))
	f.preview = &spec.Preview{Ref: ref, HeadSHA: sha, Status: spec.StatusDeploying}
	return nil
}

func (f *fakeDeployer) Delete(ref spec.PRRef) error {
	f.calls = append(f.calls, "delete "+ref.String())
	f.preview = nil
	return f.err
}

func (f *fakeDeployer) State(context.Context, spec.PRRef) (spec.Preview, error) {
	if f.err != nil {
		return spec.Preview{}, f.err
	}
	if f.preview == nil {
		return spec.Preview{}, store.ErrNotFound
	}
	return *f.preview, nil
}

func call(t *testing.T, d App, method, path, auth, body string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	New(token, openStore(t, spec.StatusReady, ""), d, Info{}, discard).ServeHTTP(w, r)
	return w.Code, strings.TrimSpace(w.Body.String())
}

func TestAPI(t *testing.T) {
	const path = "/api/previews/Acme/app/7"
	sha := strings.Repeat("a", 40)
	d := &fakeDeployer{}
	for _, tt := range []struct {
		method, path, want string
		status             int
	}{
		{"GET", path, `{"status":"none"}`, 200},
		{"PUT", path + "?sha=" + sha, `{"status":"deploying","sha":"` + sha + `"}`, 202},
		{"GET", path, `{"status":"deploying","sha":"` + sha + `"}`, 200},
		{"DELETE", path, `{"status":"none"}`, 202},
		{"PUT", path, "complete commit id", 400},
		{"PUT", path + "?sha=abc", "complete commit id", 400},
		{"GET", "/api/previews/acme/app/0", "invalid pull request", 400},
		{"GET", "/api/previews/acme/a%2Fb/1", "invalid pull request", 400},
		{"GET", "/api/previews", "", 404},
	} {
		status, body := call(t, d, tt.method, tt.path, "Bearer "+token, "sources")
		if status != tt.status || !strings.Contains(body, tt.want) {
			t.Errorf("%s %s: %d %q, want %d %q", tt.method, tt.path, status, body, tt.status, tt.want)
		}
	}
	if got := strings.Join(d.calls, ", "); got != "push acme/app#7 sources, delete acme/app#7" {
		t.Errorf("calls: %s", got)
	}
}

func TestAPINeedsTheToken(t *testing.T) {
	d := &fakeDeployer{}
	for _, auth := range []string{"", token, "Bearer", "Bearer ", "Bearer " + token + "x", "Basic " + token} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			if status, _ := call(t, d, method, "/api/previews/acme/app/7?sha="+strings.Repeat("a", 40), auth, ""); status != http.StatusUnauthorized {
				t.Errorf("%s with %q: %d", method, auth, status)
			}
		}
	}
	if len(d.calls) != 0 {
		t.Errorf("calls: %v", d.calls)
	}
}

func TestAPIErrors(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
	}{
		{&http.MaxBytesError{}, http.StatusRequestEntityTooLarge},
		{reconcile.ErrStopping, http.StatusServiceUnavailable},
		{io.ErrUnexpectedEOF, http.StatusBadRequest},
		{errors.New("disk"), http.StatusInternalServerError},
	} {
		status, body := call(t, &fakeDeployer{err: tt.err}, "PUT", "/api/previews/acme/app/7?sha="+strings.Repeat("a", 40), "Bearer "+token, "")
		if status != tt.status || strings.Contains(body, "disk") {
			t.Errorf("%v: %d %q, want %d", tt.err, status, body, tt.status)
		}
	}
}
