package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/reconcile"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

func (f *fakeDeployer) Views(context.Context) ([]reconcile.View, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []reconcile.View{{
		Preview: spec.Preview{Ref: spec.PRRef{Repo: spec.Repo{Owner: "acme", Name: "app"}, Number: 7}, Status: spec.StatusReady, Upstream: "inside:80"},
		Detail: backend.Detail{Expose: spec.Endpoint{Service: "web", Port: 80},
			Services: []backend.Service{{ServiceState: backend.ServiceState{Service: "web", State: "running"}}}},
	}}, nil
}

func (f *fakeDeployer) Usage(_ context.Context, _ spec.PRRef, service string) (backend.Usage, error) {
	if service != "web" {
		return backend.Usage{}, store.ErrNotFound
	}
	return backend.Usage{CPU: "1%", Memory: "2MiB"}, f.err
}

// Logs writes a line and goes on until the client leaves.
func (f *fakeDeployer) Logs(ctx context.Context, _ spec.PRRef, service string, w io.Writer) error {
	switch {
	case service != "web":
		return store.ErrNotFound
	case f.err != nil:
		return f.err
	}
	_, err := io.WriteString(w, "hello\n")
	<-ctx.Done()
	return err
}

func TestConsoleAPI(t *testing.T) {
	const services = "/api/previews/acme/app/7/services/"
	broken := &fakeDeployer{err: errors.New("disk")}
	for _, tt := range []struct {
		d          *fakeDeployer
		path, want string
		status     int
	}{
		{&fakeDeployer{}, "/api/overview", `{"repo":"acme/app","number":7,"status":"ready"`, 200},
		{&fakeDeployer{}, "/api/overview", `"services":[{"name":"web","state":"running"}]`, 200},
		{&fakeDeployer{}, services + "web/usage", `{"cpu":"1%","memory":"2MiB"}`, 200},
		{&fakeDeployer{}, services + "db/usage", "no such service", 404},
		{&fakeDeployer{}, services + "db/logs", "no such service", 404},
		{broken, "/api/overview", "internal error", 500},
		{broken, services + "web/usage", "internal error", 500},
		{broken, services + "web/logs", "internal error", 500},
	} {
		status, body := call(t, tt.d, "GET", tt.path, "Bearer "+token, "")
		if status != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, "inside") {
			t.Errorf("%s: %d %q, want %d %q", tt.path, status, body, tt.status, tt.want)
		}
		if status, _ := call(t, tt.d, "GET", tt.path, "", ""); status != http.StatusUnauthorized {
			t.Errorf("%s without the token: %d", tt.path, status)
		}
	}
}

// Logs arrive at once and outlive the deadlines of the server.
func TestLogsStream(t *testing.T) {
	srv := httptest.NewUnstartedServer(New(token, openStore(t, spec.StatusReady, ""), &fakeDeployer{}, Info{}, discard))
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 50*time.Millisecond, 50*time.Millisecond
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/previews/acme/app/7/services/web/logs", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := bufio.NewReader(resp.Body)
	if line, err := body.ReadString('\n'); line != "hello\n" {
		t.Fatalf("%q, %v", line, err)
	}
	ended := make(chan error, 1)
	go func() { _, err := body.ReadByte(); ended <- err }()
	select {
	case err := <-ended:
		t.Errorf("the stream ended: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}
