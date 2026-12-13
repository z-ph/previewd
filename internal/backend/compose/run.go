package compose

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Runner runs the docker CLI. The default runs real processes; tests
// substitute a fake.
type Runner interface {
	Run(ctx context.Context, c Command) error
}

// Command is one docker CLI invocation.
type Command struct {
	Path   string   // docker binary
	Args   []string // arguments after the binary
	Env    []string // complete environment; never inherited
	Dir    string
	Stdout io.Writer
	Stderr io.Writer
}

// ExecRunner runs commands with os/exec.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, c Command) error {
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Env = c.Env
	if cmd.Env == nil {
		cmd.Env = []string{} // nil would inherit previewd's environment
	}
	cmd.Dir = c.Dir
	cmd.Stdout = c.Stdout
	cmd.Stderr = c.Stderr
	// Not SIGKILL at once: docker runs compose as a child and waits for it.
	// Killed, it would leave a zombie behind, because previewd is often PID 1.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

// EnvAllowlist names the variables the docker CLI needs. Everything else in
// previewd's environment (tokens, secrets) is withheld, because compose
// interpolates ${VAR} in the repository's compose file from its environment.
var EnvAllowlist = []string{
	"PATH", "HOME", "TMPDIR",
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY",
	"DOCKER_API_VERSION", "DOCKER_BUILDKIT", "BUILDKIT_PROGRESS",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
}

// FilterEnv keeps the EnvAllowlist entries of environ ("KEY=value" pairs,
// as from os.Environ).
func FilterEnv(environ []string) []string {
	out := []string{}
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		for _, allowed := range EnvAllowlist {
			if key == allowed {
				out = append(out, kv)
				break
			}
		}
	}
	return out
}

// CommandError is a failed docker invocation with the end of its output.
type CommandError struct {
	Args   []string
	Err    error
	Output string // last bytes of stderr (and stdout where useful)
}

func (e *CommandError) Error() string {
	msg := fmt.Sprintf("docker %s: %v", Verb(e.Args), e.Err)
	if out := strings.TrimSpace(e.Output); out != "" {
		msg += "\n" + out
	}
	return msg
}

func (e *CommandError) Unwrap() error { return e.Err }

// Verb names a docker invocation for messages: "compose up", "network
// create", ... (compose's global flags are skipped).
func Verb(args []string) string {
	if len(args) == 0 {
		return ""
	}
	if args[0] != "compose" {
		return strings.Join(args[:min(len(args), 2)], " ")
	}
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "-p", "--project-directory", "--env-file", "-f":
			i++
		default:
			return "compose " + args[i]
		}
	}
	return "compose"
}

// tail keeps the last max bytes written to it.
type tail struct {
	buf []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.buf) }

// limited fails writes beyond max bytes, so a runaway command cannot
// exhaust memory.
type limited struct {
	bytes.Buffer
	max int
}

var errTooLarge = fmt.Errorf("output too large")

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.max {
		return 0, errTooLarge
	}
	return l.Buffer.Write(p)
}
