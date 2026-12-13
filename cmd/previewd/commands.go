package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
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
	ref, err := find(ctx, c, fs.Arg(0))
	if err != nil {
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

// destroy asks the running service to delete a preview.
func destroy(ctx context.Context, c config, args []string, stdout, _ io.Writer) error {
	if len(args) != 1 {
		return errUsage
	}
	ref, err := find(ctx, c, args[0])
	if err != nil {
		return err
	}
	url := fmt.Sprintf("http://%s/api/previews/%v/%d", localAddress(c.listen), ref.Repo, ref.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	// Not http.DefaultClient: the service is here, whatever HTTP_PROXY says.
	client := &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("is the service running? %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("the service answered %s", resp.Status)
	}
	fmt.Fprintf(stdout, "Deleting the preview of %v. The next push to the pull request creates it again, unless you remove the label.\n", ref)
	return nil
}

// localAddress turns an address to listen on into one to connect to.
func localAddress(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}

// find returns the pull request named by s, owner/name#n or just n, if it has
// a preview.
func find(ctx context.Context, c config, s string) (spec.PRRef, error) {
	st, err := openStore(ctx, c)
	if err != nil {
		return spec.PRRef{}, err
	}
	defer st.Close()
	previews, err := st.List(ctx)
	if err != nil {
		return spec.PRRef{}, err
	}
	var found []spec.PRRef
	for _, p := range previews {
		if s == strconv.Itoa(p.Ref.Number) || strings.EqualFold(s, p.Ref.String()) {
			found = append(found, p.Ref)
		}
	}
	switch len(found) {
	case 0:
		return spec.PRRef{}, fmt.Errorf("%s has no preview", s)
	case 1:
		return found[0], nil
	}
	return spec.PRRef{}, errors.New("several repositories have a preview with that number: use owner/name#number")
}
