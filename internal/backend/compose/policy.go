package compose

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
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

// Key allowlists live in spec (keys.go), shared with the raw-file check.
var (
	mountKeys       = set("type", "source", "target", "read_only", "volume", "tmpfs")
	serviceNetKeys  = set("aliases")
	limitKeys       = []string{"mem_limit", "cpus", "pids_limit"}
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
// repository checkout is src. It returns all problems found.
func checkModel(m model, project string, src *checkout) []string {
	var problems []string
	addf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, k := range sortedKeys(m) {
		if !spec.TopLevelKeyAllowed(k) {
			addf("top-level %q is not allowed", k)
		}
	}
	if name, _ := m["name"].(string); name != project {
		addf("project name %q is not allowed", name)
	}

	networks, _ := m["networks"].(model)
	for _, k := range sortedKeys(networks) {
		n, _ := networks[k].(model)
		for _, key := range unknownKeys(n, spec.NetworkKeyAllowed) {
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
		for _, key := range unknownKeys(v, spec.VolumeKeyAllowed) {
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
		for _, p := range checkService(svc, networks, volumes, src) {
			addf("service %q: %s", name, p)
		}
	}
	return problems
}

func checkService(svc, networks, volumes model, src *checkout) []string {
	var problems []string
	addf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, k := range sortedKeys(svc) {
		if !spec.ServiceKeyAllowed(k) {
			addf("%q is not allowed", k)
		}
	}

	if b, ok := svc["build"]; ok {
		build, _ := b.(model)
		for _, k := range unknownKeys(build, spec.BuildKeyAllowed) {
			addf("build.%s is not allowed", k)
		}
		ctx, _ := build["context"].(string)
		if !src.has(ctx, true) {
			addf("build context must be a directory inside the repository")
		}
		if df, ok := build["dockerfile"].(string); ok {
			if !filepath.IsAbs(df) {
				df = filepath.Join(ctx, df)
			}
			if !src.has(df, false) {
				addf("build.dockerfile must be a file inside the repository")
			}
		}
		// compose tags the built image with `image`; a shared name such as
		// postgres:17 would replace the image every other preview uses.
		if _, ok := svc["image"]; ok {
			addf("image cannot be combined with build (built images are named by previewd)")
		}
	}

	// compose v5 inlines env_file into environment, so this only matters
	// for compose versions that keep the key.
	switch files := svc["env_file"].(type) {
	case nil:
	case []any:
		for _, f := range files {
			p, _ := f.(string)
			if e, ok := f.(model); ok {
				p, _ = e["path"].(string)
			}
			if !src.has(p, false) {
				addf("env_file must be a file inside the repository")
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
			if _, declared := networks[k]; !declared {
				addf("network %q is not declared", k)
				continue
			}
			if cfg, ok := nets[k].(model); ok {
				for _, key := range unknownKeys(cfg, in(serviceNetKeys)) {
					addf("networks.%s.%s is not allowed", k, key)
				}
			}
		}
	}

	mounts, _ := svc["volumes"].([]any)
	for _, raw := range mounts {
		mnt, _ := raw.(model)
		for _, k := range unknownKeys(mnt, in(mountKeys)) {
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

// checkout answers whether paths of the normalised model lie inside the
// repository checkout. Paths are resolved through an os.Root, so symbolic
// links in the checkout are followed only as far as they stay inside it.
type checkout struct {
	dir  string // absolute
	root *os.Root
}

// has reports whether the absolute path p is inside the checkout and exists
// there as a directory (dir) or regular file.
func (c *checkout) has(p string, dir bool) bool {
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	rel, err := filepath.Rel(c.dir, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	fi, err := c.root.Stat(rel)
	if err != nil {
		return false
	}
	if dir {
		return fi.IsDir()
	}
	return fi.Mode().IsRegular()
}

func unknownKeys(m model, allowed func(string) bool) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		if !allowed(k) {
			out = append(out, k)
		}
	}
	return out
}

func in(m map[string]bool) func(string) bool { return func(k string) bool { return m[k] } }

func sortedKeys(m model) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// prepare validates the normalised model of the checkout in dir and turns it
// into the file previewd runs: the same model with resource limits and without
// raw network access on every service. The exposed service joins the shared network only after
// `up`, through `docker network connect` with a previewd-chosen alias (see
// Backend.Up), so nothing in the file can claim a name on that network.
func prepare(normalized []byte, project, dir string, expose spec.Endpoint, limits Limits) ([]byte, error) {
	var m model
	if err := json.Unmarshal(normalized, &m); err != nil {
		return nil, fmt.Errorf("parse normalised compose model: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if problems := checkModel(m, project, &checkout{dir: dir, root: root}); len(problems) > 0 {
		return nil, &spec.ValidationError{Problems: problems}
	}
	services := m["services"].(model)
	if _, ok := services[expose.Service].(model); !ok {
		return nil, &spec.ValidationError{Problems: []string{fmt.Sprintf("x-preview.expose.service %q is not a service", expose.Service)}}
	}
	for _, name := range sortedKeys(services) {
		s := services[name].(model)
		for _, k := range limitKeys {
			delete(s, k)
		}
		s["mem_limit"] = limits.Memory
		s["cpus"] = limits.CPUs
		s["pids_limit"] = limits.PIDs
		// With raw packets a container can take over the addresses of others
		// on the shared network (ARP spoofing), previewd's gateway included.
		s["cap_drop"] = []string{"NET_RAW"}
	}
	return json.MarshalIndent(m, "", "  ")
}

// Alias is the DNS name of a preview's exposed service on the shared
// network: "pv-" and 16 hex digits of a hash of project and service. It is
// short (DNS labels are limited to 63 characters, project names are not)
// and cannot be produced by a compose service or container name, all of
// which start with the project name.
func Alias(project, service string) string {
	sum := sha256.Sum256([]byte(project + "\x00" + service))
	return "pv-" + hex.EncodeToString(sum[:8])
}
