package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/z-ph/previewd/internal/backend/compose"
	"github.com/z-ph/previewd/internal/spec"
)

// config is previewd's configuration, read from the environment.
type config struct {
	domain         string
	repos          []spec.Repo
	token          string
	githubAPI      string // empty for github.com
	webhookSecret  string
	label          string
	allowForks     bool
	dataDir        string
	caddyAdmin     string
	network        string
	listen         string
	internalListen string
	maxPreviews    int
	maxDeploys     int
	limits         compose.Limits
	dockerEnv      []string
}

func (c config) database() string   { return filepath.Join(c.dataDir, "previewd.db") }
func (c config) workDir() string    { return filepath.Join(c.dataDir, "work") }
func (c config) composeDir() string { return filepath.Join(c.dataDir, "compose") }

// parseConfig reads environ ("KEY=value" pairs) and reports all problems at
// once. Unknown PREVIEWD_ variables are errors: they are usually typos.
func parseConfig(environ []string) (config, error) {
	const prefix = "PREVIEWD_"
	values := map[string]string{}
	for _, kv := range environ {
		if key, value, _ := strings.Cut(kv, "="); strings.HasPrefix(key, prefix) {
			values[key] = strings.TrimSpace(value)
		}
	}
	var problems []error
	get := func(key, fallback string) string {
		key = prefix + key
		value := values[key]
		delete(values, key)
		if value == "" {
			return fallback
		}
		return value
	}
	required := func(key string) string {
		value := get(key, "")
		if value == "" {
			problems = append(problems, fmt.Errorf("%s%s is required", prefix, key))
		}
		return value
	}
	positive := func(key, fallback string) int {
		n, err := strconv.Atoi(get(key, fallback))
		if err != nil || n <= 0 {
			problems = append(problems, fmt.Errorf("%s%s must be a positive number", prefix, key))
		}
		return n
	}

	c := config{
		domain:         spec.NormalizeHost(required("DOMAIN")),
		token:          required("GITHUB_TOKEN"),
		githubAPI:      get("GITHUB_API", ""),
		webhookSecret:  get("WEBHOOK_SECRET", ""),
		label:          get("LABEL", "preview"),
		dataDir:        get("DATA_DIR", "/var/lib/previewd"),
		caddyAdmin:     get("CADDY_ADMIN", "unix:///run/caddy/admin.sock"),
		network:        get("NETWORK", "previewd"),
		listen:         get("LISTEN", ":8080"),
		internalListen: get("INTERNAL_LISTEN", "127.0.0.1:8081"),
		maxPreviews:    positive("MAX_PREVIEWS", "20"),
		maxDeploys:     positive("MAX_DEPLOYS", "2"),
		limits:         compose.Limits{Memory: get("SERVICE_MEMORY", compose.DefaultLimits.Memory)},
		dockerEnv:      compose.FilterEnv(environ),
	}
	for _, s := range strings.Split(required("REPOS"), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		repo, err := spec.ParseRepo(s)
		if err != nil {
			problems = append(problems, fmt.Errorf("%sREPOS: %w", prefix, err))
			continue
		}
		c.repos = append(c.repos, repo)
	}
	var err error
	if c.allowForks, err = strconv.ParseBool(get("ALLOW_FORKS", "false")); err != nil {
		problems = append(problems, fmt.Errorf("%sALLOW_FORKS must be true or false", prefix))
	}
	if c.limits.CPUs, err = strconv.ParseFloat(get("SERVICE_CPUS", "1"), 64); err != nil || c.limits.CPUs <= 0 {
		problems = append(problems, fmt.Errorf("%sSERVICE_CPUS must be a positive number", prefix))
	}
	if !filepath.IsAbs(c.dataDir) {
		problems = append(problems, fmt.Errorf("%sDATA_DIR must be an absolute path", prefix))
	}
	for key := range values {
		problems = append(problems, fmt.Errorf("unknown variable %s", key))
	}
	return c, errors.Join(problems...)
}

// pullRequest parses owner/name#n, or a bare number when one repository is
// served.
func (c config) pullRequest(s string) (spec.PRRef, error) {
	if _, err := strconv.Atoi(s); err == nil {
		if len(c.repos) != 1 {
			return spec.PRRef{}, errors.New("several repositories are served: use owner/name#number")
		}
		s = c.repos[0].String() + "#" + s
	}
	ref, err := spec.ParsePRRef(s)
	if err != nil {
		return spec.PRRef{}, err
	}
	for _, repo := range c.repos {
		if repo == ref.Repo {
			return ref, nil
		}
	}
	return spec.PRRef{}, fmt.Errorf("%v is not in PREVIEWD_REPOS", ref.Repo)
}
