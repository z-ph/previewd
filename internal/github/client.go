// Package github talks to GitHub for previewd: it verifies and parses
// webhooks into spec.Event, reads pull requests, maintains previewd's single
// comment on a pull request, removes labels and downloads source tarballs.
//
// Adapter layer: may import spec only.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v93/github"

	"github.com/z-ph/previewd/internal/spec"
)

// Marker starts every comment previewd writes, so it can find its own
// comment again after losing state.
const Marker = "<!-- previewd -->"

// ErrNotFound is returned when a pull request, comment or label is gone.
var ErrNotFound = errors.New("not found on GitHub")

// Options configures a Client.
type Options struct {
	Token string // fine-grained PAT: contents read, pull requests read/write, issues write
	// HTTPClient for API calls; its Timeout bounds each call. Default: 30s.
	// Downloads use the same transport with DownloadTimeout instead.
	HTTPClient *http.Client
	// DownloadTimeout bounds one Download from looking up the archive link
	// to extracting the last file. Default 10 minutes.
	DownloadTimeout time.Duration
	// BaseURL of the REST API, for tests or GitHub Enterprise. Default api.github.com.
	BaseURL string
	// Extract limits applied to downloaded sources.
	Extract ExtractLimits
}

// Client is a GitHub API client scoped to what previewd needs.
type Client struct {
	gh       *gh.Client
	download *http.Client // unauthenticated: archive links are pre-signed
	dlLimit  time.Duration
	limits   ExtractLimits
	loginMu  sync.Mutex
	login    string // authenticated user, resolved lazily
	pageSize int
}

// New returns a Client.
func New(o Options) (*Client, error) {
	if o.Token == "" {
		return nil, errors.New("github: token is required")
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if o.DownloadTimeout <= 0 {
		o.DownloadTimeout = 10 * time.Minute
	}
	download := *o.HTTPClient
	download.Timeout = 0 // Download sets a deadline on the context
	opts := []gh.ClientOptionsFunc{gh.WithHTTPClient(o.HTTPClient), gh.WithAuthToken(o.Token), gh.WithUserAgent("previewd")}
	if o.BaseURL != "" {
		base := strings.TrimRight(o.BaseURL, "/") + "/"
		opts = append(opts, gh.WithURLs(&base, &base))
	}
	c, err := gh.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	return &Client{gh: c, download: &download, dlLimit: o.DownloadTimeout, limits: o.Extract.withDefaults(), pageSize: 100}, nil
}

func notFound(resp *gh.Response, err error) error {
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return err
}

// PullRequest fetches the current state of a pull request.
func (c *Client) PullRequest(ctx context.Context, ref spec.PRRef) (spec.PullRequest, error) {
	pr, resp, err := c.gh.PullRequests.Get(ctx, ref.Repo.Owner, ref.Repo.Name, ref.Number)
	if err != nil {
		return spec.PullRequest{}, fmt.Errorf("github: get %v: %w", ref, notFound(resp, err))
	}
	return toSpec(ref.Repo, pr), nil
}

// ListLabeled returns the open pull requests of repo that carry label.
func (c *Client) ListLabeled(ctx context.Context, repo spec.Repo, label string) ([]spec.PullRequest, error) {
	opts := &gh.PullRequestListOptions{State: "open", ListOptions: gh.ListOptions{PerPage: c.pageSize}}
	var out []spec.PullRequest
	for {
		prs, resp, err := c.gh.PullRequests.List(ctx, repo.Owner, repo.Name, opts)
		if err != nil {
			return nil, fmt.Errorf("github: list pull requests of %v: %w", repo, notFound(resp, err))
		}
		for _, pr := range prs {
			if s := toSpec(repo, pr); s.HasLabel(label) {
				out = append(out, s)
			}
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

func toSpec(repo spec.Repo, pr *gh.PullRequest) spec.PullRequest {
	out := spec.PullRequest{
		Ref:     spec.PRRef{Repo: repo, Number: pr.GetNumber()},
		HeadSHA: pr.GetHead().GetSHA(),
		Open:    pr.GetState() == "open",
	}
	if r := pr.GetHead().GetRepo(); r != nil {
		out.HeadRepo = spec.Repo{Owner: r.GetOwner().GetLogin(), Name: r.GetName()}
	}
	for _, l := range pr.Labels {
		out.Labels = append(out.Labels, l.GetName())
	}
	return out
}

// CanWrite reports whether user may push to repo.
func (c *Client) CanWrite(ctx context.Context, repo spec.Repo, user string) (bool, error) {
	level, resp, err := c.gh.Repositories.GetPermissionLevel(ctx, repo.Owner, repo.Name, user)
	if err != nil {
		if err = notFound(resp, err); errors.Is(err, ErrNotFound) {
			return false, nil // neither a collaborator nor a member
		}
		return false, fmt.Errorf("github: permission of %s in %v: %w", user, repo, err)
	}
	// GitHub reports the maintain role as write, and triage as read.
	return level.GetPermission() == "admin" || level.GetPermission() == "write", nil
}

// RemoveLabel removes label from the pull request. A missing label is not
// an error.
func (c *Client) RemoveLabel(ctx context.Context, ref spec.PRRef, label string) error {
	resp, err := c.gh.Issues.RemoveLabelForIssue(ctx, ref.Repo.Owner, ref.Repo.Name, ref.Number, label)
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("github: remove label from %v: %w", ref, err)
	}
	return nil
}

// UpsertComment writes body as previewd's comment on the pull request and
// returns the comment id. It edits comment id when given, else the newest
// previewd comment by the authenticated user, else creates one.
func (c *Client) UpsertComment(ctx context.Context, ref spec.PRRef, id int64, body string) (int64, error) {
	req := gh.IssueCommentRequest{Body: Marker + "\n" + body}
	if id == 0 {
		found, err := c.findComment(ctx, ref)
		if err != nil {
			return 0, err
		}
		id = found
	}
	if id != 0 {
		cm, resp, err := c.gh.Issues.UpdateComment(ctx, ref.Repo.Owner, ref.Repo.Name, id, req)
		if err == nil {
			return cm.GetID(), nil
		}
		if resp == nil || resp.StatusCode != http.StatusNotFound {
			return 0, fmt.Errorf("github: edit comment on %v: %w", ref, err)
		}
		// Deleted by someone: write a new one.
	}
	cm, resp, err := c.gh.Issues.CreateComment(ctx, ref.Repo.Owner, ref.Repo.Name, ref.Number, req)
	if err != nil {
		return 0, fmt.Errorf("github: comment on %v: %w", ref, notFound(resp, err))
	}
	return cm.GetID(), nil
}

func (c *Client) findComment(ctx context.Context, ref spec.PRRef) (int64, error) {
	login, err := c.self(ctx)
	if err != nil {
		return 0, err
	}
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: c.pageSize}}
	var found int64
	for {
		cms, resp, err := c.gh.Issues.ListComments(ctx, ref.Repo.Owner, ref.Repo.Name, ref.Number, opts)
		if err != nil {
			return 0, fmt.Errorf("github: list comments of %v: %w", ref, notFound(resp, err))
		}
		for _, cm := range cms {
			if strings.HasPrefix(cm.GetBody(), Marker) && strings.EqualFold(cm.GetUser().GetLogin(), login) {
				found = cm.GetID()
			}
		}
		if resp.NextPage == 0 {
			return found, nil
		}
		opts.Page = resp.NextPage
	}
}

func (c *Client) self(ctx context.Context) (string, error) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if c.login != "" {
		return c.login, nil
	}
	u, _, err := c.gh.Users.Get(ctx, "")
	if err != nil {
		return "", fmt.Errorf("github: who am I: %w", err)
	}
	c.login = u.GetLogin()
	return c.login, nil
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Download fetches the tarball of commit sha in repo and extracts it into
// dest, which must not exist yet. Extraction is hardened against hostile
// archives (see ExtractTarGz). On error dest may be left partially extracted;
// the caller removes it.
func (c *Client) Download(ctx context.Context, repo spec.Repo, sha, dest string) error {
	if !shaRE.MatchString(sha) {
		return fmt.Errorf("github: %q is not a commit sha", sha)
	}
	// The deadline must cover GetArchiveLink too: it talks to the transport
	// directly, so the API client's Timeout does not apply to it.
	ctx, cancel := context.WithTimeout(ctx, c.dlLimit)
	defer cancel()
	link, resp, err := c.gh.Repositories.GetArchiveLink(ctx, repo.Owner, repo.Name, gh.Tarball,
		&gh.RepositoryContentGetOptions{Ref: sha}, 0)
	if err != nil {
		return fmt.Errorf("github: archive link for %v@%s: %w", repo, sha[:7], notFound(resp, err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.String(), nil)
	if err != nil {
		return err
	}
	dl, err := c.download.Do(req)
	if err != nil {
		// The URL is pre-signed (token in the query): never put it in an error.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("github: download %v@%s: %w", repo, sha[:7], err)
	}
	defer dl.Body.Close()
	if dl.StatusCode == http.StatusNotFound { // the API redirects for any id
		return fmt.Errorf("github: download %v@%s: %w", repo, sha[:7], ErrNotFound)
	}
	if dl.StatusCode != http.StatusOK {
		return fmt.Errorf("github: download %v@%s: %s", repo, sha[:7], dl.Status)
	}
	if err := ExtractTarGz(dl.Body, dest, c.limits); err != nil {
		return fmt.Errorf("github: extract %v@%s: %w", repo, sha[:7], err)
	}
	return nil
}
