package compose

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/z-ph/previewd/internal/spec"
)

// The policy below is applied to the output of `docker compose config
// --format json`, i.e. after interpolation, env_file and extends have been
// resolved, so it sees exactly what compose will run. It is an allowlist:
// the repository is untrusted, and anything not listed could reach the host
// (bind mounts, privileged, devices, host namespaces, extra networks...).

var (
	topKeys = set("name", "services", "networks", "volumes")

	serviceKeys = set("image", "build", "command", "entrypoint", "environment", "env_file",
		"depends_on", "healthcheck", "expose", "working_dir", "user", "labels", "tmpfs",
		"volumes", "networks", "restart", "stop_grace_period", "stop_signal", "init",
		"pull_policy", "platform", "hostname", "tty", "stdin_open", "profiles")

	// No ssh, secrets, network, entitlements, extra_hosts, additional_contexts,
	// cache_from/cache_to (local cache paths) or tags (could overwrite shared
	// image names).
	buildKeys = set("context", "dockerfile", "dockerfile_inline", "args", "target", "labels",
		"no_cache", "pull")

	mountKeys       = set("type", "source", "target", "read_only", "volume", "tmpfs")
	networkKeys     = set("name", "ipam", "internal", "labels", "driver")
	volumeKeys      = set("name", "labels")
	serviceNetKeys  = set("aliases")
	limitKeys       = []string{"mem_limit", "cpus", "pids_limit"}
	ingressNetwork  = "previewd_ingress" // key of the shared proxy network in the final model
	reservedLabelNS = "com.docker."
)

func set(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

type model = map[string]any

// checkModel validates a normalised compose model for project, whose
// repository checkout is dir. It returns all problems found.
func checkModel(m model, project, dir string) []string {
	var problems []string
	addf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, k := range sortedKeys(m) {
		if !topKeys[k] && !strings.HasPrefix(k, "x-") {
			addf("top-level %q is not allowed", k)
		}
	}
	if name, _ := m["name"].(string); name != project {
		addf("project name %q is not allowed", name)
	}

	networks, _ := m["networks"].(model)
	for _, k := range sortedKeys(networks) {
		n, _ := networks[k].(model)
		if k == ingressNetwork {
			addf("network %q: the name is reserved for previewd", k)
			continue
		}
		for _, key := range unknownKeys(n, networkKeys) {
			addf("network %q: %q is not allowed", k, key)
		}
		if name, _ := n["name"].(string); name != project+"_"+k {
			addf("network %q: custom name %q is not allowed", k, name)
		}
		if d, ok := n["driver"]; ok && d != "bridge" {
			addf("network %q: driver %v is not allowed", k, d)
		}
		if ipam, ok := n["ipam"].(model); ok && len(ipam) > 0 {
			addf("network %q: ipam is not allowed", k)
		}
	}

	volumes, _ := m["volumes"].(model)
	for _, k := range sortedKeys(volumes) {
		v, _ := volumes[k].(model)
		for _, key := range unknownKeys(v, volumeKeys) {
			addf("volume %q: %q is not allowed", k, key)
		}
		if name, _ := v["name"].(string); name != project+"_"+k {
			addf("volume %q: custom name %q is not allowed", k, name)
		}
	}

	services, _ := m["services"].(model)
	if len(services) == 0 {
		addf("no services defined")
	}
	for _, name := range sortedKeys(services) {
		svc, ok := services[name].(model)
		if !ok {
			addf("service %q: not a mapping", name)
			continue
		}
		for _, p := range checkService(svc, networks, volumes, dir) {
			addf("service %q: %s", name, p)
		}
	}
	return problems
}

func checkService(svc, networks, volumes model, dir string) []string {
	var problems []string
	addf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, k := range sortedKeys(svc) {
		if !serviceKeys[k] && !strings.HasPrefix(k, "x-") {
			addf("%q is not allowed", k)
		}
	}

	if b, ok := svc["build"]; ok {
		build, _ := b.(model)
		for _, k := range unknownKeys(build, buildKeys) {
			addf("build.%s is not allowed", k)
		}
		ctx, _ := build["context"].(string)
		if !inside(dir, ctx) {
			addf("build context must be inside the repository")
		}
		if df, ok := build["dockerfile"].(string); ok {
			if !filepath.IsAbs(df) {
				df = filepath.Join(ctx, df)
			}
			if !inside(dir, df) {
				addf("build.dockerfile must be inside the repository")
			}
		}
		// compose tags the built image with `image`; a shared name such as
		// postgres:17 would replace the image every other preview uses.
		if _, ok := svc["image"]; ok {
			addf("image cannot be combined with build (built images are named by previewd)")
		}
	}

	switch files := svc["env_file"].(type) {
	case nil:
	case []any:
		for _, f := range files {
			p, _ := f.(string)
			if e, ok := f.(model); ok {
				p, _ = e["path"].(string)
			}
			if !inside(dir, p) {
				addf("env_file must be inside the repository")
			}
		}
	default:
		addf("env_file has an unexpected form")
	}

	if labels, ok := svc["labels"].(model); ok {
		for _, k := range sortedKeys(labels) {
			if strings.HasPrefix(k, reservedLabelNS) {
				addf("label %q is reserved", k)
			}
		}
	}

	if nets, ok := svc["networks"].(model); ok {
		for _, k := range sortedKeys(nets) {
			if _, declared := networks[k]; !declared || k == ingressNetwork {
				addf("network %q is not declared", k)
				continue
			}
			if cfg, ok := nets[k].(model); ok {
				for _, key := range unknownKeys(cfg, serviceNetKeys) {
					addf("networks.%s.%s is not allowed", k, key)
				}
			}
		}
	}

	mounts, _ := svc["volumes"].([]any)
	for _, raw := range mounts {
		mnt, _ := raw.(model)
		for _, k := range unknownKeys(mnt, mountKeys) {
			addf("volume mount option %q is not allowed", k)
		}
		target, _ := mnt["target"].(string)
		switch typ, _ := mnt["type"].(string); typ {
		case "volume":
			if src, _ := mnt["source"].(string); src != "" {
				if _, declared := volumes[src]; !declared {
					addf("volume %q (mounted at %s) is not declared under top-level volumes", src, target)
				}
			}
		case "tmpfs":
		default:
			addf("%s mount at %s is not allowed (only named volumes and tmpfs; no host paths)", typ, target)
		}
	}
	return problems
}

// inside reports whether p is dir or below it (both absolute, cleaned).
func inside(dir, p string) bool {
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func unknownKeys(m model, allowed map[string]bool) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		if !allowed[k] {
			out = append(out, k)
		}
	}
	return out
}

func sortedKeys(m model) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// prepare validates the normalised model and turns it into the file previewd
// runs: resource limits on every service, and the exposed service (only that
// one) attached to the shared proxy network under a per-project alias.
func prepare(normalized []byte, project, dir, network string, expose spec.Endpoint, limits Limits) ([]byte, string, error) {
	var m model
	if err := json.Unmarshal(normalized, &m); err != nil {
		return nil, "", fmt.Errorf("parse normalised compose model: %w", err)
	}
	if problems := checkModel(m, project, dir); len(problems) > 0 {
		return nil, "", &spec.ValidationError{Problems: problems}
	}
	services := m["services"].(model)
	svc, ok := services[expose.Service].(model)
	if !ok {
		return nil, "", &spec.ValidationError{Problems: []string{fmt.Sprintf("x-preview.expose.service %q is not a service", expose.Service)}}
	}

	for _, name := range sortedKeys(services) {
		s := services[name].(model)
		for _, k := range limitKeys {
			delete(s, k)
		}
		s["mem_limit"] = limits.Memory
		s["cpus"] = limits.CPUs
		s["pids_limit"] = limits.PIDs
	}

	alias := project + "-" + strings.ToLower(expose.Service)
	nets, _ := svc["networks"].(model)
	if nets == nil {
		nets = model{"default": nil}
	}
	nets[ingressNetwork] = model{"aliases": []any{alias}}
	svc["networks"] = nets

	top, _ := m["networks"].(model)
	if top == nil {
		top = model{}
	}
	top[ingressNetwork] = model{"name": network, "external": true}
	m["networks"] = top

	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, "", err
	}
	return out, fmt.Sprintf("%s:%d", alias, expose.Port), nil
}
