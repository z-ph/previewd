// Package compose implements backend.Backend by shelling out to the
// `docker compose` CLI, one compose project per pull request.
//
// Each deployment first runs `docker compose config` on the repository's
// file, validates the normalised model against an allowlist (see policy.go),
// adds resource limits and the shared network, and runs `up` on that
// generated file, so compose executes exactly what was checked. The docker
// CLI runs with an explicit, minimal environment and an empty --env-file, so
// the compose file cannot interpolate previewd's secrets.
package compose

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
)

// Limits are applied to every service of every preview.
type Limits struct {
	Memory string  // compose mem_limit, e.g. "1g"
	CPUs   float64 // compose cpus
	PIDs   int     // compose pids_limit
}

// DefaultLimits are used for zero fields of Options.Limits.
var DefaultLimits = Limits{Memory: "1g", CPUs: 1, PIDs: 1024}

// Options configures a Backend.
type Options struct {
	// StateDir is a previewd-owned directory for generated files, one
	// subdirectory per project. Required.
	StateDir string
	// Docker is the docker CLI binary. Default "docker".
	Docker string
	// Env is the complete environment of docker processes. Build it with
	// FilterEnv(os.Environ()). Nothing else is inherited.
	Env []string
	// Network is the shared network previewd reaches previews on. Only the
	// exposed service of each preview joins it. Default "previewd".
	Network string
	// WaitTimeout bounds how long `up --wait` waits for healthy services.
	// Default 10 minutes.
	WaitTimeout time.Duration
	// Limits per service; zero fields take DefaultLimits.
	Limits Limits
	// Runner runs docker. Default ExecRunner.
	Runner Runner
}

// Backend runs previews with docker compose.
type Backend struct {
	o Options
}

var _ backend.Backend = (*Backend)(nil)

// New returns a Backend.
func New(o Options) (*Backend, error) {
	if o.StateDir == "" || !filepath.IsAbs(o.StateDir) {
		return nil, errors.New("compose: StateDir must be an absolute path")
	}
	if o.Docker == "" {
		o.Docker = "docker"
	}
	if o.Env == nil {
		o.Env = []string{}
	}
	if o.Network == "" {
		o.Network = "previewd"
	}
	if o.WaitTimeout <= 0 {
		o.WaitTimeout = 10 * time.Minute
	}
	if o.Limits.Memory == "" {
		o.Limits.Memory = DefaultLimits.Memory
	}
	if o.Limits.CPUs <= 0 {
		o.Limits.CPUs = DefaultLimits.CPUs
	}
	if o.Limits.PIDs <= 0 {
		o.Limits.PIDs = DefaultLimits.PIDs
	}
	if o.Runner == nil {
		o.Runner = ExecRunner{}
	}
	return &Backend{o: o}, nil
}

const (
	modelFile    = "compose.json"
	emptyEnv     = "empty.env"
	maxModel     = 8 << 20
	outputTail   = 4 << 10
	maxPSOutput  = 1 << 20
	pruneTimeout = 2 * time.Minute
)

func (b *Backend) stateDir(ref spec.PRRef) string { return filepath.Join(b.o.StateDir, ref.Project()) }

// run executes docker with args. Stdout goes to stdout (or is discarded);
// on failure the error carries the tail of stderr (and of stdout when
// tailStdout is set).
func (b *Backend) run(ctx context.Context, dir string, stdout io.Writer, tailStdout bool, args ...string) error {
	errTail := &tail{max: outputTail}
	if stdout == nil {
		stdout = io.Discard
	}
	if tailStdout {
		stdout = io.MultiWriter(stdout, errTail)
	}
	err := b.o.Runner.Run(ctx, Command{Path: b.o.Docker, Args: args, Env: b.o.Env, Dir: dir, Stdout: stdout, Stderr: errTail})
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w (%w)", ctx.Err(), err)
		}
		return &CommandError{Args: args, Err: err, Output: errTail.String()}
	}
	return nil
}

// composeArgs are the global flags of every compose call: explicit project,
// project directory, env file and compose file.
func (b *Backend) composeArgs(ref spec.PRRef, projectDir, file string) []string {
	args := []string{"compose", "-p", ref.Project(), "--project-directory", projectDir,
		"--env-file", filepath.Join(b.o.StateDir, emptyEnv)}
	if file != "" {
		args = append(args, "-f", file)
	}
	return args
}

// Up implements backend.Backend.
func (b *Backend) Up(ctx context.Context, req backend.UpRequest) (string, error) {
	if req.Config == nil {
		return "", errors.New("compose: Up without a config")
	}
	srcDir, err := filepath.Abs(req.Dir)
	if err != nil {
		return "", err
	}
	if err := b.initStateDir(); err != nil {
		return "", err
	}
	state := b.stateDir(req.Ref)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return "", err
	}
	projectDir := filepath.Join(srcDir, filepath.Dir(filepath.FromSlash(spec.ConfigPath)))
	userFile := filepath.Join(srcDir, filepath.FromSlash(spec.ConfigPath))

	normalized := &limited{max: maxModel}
	args := append(b.composeArgs(req.Ref, projectDir, userFile), "config", "--format", "json")
	if err := b.run(ctx, state, normalized, false, args...); err != nil {
		// compose's message can quote the file it failed to read. Every
		// file it may read was checked by spec.LoadConfig, but do not echo
		// it anyway: the author can run the same command on the branch.
		var cerr *CommandError
		if errors.As(err, &cerr) {
			cerr.Output = ""
		}
		return "", fmt.Errorf("%s is not valid for docker compose (run `docker compose -f %s config` on the branch for details): %w",
			spec.ConfigPath, spec.ConfigPath, err)
	}
	final, err := prepare(normalized.Bytes(), req.Ref.Project(), srcDir, req.Config.Expose, b.o.Limits)
	if err != nil {
		return "", err
	}
	modelPath := filepath.Join(state, modelFile)
	// Not in place: Inspect may be reading the old one.
	if err := os.WriteFile(modelPath+".new", final, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(modelPath+".new", modelPath); err != nil {
		return "", err
	}

	if err := b.ensureNetwork(ctx, state); err != nil {
		return "", err
	}
	base := b.composeArgs(req.Ref, projectDir, modelPath)
	up := append(append([]string{}, base...), "up", "--detach", "--build", "--wait",
		"--wait-timeout", strconv.Itoa(int(b.o.WaitTimeout.Seconds())), "--remove-orphans")
	if err := b.run(ctx, state, nil, false, up...); err != nil {
		return "", err
	}
	alias, err := b.connect(ctx, req.Ref, base, state, req.Config.Expose.Service)
	if err != nil {
		return "", err
	}

	if req.RunInit && req.Config.Init != nil {
		exec := append(append([]string{}, base...), "exec", "-T", req.Config.Init.Service)
		exec = append(exec, req.Config.Init.Command...)
		if err := b.run(ctx, state, nil, true, exec...); err != nil {
			return "", fmt.Errorf("init: %w", err)
		}
	}
	b.pruneImages(ctx, req.Ref, state, false)
	return fmt.Sprintf("%s:%d", alias, req.Config.Expose.Port), nil
}

// pruneImages deletes unused images of ref's compose project. With all false
// (during Up), only untagged images left behind by rebuilds are removed; with
// all true (during Down, once containers are gone), any remaining tagged images
// of the project — such as services that were renamed or removed, or when
// compose.json is missing — are removed as well. Images without this project's
// label (shared base images and other previews) are not touched. It only frees
// disk space, so a failure does not fail the caller; the next Up or Down tries
// again.
func (b *Backend) pruneImages(ctx context.Context, ref spec.PRRef, dir string, all bool) {
	pctx, cancel := context.WithTimeout(ctx, pruneTimeout)
	defer cancel()
	args := []string{"image", "prune"}
	if all {
		args = append(args, "--all")
	}
	args = append(args, "--force", "--filter", "label="+labelProject+"="+ref.Project())
	_ = b.run(pctx, dir, nil, false, args...)
}

// pruneBuildCache deletes dangling BuildKit cache once a preview's images are
// gone. Layers that belonged only to this preview are no longer shared with any
// image and are reclaimed; layers shared with other active previews, base
// images or in-flight builds are kept. It only frees disk space, so a failure
// does not fail Down.
func (b *Backend) pruneBuildCache(ctx context.Context, dir string) {
	pctx, cancel := context.WithTimeout(ctx, pruneTimeout)
	defer cancel()
	_ = b.run(pctx, dir, nil, false, "builder", "prune", "--force")
}

// connect attaches the containers of the exposed service to the shared
// network under Alias. Compose never manages that network, so service names
// (which compose adds as aliases on every network it attaches) never appear
// there. Recreated containers are reconnected on every Up.
func (b *Backend) connect(ctx context.Context, ref spec.PRRef, base []string, dir, service string) (string, error) {
	ids := &limited{max: maxPSOutput}
	ps := append(append([]string{}, base...), "ps", "--quiet", "--", service)
	if err := b.run(ctx, dir, ids, false, ps...); err != nil {
		return "", err
	}
	containers := strings.Fields(ids.String())
	if len(containers) == 0 {
		return "", fmt.Errorf("service %q has no running container", service)
	}
	alias := Alias(ref.Project(), service)
	for _, id := range containers {
		err := b.run(ctx, dir, nil, false, "network", "connect", "--alias", alias, b.o.Network, id)
		var cerr *CommandError
		if errors.As(err, &cerr) && strings.Contains(cerr.Output, "already exists") {
			continue // not recreated: still connected with the same alias
		}
		if err != nil {
			return "", err
		}
	}
	return alias, nil
}

func (b *Backend) ensureNetwork(ctx context.Context, dir string) error {
	if b.run(ctx, dir, nil, false, "network", "inspect", "--format", "{{.Name}}", b.o.Network) == nil {
		return nil
	}
	err := b.run(ctx, dir, nil, false, "network", "create", b.o.Network)
	var cerr *CommandError
	if errors.As(err, &cerr) && strings.Contains(cerr.Output, "already exists") {
		return nil // created concurrently
	}
	return err
}

// initStateDir creates the state directory and the empty env file every
// compose call uses instead of a repository .env.
func (b *Backend) initStateDir() error {
	if err := os.MkdirAll(b.o.StateDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(b.o.StateDir, emptyEnv), nil, 0o600)
}

// projectArgs returns the compose flags for commands on an existing project:
// the generated model when there is one, else project-name-only mode, run
// from a directory without compose files.
func (b *Backend) projectArgs(ref spec.PRRef) (args []string, dir string, err error) {
	if err := b.initStateDir(); err != nil {
		return nil, "", err
	}
	dir = b.stateDir(ref)
	file := filepath.Join(dir, modelFile)
	if _, err := os.Stat(file); err != nil {
		file, dir = "", b.o.StateDir
	}
	return b.composeArgs(ref, dir, file), dir, nil
}

// Down implements backend.Backend.
func (b *Backend) Down(ctx context.Context, ref spec.PRRef) error {
	args, dir, err := b.projectArgs(ref)
	if err != nil {
		return err
	}
	args = append(args, "down", "--volumes", "--remove-orphans", "--rmi", "local", "--timeout", "10")
	if err := b.run(ctx, dir, nil, false, args...); err != nil {
		return err
	}
	b.pruneImages(ctx, ref, dir, true)
	b.pruneBuildCache(ctx, dir)
	return os.RemoveAll(b.stateDir(ref))
}

// Logs implements backend.Backend.
func (b *Backend) Logs(ctx context.Context, ref spec.PRRef, opts backend.LogsOptions, w io.Writer) error {
	args, dir, err := b.projectArgs(ref)
	if err != nil {
		return err
	}
	args = append(args, "logs", "--no-color")
	if opts.Tail > 0 {
		args = append(args, "--tail", strconv.Itoa(opts.Tail))
	}
	if opts.Follow {
		args = append(args, "--follow")
	}
	if opts.Bare {
		args = append(args, "--no-log-prefix")
	}
	if opts.Service != "" {
		args = append(args, "--", opts.Service)
	}
	errTail := &tail{max: outputTail}
	err = b.o.Runner.Run(ctx, Command{Path: b.o.Docker, Args: args, Env: b.o.Env, Dir: dir, Stdout: w, Stderr: io.MultiWriter(w, errTail)})
	if err != nil {
		return &CommandError{Args: args, Err: err, Output: errTail.String()}
	}
	return nil
}

// Status implements backend.Backend.
func (b *Backend) Status(ctx context.Context, ref spec.PRRef) (backend.Status, error) {
	args, dir, err := b.projectArgs(ref)
	if err != nil {
		return backend.Status{}, err
	}
	out := &limited{max: maxPSOutput}
	if err := b.run(ctx, dir, out, false, append(args, "ps", "--all", "--format", "json")...); err != nil {
		return backend.Status{}, err
	}
	// Without the file, not deployed by this previewd, nothing is known to be
	// one-shot.
	modelJSON, _ := os.ReadFile(filepath.Join(b.stateDir(ref), modelFile))
	return parsePS(out.Bytes(), oneShots(modelJSON))
}

// oneShots returns the services of the generated model that another service
// waits for with service_completed_successfully. They are the only ones that
// may exit: `up --wait` fails when any other service does.
func oneShots(modelJSON []byte) map[string]bool {
	out := map[string]bool{}
	var m struct {
		Services map[string]struct {
			DependsOn map[string]struct {
				Condition string `json:"condition"`
			} `json:"depends_on"`
		} `json:"services"`
	}
	if err := json.Unmarshal(modelJSON, &m); err != nil {
		return out
	}
	for _, svc := range m.Services {
		for name, dep := range svc.DependsOn {
			if dep.Condition == "service_completed_successfully" {
				out[name] = true
			}
		}
	}
	return out
}

type psEntry struct {
	Service  string `json:"Service"`
	State    string `json:"State"`
	Health   string `json:"Health"`
	ExitCode int    `json:"ExitCode"`
}

// parsePS accepts both formats `docker compose ps --format json` has used:
// one JSON array, or one JSON object per line.
func parsePS(out []byte, oneShot map[string]bool) (backend.Status, error) {
	var entries []psEntry
	out = bytes.TrimSpace(out)
	if bytes.HasPrefix(out, []byte("[")) {
		if err := json.Unmarshal(out, &entries); err != nil {
			return backend.Status{}, fmt.Errorf("parse compose ps: %w", err)
		}
	} else {
		sc := bufio.NewScanner(bytes.NewReader(out))
		sc.Buffer(nil, maxPSOutput)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var e psEntry
			if err := json.Unmarshal(line, &e); err != nil {
				return backend.Status{}, fmt.Errorf("parse compose ps: %w", err)
			}
			entries = append(entries, e)
		}
	}
	var st backend.Status
	for _, e := range entries {
		st.Services = append(st.Services, backend.ServiceState{
			Service: e.Service, State: e.State, Health: e.Health,
			Done: e.State == "exited" && e.ExitCode == 0 && oneShot[e.Service],
		})
	}
	return st, nil
}
