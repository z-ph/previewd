package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ConfigPath is where a repository keeps its preview compose file, relative
// to the repository root.
const ConfigPath = ".preview/compose.yml"

// maxConfigSize bounds how much of a compose file LoadConfig reads.
const maxConfigSize = 1 << 20

// Config is what previewd needs from a .preview/compose.yml. The file itself
// is handed to `docker compose` unchanged; previewd only reads the service
// names and its own `x-preview` extension:
//
//	x-preview:
//	  expose:            # required: the service and container port to route to
//	    service: web
//	    port: 3000
//	  init:              # optional: run once after the first successful start
//	    service: api
//	    command: npm run seed    # a string runs via sh -c; a list runs as is
type Config struct {
	Services []string // service names, sorted
	Expose   Endpoint
	Init     *InitHook // nil when the file has no init hook

	// paths are the local files and directories the compose file refers
	// to; LoadConfig checks that they stay inside the repository.
	paths []pathRef
}

// InitHook is a command run inside a service once, after the preview's first
// successful start (typically to seed a database).
type InitHook struct {
	Service string
	Command []string
}

// ValidationError lists everything wrong with a compose file, so that one
// pull request comment can show all problems at once.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return ConfigPath + ": " + strings.Join(e.Problems, "; ")
}

// LoadConfig reads and validates ConfigPath under the repository root dir.
// The repository is untrusted: symbolic links may not lead outside dir, and
// the file must be a regular file.
func LoadConfig(dir string) (*Config, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(ConfigPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &ValidationError{Problems: []string{"file not found in the pull request branch"}}
		}
		// Escaping links and other path errors: do not echo the target.
		return nil, &ValidationError{Problems: []string{"cannot be opened inside the repository (symbolic links must stay inside it)"}}
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, &ValidationError{Problems: []string{"must be a regular file"}}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigSize {
		return nil, &ValidationError{Problems: []string{fmt.Sprintf("file is larger than %d bytes", maxConfigSize)}}
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		return nil, err
	}
	if problems := checkPaths(root, cfg.paths); len(problems) > 0 {
		return nil, &ValidationError{Problems: problems}
	}
	return cfg, nil
}

type rawFile struct {
	Services map[string]*rawService `yaml:"services"`
	Include  yaml.Node              `yaml:"include"`
	XPreview yaml.Node              `yaml:"x-preview"`
}

type rawService struct {
	ContainerName string      `yaml:"container_name"`
	Ports         []yaml.Node `yaml:"ports"`
	NetworkMode   string      `yaml:"network_mode"`
	Build         yaml.Node   `yaml:"build"`
	EnvFile       yaml.Node   `yaml:"env_file"`
	Extends       yaml.Node   `yaml:"extends"`
}

type rawXPreview struct {
	Expose *struct {
		Service string `yaml:"service"`
		Port    int    `yaml:"port"`
	} `yaml:"expose"`
	Init *struct {
		Service string    `yaml:"service"`
		Command yaml.Node `yaml:"command"`
	} `yaml:"init"`
}

// ParseConfig parses and validates the contents of a .preview/compose.yml.
// Validation problems are returned as a *ValidationError.
func ParseConfig(data []byte) (*Config, error) {
	doc, err := singleDocument(data)
	if err != nil {
		return nil, &ValidationError{Problems: []string{err.Error()}}
	}
	var raw rawFile
	if err := doc.Decode(&raw); err != nil {
		return nil, &ValidationError{Problems: []string{"invalid YAML: " + yamlMessage(err)}}
	}

	var problems []string
	addf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	cfg := &Config{}
	if len(raw.Services) == 0 {
		addf("no services defined")
	}
	// `docker compose config` reads every file these keys point at, so they
	// are checked before it runs: other files could be anywhere on the host.
	if !raw.Include.IsZero() {
		addf("include is not supported")
	}
	problems = append(problems, checkKeys(doc)...)
	for name, svc := range raw.Services {
		cfg.Services = append(cfg.Services, name)
		if svc == nil {
			continue
		}
		// Every pull request runs the same file side by side on one host, so
		// anything that claims a host-wide name or port would collide.
		if svc.ContainerName != "" {
			addf("service %q: container_name is not allowed (every pull request needs its own containers)", name)
		}
		if len(svc.Ports) > 0 {
			addf("service %q: ports are not allowed (host ports collide between pull requests; previewd routes to x-preview.expose)", name)
		}
		if svc.NetworkMode == "host" {
			addf("service %q: network_mode: host is not allowed", name)
		}
		refs, errs := servicePaths(svc)
		for _, e := range errs {
			addf("service %q: %s", name, e)
		}
		cfg.paths = append(cfg.paths, refs...)
	}
	sort.Strings(cfg.Services)
	has := func(service string) bool {
		_, ok := raw.Services[service]
		return ok
	}

	var x rawXPreview
	if raw.XPreview.IsZero() {
		addf("missing x-preview.expose (which service and port to route to)")
	} else if err := decodeStrict(&raw.XPreview, &x); err != nil {
		addf("x-preview: %s", yamlMessage(err))
	} else {
		if e := x.Expose; e == nil {
			addf("missing x-preview.expose (which service and port to route to)")
		} else {
			cfg.Expose = Endpoint{Service: e.Service, Port: e.Port}
			if e.Service == "" {
				addf("x-preview.expose.service is required")
			} else if len(raw.Services) > 0 && !has(e.Service) {
				addf("x-preview.expose.service %q is not a service in this file", e.Service)
			}
			if e.Port < 1 || e.Port > 65535 {
				addf("x-preview.expose.port must be between 1 and 65535")
			}
		}
		if in := x.Init; in != nil {
			hook := &InitHook{Service: in.Service}
			if in.Service == "" {
				addf("x-preview.init.service is required")
			} else if len(raw.Services) > 0 && !has(in.Service) {
				addf("x-preview.init.service %q is not a service in this file", in.Service)
			}
			cmd, err := parseCommand(&in.Command)
			if err != nil {
				addf("x-preview.init.command: %v", err)
			}
			hook.Command = cmd
			cfg.Init = hook
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, &ValidationError{Problems: problems}
	}
	return cfg, nil
}

// decodeStrict decodes node into out, rejecting unknown fields so that typos
// in x-preview are reported instead of silently ignored.
func decodeStrict(node *yaml.Node, out any) error {
	buf, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(buf))
	dec.KnownFields(true)
	return dec.Decode(out)
}

// parseCommand accepts a string (run via sh -c) or a list of strings.
func parseCommand(n *yaml.Node) ([]string, error) {
	switch n.Kind {
	case 0:
		return nil, errors.New("is required")
	case yaml.ScalarNode:
		if n.Tag != "!!str" || strings.TrimSpace(n.Value) == "" {
			return nil, errors.New("must be a non-empty string or list of strings")
		}
		return []string{"sh", "-c", n.Value}, nil
	case yaml.SequenceNode:
		var args []string
		if err := n.Decode(&args); err != nil || len(args) == 0 {
			return nil, errors.New("must be a non-empty string or list of strings")
		}
		return args, nil
	default:
		return nil, errors.New("must be a non-empty string or list of strings")
	}
}

// yamlMessage strips the library prefix from YAML errors.
func yamlMessage(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "yaml: unmarshal errors:\n")
	msg = strings.TrimPrefix(msg, "yaml: ")
	return strings.Join(strings.Fields(msg), " ")
}

// singleDocument parses data as exactly one YAML document. compose merges
// every document of a multi-document file, so a second document would
// bypass every check made on the first.
func singleDocument(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return &yaml.Node{}, nil // empty file
		}
		return nil, fmt.Errorf("invalid YAML: %s", yamlMessage(err))
	}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
		return &doc, nil
	case err != nil:
		return nil, fmt.Errorf("invalid YAML: %s", yamlMessage(err))
	default:
		// Any further document, whatever its content or tag, is rejected.
		return nil, errors.New("multiple YAML documents (---) are not supported")
	}
}

// checkKeys applies the key allowlists (keys.go) to the raw file. Decoding
// into maps resolves anchors and merge keys (<<: *base), so keys cannot hide
// behind them. Keys with a dedicated message elsewhere are skipped here.
func checkKeys(doc *yaml.Node) []string {
	var top map[string]any
	if err := doc.Decode(&top); err != nil {
		// The typed decode skips unknown keys, so it can succeed where this
		// fails; never let an undecodable file through unchecked.
		return []string{"invalid YAML: " + yamlMessage(err)}
	}
	var problems []string
	addf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	special := set("include", "ports", "container_name", "network_mode")

	for _, k := range sortedKeys(top) {
		if !TopLevelKeyAllowed(k) && !rawTopLevelKeys[k] && !special[k] {
			addf("top-level %q is not allowed", k)
		}
	}
	for _, section := range []struct {
		name    string
		allowed func(string) bool
	}{{"networks", NetworkKeyAllowed}, {"volumes", VolumeKeyAllowed}} {
		entries, _ := top[section.name].(map[string]any)
		for _, name := range sortedKeys(entries) {
			entry, _ := entries[name].(map[string]any)
			for _, k := range sortedKeys(entry) {
				if !section.allowed(k) {
					addf("%s %q: %q is not allowed", section.name[:len(section.name)-1], name, k)
				}
			}
		}
	}
	services, _ := top["services"].(map[string]any)
	for _, name := range sortedKeys(services) {
		svc, _ := services[name].(map[string]any)
		for _, k := range sortedKeys(svc) {
			if !ServiceKeyAllowed(k) && !rawServiceKeys[k] && !special[k] {
				addf("service %q: %q is not allowed", name, k)
			}
		}
		build, _ := svc["build"].(map[string]any)
		for _, k := range sortedKeys(build) {
			if !BuildKeyAllowed(k) {
				addf("service %q: build.%s is not allowed", name, k)
			}
		}
	}
	return problems
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
