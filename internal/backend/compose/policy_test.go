package compose

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/z-ph/previewd/internal/spec"
)

const (
	testProject = "o-app-12345678-pr-1"
	testDir     = "/work/src"
)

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
	out, upstream, err := prepare(normalized(t, nil), testProject, testDir, "previewd", expose, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if upstream != testProject+"-web:3000" {
		t.Fatalf("upstream = %q", upstream)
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
	}
	webNets := svc(m, "web")["networks"].(model)
	if _, ok := webNets["default"]; !ok {
		t.Error("web lost the default network")
	}
	ing, _ := webNets[ingressNetwork].(model)
	if aliases, _ := ing["aliases"].([]any); len(aliases) != 1 || aliases[0] != testProject+"-web" {
		t.Errorf("ingress aliases = %v", ing)
	}
	if _, ok := svc(m, "db")["networks"].(model)[ingressNetwork]; ok {
		t.Error("db joined the shared network; only the exposed service may")
	}
	top := m["networks"].(model)[ingressNetwork].(model)
	if top["name"] != "previewd" || top["external"] != true {
		t.Errorf("ingress network = %v", top)
	}
}

func TestPrepareAddsNetworksWhenMissing(t *testing.T) {
	in := normalized(t, func(m model) {
		delete(m, "networks")
		delete(svc(m, "web"), "networks")
		delete(svc(m, "db"), "networks")
	})
	out, _, err := prepare(in, testProject, testDir, "pv", expose, Limits{Memory: "2g", CPUs: 2, PIDs: 10})
	if err != nil {
		t.Fatal(err)
	}
	var m model
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc(m, "web")["networks"].(model)["default"]; !ok {
		t.Error("default network not kept")
	}
	if svc(m, "web")["mem_limit"] != "2g" {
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
		{"reserved network key", func(m model) {
			m["networks"].(model)[ingressNetwork] = model{"name": testProject + "_" + ingressNetwork}
		}, "reserved for previewd"},
		{"undeclared service network", func(m model) { svc(m, "db")["networks"] = model{"other": nil} }, `network "other" is not declared`},
		{"service network ip", func(m model) {
			svc(m, "db")["networks"] = model{"default": model{"ipv4_address": "10.0.0.2"}}
		}, "networks.default.ipv4_address"},
		{"build context outside", func(m model) { svc(m, "web")["build"].(model)["context"] = "/etc" }, "build context must be inside"},
		{"build context sibling", func(m model) { svc(m, "web")["build"].(model)["context"] = testDir + "-other" }, "build context must be inside"},
		{"build remote", func(m model) { svc(m, "web")["build"].(model)["context"] = "https://x/y.git" }, "build context must be inside"},
		{"dockerfile outside", func(m model) { svc(m, "web")["build"].(model)["dockerfile"] = "../../etc/Dockerfile" }, "build.dockerfile"},
		{"dockerfile absolute outside", func(m model) { svc(m, "web")["build"].(model)["dockerfile"] = "/etc/Dockerfile" }, "build.dockerfile"},
		{"build ssh", func(m model) { svc(m, "web")["build"].(model)["ssh"] = []any{"default"} }, "build.ssh"},
		{"build secrets", func(m model) { svc(m, "web")["build"].(model)["secrets"] = []any{} }, "build.secrets"},
		{"build network", func(m model) { svc(m, "web")["build"].(model)["network"] = "host" }, "build.network"},
		{"build contexts", func(m model) { svc(m, "web")["build"].(model)["additional_contexts"] = model{} }, "build.additional_contexts"},
		{"build tags", func(m model) { svc(m, "web")["build"].(model)["tags"] = []any{"postgres:17"} }, "build.tags"},
		{"image with build", func(m model) { svc(m, "web")["image"] = "postgres:17" }, "image cannot be combined with build"},
		{"env_file outside", func(m model) { svc(m, "web")["env_file"] = []any{"/etc/environment"} }, "env_file must be inside"},
		{"env_file form", func(m model) { svc(m, "web")["env_file"] = "x" }, "env_file has an unexpected form"},
		{"reserved label", func(m model) { svc(m, "web")["labels"] = model{"com.docker.compose.project": "x"} }, "reserved"},
		{"service not a map", func(m model) { m["services"].(model)["bad"] = "x" }, `service "bad": not a mapping`},
		{"no services", func(m model) { m["services"] = model{} }, "no services defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := prepare(normalized(t, tt.edit), testProject, testDir, "previewd", expose, DefaultLimits)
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
	if _, _, err := prepare([]byte("{"), testProject, testDir, "pv", expose, DefaultLimits); err == nil {
		t.Error("invalid JSON accepted")
	}
	other := spec.Endpoint{Service: "nope", Port: 1}
	var verr *spec.ValidationError
	if _, _, err := prepare(normalized(t, nil), testProject, testDir, "pv", other, DefaultLimits); !errors.As(err, &verr) {
		t.Errorf("unknown expose service: %v", err)
	}
}

func TestInside(t *testing.T) {
	for p, want := range map[string]bool{
		"/work/src":         true,
		"/work/src/a/b":     true,
		"/work/src/../x":    false,
		"/work/srcx":        false,
		"/work":             false,
		"relative/path":     false,
		"":                  false,
		"/work/src/..hid/x": true,
	} {
		if got := inside("/work/src", p); got != want {
			t.Errorf("inside(%q) = %v, want %v", p, got, want)
		}
	}
}
