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
  previewd destroy <pr>                       remove the label and so the preview
  previewd version

<pr> is owner/name#number, or just the number when one repository is served.

Environment:
  PREVIEWD_DOMAIN           previews live under this domain (required)
  PREVIEWD_REPOS            comma-separated owner/name list (required)
  PREVIEWD_GITHUB_TOKEN     fine-grained token: contents read, pull requests
                            and issues read/write (required)
  PREVIEWD_GITHUB_API       REST API of a GitHub Enterprise server
                            (https://api.github.com)
  PREVIEWD_WEBHOOK_SECRET   secret of the GitHub webhook (required by serve)
  PREVIEWD_LABEL            label that opts in (preview)
  PREVIEWD_ALLOW_FORKS      deploy fork commits that somebody with write access
                            approved with the comment "/preview <commit>" (false)
  PREVIEWD_DATA_DIR         state directory (/var/lib/previewd)
  PREVIEWD_CADDY_ADMIN      Caddy Admin API (unix:///run/caddy/admin.sock)
  PREVIEWD_NETWORK          Docker network shared with Caddy (previewd)
  PREVIEWD_LISTEN           public address: /webhook (:8080)
  PREVIEWD_INTERNAL_LISTEN  private address: /internal/caddy-ask and
                            /api/previews (127.0.0.1:8081). If Caddy runs in
                            another container, listen on a network that only
                            the two share
  PREVIEWD_MAX_PREVIEWS     previews that may exist at once (20)
  PREVIEWD_MAX_DEPLOYS      deployments that may run at once (2)
  PREVIEWD_SERVICE_MEMORY   memory limit of each service (1g)
  PREVIEWD_SERVICE_CPUS     CPU limit of each service (1)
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
