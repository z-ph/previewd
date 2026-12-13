package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
)

const (
	labelProject = "com.docker.compose.project"
	labelService = "com.docker.compose.service"
	maxInspect   = 32 << 20
)

// container is what `docker container inspect` reports, as far as it matters here.
type container struct {
	RestartCount int
	Config       struct{ Labels map[string]string }
	State        struct {
		Status    string
		ExitCode  int
		StartedAt time.Time
		Health    *struct{ Status string }
	}
}

// Inspect implements backend.Backend. It asks docker once for all previews:
// compose would need a call, and some hundred milliseconds, for each.
func (b *Backend) Inspect(ctx context.Context, refs []spec.PRRef) (map[spec.PRRef]backend.Detail, error) {
	if err := b.initStateDir(); err != nil {
		return nil, err
	}
	out := map[spec.PRRef]backend.Detail{}
	projects := map[string]bool{}
	oneShot := map[spec.PRRef]map[string]bool{}
	for _, ref := range refs {
		modelJSON, err := os.ReadFile(filepath.Join(b.stateDir(ref), modelFile))
		if errors.Is(err, fs.ErrNotExist) {
			continue // not deployed yet, or refused
		}
		if err != nil {
			return nil, err
		}
		if out[ref], err = parseDetail(modelJSON); err != nil {
			return nil, err
		}
		oneShot[ref] = oneShots(modelJSON)
		projects[ref.Project()] = true
	}
	found, err := b.containers(ctx, projects)
	if err != nil {
		return nil, err
	}
	for ref, d := range out {
		for i := range d.Services {
			s := &d.Services[i]
			c, ok := found[[2]string{ref.Project(), s.Service}]
			if !ok {
				continue
			}
			s.State, s.ExitCode, s.Restarts, s.StartedAt = c.State.Status, c.State.ExitCode, c.RestartCount, c.State.StartedAt
			if c.State.Health != nil {
				s.Health = c.State.Health.Status
			}
			s.Done = oneShot[ref][s.Service] && s.State == "exited" && s.ExitCode == 0
		}
	}
	return out, nil
}

// containers returns the containers of projects by project and service. While
// compose replaces a container there are two: the newer one counts.
func (b *Backend) containers(ctx context.Context, projects map[string]bool) (map[[2]string]container, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	list := &limited{max: maxPSOutput}
	if err := b.run(ctx, b.o.StateDir, list, false, "container", "ls", "--all", "--no-trunc", "--filter", "label=com.docker.compose.oneoff=False",
		"--format", `{{.ID}} {{.Label "`+labelProject+`"}}`); err != nil {
		return nil, err
	}
	args := []string{"container", "inspect"}
	for line := range strings.Lines(list.String()) {
		if id, project, _ := strings.Cut(strings.TrimSpace(line), " "); projects[project] {
			args = append(args, id)
		}
	}
	if len(args) == 2 {
		return nil, nil
	}
	data := &limited{max: maxInspect}
	err := b.run(ctx, b.o.StateDir, data, false, args...)
	var found []container
	// docker reports the others when a container has gone in the meantime,
	// but fails.
	if jerr := json.Unmarshal(data.Bytes(), &found); jerr != nil {
		return nil, errors.Join(err, fmt.Errorf("parse docker container inspect: %w", jerr))
	}
	out := map[[2]string]container{}
	for _, c := range found {
		key := [2]string{c.Config.Labels[labelProject], c.Config.Labels[labelService]}
		if _, ok := out[key]; !ok { // docker lists the newest first
			out[key] = c
		}
	}
	return out, nil
}

// parseDetail returns what the generated model says about the services.
func parseDetail(modelJSON []byte) (backend.Detail, error) {
	var m struct {
		Services map[string]struct {
			Image string `json:"image"`
			Build *struct {
				Dockerfile string `json:"dockerfile"`
				Inline     string `json:"dockerfile_inline"`
			} `json:"build"`
			DependsOn map[string]json.RawMessage `json:"depends_on"`
			Volumes   []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
			} `json:"volumes"`
		} `json:"services"`
		Preview struct {
			Expose struct {
				Service string `json:"service"`
				Port    int    `json:"port"`
			} `json:"expose"`
		} `json:"x-preview"`
	}
	if err := json.Unmarshal(modelJSON, &m); err != nil {
		return backend.Detail{}, fmt.Errorf("parse the generated compose file: %w", err)
	}
	d := backend.Detail{Expose: spec.Endpoint{Service: m.Preview.Expose.Service, Port: m.Preview.Expose.Port}}
	for name, svc := range m.Services {
		s := backend.Service{ServiceState: backend.ServiceState{Service: name}, Image: svc.Image}
		if b := svc.Build; b != nil {
			switch {
			case b.Inline != "":
				s.Dockerfile = "dockerfile_inline"
			case b.Dockerfile == "":
				s.Dockerfile = "Dockerfile"
			case filepath.IsAbs(b.Dockerfile): // do not show paths of the host
				s.Dockerfile = filepath.Base(b.Dockerfile)
			default:
				s.Dockerfile = b.Dockerfile
			}
		}
		for dep := range svc.DependsOn {
			s.DependsOn = append(s.DependsOn, dep)
		}
		sort.Strings(s.DependsOn)
		for _, v := range svc.Volumes {
			if v.Type == "volume" && v.Source != "" {
				s.Volumes = append(s.Volumes, v.Source)
			}
		}
		d.Services = append(d.Services, s)
	}
	sort.Slice(d.Services, func(i, j int) bool { return d.Services[i].Service < d.Services[j].Service })
	return d, nil
}

// Usage implements backend.Backend.
func (b *Backend) Usage(ctx context.Context, ref spec.PRRef, service string) (backend.Usage, error) {
	if err := b.initStateDir(); err != nil {
		return backend.Usage{}, err
	}
	ids := &limited{max: maxPSOutput}
	if err := b.run(ctx, b.o.StateDir, ids, false, "container", "ls", "--quiet", "--filter", "label="+labelProject+"="+ref.Project(),
		"--filter", "label="+labelService+"="+service); err != nil {
		return backend.Usage{}, err
	}
	id, _, _ := strings.Cut(strings.TrimSpace(ids.String()), "\n")
	if id == "" {
		return backend.Usage{}, nil
	}
	out := &limited{max: maxPSOutput}
	if err := b.run(ctx, b.o.StateDir, out, false, "container", "stats", "--no-stream", "--format", "json", id); err != nil {
		return backend.Usage{}, err
	}
	var s struct{ CPUPerc, MemUsage string }
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &s); err != nil {
		return backend.Usage{}, fmt.Errorf("parse docker container stats: %w", err)
	}
	return backend.Usage{CPU: s.CPUPerc, Memory: s.MemUsage}, nil
}
