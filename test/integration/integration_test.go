//go:build integration

// Package integration runs previewd's compose backend and the forwarding to
// previews against a real Docker daemon. Run it through run.sh, which builds
// the test image and sets up the network that the test shares with previews:
//
//	test/integration/run.sh
package integration

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/backend/compose"
	"github.com/z-ph/previewd/internal/server"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

const domain = "preview.localhost"

type env struct {
	run, network, runner, testdata string
}

func loadEnv(t *testing.T) env {
	t.Helper()
	e := env{
		run:      os.Getenv("IT_RUN"),
		network:  os.Getenv("IT_NETWORK"),
		runner:   os.Getenv("IT_RUNNER"),
		testdata: os.Getenv("IT_TESTDATA"),
	}
	if e.run == "" || e.network == "" || e.runner == "" || e.testdata == "" {
		t.Skip("IT_* variables not set; run test/integration/run.sh")
	}
	return e
}

// previewd is the public server of previewd with a store of its own.
type previewd struct {
	t     *testing.T
	store *store.Store
	url   string
}

func newPreviewd(t *testing.T) previewd {
	t.Helper()
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New("secret", st, nil, server.Info{}, slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { srv.Close(); st.Close() })
	return previewd{t, st, srv.URL}
}

// serve records that upstream serves ref.
func (p previewd) serve(ref spec.PRRef, upstream string) {
	p.t.Helper()
	if _, err := p.store.Put(p.t.Context(), spec.Preview{Ref: ref, Status: spec.StatusReady, Host: ref.Host(domain), Upstream: upstream}); err != nil {
		p.t.Fatal(err)
	}
}

func docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// get fetches path from host.
func (p previewd) get(host, path string) (int, string) {
	p.t.Helper()
	req, _ := http.NewRequestWithContext(p.t.Context(), http.MethodGet, p.url+path, nil)
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, strings.TrimSpace(string(body))
}

func (p previewd) want(host, path, body string) {
	p.t.Helper()
	if status, got := p.get(host, path); status != http.StatusOK || got != body {
		p.t.Fatalf("GET %s%s: %d %q, want %q", host, path, status, got, body)
	}
}

func checkout(t *testing.T, e env, version string) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("cp", "-a", filepath.Join(e.testdata, "demo")+"/.", dir).CombinedOutput(); err != nil {
		t.Fatalf("copy testdata: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPreviewLifecycle(t *testing.T) {
	e := loadEnv(t)
	ctx := context.Background()
	if out, err := docker(t, "compose", "version"); err != nil {
		t.Fatalf("docker compose: %v %s", err, out)
	}

	limits := compose.Limits{Memory: "256m", CPUs: 0.5, PIDs: 256}
	b, err := compose.New(compose.Options{
		StateDir: t.TempDir(), Env: compose.FilterEnv(os.Environ()), Network: e.network,
		WaitTimeout: 3 * time.Minute, Limits: limits,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := newPreviewd(t)

	ref := spec.PRRef{Repo: spec.Repo{Owner: "it", Name: e.run}, Number: 1}
	host := ref.Host(domain)
	project := ref.Project()
	t.Cleanup(func() {
		if err := b.Down(context.Background(), ref); err != nil {
			t.Logf("cleanup down: %v", err)
		}
	})

	// 1. Create.
	dir := checkout(t, e, "version-one")
	cfg, err := spec.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := b.Up(ctx, backend.UpRequest{Ref: ref, Dir: dir, Config: cfg, RunInit: true})
	if err != nil {
		t.Fatal(err)
	}
	p.serve(ref, upstream)
	p.want(host, "/", "version-one")
	p.want(host, "/data/seed.txt", "seeded")
	if st, err := b.Status(ctx, ref); err != nil || !st.Running() || len(st.Services) != 3 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	t.Logf("created %s -> %s", host, upstream)

	// 2. Isolation and limits.
	web, cache := project+"-web-1", project+"-cache-1"
	if out, _ := docker(t, "exec", web, "sh", "-c", "echo $LEAK"); out != "not-leaked" {
		t.Errorf("compose interpolated the runner's environment: LEAK=%q", out)
	}
	members, err := docker(t, "network", "inspect", "-f", "{{range .Containers}}{{.Name}} {{end}}", e.network)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(members)
	sort.Strings(got)
	want := []string{e.runner, web}
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("shared network members = %q, want only previewd and the exposed service %q", got, want)
	}
	// By address: some resolvers answer every unknown name.
	addr, err := docker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+e.network+"\").IPAddress}}", e.runner)
	if err != nil || addr == "" {
		t.Fatalf("address of the runner: %q %v", addr, err)
	}
	ln, err := net.Listen("tcp", ":0") // plays previewd's public port
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	for _, probe := range []struct {
		from, host, port string
		reach            bool
	}{
		{cache, "web", "8080", true}, // services of a preview reach each other
		{web, addr, port, true},
		{cache, addr, port, false}, // only the exposed one is on the shared network
	} {
		out, err := docker(t, "exec", probe.from, "nc", "-z", "-w", "3", probe.host, probe.port)
		if (err == nil) != probe.reach {
			t.Errorf("%s to %s:%s: reached = %v, want %v: %s", probe.from, probe.host, probe.port, err == nil, probe.reach, out)
		}
	}
	if out, _ := docker(t, "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.PidsLimit}} {{.HostConfig.NanoCpus}} {{.HostConfig.CapDrop}}", web); !strings.HasPrefix(out, "268435456 256 500000000 [") || !strings.Contains(out, "NET_RAW") {
		t.Errorf("limits = %q", out)
	}

	// 3. Update: new commit, init does not run again, data survives.
	dir2 := checkout(t, e, "version-two")
	cfg2, err := spec.LoadConfig(dir2)
	if err != nil {
		t.Fatal(err)
	}
	upstream2, err := b.Up(ctx, backend.UpRequest{Ref: ref, Dir: dir2, Config: cfg2})
	if err != nil {
		t.Fatal(err)
	}
	p.serve(ref, upstream2)
	p.want(host, "/", "version-two")
	p.want(host, "/data/seed.txt", "seeded") // init must not run again, the volume must survive
	if members, _ := docker(t, "network", "inspect", "-f", "{{range .Containers}}{{.Name}} {{end}}", e.network); len(strings.Fields(members)) != 2 {
		t.Errorf("shared network after update: %q", members)
	}

	// 4. Delete.
	if err := b.Down(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Status(ctx, ref); err != nil || len(st.Services) != 0 {
		t.Errorf("status after down = %+v, %v", st, err)
	}
	if out, _ := docker(t, "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+project); out != "" {
		t.Errorf("volumes left: %q", out)
	}
	if out, _ := docker(t, "image", "ls", "-aq", "--filter", "label=com.docker.compose.project="+project); out != "" {
		t.Errorf("built images left: %q", out)
	}
	if status, body := p.get(host, "/"); status != http.StatusBadGateway {
		t.Errorf("after delete: %d %q", status, body)
	}
}

func TestDownCleansRenamedServiceAndKeepsOtherPreview(t *testing.T) {
	e := loadEnv(t)
	ctx := context.Background()
	b, err := compose.New(compose.Options{
		StateDir: t.TempDir(), Env: compose.FilterEnv(os.Environ()), Network: e.network,
		WaitTimeout: 3 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := newPreviewd(t)

	prA := spec.PRRef{Repo: spec.Repo{Owner: "it", Name: e.run}, Number: 5}
	prB := spec.PRRef{Repo: spec.Repo{Owner: "it", Name: e.run}, Number: 6}
	for _, ref := range []spec.PRRef{prA, prB} {
		t.Cleanup(func() { _ = b.Down(context.Background(), ref) })
	}

	writeService := func(version, svc string) (string, *spec.Config) {
		dir := checkout(t, e, version)
		yml := "services:\n  " + svc + ":\n    build: ..\n" +
			"    healthcheck: {test: [CMD, wget, -qO-, http://127.0.0.1:8080/], interval: 1s, retries: 30}\n" +
			"x-preview: {expose: {service: " + svc + ", port: 8080}}\n"
		if err := os.WriteFile(filepath.Join(dir, spec.ConfigPath), []byte(yml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := spec.LoadConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, cfg
	}

	// Build prA with service "oldweb", then rename it to "web" so the tagged
	// "<project>-oldweb" image is no longer in the latest compose model.
	dirA1, cfgA1 := writeService("prA-v1", "oldweb")
	if _, err := b.Up(ctx, backend.UpRequest{Ref: prA, Dir: dirA1, Config: cfgA1}); err != nil {
		t.Fatal(err)
	}
	dirA2, cfgA2 := writeService("prA-v2", "web")
	if _, err := b.Up(ctx, backend.UpRequest{Ref: prA, Dir: dirA2, Config: cfgA2}); err != nil {
		t.Fatal(err)
	}

	// Keep another preview running alongside it.
	dirB, cfgB := writeService("prB-v1", "web")
	upstreamB, err := b.Up(ctx, backend.UpRequest{Ref: prB, Dir: dirB, Config: cfgB})
	if err != nil {
		t.Fatal(err)
	}
	p.serve(prB, upstreamB)

	if err := b.Down(ctx, prA); err != nil {
		t.Fatal(err)
	}
	if out, _ := docker(t, "image", "ls", "-aq", "--filter", "label=com.docker.compose.project="+prA.Project()); out != "" {
		t.Errorf("prA images left after down (including renamed service): %q", out)
	}
	if out, _ := docker(t, "image", "ls", "-q", prB.Project()+"-web"); out == "" {
		t.Errorf("prB image was removed when prA went down")
	}
	p.want(prB.Host(domain), "/", "prB-v1")
}

func TestPolicyRejectsHostAccess(t *testing.T) {
	e := loadEnv(t)
	ctx := context.Background()
	b, err := compose.New(compose.Options{StateDir: t.TempDir(), Env: compose.FilterEnv(os.Environ()), Network: e.network})
	if err != nil {
		t.Fatal(err)
	}
	// A file on "the host" (the runner plays previewd's host) that a
	// hostile compose file tries to pull into its containers.
	hostFile := filepath.Join(t.TempDir(), "host.env")
	if err := os.WriteFile(hostFile, []byte("STOLEN=host-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := spec.PRRef{Repo: spec.Repo{Owner: "it", Name: e.run}, Number: 2}
	head := "x-preview: {expose: {service: web, port: 80}}\nservices:\n  web:\n    image: busybox:1.37\n"
	cases := map[string]string{
		"docker socket":    head + "    volumes: [/var/run/docker.sock:/var/run/docker.sock]\n",
		"privileged":       head + "    privileged: true\n",
		"host pid":         head + "    pid: host\n",
		"hostname":         head + "    hostname: api.github.com\n",
		"external net":     head + "    networks: [shared]\nnetworks:\n  shared: {name: " + e.network + ", external: true}\n",
		"second document":  head + "---\nservices:\n  web:\n    env_file: " + hostFile + "\n",
		"label_file":       head + "    label_file: " + hostFile + "\n",
		"label_file merge": "x-base: &base\n  label_file: " + hostFile + "\n" + head + "    <<: *base\n",
	}
	for name, yml := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, ".preview"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, spec.ConfigPath), []byte(yml), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := spec.LoadConfig(dir)
			if err == nil {
				_, err = b.Up(ctx, backend.UpRequest{Ref: ref, Dir: dir, Config: cfg})
			}
			var verr *spec.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %v, want a policy rejection", err)
			}
			if strings.Contains(err.Error(), "host-secret") {
				t.Fatalf("rejection leaks the host file: %v", err)
			}
			t.Logf("rejected: %v", err)
			if out, _ := docker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+ref.Project()); out != "" {
				t.Fatalf("containers were created: %q", out)
			}
		})
	}
}

// nslookup resolves name from inside container and returns the addresses.
func nslookup(t *testing.T, container, name string) []string {
	t.Helper()
	out, _ := docker(t, "exec", container, "nslookup", name)
	var addrs []string
	answer := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Name:") {
			answer = true
			continue
		}
		if answer && strings.HasPrefix(line, "Address") {
			f := strings.Fields(strings.TrimPrefix(strings.TrimPrefix(line, "Address:"), "Address"))
			if len(f) > 0 {
				addrs = append(addrs, f[len(f)-1])
			}
		}
	}
	sort.Strings(addrs)
	return addrs
}

// TestImpersonation: a second preview names its services after the first
// preview's DNS names on the shared network. Neither may resolve to it.
func TestImpersonation(t *testing.T) {
	e := loadEnv(t)
	ctx := context.Background()
	b, err := compose.New(compose.Options{StateDir: t.TempDir(), Env: compose.FilterEnv(os.Environ()), Network: e.network,
		WaitTimeout: 3 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	p := newPreviewd(t)

	victim := spec.PRRef{Repo: spec.Repo{Owner: "it", Name: e.run}, Number: 3}
	attacker := spec.PRRef{Repo: spec.Repo{Owner: "it", Name: e.run}, Number: 4}
	for _, ref := range []spec.PRRef{victim, attacker} {
		t.Cleanup(func() { _ = b.Down(context.Background(), ref) })
	}

	dir := checkout(t, e, "the-victim")
	cfg, err := spec.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := b.Up(ctx, backend.UpRequest{Ref: victim, Dir: dir, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	alias, _, _ := strings.Cut(upstream, ":")
	oldStyle := victim.Project() + "-web" // the alias format before the fix

	evil := t.TempDir()
	svc := func(name string) string {
		return "  " + name + ":\n    image: busybox:1.37\n    command: [sh, -c, 'mkdir -p /www && echo attacker > /www/index.html && exec httpd -f -p 8080 -h /www']\n"
	}
	yml := "services:\n" + svc(alias) + svc(oldStyle) + "x-preview: {expose: {service: " + alias + ", port: 8080}}\n"
	if err := os.MkdirAll(filepath.Join(evil, ".preview"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evil, spec.ConfigPath), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	ecfg, err := spec.LoadConfig(evil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Up(ctx, backend.UpRequest{Ref: attacker, Dir: evil, Config: ecfg}); err != nil {
		t.Fatal(err)
	}

	victimIP, err := docker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+e.network+"\").IPAddress}}", victim.Project()+"-web-1")
	if err != nil || victimIP == "" {
		t.Fatalf("victim IP: %q %v", victimIP, err)
	}
	if got := nslookup(t, e.runner, alias); len(got) != 1 || got[0] != victimIP {
		t.Errorf("%s resolves to %q on the shared network, want only the victim %s", alias, got, victimIP)
	}
	// Compare with the containers on the network instead of expecting no
	// answer: some resolvers answer every unknown name with a fake address.
	addrs, err := docker(t, "network", "inspect", "-f", "{{range .Containers}}{{.IPv4Address}} {{.IPv6Address}} {{end}}", e.network)
	if err != nil || !strings.Contains(addrs, victimIP+"/") {
		t.Fatalf("addresses on the shared network: %q %v", addrs, err)
	}
	for _, ip := range nslookup(t, e.runner, oldStyle) {
		if strings.Contains(" "+addrs, " "+ip+"/") {
			t.Errorf("%s resolves to %s on the shared network; service names must not be visible there", oldStyle, ip)
		}
	}

	p.serve(victim, upstream)
	for i := 0; i < 5; i++ {
		p.want(victim.Host(domain), "/", "the-victim")
	}
}
