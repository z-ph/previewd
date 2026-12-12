package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

func environ(t *testing.T, extra ...string) []string {
	return append([]string{"PATH=/bin", "SECRET=x", "PREVIEWD_DOMAIN=Preview.Example.com.", "PREVIEWD_REPOS=Acme/App",
		"PREVIEWD_GITHUB_TOKEN=t", "PREVIEWD_GITHUB_API=http://127.0.0.1:1", "PREVIEWD_DATA_DIR=" + t.TempDir()}, extra...)
}

func TestParseConfig(t *testing.T) {
	c, err := parseConfig(environ(t, "PREVIEWD_REPOS=Acme/App, acme/web,", "PREVIEWD_ALLOW_FORKS=true", "PREVIEWD_SERVICE_CPUS=0.5"))
	if err != nil {
		t.Fatal(err)
	}
	if c.domain != "preview.example.com" || len(c.repos) != 2 || c.repos[1].String() != "acme/web" || !c.allowForks ||
		c.label != "preview" || c.maxPreviews != 20 || c.limits.CPUs != 0.5 || c.limits.Memory != "1g" {
		t.Errorf("config %+v", c)
	}
	if strings.Join(c.dockerEnv, " ") != "PATH=/bin" {
		t.Errorf("docker would see %v", c.dockerEnv)
	}

	_, err = parseConfig([]string{"PREVIEWD_REPOS=nope", "PREVIEWD_ALLOW_FORKS=maybe", "PREVIEWD_MAX_DEPLOYS=0",
		"PREVIEWD_SERVICE_CPUS=-1", "PREVIEWD_DATA_DIR=x", "PREVIEWD_TOKEN=hunter2"})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"DOMAIN is required", "GITHUB_TOKEN is required", `invalid repository "nope"`, "ALLOW_FORKS",
		"MAX_DEPLOYS", "SERVICE_CPUS", "DATA_DIR", "unknown variable PREVIEWD_TOKEN"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Error("error shows a value that may be a secret")
	}
}

func TestPullRequestArgument(t *testing.T) {
	one, err := parseConfig(environ(t))
	if err != nil {
		t.Fatal(err)
	}
	two, err := parseConfig(environ(t, "PREVIEWD_REPOS=acme/app,acme/web"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		c        config
		in, want string
	}{
		{one, "7", "acme/app#7"},
		{one, "ACME/app#7", "acme/app#7"},
		{one, "0", ""},
		{one, "acme/web#7", ""},
		{one, "x", ""},
		{two, "7", ""},
		{two, "acme/web#7", "acme/web#7"},
	} {
		ref, err := tt.c.pullRequest(tt.in)
		if (err == nil) != (tt.want != "") || (err == nil && ref.String() != tt.want) {
			t.Errorf("%q: %v, %v; want %q", tt.in, ref, err, tt.want)
		}
	}
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	env := environ(t)
	c, err := parseConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, c.database())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, spec.Preview{Ref: spec.PRRef{Repo: c.repos[0], Number: 7}, HeadSHA: "0123456789",
		Status: spec.StatusReady, URL: "https://pr-7.example.com"}); err != nil {
		t.Fatal(err)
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
		{"logs 8", "", "acme/app#8 has no preview"},
		{"destroy", "", "invalid usage"},
		{"destroy acme/web#1", "", "not in PREVIEWD_REPOS"},
		{"serve", "", "WEBHOOK_SECRET is required"},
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
}

func TestServeStartsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	env := environ(t, "PREVIEWD_WEBHOOK_SECRET=s", "PREVIEWD_LISTEN=127.0.0.1:0", "PREVIEWD_INTERNAL_LISTEN=127.0.0.1:0")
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
