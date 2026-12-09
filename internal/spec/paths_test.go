package spec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pathsHead = "x-preview: {expose: {service: a, port: 80}}\nservices:\n  a:\n    image: x\n"

func TestParseConfigPathProblems(t *testing.T) {
	tests := []struct {
		name string
		svc  string // extra lines under service a
		top  string // extra top-level lines
		want []string
	}{
		{"include", "", "include: [other.yml]", []string{"include is not supported"}},
		{"extends file", "    extends: {file: /etc/x.yml, service: b}\n", "", []string{"extends.file is not supported"}},
		{"env_file absolute", "    env_file: /etc/environment\n", "", []string{`env_file "/etc/environment" must be a relative path`}},
		{"env_file escaping", "    env_file: [../../x.env]\n", "", []string{`env_file "../../x.env" must stay inside`}},
		{"env_file variable", "    env_file: ${HOME}/.docker/config.json\n", "", []string{"must not use variables"}},
		{"env_file home", "    env_file: ~/.netrc\n", "", []string{"must be a relative path"}},
		{"env_file bad entry", "    env_file: [{required: false}]\n", "", []string{"env_file entries must be"}},
		{"env_file map", "    env_file: {path: x}\n", "", []string{"env_file must be a path or a list"}},
		{"build escaping", "    build: ../..\n", "", []string{`build context "../.." must stay inside`}},
		{"build remote", "    build: https://github.com/x/y.git\n", "", []string{"remote build contexts"}},
		{"build ssh remote", "    build: {context: 'git@github.com:x/y.git'}\n", "", []string{"remote build contexts"}},
		{"dockerfile escaping", "    build: {context: .., dockerfile: ../../Dockerfile}\n", "", []string{`dockerfile "../../Dockerfile" must stay inside`}},
		{"dockerfile absolute", "    build: {context: .., dockerfile: /etc/passwd}\n", "", []string{"must be a relative path"}},
		{"build list", "    build: [x]\n", "", []string{"build must be a path or a mapping"}},
		{"build bad mapping", "    build: {context: [x]}\n", "", []string{"build: "}},
		{"empty path", "    env_file: ''\n", "", []string{"is empty"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(pathsHead + tt.svc + tt.top))
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %v", err)
			}
			if len(verr.Problems) != len(tt.want) {
				t.Fatalf("problems = %q, want %q", verr.Problems, tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q does not mention %q", err, w)
				}
			}
		})
	}
}

func TestParseConfigPathsAccepted(t *testing.T) {
	cfg, err := ParseConfig([]byte(pathsHead + `    extends: {service: b}
    env_file: [../app.env, {path: ../opt.env, required: false}]
    build: {context: .., dockerfile: docker/Dockerfile}
  b:
    build: {context: ., dockerfile_inline: "FROM scratch"}
  c:
    extends: b
`))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]pathRef{}
	for _, r := range cfg.paths {
		got[r.what+" "+r.rel] = r
	}
	for _, key := range []string{"env_file app.env", "env_file opt.env", "build context .", "dockerfile docker/Dockerfile", "build context .preview"} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing %q in %+v", key, cfg.paths)
		}
	}
	if !got["env_file opt.env"].optional || got["env_file app.env"].optional {
		t.Errorf("optional flags wrong: %+v", cfg.paths)
	}
	if len(cfg.paths) != 5 {
		t.Errorf("paths = %+v", cfg.paths)
	}
}

func TestLoadConfigCheckPaths(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.env"), "TOKEN=s3cr3t\n")

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ConfigPath), pathsHead+`    env_file: [../link.env, ../missing.env, {path: ../optional.env, required: false}, ../adir]
    build: {context: ../ctx, dockerfile: Dockerfile}
  b:
    build: ../file-not-dir
  c:
    build: ../ctx-link
`)
	if err := os.Symlink(filepath.Join(outside, "secret.env"), filepath.Join(dir, "link.env")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(dir, "adir"))
	mkdir(t, filepath.Join(dir, "ctx")) // no Dockerfile inside
	writeFile(t, filepath.Join(dir, "file-not-dir"), "")
	if err := os.Symlink(outside, filepath.Join(dir, "ctx-link")); err != nil {
		t.Fatal(err)
	}

	_, err := LoadConfig(dir)
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v", err)
	}
	want := []string{
		`env_file "../link.env" must stay inside the repository`,
		`env_file "../missing.env" not found`,
		`env_file "../adir" is not a regular file`,
		`dockerfile "Dockerfile" not found`,
		`build context "../file-not-dir" is not a directory`,
		`build context "../ctx-link" must stay inside the repository`,
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q does not mention %q", err, w)
		}
	}
	if len(verr.Problems) != len(want) || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), outside) {
		t.Errorf("problems = %q", verr.Problems)
	}
}

func TestParseConfigRejectsFileReadingKeys(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"second document", pathsHead + "---\nservices:\n  a:\n    env_file: /etc/environment\n", "multiple YAML documents"},
		{"label_file", pathsHead + "    label_file: /etc/hostname\n", `service "a": "label_file" is not allowed`},
		{"label_file via merge key", "x-base: &base\n  label_file: /etc/hostname\n" + pathsHead + "    <<: *base\n", `"label_file" is not allowed`},
		{"env_file via merge key", "x-base: &base\n  env_file: /etc/environment\n" + pathsHead + "    <<: *base\n", "must be a relative path"},
		{"configs", pathsHead + "configs:\n  c: {file: /etc/passwd}\n", `top-level "configs" is not allowed`},
		{"secrets", pathsHead + "secrets:\n  s: {file: /etc/shadow}\n", `top-level "secrets" is not allowed`},
		{"service secrets", pathsHead + "    secrets: [s]\n", `"secrets" is not allowed`},
		{"privileged", pathsHead + "    privileged: true\n", `"privileged" is not allowed`},
		{"build ssh", pathsHead + "    build: {context: .., ssh: [default]}\n", "build.ssh is not allowed"},
		{"build additional_contexts", pathsHead + "    build: {context: .., additional_contexts: {x: /etc}}\n", "build.additional_contexts is not allowed"},
		{"external network", pathsHead + "networks:\n  n: {external: true}\n", `network "n": "external" is not allowed`},
		{"volume driver_opts", pathsHead + "volumes:\n  v: {driver_opts: {device: /etc}}\n", `volume "v": "driver_opts" is not allowed`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(tt.yaml))
			var verr *ValidationError
			if !errors.As(err, &verr) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestParseConfigDocumentMarkers(t *testing.T) {
	for name, y := range map[string]string{
		"leading marker": "---\n" + pathsHead,

		"explicit end":         pathsHead + "...\n",
		"version key":          "version: '3.9'\n" + pathsHead,
		"extension in service": pathsHead + "    x-note: hi\n",
	} {
		if _, err := ParseConfig([]byte(y)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, y := range map[string]string{
		"broken second document":  pathsHead + "---\n: [\n",
		"empty trailing document": pathsHead + "---\n",
		"null second document":    pathsHead + "--- !!null\n",
		"tagged null document":    pathsHead + "--- !!null ''\n",
	} {
		var verr *ValidationError
		if _, err := ParseConfig([]byte(y)); !errors.As(err, &verr) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// The typed decode ignores unknown keys; the key check must not let a
	// file it cannot decode pass (compose's !reset drops x-junk later).
	junk := pathsHead + "    label_file: /etc/hostname\nx-junk: !reset {a: !!binary \"%%%\"}\n"
	if _, err := ParseConfig([]byte(junk)); err == nil || !strings.Contains(err.Error(), "invalid YAML") {
		t.Errorf("undecodable extension: err = %v", err)
	}
}
