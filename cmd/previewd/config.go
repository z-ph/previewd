package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/z-ph/previewd/internal/backend/compose"
	"github.com/z-ph/previewd/internal/spec"
)

// minToken keeps out tokens that can be guessed: whoever has the token runs
// code on this machine.
const minToken = 32

// config is previewd's configuration, read from the environment.
type config struct {
	domain      string
	token       string
	dataDir     string
	network     string
	listen      string
	expire      time.Duration
	maxPreviews int
	maxDeploys  int
	limits      compose.Limits
	dockerEnv   []string
}

func (c config) database() string   { return filepath.Join(c.dataDir, "previewd.db") }
func (c config) workDir() string    { return filepath.Join(c.dataDir, "work") }
func (c config) sourcesDir() string { return filepath.Join(c.dataDir, "sources") }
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
		domain:      spec.NormalizeHost(required("DOMAIN")),
		token:       required("TOKEN"),
		dataDir:     get("DATA_DIR", "/var/lib/previewd"),
		network:     get("NETWORK", "previewd"),
		listen:      get("LISTEN", ":8080"),
		expire:      time.Duration(positive("EXPIRE_DAYS", "7")) * 24 * time.Hour,
		maxPreviews: positive("MAX_PREVIEWS", "20"),
		maxDeploys:  positive("MAX_DEPLOYS", "2"),
		limits:      compose.Limits{Memory: get("SERVICE_MEMORY", compose.DefaultLimits.Memory)},
		dockerEnv:   compose.FilterEnv(environ),
	}
	if c.token != "" && len(c.token) < minToken {
		problems = append(problems, fmt.Errorf("%sTOKEN must have at least %d characters", prefix, minToken))
	}
	var err error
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
