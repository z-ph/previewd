package server

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
)

// front starts previewd's public server with short webhook deadlines, for a
// preview at pr-7.example.com that app serves.
func front(t *testing.T, app http.Handler) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(app)
	t.Cleanup(upstream.Close)
	srv := httptest.NewUnstartedServer(public(openStore(t, spec.StatusReady, upstream.Listener.Addr().String())))
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 100*time.Millisecond, 100*time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func request(t *testing.T, srv *httptest.Server, method, path string, body io.Reader) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = "PR-7.example.com:443"
	return r
}

func do(t *testing.T, r *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestForward(t *testing.T) {
	srv := front(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprintf(w, "%s %s host=%s for=%q proto=%q fhost=%q body=%s", r.Method, r.URL, r.Host,
			r.Header.Values("X-Forwarded-For"), r.Header.Values("X-Forwarded-Proto"), r.Header.Values("X-Forwarded-Host"), body)
	}))
	// The paths of previewd itself belong to the application here.
	r := request(t, srv, http.MethodPost, "/webhook?a=b%20c;d&e=100%", strings.NewReader("hi"))
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	r.Header.Set("X-Forwarded-Proto", "http")
	status, got := do(t, r)
	want := `POST /webhook?a=b%20c;d&e=100% host=PR-7.example.com:443 for=["198.51.100.7, 127.0.0.1"] proto=["http"] fhost=["PR-7.example.com:443"] body=hi`
	if status != http.StatusTeapot || got != want {
		t.Errorf("got %d %s\nwant %s", status, got, want)
	}
	if _, got := do(t, request(t, srv, http.MethodGet, "/", nil)); !strings.Contains(got, `for=["127.0.0.1"] proto=["https"]`) {
		t.Errorf("without a header of the proxy: %s", got)
	}
}

func TestForwardOutlivesWebhookDeadlines(t *testing.T) {
	srv := front(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		time.Sleep(200 * time.Millisecond)
		fmt.Fprintf(w, "%s done", body)
	}))
	slow, in := io.Pipe()
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(in, "upload")
		in.Close()
	}()
	if status, got := do(t, request(t, srv, http.MethodPost, "/", slow)); status != http.StatusOK || got != "upload done" {
		t.Errorf("%d %q", status, got)
	}
}

func TestForwardWebSocket(t *testing.T) {
	srv := front(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		_, _ = rw.WriteString("echo " + line)
		_ = rw.Flush()
	}))
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: pr-7.example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	in := bufio.NewReader(conn)
	resp, err := http.ReadResponse(in, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("%v %v", resp, err)
	}
	time.Sleep(200 * time.Millisecond) // longer than the deadlines
	fmt.Fprint(conn, "hello\n")
	if line, err := in.ReadString('\n'); line != "echo hello\n" {
		t.Errorf("%q %v", line, err)
	}
}

// A preview that requests itself through previewd must not take it down.
func TestForwardLimitsRequests(t *testing.T) {
	var srv *httptest.Server
	var calls atomic.Int32
	srv = front(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > maxRequests+10 {
			t.Error("the loop does not end")
			return
		}
		again := request(t, srv, http.MethodGet, "/", nil)
		resp, err := http.DefaultClient.Do(again)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
	}))
	for range 2 { // everything is released in between
		calls.Store(0)
		if status, _ := do(t, request(t, srv, http.MethodGet, "/", nil)); status != http.StatusServiceUnavailable {
			t.Errorf("status %d", status)
		}
		if n := calls.Load(); n != maxRequests {
			t.Errorf("%d requests at once, want %d", n, maxRequests)
		}
	}
}

func TestPreviewWithoutAnswer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close() // nobody listens there now
	for upstream, want := range map[string]int{"": http.StatusServiceUnavailable, ln.Addr().String(): http.StatusBadGateway} {
		r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		r.Host = "pr-7.example.com"
		w := httptest.NewRecorder()
		public(openStore(t, spec.StatusFailed, upstream)).ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), "127.0.0.1") {
			t.Errorf("upstream %q: %d %q, want %d", upstream, w.Code, w.Body, want)
		}
	}
}
