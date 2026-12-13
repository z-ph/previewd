package compose

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
)

const inspectModel = `{
  "services": {
    "web": {"build": {"context": "/work", "dockerfile": "docker/web"}, "depends_on": {"migrate": {"condition": "service_completed_successfully"}, "db": {}}},
    "migrate": {"build": {"context": "/work", "dockerfile": "/work/secret/Dockerfile"}},
    "db": {"image": "postgres:18", "volumes": [{"type": "volume", "source": "data"}, {"type": "tmpfs"}]}
  },
  "x-preview": {"expose": {"service": "web", "port": 3000}}
}`

const inspected = `[
  {"RestartCount": 2, "Config": {"Labels": {"com.docker.compose.project": "PROJECT", "com.docker.compose.service": "web"}},
   "State": {"Status": "running", "StartedAt": "2026-12-13T10:00:00.5Z", "Health": {"Status": "healthy"}}},
  {"Config": {"Labels": {"com.docker.compose.project": "PROJECT", "com.docker.compose.service": "migrate"}},
   "State": {"Status": "exited", "StartedAt": "2026-12-13T09:00:00Z"}},
  {"Config": {"Labels": {"com.docker.compose.project": "PROJECT", "com.docker.compose.service": "web"}},
   "State": {"Status": "exited", "ExitCode": 137, "StartedAt": "2026-12-13T08:00:00Z"}}
]`

func writeModel(t *testing.T, state string, content string) {
	t.Helper()
	dir := filepath.Join(state, ref.Project())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, modelFile), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func prints(s string) func(Command) error {
	return func(c Command) error {
		_, err := io.WriteString(c.Stdout, s)
		return err
	}
}

func TestInspect(t *testing.T) {
	project := ref.Project()
	r := &fakeRunner{answers: map[string]func(Command) error{
		"container ls":      prints("c1 " + project + "\nc2 " + project + "\nc3 other\n"),
		"container inspect": prints(strings.ReplaceAll(inspected, "PROJECT", project)),
	}}
	b, state := newBackend(t, r)
	writeModel(t, state, inspectModel)
	other := spec.PRRef{Repo: ref.Repo, Number: 99}

	got, err := b.Inspect(t.Context(), []spec.PRRef{ref, other})
	if err != nil {
		t.Fatal(err)
	}
	want := map[spec.PRRef]backend.Detail{ref: {
		Expose: spec.Endpoint{Service: "web", Port: 3000},
		Services: []backend.Service{
			{ServiceState: backend.ServiceState{Service: "db"}, Image: "postgres:18", Volumes: []string{"data"}},
			{ServiceState: backend.ServiceState{Service: "migrate", State: "exited", Done: true}, Dockerfile: "Dockerfile",
				StartedAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)},
			{ServiceState: backend.ServiceState{Service: "web", State: "running", Health: "healthy"}, Dockerfile: "docker/web",
				StartedAt: time.Date(2026, 12, 13, 10, 0, 0, 5e8, time.UTC), Restarts: 2, DependsOn: []string{"db", "migrate"}},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if args := r.call("container inspect").Args; !slices.Equal(args[len(args)-2:], []string{"c1", "c2"}) {
		t.Errorf("inspects %q", args)
	}
}

// Before its container exists, a one-shot service has not done its work.
func TestInspectWithoutContainers(t *testing.T) {
	b, state := newBackend(t, &fakeRunner{})
	writeModel(t, state, inspectModel)
	got, err := b.Inspect(t.Context(), []spec.PRRef{ref})
	if err != nil || len(got[ref].Services) != 3 {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, s := range got[ref].Services {
		if s.State != "" || s.Done {
			t.Errorf("%+v", s)
		}
	}
}

func TestInspectWhileAContainerGoes(t *testing.T) {
	answer := prints(strings.ReplaceAll(inspected, "PROJECT", ref.Project()))
	r := &fakeRunner{answers: map[string]func(Command) error{
		"container ls":      prints("c1 " + ref.Project() + "\n"),
		"container inspect": func(c Command) error { return errors.Join(answer(c), errors.New("no such container")) },
	}}
	b, state := newBackend(t, r)
	writeModel(t, state, inspectModel)
	if got, err := b.Inspect(t.Context(), []spec.PRRef{ref}); err != nil || got[ref].Services[2].State != "running" {
		t.Errorf("%+v, %v", got, err)
	}
	r.answers["container inspect"] = func(Command) error { return errors.New("no daemon") }
	if _, err := b.Inspect(t.Context(), []spec.PRRef{ref}); err == nil {
		t.Error("docker's error is lost")
	}
}

func TestUsage(t *testing.T) {
	r := &fakeRunner{answers: map[string]func(Command) error{
		"container ls":    prints("c1\n"),
		"container stats": prints(`{"CPUPerc":"1.25%","MemUsage":"13MiB / 1GiB"}` + "\n"),
	}}
	b, _ := newBackend(t, r)
	if u, err := b.Usage(t.Context(), ref, "web"); err != nil || u != (backend.Usage{CPU: "1.25%", Memory: "13MiB / 1GiB"}) {
		t.Errorf("%+v, %v", u, err)
	}
	r.answers["container ls"] = prints("")
	if u, err := b.Usage(t.Context(), ref, "web"); err != nil || u != (backend.Usage{}) {
		t.Errorf("not running: %+v, %v", u, err)
	}
}
