//go:build integration

// Package integration runs previewd's compose backend and Caddy proxy against
// a real Docker daemon and a real Caddy. Run it through run.sh, which builds
// the test image and sets up Caddy, networks and volumes:
//
//	test/integration/run.sh
//
// Topology (all names carry the run id IT_RUN):
//
//	<run>-ingress   network: Caddy + the exposed service of each preview
//	<run>-internal  network: Caddy + this test (plays previewd; serves "ask")
//	<run>-admin     volume:  Caddy's Admin API unix socket
package integration

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/backend/compose"
	"github.com/z-ph/previewd/internal/proxy/caddy"
	"github.com/z-ph/previewd/internal/spec"
)

const domain = "preview.localhost"

type env struct {
	run, network, admin, caddyHost, testdata string
}

func loadEnv(t *testing.T) env {
	t.Helper()
	e := env{
		run:       os.Getenv("IT_RUN"),
		network:   os.Getenv("IT_NETWORK"),
		admin:     os.Getenv("IT_ADMIN"),
		caddyHost: os.Getenv("IT_CADDY"),
		testdata:  os.Getenv("IT_TESTDATA"),
	}
	if e.run == "" || e.network == "" || e.admin == "" || e.caddyHost == "" || e.testdata == "" {
		t.Skip("IT_* variables not set; run test/integration/run.sh")
	}
	return e
}

// askServer is Caddy's on-demand TLS permission endpoint, as previewd's
// /internal/caddy-ask will be: only known hosts get a certificate.
type askServer struct {
	mu    sync.Mutex
	hosts map[string]bool
}

func (a *askServer) allow(host string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hosts[host] = ok
}

func (a *askServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	ok := a.hosts[r.URL.Query().Get("domain")]
	a.mu.Unlock()
	if !ok {
		http.Error(w, "unknown host", http.StatusNotFound)
	}
}

func docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// rootCAs fetches the root of Caddy's internal CA over the admin socket.
func rootCAs(ctx context.Context, admin string) (*x509.CertPool, error) {
	sock := strings.TrimPrefix(admin, "unix://")
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://caddy/pki/ca/local", nil)
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var ca struct {
		Root string `json:"root_certificate"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ca); err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca.Root)) {
		return nil, errors.New("no root certificate")
	}
	return pool, nil
}

// get fetches https://host/path through Caddy, verifying the certificate.
func get(ctx context.Context, e env, host, path string) (int, string, error) {
	roots, err := rootCAs(ctx, e.admin)
	if err != nil {
		return 0, "", fmt.Errorf("root CA: %w", err)
	}
	var d net.Dialer
	c := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: host},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, "tcp", e.caddyHost+":443")
			},
		},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, strings.TrimSpace(string(body)), nil
}

// eventually retries get until want(body) holds or a minute passes.
func eventually(t *testing.T, e env, host, path string, want func(int, string) bool) string {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(time.Minute)
	for {
		status, body, err := get(ctx, e, host, path)
		if err == nil && want(status, body) {
			return body
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET https://%s%s: status %d body %q err %v", host, path, status, body, err)
		}
		time.Sleep(time.Second)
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

	ask := &askServer{hosts: map[string]bool{}}
	ln, err := net.Listen("tcp", ":9999")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: ask}
	go srv.Serve(ln) //nolint:errcheck // closed below
	t.Cleanup(func() { srv.Close() })

	limits := compose.Limits{Memory: "256m", CPUs: 0.5, PIDs: 256}
	b, err := compose.New(compose.Options{
		StateDir: t.TempDir(), Env: compose.FilterEnv(os.Environ()), Network: e.network,
		WaitTimeout: 3 * time.Minute, Limits: limits,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := caddy.New(caddy.Options{Admin: e.admin})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Check(ctx); err != nil {
		t.Fatal(err)
	}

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
	ask.allow(host, true)
	if err := p.AddRoute(ctx, host, upstream); err != nil {
		t.Fatal(err)
	}
	eventually(t, e, host, "/", func(s int, b string) bool { return s == 200 && b == "version-one" })
	eventually(t, e, host, "/data/seed.txt", func(s int, b string) bool { return s == 200 && b == "seeded" })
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
	want := []string{e.caddyHost, web}
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("shared network members = %q, want only Caddy and the exposed service %q", got, want)
	}
	for _, probe := range []struct{ from, url string }{
		{web, "http://" + e.caddyHost + ":2019/config/"},                 // no TCP admin anywhere
		{web, "http://" + os.Getenv("IT_RUNNER") + ":9999/ask?domain=x"}, // previewd is not reachable
		{cache, "http://" + e.caddyHost + ":443/"},                       // non-exposed services are not on the shared network
	} {
		if out, err := docker(t, "exec", probe.from, "wget", "-T", "3", "-qO-", probe.url); err == nil {
			t.Errorf("%s reached %s: %q", probe.from, probe.url, out)
		}
	}
	if out, _ := docker(t, "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.PidsLimit}} {{.HostConfig.NanoCpus}}", web); out != "268435456 256 500000000" {
		t.Errorf("limits = %q", out)
	}
	if _, _, err := get(ctx, e, ref.Host("other.localhost"), "/"); err == nil {
		t.Error("Caddy issued a certificate for a host previewd does not know")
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
	if err := p.AddRoute(ctx, host, upstream2); err != nil {
		t.Fatal(err)
	}
	eventually(t, e, host, "/", func(s int, b string) bool { return s == 200 && b == "version-two" })
	if body := eventually(t, e, host, "/data/seed.txt", func(s int, _ string) bool { return s == 200 }); body != "seeded" {
		t.Errorf("seed after update = %q, want one line (init must not re-run, volume must survive)", body)
	}
	if members, _ := docker(t, "network", "inspect", "-f", "{{range .Containers}}{{.Name}} {{end}}", e.network); len(strings.Fields(members)) != 2 {
		t.Errorf("shared network after update: %q", members)
	}

	// 4. Delete.
	if err := b.Down(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveRoute(ctx, host); err != nil {
		t.Fatal(err)
	}
	ask.allow(host, false)
	if st, err := b.Status(ctx, ref); err != nil || len(st.Services) != 0 {
		t.Errorf("status after down = %+v, %v", st, err)
	}
	if out, _ := docker(t, "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+project); out != "" {
		t.Errorf("volumes left: %q", out)
	}
	if out, _ := docker(t, "image", "ls", "-q", project+"-web"); out != "" {
		t.Errorf("built image left: %q", out)
	}
	if status, body, err := get(ctx, e, host, "/"); err == nil && strings.Contains(body, "version") {
		t.Errorf("preview still served after delete: %d %q", status, body)
	}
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
	p, err := caddy.New(caddy.Options{Admin: e.admin})
	if err != nil {
		t.Fatal(err)
	}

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
	if got := nslookup(t, e.caddyHost, alias); len(got) != 1 || got[0] != victimIP {
		t.Errorf("%s resolves to %q on the shared network, want only the victim %s", alias, got, victimIP)
	}
	// Compare with the containers on the network instead of expecting no
	// answer: some resolvers answer every unknown name with a fake address.
	addrs, err := docker(t, "network", "inspect", "-f", "{{range .Containers}}{{.IPv4Address}} {{.IPv6Address}} {{end}}", e.network)
	if err != nil || !strings.Contains(addrs, victimIP+"/") {
		t.Fatalf("addresses on the shared network: %q %v", addrs, err)
	}
	for _, ip := range nslookup(t, e.caddyHost, oldStyle) {
		if strings.Contains(" "+addrs, " "+ip+"/") {
			t.Errorf("%s resolves to %s on the shared network; service names must not be visible there", oldStyle, ip)
		}
	}

	host := victim.Host(domain)
	if err := p.AddRoute(ctx, host, upstream); err != nil {
		t.Fatal(err)
	}
	ask := &askServer{hosts: map[string]bool{host: true}}
	srv := &http.Server{Addr: ":9999", Handler: ask}
	go srv.ListenAndServe() //nolint:errcheck // closed below
	t.Cleanup(func() { srv.Close(); _ = p.RemoveRoute(context.Background(), host) })
	for i := 0; i < 5; i++ {
		eventually(t, e, host, "/", func(s int, b string) bool { return s == 200 && b == "the-victim" })
	}
}
