package compose

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/z-ph/previewd/internal/spec"
)

const testProject = "o-app-12345678-pr-1"

// testDir is a real checkout (TestMain), because the policy resolves build
// paths through an os.Root.
var testDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "compose-policy")
	if err != nil {
		panic(err)
	}
	for name, data := range map[string]string{"Dockerfile": "FROM scratch\n", "app.env": "A=1\n", "opt.env": "", "docker/Dockerfile": ""} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			panic(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			panic(err)
		}
	}
	for link, target := range map[string]string{"etc-link": "/etc", "passwd-link": "/etc/passwd", "inner-link": "docker"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			panic(err)
		}
	}
	testDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// normalized returns a minimal valid normalised model with edits applied.
func normalized(t *testing.T, edit func(m model)) []byte {
	t.Helper()
	m := model{
		"name": testProject,
		"networks": model{
			"default": model{"name": testProject + "_default", "ipam": model{}},
		},
		"volumes": model{"data": model{"name": testProject + "_data"}},
		"services": model{
			"web": model{
				"command": nil, "entrypoint": nil,
				"build":       model{"context": testDir, "dockerfile": "Dockerfile", "args": model{"A": "1"}},
				"environment": model{"DATABASE_URL": "postgres://db/app"},
				"networks":    model{"default": nil},
				"volumes": []any{
					model{"type": "volume", "source": "data", "target": "/data", "volume": model{}},
					model{"type": "tmpfs", "target": "/tmp"},
				},
				"labels":     model{"app": "web"},
				"depends_on": model{"db": model{"condition": "service_healthy", "required": true}},
				"env_file":   []any{testDir + "/app.env", model{"path": testDir + "/opt.env", "required": false}},
			},
			"db": model{
				"image":       "postgres:17",
				"networks":    model{"default": model{"aliases": []any{"database"}}},
				"healthcheck": model{"test": []any{"CMD", "pg_isready"}},
				"x-note":      "extension fields are fine",
			},
		},
		"x-preview": model{"expose": model{"service": "web", "port": 3000}},
	}
	if edit != nil {
		edit(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func svc(m model, name string) model { return m["services"].(model)[name].(model) }

var expose = spec.Endpoint{Service: "web", Port: 3000}

func TestPrepareValid(t *testing.T) {
	out, err := prepare(normalized(t, nil), testProject, testDir, expose, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	var m model
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "db"} {
		s := svc(m, name)
		if s["mem_limit"] != "1g" || s["cpus"] != 1.0 || s["pids_limit"] != 1024.0 {
			t.Errorf("%s limits: %v %v %v", name, s["mem_limit"], s["cpus"], s["pids_limit"])
		}
		if fmt.Sprint(s["cap_drop"]) != "[NET_RAW]" {
			t.Errorf("%s may send raw packets: cap_drop %v", name, s["cap_drop"])
		}
	}
	// The file never mentions the shared network: previewd connects
	// the exposed service itself after up.
	if strings.Contains(string(out), "external") || len(m["networks"].(model)) != 1 {
		t.Errorf("networks = %v", m["networks"])
	}
}

func TestAlias(t *testing.T) {
	a := Alias(strings.Repeat("long-owner-long-repository-name", 3)+"-pr-12345", "web")
	if len(a) != 19 || !strings.HasPrefix(a, "pv-") {
		t.Fatalf("alias %q", a)
	}
	if a == Alias("x-pr-1", "web") || Alias("p", "web") == Alias("p", "api") {
		t.Fatal("aliases collide")
	}
}

func TestPrepareCustomLimits(t *testing.T) {
	out, err := prepare(normalized(t, nil), testProject, testDir, expose, Limits{Memory: "2g", CPUs: 2, PIDs: 10})
	if err != nil {
		t.Fatal(err)
	}
	var m model
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if svc(m, "web")["mem_limit"] != "2g" || svc(m, "db")["pids_limit"] != 10.0 {
		t.Error("custom limits ignored")
	}
}

func TestPrepareRejects(t *testing.T) {
	tests := []struct {
		name string
		edit func(m model)
		want string
	}{
		{"top-level secrets", func(m model) { m["secrets"] = model{} }, `top-level "secrets"`},
		{"top-level configs", func(m model) { m["configs"] = model{} }, `top-level "configs"`},
		{"wrong project", func(m model) { m["name"] = "other" }, `project name "other"`},
		{"privileged", func(m model) { svc(m, "db")["privileged"] = true }, `"privileged" is not allowed`},
		{"cap_add", func(m model) { svc(m, "db")["cap_add"] = []any{"SYS_ADMIN"} }, `"cap_add"`},
		{"devices", func(m model) { svc(m, "db")["devices"] = []any{"/dev/kvm"} }, `"devices"`},
		{"pid host", func(m model) { svc(m, "db")["pid"] = "host" }, `"pid"`},
		{"network_mode", func(m model) { svc(m, "db")["network_mode"] = "host" }, `"network_mode"`},
		{"ports", func(m model) { svc(m, "db")["ports"] = []any{} }, `"ports"`},
		{"container_name", func(m model) { svc(m, "db")["container_name"] = "x" }, `"container_name"`},
		{"extra_hosts", func(m model) { svc(m, "db")["extra_hosts"] = []any{} }, `"extra_hosts"`},
		{"user limits", func(m model) { svc(m, "db")["mem_limit"] = "64g" }, `"mem_limit"`},
		{"deploy", func(m model) { svc(m, "db")["deploy"] = model{} }, `"deploy"`},
		{"bind mount", func(m model) {
			svc(m, "web")["volumes"] = []any{model{"type": "bind", "source": "/var/run/docker.sock", "target": "/s"}}
		}, "bind mount at /s is not allowed"},
		{"bind options", func(m model) {
			svc(m, "web")["volumes"] = []any{model{"type": "volume", "source": "data", "target": "/d", "bind": model{}}}
		}, `mount option "bind"`},
		{"undeclared volume", func(m model) {
			svc(m, "web")["volumes"] = []any{model{"type": "volume", "source": "other", "target": "/d"}}
		}, `volume "other" (mounted at /d) is not declared`},
		{"external volume", func(m model) { m["volumes"].(model)["data"].(model)["external"] = true }, `volume "data": "external"`},
		{"volume driver", func(m model) { m["volumes"].(model)["data"].(model)["driver_opts"] = model{} }, `"driver_opts"`},
		{"volume custom name", func(m model) { m["volumes"].(model)["data"].(model)["name"] = "shared" }, `volume "data": custom name "shared"`},
		{"network custom name", func(m model) { m["networks"].(model)["default"].(model)["name"] = "previewd" }, `custom name "previewd"`},
		{"network external", func(m model) { m["networks"].(model)["default"].(model)["external"] = true }, `network "default": "external"`},
		{"network driver", func(m model) { m["networks"].(model)["default"].(model)["driver"] = "macvlan" }, "driver macvlan"},
		{"network ipam", func(m model) { m["networks"].(model)["default"].(model)["ipam"] = model{"config": []any{}} }, "ipam is not allowed"},
		{"undeclared service network", func(m model) { svc(m, "db")["networks"] = model{"other": nil} }, `network "other" is not declared`},
		{"service network ip", func(m model) {
			svc(m, "db")["networks"] = model{"default": model{"ipv4_address": "10.0.0.2"}}
		}, "networks.default.ipv4_address"},
		{"build context outside", func(m model) { svc(m, "web")["build"].(model)["context"] = "/etc" }, "build context must be"},
		{"build context sibling", func(m model) { svc(m, "web")["build"].(model)["context"] = testDir + "-other" }, "build context must be"},
		{"build remote", func(m model) { svc(m, "web")["build"].(model)["context"] = "https://x/y.git" }, "build context must be"},
		{"build context symlink out", func(m model) { svc(m, "web")["build"].(model)["context"] = testDir + "/etc-link" }, "build context must be"},
		{"build context missing", func(m model) { svc(m, "web")["build"].(model)["context"] = testDir + "/nope" }, "build context must be"},
		{"build context is a file", func(m model) { svc(m, "web")["build"].(model)["context"] = testDir + "/app.env" }, "build context must be"},
		{"dockerfile symlink out", func(m model) { svc(m, "web")["build"].(model)["dockerfile"] = "passwd-link" }, "build.dockerfile"},
		{"dockerfile missing", func(m model) { svc(m, "web")["build"].(model)["dockerfile"] = "Nope" }, "build.dockerfile"},
		{"dockerfile outside", func(m model) { svc(m, "web")["build"].(model)["dockerfile"] = "../../etc/Dockerfile" }, "build.dockerfile"},
		{"dockerfile absolute outside", func(m model) { svc(m, "web")["build"].(model)["dockerfile"] = "/etc/Dockerfile" }, "build.dockerfile"},
		{"build ssh", func(m model) { svc(m, "web")["build"].(model)["ssh"] = []any{"default"} }, "build.ssh"},
		{"build secrets", func(m model) { svc(m, "web")["build"].(model)["secrets"] = []any{} }, "build.secrets"},
		{"build network", func(m model) { svc(m, "web")["build"].(model)["network"] = "host" }, "build.network"},
		{"build contexts", func(m model) { svc(m, "web")["build"].(model)["additional_contexts"] = model{} }, "build.additional_contexts"},
		{"build tags", func(m model) { svc(m, "web")["build"].(model)["tags"] = []any{"postgres:17"} }, "build.tags"},
		{"image with build", func(m model) { svc(m, "web")["image"] = "postgres:17" }, "image cannot be combined with build"},
		{"env_file outside", func(m model) { svc(m, "web")["env_file"] = []any{"/etc/environment"} }, "env_file must be"},
		{"env_file symlink out", func(m model) { svc(m, "web")["env_file"] = []any{testDir + "/passwd-link"} }, "env_file must be"},
		{"hostname", func(m model) { svc(m, "web")["hostname"] = "api.github.com" }, `"hostname" is not allowed`},
		{"label_file", func(m model) { svc(m, "web")["label_file"] = []any{"/etc/hostname"} }, `"label_file" is not allowed`},
		{"env_file form", func(m model) { svc(m, "web")["env_file"] = "x" }, "env_file has an unexpected form"},
		{"reserved label", func(m model) { svc(m, "web")["labels"] = model{"com.docker.compose.project": "x"} }, "reserved"},
		{"service not a map", func(m model) { m["services"].(model)["bad"] = "x" }, `service "bad": not a mapping`},
		{"no services", func(m model) { m["services"] = model{} }, "no services defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := prepare(normalized(t, tt.edit), testProject, testDir, expose, DefaultLimits)
			var verr *spec.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %v, want ValidationError", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("%q does not mention %q", err, tt.want)
			}
		})
	}
}

func TestPrepareBadInput(t *testing.T) {
	if _, err := prepare([]byte("{"), testProject, testDir, expose, DefaultLimits); err == nil {
		t.Error("invalid JSON accepted")
	}
	other := spec.Endpoint{Service: "nope", Port: 1}
	var verr *spec.ValidationError
	if _, err := prepare(normalized(t, nil), testProject, testDir, other, DefaultLimits); !errors.As(err, &verr) {
		t.Errorf("unknown expose service: %v", err)
	}
	if _, err := prepare(normalized(t, nil), testProject, filepath.Join(testDir, "missing"), expose, DefaultLimits); err == nil {
		t.Error("missing checkout accepted")
	}
}

func TestPrepareAcceptsInnerLinks(t *testing.T) {
	in := normalized(t, func(m model) {
		svc(m, "web")["build"].(model)["context"] = testDir + "/inner-link"
	})
	if _, err := prepare(in, testProject, testDir, expose, DefaultLimits); err != nil {
		t.Fatalf("symlink inside the checkout rejected: %v", err)
	}
}

func TestCheckoutHas(t *testing.T) {
	root, err := os.OpenRoot(testDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	c := &checkout{dir: testDir, root: root}
	for _, tt := range []struct {
		p    string
		dir  bool
		want bool
	}{
		{testDir, true, true},
		{testDir + "/docker", true, true},
		{testDir + "/Dockerfile", false, true},
		{testDir + "/Dockerfile", true, false},
		{testDir + "/docker", false, false},
		{testDir + "/../x", true, false},
		{testDir + "x", true, false},
		{"relative", true, false},
		{"", true, false},
		{testDir + "/etc-link", true, false},
		{testDir + "/inner-link", true, true},
	} {
		if got := c.has(tt.p, tt.dir); got != tt.want {
			t.Errorf("has(%q, %v) = %v, want %v", tt.p, tt.dir, got, tt.want)
		}
	}
}
