package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
)

// fakeRunner answers docker invocations by verb ("config", "up",
// "network inspect", ...).
type fakeRunner struct {
	mu      sync.Mutex
	calls   []Command
	answers map[string]func(c Command) error
}

func (f *fakeRunner) Run(_ context.Context, c Command) error {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	answer := f.answers[verb(c.Args)]
	f.mu.Unlock()
	if answer == nil {
		if verb(c.Args) == "ps" && slices.Contains(c.Args, "--quiet") {
			_, err := io.WriteString(c.Stdout, "c1\n")
			return err
		}
		return nil
	}
	return answer(c)
}

func (f *fakeRunner) verbs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, verb(c.Args))
	}
	return out
}

func (f *fakeRunner) call(v string) Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if verb(c.Args) == v {
			return c
		}
	}
	return Command{}
}

// verb is Verb without the "compose " prefix, as the fake keys answers.
func verb(args []string) string { return strings.TrimPrefix(Verb(args), "compose ") }

func flag(args []string, name string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1], true
		}
	}
	return "", false
}

var (
	ref = spec.PRRef{Repo: spec.Repo{Owner: "o", Name: "app"}, Number: 1}
	env = []string{"PATH=/usr/bin", "DOCKER_HOST=unix:///var/run/docker.sock"}
)

func newBackend(t *testing.T, r Runner) (*Backend, string) {
	t.Helper()
	state := t.TempDir()
	b, err := New(Options{StateDir: state, Env: env, Runner: r, WaitTimeout: 90 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return b, state
}

// configAnswer prints a valid normalised model for the checkout dir.
func configAnswer(dir string) func(c Command) error {
	return func(c Command) error {
		m := model{
			"name": ref.Project(),
			"services": model{
				"web": model{"build": model{"context": dir}, "networks": model{"default": nil}},
				"db":  model{"image": "postgres:17"},
			},
			"networks": model{"default": model{"name": ref.Project() + "_default"}},
		}
		return json.NewEncoder(c.Stdout).Encode(m)
	}
}

func upRequest(dir string, init bool) backend.UpRequest {
	return backend.UpRequest{
		Ref: ref, Dir: dir, RunInit: init,
		Config: &spec.Config{
			Expose: spec.Endpoint{Service: "web", Port: 3000},
			Init:   &spec.InitHook{Service: "web", Command: []string{"sh", "-c", "seed"}},
		},
	}
}

func TestNew(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("missing StateDir accepted")
	}
	if _, err := New(Options{StateDir: "relative"}); err == nil {
		t.Error("relative StateDir accepted")
	}
	b, err := New(Options{StateDir: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if b.o.Docker != "docker" || b.o.Network != "previewd" || b.o.WaitTimeout != 10*time.Minute ||
		b.o.Limits != DefaultLimits || b.o.Env == nil || b.o.Runner == nil {
		t.Fatalf("defaults: %+v", b.o)
	}
}

func TestUp(t *testing.T) {
	dir := t.TempDir()
	r := &fakeRunner{answers: map[string]func(Command) error{"config": configAnswer(dir)}}
	b, state := newBackend(t, r)

	upstream, err := b.Up(context.Background(), upRequest(dir, true))
	if err != nil {
		t.Fatal(err)
	}
	if want := Alias(ref.Project(), "web") + ":3000"; upstream != want {
		t.Fatalf("upstream = %q, want %q", upstream, want)
	}
	if got, want := r.verbs(), []string{"config", "network inspect", "up", "ps", "network connect", "exec", "image prune"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}

	emptyEnvPath := filepath.Join(state, emptyEnv)
	model := filepath.Join(state, ref.Project(), modelFile)
	for _, c := range r.calls {
		if !reflect.DeepEqual(c.Env, env) {
			t.Errorf("%v: env = %q", c.Args, c.Env)
		}
		if c.Path != "docker" {
			t.Errorf("path = %q", c.Path)
		}
		if c.Args[0] != "compose" {
			continue
		}
		if p, _ := flag(c.Args, "-p"); p != ref.Project() {
			t.Errorf("%v: project %q", c.Args, p)
		}
		if e, _ := flag(c.Args, "--env-file"); e != emptyEnvPath {
			t.Errorf("%v: env file %q", c.Args, e)
		}
		if pd, _ := flag(c.Args, "--project-directory"); pd != filepath.Join(dir, ".preview") {
			t.Errorf("%v: project dir %q", c.Args, pd)
		}
	}
	if f, _ := flag(r.call("config").Args, "-f"); f != filepath.Join(dir, ".preview", "compose.yml") {
		t.Errorf("config reads %q", f)
	}
	up := r.call("up").Args
	if f, _ := flag(up, "-f"); f != model {
		t.Errorf("up runs %q, want the generated model", f)
	}
	if w, _ := flag(up, "--wait-timeout"); w != "90" || !strings.Contains(strings.Join(up, " "), "--detach --build --wait") {
		t.Errorf("up args %q", up)
	}
	if got := r.call("exec").Args; !reflect.DeepEqual(got[len(got)-5:], []string{"-T", "web", "sh", "-c", "seed"}) {
		t.Errorf("exec args %q", got)
	}

	data, err := os.ReadFile(model)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("external")) || !bytes.Contains(data, []byte("pids_limit")) {
		t.Errorf("generated model mentions an external network or lacks limits:\n%s", data)
	}
	if got, want := r.call("network connect").Args, []string{"network", "connect", "--alias", Alias(ref.Project(), "web"), "previewd", "c1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("connect args %q, want %q", got, want)
	}
	if got := strings.Join(r.call("ps").Args, " "); !strings.HasSuffix(got, "ps --quiet -- web") {
		t.Errorf("ps args %q", got)
	}
	if fi, err := os.Stat(emptyEnvPath); err != nil || fi.Size() != 0 {
		t.Errorf("empty env file: %v", err)
	}
}

func TestUpWithoutInit(t *testing.T) {
	dir := t.TempDir()
	r := &fakeRunner{answers: map[string]func(Command) error{"config": configAnswer(dir)}}
	b, _ := newBackend(t, r)
	if _, err := b.Up(context.Background(), upRequest(dir, false)); err != nil {
		t.Fatal(err)
	}
	req := upRequest(dir, true)
	req.Config.Init = nil
	if _, err := b.Up(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	for _, v := range r.verbs() {
		if v == "exec" {
			t.Fatal("init ran")
		}
	}
}

func TestUpCreatesNetwork(t *testing.T) {
	dir := t.TempDir()
	for _, createErr := range []string{"", "network with name previewd already exists"} {
		r := &fakeRunner{answers: map[string]func(Command) error{
			"config":          configAnswer(dir),
			"network inspect": func(Command) error { return errors.New("exit status 1") },
			"network create": func(c Command) error {
				if createErr == "" {
					return nil
				}
				fmt.Fprintln(c.Stderr, createErr)
				return errors.New("exit status 1")
			},
		}}
		b, _ := newBackend(t, r)
		if _, err := b.Up(context.Background(), upRequest(dir, false)); err != nil {
			t.Fatalf("create error %q: %v", createErr, err)
		}
		if got := r.call("network create").Args; got[len(got)-1] != "previewd" {
			t.Errorf("create args %q", got)
		}
	}
}

func TestUpFailures(t *testing.T) {
	dir := t.TempDir()
	fail := func(msg string) func(c Command) error {
		return func(c Command) error {
			fmt.Fprintln(c.Stderr, msg)
			return errors.New("exit status 1")
		}
	}
	tests := []struct {
		name    string
		answers map[string]func(Command) error
		want    string
	}{
		{"config fails", map[string]func(Command) error{"config": fail("failed to read /etc/shadow: line 1: root:$6$secret")}, "is not valid for docker compose"},
		{"ps fails", map[string]func(Command) error{"config": configAnswer(dir), "ps": fail("ps broke")}, "ps broke"},
		{"no container", map[string]func(Command) error{"config": configAnswer(dir), "ps": func(Command) error { return nil }}, "has no running container"},
		{"connect fails", map[string]func(Command) error{"config": configAnswer(dir), "network connect": fail("no such network")}, "no such network"},
		{"policy", map[string]func(Command) error{"config": func(c Command) error {
			_, err := io.WriteString(c.Stdout, `{"name":"`+ref.Project()+`","services":{"web":{"privileged":true}}}`)
			return err
		}}, `"privileged" is not allowed`},
		{"network fails", map[string]func(Command) error{
			"config":          configAnswer(dir),
			"network inspect": fail("no such network"),
			"network create":  fail("permission denied"),
		}, "permission denied"},
		{"up fails", map[string]func(Command) error{"config": configAnswer(dir), "up": fail("container web is unhealthy")}, "unhealthy"},
		{"init fails", map[string]func(Command) error{
			"config": configAnswer(dir),
			"exec": func(c Command) error {
				fmt.Fprintln(c.Stdout, "relation users does not exist")
				return errors.New("exit status 2")
			},
		}, "init: docker compose exec: exit status 2\nrelation users does not exist"},
		{"model too large", map[string]func(Command) error{"config": func(c Command) error {
			_, err := c.Stdout.Write(make([]byte, maxModel+1))
			return err
		}}, "output too large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := newBackend(t, &fakeRunner{answers: tt.answers})
			_, err := b.Up(context.Background(), upRequest(dir, true))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want mention of %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error echoes compose config output: %v", err)
			}
		})
	}

	b, _ := newBackend(t, &fakeRunner{})
	if _, err := b.Up(context.Background(), backend.UpRequest{Ref: ref, Dir: dir}); err == nil {
		t.Error("Up without config succeeded")
	}
}

func TestUpCanceled(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	r := &fakeRunner{answers: map[string]func(Command) error{"config": func(Command) error {
		cancel()
		return errors.New("signal: killed")
	}}}
	b, _ := newBackend(t, r)
	_, err := b.Up(ctx, upRequest(dir, false))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	var cerr *CommandError
	if !errors.As(err, &cerr) {
		t.Fatalf("err = %T", err)
	}
}

// Replaced images of the project are deleted after Up; Down deletes all
// remaining project images (including tagged ones left by renamed/removed
// services) and prunes dangling build cache. Failures to prune do not fail
// deployments or teardowns.
func TestPruneImages(t *testing.T) {
	dir := t.TempDir()
	r := &fakeRunner{answers: map[string]func(Command) error{
		"config":        configAnswer(dir),
		"image prune":   func(Command) error { return errors.New("exit status 1") },
		"builder prune": func(Command) error { return errors.New("exit status 1") },
	}}
	b, state := newBackend(t, r)
	ctx := context.Background()
	if _, err := b.Up(ctx, upRequest(dir, false)); err != nil {
		t.Fatal(err)
	}
	wantUp := []string{"image", "prune", "--force", "--filter", "label=com.docker.compose.project=" + ref.Project()}
	if got := r.call("image prune").Args; !reflect.DeepEqual(got, wantUp) {
		t.Errorf("after up: %q", got)
	}
	if slices.Contains(r.verbs(), "builder prune") {
		t.Errorf("Up unexpectedly ran builder prune: %q", r.verbs())
	}
	r.calls = nil
	if err := b.Down(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if got, want := r.verbs(), []string{"down", "image prune", "builder prune"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("down verbs = %q, want %q", got, want)
	}
	wantDown := []string{"image", "prune", "--all", "--force", "--filter", "label=com.docker.compose.project=" + ref.Project()}
	if got := r.call("image prune").Args; !reflect.DeepEqual(got, wantDown) {
		t.Errorf("after down: %q, want %q", got, wantDown)
	}
	wantBuilder := []string{"builder", "prune", "--force"}
	if got := r.call("builder prune").Args; !reflect.DeepEqual(got, wantBuilder) {
		t.Errorf("builder prune: %q, want %q", got, wantBuilder)
	}
	if _, err := os.Stat(filepath.Join(state, ref.Project())); !os.IsNotExist(err) {
		t.Errorf("state dir survived prune failures: %v", err)
	}
}

type runnerFunc func(context.Context, Command) error

func (f runnerFunc) Run(ctx context.Context, c Command) error { return f(ctx, c) }

func TestDownPruneHasDeadline(t *testing.T) {
	seen := map[string]bool{}
	b, _ := newBackend(t, runnerFunc(func(ctx context.Context, c Command) error {
		v := verb(c.Args)
		if v == "image prune" || v == "builder prune" {
			if _, ok := ctx.Deadline(); !ok {
				t.Errorf("%s ran without a deadline", v)
			}
			seen[v] = true
		}
		return nil
	}))
	if err := b.Down(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if !seen["image prune"] || !seen["builder prune"] {
		t.Fatalf("seen = %v, want both image prune and builder prune", seen)
	}
}

func TestDown(t *testing.T) {
	dir := t.TempDir()
	r := &fakeRunner{answers: map[string]func(Command) error{"config": configAnswer(dir)}}
	b, state := newBackend(t, r)
	ctx := context.Background()

	if _, err := b.Up(ctx, upRequest(dir, false)); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	if err := b.Down(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if got, want := r.verbs(), []string{"down", "image prune", "builder prune"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("down calls = %q, want %q", got, want)
	}
	down := r.call("down")
	if f, _ := flag(down.Args, "-f"); f != filepath.Join(state, ref.Project(), modelFile) {
		t.Errorf("down -f %q", f)
	}
	if !strings.Contains(strings.Join(down.Args, " "), "down --volumes --remove-orphans --rmi local") {
		t.Errorf("down args %q", down.Args)
	}
	if _, err := os.Stat(filepath.Join(state, ref.Project())); !os.IsNotExist(err) {
		t.Errorf("state dir survived: %v", err)
	}

	// Without a generated model (never deployed, or state lost): project
	// name only, run from the state root.
	r.calls = nil
	if err := b.Down(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if got, want := r.verbs(), []string{"down", "image prune", "builder prune"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("down without model calls = %q, want %q", got, want)
	}
	down = r.call("down")
	if _, ok := flag(down.Args, "-f"); ok || down.Dir != state {
		t.Errorf("down without model: args %q dir %q", down.Args, down.Dir)
	}
	if got := r.call("image prune").Args; !slices.Contains(got, "--all") {
		t.Errorf("down without model image prune missing --all: %q", got)
	}

	r.calls = nil
	r.answers["down"] = func(Command) error { return errors.New("exit status 1") }
	if err := b.Down(ctx, ref); err == nil {
		t.Error("down error swallowed")
	}
	if got := r.verbs(); !reflect.DeepEqual(got, []string{"down"}) {
		t.Errorf("failed down ran cleanup: %q", got)
	}
}

func TestStateDirErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := New(Options{StateDir: filepath.Join(file, "state"), Runner: &fakeRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := b.Up(ctx, upRequest(t.TempDir(), false)); err == nil {
		t.Error("Up with unusable state dir")
	}
	if err := b.Down(ctx, ref); err == nil {
		t.Error("Down with unusable state dir")
	}
	if err := b.Logs(ctx, ref, backend.LogsOptions{}, io.Discard); err == nil {
		t.Error("Logs with unusable state dir")
	}
	if _, err := b.Status(ctx, ref); err == nil {
		t.Error("Status with unusable state dir")
	}
}

func TestLogs(t *testing.T) {
	r := &fakeRunner{answers: map[string]func(Command) error{"logs": func(c Command) error {
		fmt.Fprintln(c.Stdout, "web-1 | listening")
		fmt.Fprintln(c.Stderr, "warning")
		return nil
	}}}
	b, _ := newBackend(t, r)
	var buf bytes.Buffer
	err := b.Logs(context.Background(), ref, backend.LogsOptions{Service: "web", Tail: 50, Follow: true}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != "web-1 | listening\nwarning\n" {
		t.Errorf("logs = %q", buf.String())
	}
	args := strings.Join(r.call("logs").Args, " ")
	if !strings.HasSuffix(args, "logs --no-color --tail 50 --follow -- web") {
		t.Errorf("args %q", args)
	}

	r.answers["logs"] = func(c Command) error {
		fmt.Fprintln(c.Stderr, "no such service")
		return errors.New("exit status 1")
	}
	if err := b.Logs(context.Background(), ref, backend.LogsOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "no such service") {
		t.Errorf("err = %v", err)
	}
}

func TestStatus(t *testing.T) {
	outputs := map[string]backend.Status{
		"": {},
		`[{"Service":"web","State":"running","Health":"healthy"},{"Service":"db","State":"running"}]`: {Services: []backend.ServiceState{
			{Service: "web", State: "running", Health: "healthy"}, {Service: "db", State: "running"}}},
		"{\"Service\":\"web\",\"State\":\"exited\"}\n\n{\"Service\":\"db\",\"State\":\"running\",\"Health\":\"starting\"}\n": {Services: []backend.ServiceState{
			{Service: "web", State: "exited"}, {Service: "db", State: "running", Health: "starting"}}},
	}
	for out, want := range outputs {
		r := &fakeRunner{answers: map[string]func(Command) error{"ps": func(c Command) error {
			_, err := io.WriteString(c.Stdout, out)
			return err
		}}}
		b, _ := newBackend(t, r)
		got, err := b.Status(context.Background(), ref)
		if err != nil {
			t.Fatalf("%q: %v", out, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v", out, got)
		}
	}
	for _, bad := range []string{"[{", "{nope}"} {
		r := &fakeRunner{answers: map[string]func(Command) error{"ps": func(c Command) error {
			_, err := io.WriteString(c.Stdout, bad)
			return err
		}}}
		b, _ := newBackend(t, r)
		if _, err := b.Status(context.Background(), ref); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	b, _ := newBackend(t, &fakeRunner{answers: map[string]func(Command) error{"ps": func(Command) error { return errors.New("x") }}})
	if _, err := b.Status(context.Background(), ref); err == nil {
		t.Error("ps error swallowed")
	}
}

func TestStatusOneShot(t *testing.T) {
	const model = `{"services": {"migrate": {}, "seed": {}, "web": {"depends_on": {
		"migrate": {"condition": "service_completed_successfully"}, "seed": {"condition": "service_started"}}}}}`
	const out = `[{"Service":"web","State":"running"},{"Service":"migrate","State":"exited","ExitCode":%d},{"Service":"seed","State":"exited"}]`
	for _, tt := range []struct {
		model string
		exit  int
		want  bool
	}{{model, 0, true}, {model, 1, false}, {"", 0, false}, {"{", 0, false}} {
		b, _ := newBackend(t, &fakeRunner{answers: map[string]func(Command) error{"ps": func(c Command) error {
			_, err := fmt.Fprintf(c.Stdout, out, tt.exit)
			return err
		}}})
		if tt.model != "" {
			if err := os.MkdirAll(b.stateDir(ref), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(b.stateDir(ref), modelFile), []byte(tt.model), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		st, err := b.Status(context.Background(), ref)
		if err != nil || len(st.Services) != 3 {
			t.Fatalf("%+v, %v", st, err)
		}
		if st.Services[1].Done != tt.want || st.Services[0].Done || st.Services[2].Done {
			t.Errorf("model %q, exit %d: %+v", tt.model, tt.exit, st)
		}
	}
}

func TestFilterEnv(t *testing.T) {
	in := []string{"PATH=/bin", "GITHUB_TOKEN=secret", "DOCKER_HOST=tcp://x", "HOME=/root", "PREVIEWD_TOKEN=s", "EMPTY"}
	got := FilterEnv(in)
	if want := []string{"PATH=/bin", "DOCKER_HOST=tcp://x", "HOME=/root"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FilterEnv = %q", got)
	}
	if got := FilterEnv(nil); got == nil {
		t.Fatal("FilterEnv(nil) = nil; nil would inherit the environment")
	}
}

func TestExecRunnerDoesNotInheritEnv(t *testing.T) {
	t.Setenv("PREVIEWD_TEST_SECRET", "s3cr3t")
	var out bytes.Buffer
	err := ExecRunner{}.Run(context.Background(), Command{
		Path: "/bin/sh", Args: []string{"-c", "echo \"[$PREVIEWD_TEST_SECRET][$X]\""},
		Env: nil, Stdout: &out, Stderr: io.Discard,
	})
	if err != nil {
		t.Skipf("no /bin/sh: %v", err)
	}
	if out.String() != "[][]\n" {
		t.Fatalf("child saw %q", out.String())
	}
	out.Reset()
	if err := (ExecRunner{}).Run(context.Background(), Command{
		Path: "/bin/sh", Args: []string{"-c", "echo \"[$X]\""}, Env: []string{"X=1"}, Stdout: &out,
	}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "[1]\n" {
		t.Fatalf("explicit env not passed: %q", out.String())
	}
}

func TestTailAndCommandError(t *testing.T) {
	tl := &tail{max: 5}
	_, _ = io.WriteString(tl, "hello ")
	_, _ = io.WriteString(tl, "world")
	if tl.String() != "world" {
		t.Fatalf("tail = %q", tl.String())
	}
	e := &CommandError{Args: []string{"compose"}, Err: errors.New("x")}
	if e.Error() != "docker compose: x" || !errors.Is(e, e.Err) {
		t.Fatalf("Error() = %q", e.Error())
	}
	for args, want := range map[string]string{
		"":                                      "",
		"version":                               "version",
		"network inspect --format x previewd":   "network inspect",
		"compose -p x --env-file e -f f up -d":  "compose up",
		"compose -p x --project-directory d ps": "compose ps",
		"compose -p x":                          "compose",
	} {
		if got := Verb(strings.Fields(args)); got != want {
			t.Errorf("Verb(%q) = %q, want %q", args, got, want)
		}
	}
}

func TestUpRelativeDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(filepath.Dir(dir))
	r := &fakeRunner{answers: map[string]func(Command) error{"config": configAnswer(dir)}}
	b, _ := newBackend(t, r)
	if _, err := b.Up(context.Background(), upRequest(filepath.Base(dir), false)); err != nil {
		t.Fatalf("relative checkout dir: %v", err)
	}
	if f, _ := flag(r.call("config").Args, "-f"); f != filepath.Join(dir, ".preview", "compose.yml") {
		t.Errorf("config -f %q", f)
	}
}

func TestUpReconnectAlreadyConnected(t *testing.T) {
	dir := t.TempDir()
	r := &fakeRunner{answers: map[string]func(Command) error{
		"config": configAnswer(dir),
		"ps": func(c Command) error {
			_, err := io.WriteString(c.Stdout, "c1\nc2\n")
			return err
		},
		"network connect": func(c Command) error {
			if c.Args[len(c.Args)-1] == "c1" {
				fmt.Fprintln(c.Stderr, "Error response from daemon: endpoint with name x already exists in network previewd")
				return errors.New("exit status 1")
			}
			return nil
		},
	}}
	b, _ := newBackend(t, r)
	if _, err := b.Up(context.Background(), upRequest(dir, false)); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, v := range r.verbs() {
		if v == "network connect" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("connect calls = %d, want one per container", n)
	}
}

// docker needs the chance to stop the compose process that it started.
func TestExecRunnerAsksToStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &bytes.Buffer{}
	err := ExecRunner{}.Run(ctx, Command{
		Path: "/bin/sh", Args: []string{"-c", `trap 'echo stopped; exit 0' TERM; echo started >&2; while :; do sleep 0.1; done`},
		Env: []string{"PATH=/usr/bin:/bin"}, Stdout: out, Stderr: writerFunc(func(p []byte) (int, error) { cancel(); return len(p), nil }),
	})
	if !errors.Is(err, context.Canceled) || out.String() != "stopped\n" {
		t.Errorf("%v, %q", err, out)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
