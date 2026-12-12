package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/store"
)

// list prints the previews in the database.
func list(ctx context.Context, c config, args []string, stdout, _ io.Writer) error {
	if len(args) != 0 {
		return errUsage
	}
	st, err := openStore(ctx, c)
	if err != nil {
		return err
	}
	defer st.Close()
	previews, err := st.List(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PULL REQUEST\tSTATUS\tCOMMIT\tUPDATED\tURL")
	for _, p := range previews {
		fmt.Fprintf(w, "%v\t%s\t%.7s\t%s\t%s\n", p.Ref, p.Status, p.HeadSHA, p.UpdatedAt.Format(time.RFC3339), p.URL)
	}
	return w.Flush()
}

// logs writes the logs of one preview.
func logs(ctx context.Context, c config, args []string, stdout, stderr io.Writer) error {
	var opts backend.LogsOptions
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&opts.Follow, "f", false, "follow the logs")
	fs.IntVar(&opts.Tail, "tail", 0, "lines per service, 0 for all")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		return errUsage
	}
	opts.Service = fs.Arg(1)
	ref, err := c.pullRequest(fs.Arg(0))
	if err != nil {
		return err
	}
	st, err := openStore(ctx, c)
	if err != nil {
		return err
	}
	defer st.Close()
	if _, err := st.Get(ctx, ref); errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%v has no preview", ref)
	} else if err != nil {
		return err
	}
	b, err := newBackend(c)
	if err != nil {
		return err
	}
	if err := b.Logs(ctx, ref, opts, stdout); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// destroy removes the preview label. The running service then deletes the
// preview, as it would if someone removed the label on GitHub.
func destroy(ctx context.Context, c config, args []string, stdout, _ io.Writer) error {
	if len(args) != 1 {
		return errUsage
	}
	ref, err := c.pullRequest(args[0])
	if err != nil {
		return err
	}
	gh, err := github.New(github.Options{Token: c.token, BaseURL: c.githubAPI})
	if err != nil {
		return err
	}
	if err := gh.RemoveLabel(ctx, ref, c.label); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Removed the %q label from %v. The service deletes the preview within a few minutes.\n", c.label, ref)
	return nil
}
