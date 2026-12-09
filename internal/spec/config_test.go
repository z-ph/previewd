package spec

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const validConfig = `
services:
  web:
    build: .
    environment:
      DATABASE_URL: postgres://postgres:postgres@db:5432/app
  db:
    image: postgres:17
    volumes: [data:/var/lib/postgresql/data]
volumes:
  data: {}
x-preview:
  expose:
    service: web
    port: 3000
  init:
    service: web
    command: npm run seed
`

func TestParseConfigValid(t *testing.T) {
	cfg, err := ParseConfig([]byte(validConfig))
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Services: []string{"db", "web"},
		Expose:   Endpoint{Service: "web", Port: 3000},
		Init:     &InitHook{Service: "web", Command: []string{"sh", "-c", "npm run seed"}},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestParseConfigInitList(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
services: {api: {image: x}}
x-preview:
  expose: {service: api, port: 8080}
  init: {service: api, command: [./seed, --fresh]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Init.Command; !reflect.DeepEqual(got, []string{"./seed", "--fresh"}) {
		t.Fatalf("command = %q", got)
	}
}

func TestParseConfigNoInit(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
services: {api: {image: x}}
x-preview: {expose: {service: api, port: 80}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Init != nil {
		t.Fatalf("init = %+v, want nil", cfg.Init)
	}
}

func TestParseConfigProblems(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want []string // substrings, one per expected problem
	}{
		{"invalid yaml", "services: [", []string{"invalid YAML"}},
		{"empty", "", []string{"no services defined", "missing x-preview.expose"}},
		{"no x-preview", "services: {a: {image: x}}", []string{"missing x-preview.expose"}},
		{"x-preview without expose", "services: {a: {image: x}}\nx-preview: {init: {service: a, command: x}}",
			[]string{"missing x-preview.expose"}},
		{"unknown x-preview field", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 1}, exposes: 1}",
			[]string{"x-preview: line"}},
		{"expose unknown service", "services: {a: {image: x}}\nx-preview: {expose: {service: b, port: 80}}",
			[]string{`expose.service "b" is not a service`}},
		{"expose missing fields", "services: {a: {image: x}}\nx-preview: {expose: {}}",
			[]string{"expose.service is required", "expose.port must be between"}},
		{"port out of range", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 70000}}",
			[]string{"expose.port must be between"}},
		{"port not a number", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: http}}",
			[]string{"x-preview: line"}},
		{"init problems", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 80}, init: {service: b}}",
			[]string{`init.service "b" is not a service`, "init.command: is required"}},
		{"init without service", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 80}, init: {command: x}}",
			[]string{"init.service is required"}},
		{"init empty command", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 80}, init: {service: a, command: ' '}}",
			[]string{"init.command: must be"}},
		{"init empty list", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 80}, init: {service: a, command: []}}",
			[]string{"init.command: must be"}},
		{"init number", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 80}, init: {service: a, command: 5}}",
			[]string{"init.command: must be"}},
		{"init map", "services: {a: {image: x}}\nx-preview: {expose: {service: a, port: 80}, init: {service: a, command: {x: y}}}",
			[]string{"init.command: must be"}},
		{"host-wide names", `
services:
  a: {image: x, container_name: fixed, ports: ["8080:80"]}
  b: {image: x, network_mode: host}
x-preview: {expose: {service: a, port: 80}}`,
			[]string{`"a": container_name`, `"a": ports`, `"b": network_mode`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(tt.yaml))
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %v, want *ValidationError", err)
			}
			if len(verr.Problems) != len(tt.want) {
				t.Fatalf("problems = %q, want %d matching %q", verr.Problems, len(tt.want), tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(verr.Error(), w) {
					t.Errorf("error %q does not mention %q", verr.Error(), w)
				}
			}
		})
	}
}

func TestParseConfigNullService(t *testing.T) {
	cfg, err := ParseConfig([]byte("services: {a: {image: x}, b: }\nx-preview: {expose: {service: a, port: 80}}"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Services, []string{"a", "b"}) {
		t.Fatalf("services = %q", cfg.Services)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()

	_, err := LoadConfig(dir)
	var verr *ValidationError
	if !errors.As(err, &verr) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing file: err = %v", err)
	}

	path := filepath.Join(dir, ConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(validConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Expose.Service != "web" {
		t.Fatalf("expose = %+v", cfg.Expose)
	}

	big := make([]byte, maxConfigSize+1)
	if err := os.WriteFile(path, big, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(dir); !errors.As(err, &verr) || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("big file: err = %v", err)
	}
}

func TestLoadConfigReadError(t *testing.T) {
	dir := t.TempDir()
	// A directory where the file should be: open succeeds, read fails.
	if err := os.MkdirAll(filepath.Join(dir, ConfigPath), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := LoadConfig(dir)
	var verr *ValidationError
	if err == nil || errors.As(err, &verr) {
		t.Fatalf("err = %v, want a plain I/O error", err)
	}
}
