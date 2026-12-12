package spec

// The compose keys a preview may use. It is an allowlist: the repository is
// untrusted, and compose keeps adding keys, some of which read host files
// while the file is merely loaded (env_file, label_file, include, extends,
// configs/secrets "file:"). spec.ParseConfig applies these lists to the raw
// file before `docker compose config` runs, and backend/compose applies them
// again to the normalised model.

var (
	topLevelKeys = set("name", "services", "networks", "volumes")

	// No hostname: Docker makes it a DNS name on the network that all previews
	// and previewd share, so it could pose as another preview or as GitHub.
	serviceKeys = set("image", "build", "command", "entrypoint", "environment", "env_file",
		"depends_on", "healthcheck", "expose", "working_dir", "user", "labels", "tmpfs",
		"volumes", "networks", "restart", "stop_grace_period", "stop_signal", "init",
		"pull_policy", "platform", "tty", "stdin_open", "profiles")

	// No ssh, secrets, network, entitlements, extra_hosts, additional_contexts,
	// cache_from/cache_to (local cache paths) or tags (could overwrite shared
	// image names).
	buildKeys = set("context", "dockerfile", "dockerfile_inline", "args", "target", "labels",
		"no_cache", "pull")

	networkKeys = set("name", "ipam", "internal", "labels", "driver")
	volumeKeys  = set("name", "labels")

	// Raw-file extras that normalisation resolves away.
	rawTopLevelKeys = set("version") // obsolete, ignored by compose
	rawServiceKeys  = set("extends") // same-file only; extends.file is rejected
)

func set(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func isExtension(key string) bool { return len(key) > 2 && key[:2] == "x-" }

// TopLevelKeyAllowed reports whether a normalised compose model may have
// key at the top level.
func TopLevelKeyAllowed(key string) bool { return topLevelKeys[key] || isExtension(key) }

// ServiceKeyAllowed reports whether a service may set key.
func ServiceKeyAllowed(key string) bool { return serviceKeys[key] || isExtension(key) }

// BuildKeyAllowed reports whether a service's build section may set key.
func BuildKeyAllowed(key string) bool { return buildKeys[key] }

// NetworkKeyAllowed reports whether a top-level network may set key.
func NetworkKeyAllowed(key string) bool { return networkKeys[key] }

// VolumeKeyAllowed reports whether a top-level volume may set key.
func VolumeKeyAllowed(key string) bool { return volumeKeys[key] }
