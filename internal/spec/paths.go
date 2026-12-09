package spec

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// pathRef is a local path a compose file refers to, relative to the
// repository root (slash-separated, cleaned, never escaping the root).
type pathRef struct {
	rel      string
	dir      bool // a directory (build context) rather than a file
	optional bool // env_file with required: false
	what     string
	raw      string // as written, for messages
	under    string // rel of the build context a Dockerfile lives in
}

// composeDir is where relative paths in the compose file are resolved from
// (compose's project directory).
var composeDir = path.Dir(ConfigPath)

// servicePaths collects the local paths of one service (env_file, build
// context and Dockerfile) and reports the ones that are not plain relative
// paths inside the repository.
func servicePaths(svc *rawService) (refs []pathRef, problems []string) {
	add := func(what, raw, base string, dir, optional bool) (string, bool) {
		under := ""
		if what == "dockerfile" {
			under = base
		}
		rel, err := repoPath(base, raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s %q %v", what, raw, err))
			return "", false
		}
		refs = append(refs, pathRef{rel: rel, dir: dir, optional: optional, what: what, raw: raw, under: under})
		return rel, true
	}

	if n := &svc.Extends; n.Kind == yaml.MappingNode {
		var ext struct {
			File string `yaml:"file"`
		}
		if err := n.Decode(&ext); err != nil || ext.File != "" {
			problems = append(problems, "extends.file is not supported (extend services of the same file)")
		}
	}

	switch n := &svc.EnvFile; n.Kind {
	case 0:
	case yaml.ScalarNode:
		add("env_file", n.Value, composeDir, false, false)
	case yaml.SequenceNode:
		for _, item := range n.Content {
			var entry struct {
				Path     string `yaml:"path"`
				Required *bool  `yaml:"required"`
			}
			if item.Kind == yaml.ScalarNode {
				entry.Path = item.Value
			} else if err := item.Decode(&entry); err != nil || entry.Path == "" {
				problems = append(problems, "env_file entries must be paths or {path, required}")
				continue
			}
			add("env_file", entry.Path, composeDir, false, entry.Required != nil && !*entry.Required)
		}
	default:
		problems = append(problems, "env_file must be a path or a list of paths")
	}

	var build struct {
		Context          string `yaml:"context"`
		Dockerfile       string `yaml:"dockerfile"`
		DockerfileInline string `yaml:"dockerfile_inline"`
	}
	switch n := &svc.Build; n.Kind {
	case 0:
		return refs, problems
	case yaml.ScalarNode:
		build.Context = n.Value
	case yaml.MappingNode:
		if err := n.Decode(&build); err != nil {
			problems = append(problems, "build: "+yamlMessage(err))
			return refs, problems
		}
	default:
		problems = append(problems, "build must be a path or a mapping")
		return refs, problems
	}
	if build.Context == "" {
		build.Context = "."
	}
	if strings.Contains(build.Context, "://") || strings.HasPrefix(build.Context, "git@") {
		problems = append(problems, fmt.Sprintf("build context %q: remote build contexts are not supported", build.Context))
		return refs, problems
	}
	ctx, ok := add("build context", build.Context, composeDir, true, false)
	if ok && build.DockerfileInline == "" {
		if build.Dockerfile == "" {
			build.Dockerfile = "Dockerfile"
		}
		add("dockerfile", build.Dockerfile, ctx, false, false)
	}
	return refs, problems
}

// repoPath resolves p (relative to the repository directory base) to a
// cleaned repository-relative path, rejecting anything that is not a plain
// relative path inside the repository. Interpolation is rejected because
// variables would be resolved from previewd's environment, not the
// repository's.
func repoPath(base, p string) (string, error) {
	switch {
	case p == "":
		return "", errors.New("is empty")
	case strings.ContainsAny(p, "$\x00"):
		return "", errors.New("must not use variables")
	case path.IsAbs(p) || filepath.IsAbs(p) || strings.HasPrefix(p, "~"):
		return "", errors.New("must be a relative path inside the repository")
	}
	rel := path.Clean(path.Join(base, p))
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", errors.New("must stay inside the repository")
	}
	return rel, nil
}

// checkPaths checks that every referenced path exists inside root with the
// right kind, following symbolic links only as far as they stay inside root.
func checkPaths(root *os.Root, refs []pathRef) []string {
	var problems []string
	failed := map[string]bool{}
	for _, r := range refs {
		if r.under != "" && failed[r.under] {
			continue // the build context is already reported
		}
		fi, err := root.Stat(filepath.FromSlash(r.rel))
		if err != nil || r.dir != fi.IsDir() {
			failed[r.rel] = true
		}
		switch {
		case errors.Is(err, os.ErrNotExist):
			if !r.optional {
				problems = append(problems, fmt.Sprintf("%s %q not found", r.what, r.raw))
			}
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s %q must stay inside the repository (symbolic links included)", r.what, r.raw))
		case r.dir && !fi.IsDir():
			problems = append(problems, fmt.Sprintf("%s %q is not a directory", r.what, r.raw))
		case !r.dir && !fi.Mode().IsRegular():
			problems = append(problems, fmt.Sprintf("%s %q is not a regular file", r.what, r.raw))
		}
	}
	return problems
}
