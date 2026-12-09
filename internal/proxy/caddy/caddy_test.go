package caddy

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeAdmin mimics the parts of Caddy's Admin API that previewd uses, with
// the status codes observed on Caddy v2.11: unknown IDs are 404, appends to
// a routes array are 200.
type fakeAdmin struct {
	mu        sync.Mutex
	routes    []map[string]any
	hasServer bool
	fail      int // when non-zero, every request answers with this status
	requests  []string
}

func (f *fakeAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.EscapedPath())
	if f.fail != 0 {
		http.Error(w, `{"error":"boom"}`, f.fail)
		return
	}
	body, _ := io.ReadAll(r.Body)
	find := func(id string) int {
		for i, rt := range f.routes {
			if rt["@id"] == id {
				return i
			}
		}
		return -1
	}
	switch {
	case r.URL.Path == "/config/apps/http/servers/previewd/routes":
		if !f.hasServer {
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("null\n"))
				return
			}
			http.Error(w, `{"error":"invalid traversal path"}`, http.StatusBadRequest)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(f.routes)
		case http.MethodPost:
			var rt map[string]any
			if err := json.Unmarshal(body, &rt); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.routes = append(f.routes, rt)
		}
	case strings.HasPrefix(r.URL.Path, "/id/"):
		i := find(strings.TrimPrefix(r.URL.Path, "/id/"))
		if i < 0 {
			http.Error(w, `{"error":"unknown object ID"}`, http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodPatch:
			var rt map[string]any
			if err := json.Unmarshal(body, &rt); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.routes[i] = rt
		case http.MethodDelete:
			f.routes = append(f.routes[:i], f.routes[i+1:]...)
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeAdmin) dial(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.routes[i]["handle"].([]any)[0].(map[string]any)
	return h["upstreams"].([]any)[0].(map[string]any)["dial"].(string)
}

func (f *fakeAdmin) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.routes)
}

func exercise(t *testing.T, p *Proxy, f *fakeAdmin) {
	t.Helper()
	ctx := context.Background()
	if err := p.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if err := p.AddRoute(ctx, "PR-1-App.Example.com.", "proj-web:3000"); err != nil {
		t.Fatal(err)
	}
	if err := p.AddRoute(ctx, "pr-2-app.example.com", "proj2-web:80"); err != nil {
		t.Fatal(err)
	}
	if err := p.AddRoute(ctx, "pr-1-app.example.com", "proj-web:4000"); err != nil {
		t.Fatal(err)
	}
	if f.count() != 2 || f.dial(0) != "proj-web:4000" || f.dial(1) != "proj2-web:80" {
		t.Fatalf("routes = %+v", f.routes)
	}
	if id := f.routes[0]["@id"]; id != "previewd-pr-1-app.example.com" {
		t.Fatalf("id = %v", id)
	}
	if err := p.RemoveRoute(ctx, "pr-1-app.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveRoute(ctx, "pr-1-app.example.com"); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if f.count() != 1 {
		t.Fatalf("routes = %+v", f.routes)
	}
}

func TestHTTPAdmin(t *testing.T) {
	f := &fakeAdmin{hasServer: true, routes: []map[string]any{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p, err := New(Options{Admin: srv.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}
	exercise(t, p, f)
}

func TestUnixAdmin(t *testing.T) {
	f := &fakeAdmin{hasServer: true, routes: []map[string]any{}}
	sock := filepath.Join(t.TempDir(), "admin.sock")
	if len(sock) > 100 {
		sock = filepath.Join("/tmp", "previewd-test-"+filepath.Base(t.TempDir())+".sock")
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: f}}
	srv.Start()
	defer srv.Close()
	p, err := New(Options{Admin: "unix://" + sock})
	if err != nil {
		t.Fatal(err)
	}
	exercise(t, p, f)
}

func TestErrors(t *testing.T) {
	ctx := context.Background()
	for _, admin := range []string{"", "tcp://x", "unix://"} {
		if _, err := New(Options{Admin: admin}); err == nil {
			t.Errorf("New(%q) succeeded", admin)
		}
	}

	f := &fakeAdmin{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p, _ := New(Options{Admin: srv.URL})

	if err := p.Check(ctx); err == nil {
		t.Error("Check passed without a server")
	}
	if err := p.AddRoute(ctx, "h.example", "up:1"); err == nil || !strings.Contains(err.Error(), "add route") {
		t.Errorf("AddRoute without server: %v", err)
	}
	if err := p.AddRoute(ctx, "", "up:1"); err == nil {
		t.Error("empty host accepted")
	}
	if err := p.AddRoute(ctx, "h.example", "no-port"); err == nil {
		t.Error("upstream without port accepted")
	}

	f.fail = http.StatusInternalServerError
	if err := p.AddRoute(ctx, "h.example", "up:1"); err == nil || !strings.Contains(err.Error(), "replace route") {
		t.Errorf("AddRoute on 500: %v", err)
	}
	if err := p.RemoveRoute(ctx, "h.example"); err == nil {
		t.Error("RemoveRoute on 500 succeeded")
	}
	if err := p.Check(ctx); err == nil {
		t.Error("Check on 500 succeeded")
	}

	srv.Close()
	if err := p.AddRoute(ctx, "h.example", "up:1"); err == nil {
		t.Error("AddRoute with admin down succeeded")
	}
	if err := p.RemoveRoute(ctx, "h.example"); err == nil {
		t.Error("RemoveRoute with admin down succeeded")
	}
	if err := p.Check(ctx); err == nil {
		t.Error("Check with admin down succeeded")
	}
}

func TestPostFailsAfterPatch404(t *testing.T) {
	// PATCH says unknown ID, then the append is rejected.
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method == http.MethodPatch {
			http.Error(w, "unknown", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()
	p, _ := New(Options{Admin: srv.URL})
	if err := p.AddRoute(context.Background(), "h.example", "up:1"); err == nil || calls != 2 {
		t.Fatalf("err = %v, calls = %d", err, calls)
	}
	srv.Close()
}
