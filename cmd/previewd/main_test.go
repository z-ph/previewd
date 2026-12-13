package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

var token = strings.Repeat("s3cr", 8)

func environ(t *testing.T, extra ...string) []string {
	return append([]string{"PATH=/bin", "SECRET=x", "PREVIEWD_DOMAIN=Preview.Example.com.", "PREVIEWD_TOKEN=" + token,
		"PREVIEWD_DATA_DIR=" + t.TempDir()}, extra...)
}

func TestParseConfig(t *testing.T) {
	c, err := parseConfig(environ(t, "PREVIEWD_EXPIRE_DAYS=3", "PREVIEWD_SERVICE_CPUS=0.5"))
	if err != nil {
		t.Fatal(err)
	}
	if c.domain != "preview.example.com" || c.token != token || c.expire != 72*time.Hour || c.maxPreviews != 20 ||
		c.limits.CPUs != 0.5 || c.limits.Memory != "1g" {
		t.Errorf("config %+v", c)
	}
	if strings.Join(c.dockerEnv, " ") != "PATH=/bin" {
		t.Errorf("docker would see %v", c.dockerEnv)
	}

	_, err = parseConfig([]string{"PREVIEWD_TOKEN=hunter2", "PREVIEWD_EXPIRE_DAYS=soon", "PREVIEWD_MAX_DEPLOYS=0",
		"PREVIEWD_SERVICE_CPUS=-1", "PREVIEWD_DATA_DIR=x", "PREVIEWD_TOKNE=hunter3"})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"DOMAIN is required", "TOKEN must have at least 32 characters", "EXPIRE_DAYS",
		"MAX_DEPLOYS", "SERVICE_CPUS", "DATA_DIR", "unknown variable PREVIEWD_TOKNE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "hunter") {
		t.Error("error shows a value that may be a secret")
	}
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	var deleted string
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+token {
			deleted = r.Method + " " + r.URL.Path
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer service.Close()
	env := environ(t, "PREVIEWD_LISTEN="+service.Listener.Addr().String())
	c, err := parseConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, c.database())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acme/app#7", "acme/web#7", "acme/web#9"} {
		ref, err := spec.ParsePRRef(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Put(ctx, spec.Preview{Ref: ref, HeadSHA: "0123456789", Status: spec.StatusReady}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	for _, tt := range []struct {
		args string
		out  string
		err  string
	}{
		{"version", "dev", ""},
		{"help", "PREVIEWD_DOMAIN", ""},
		{"ls", "acme/app#7    ready   0123456", ""},
		{"ls x", "", "invalid usage"},
		{"", "", "invalid usage"},
		{"bogus", "", "invalid usage"},
		{"logs", "", "invalid usage"},
		{"logs -bogus 7", "", "invalid usage"},
		{"logs 8", "", "8 has no preview"},
		{"logs 7", "", "several repositories"},
		{"destroy", "", "invalid usage"},
		{"destroy acme/app#9", "", "acme/app#9 has no preview"},
		{"destroy 9", "Deleting the preview of acme/web#9", ""},
		{"serve x", "", "invalid usage"},
	} {
		var out bytes.Buffer
		err := run(ctx, strings.Fields(tt.args), env, &out, io.Discard)
		if !strings.Contains(out.String(), tt.out) {
			t.Errorf("%q printed %q, want %q", tt.args, out.String(), tt.out)
		}
		if (err == nil) != (tt.err == "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
			t.Errorf("%q: err %v, want %q", tt.args, err, tt.err)
		}
	}
	if deleted != "DELETE /api/previews/acme/web/9" {
		t.Errorf("the service was asked to %q", deleted)
	}
}

func TestLocalAddress(t *testing.T) {
	for listen, want := range map[string]string{":8080": "localhost:8080", "0.0.0.0:1": "localhost:1", "[::]:1": "localhost:1",
		"10.0.0.1:1": "10.0.0.1:1", "[::1]:1": "[::1]:1"} {
		if got := localAddress(listen); got != want {
			t.Errorf("%s: %s, want %s", listen, got, want)
		}
	}
}

func TestServeStartsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	env := environ(t, "PREVIEWD_LISTEN=127.0.0.1:0")
	logged, logs := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"serve"}, env, io.Discard, logs) }()
	buf := make([]byte, 4096)
	for seen := ""; !strings.Contains(seen, "previewd started"); {
		n, err := logged.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		seen += string(buf[:n])
	}
	go func() { _, _ = io.Copy(io.Discard, logged) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("did not stop")
	}

	if err := run(context.Background(), []string{"serve"}, append(env, "PREVIEWD_LISTEN=256.0.0.1:1"), io.Discard, io.Discard); err == nil || errors.Is(err, errUsage) {
		t.Errorf("bad address: %v", err)
	}
}
