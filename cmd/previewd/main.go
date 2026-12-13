// Command previewd runs pull-request preview environments on a single Docker
// host. It is the only place that reads flags and environment variables and
// the only place that picks concrete implementations.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `previewd runs pull-request previews on a single Docker host.

Usage:
  previewd serve                              run the service
  previewd ls                                 list previews
  previewd logs [-f] [-tail N] <pr> [service] show a preview's logs
  previewd destroy <pr>                       delete a preview
  previewd version

<pr> is owner/name#number, or just the number if no other repository has a
preview with that number.

Environment:
  PREVIEWD_DOMAIN          previews live under this domain (required)
  PREVIEWD_TOKEN           clients need this to deploy; at least 32 characters
                           (required)
  PREVIEWD_DATA_DIR        state directory (/var/lib/previewd)
  PREVIEWD_NETWORK         Docker network that previewd reaches the previews on
                           (previewd)
  PREVIEWD_LISTEN          address for your reverse proxy: the previews and the
                           API (:8080)
  PREVIEWD_EXPIRE_DAYS     delete previews that nobody pushed to for so long (7)
  PREVIEWD_MAX_PREVIEWS    previews that may exist at once (20)
  PREVIEWD_MAX_DEPLOYS     deployments that may run at once (2)
  PREVIEWD_SERVICE_MEMORY  memory limit of each service (1g)
  PREVIEWD_SERVICE_CPUS    CPU limit of each service (1)
`

var errUsage = errors.New("invalid usage; run `previewd help`")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "previewd:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	commands := map[string]func(context.Context, config, []string, io.Writer, io.Writer) error{
		"serve": serve, "ls": list, "logs": logs, "destroy": destroy,
	}
	command, ok := commands[args[0]]
	if !ok {
		return errUsage
	}
	cfg, err := parseConfig(environ)
	if err != nil {
		return err
	}
	return command(ctx, cfg, args[1:], stdout, stderr)
}
