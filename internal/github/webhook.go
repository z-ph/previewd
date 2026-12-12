package github

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	gh "github.com/google/go-github/v93/github"

	"github.com/z-ph/previewd/internal/spec"
)

// ErrSignature means the webhook was not signed with the shared secret.
var ErrSignature = errors.New("webhook signature mismatch")

// ApproveCommand is what a maintainer comments, followed by a commit id, to
// approve a commit from a fork.
const ApproveCommand = "/preview"

// approveComment matches a comment that consists of the command alone.
// previewd's own comments quote the command, and they are written by the
// owner of the token, who may approve. The id must be complete: for a short
// one, the author of a fork can make a second commit that also matches.
var approveComment = regexp.MustCompile(`^` + ApproveCommand + `[ \t]+([0-9a-fA-F]{40})$`)

// ParseWebhook verifies a webhook delivery (X-Hub-Signature-256, compared in
// constant time) and converts pull_request events, and comments that approve a
// commit, into a spec.Event. ok is false for everything else (ping, push,
// other comments, ...), which callers acknowledge and ignore. The caller bounds the body size.
func ParseWebhook(header http.Header, body, secret []byte) (ev spec.Event, ok bool, err error) {
	if len(secret) == 0 {
		return spec.Event{}, false, errors.New("webhook secret is not configured")
	}
	sig := header.Get("X-Hub-Signature-256")
	if !strings.HasPrefix(sig, "sha256=") {
		return spec.Event{}, false, ErrSignature
	}
	if err := gh.ValidateSignature(sig, body, secret); err != nil {
		return spec.Event{}, false, ErrSignature
	}
	kind := header.Get("X-GitHub-Event")
	if kind != "pull_request" && kind != "issue_comment" {
		return spec.Event{}, false, nil
	}
	payload, err := gh.ParseWebHook(kind, body)
	if err != nil {
		return spec.Event{}, false, fmt.Errorf("parse %s event: %w", kind, err)
	}
	if c, isComment := payload.(*gh.IssueCommentEvent); isComment {
		ev, ok := approval(c)
		ev.DeliveryID = header.Get("X-GitHub-Delivery")
		return ev, ok, nil
	}
	e, _ := payload.(*gh.PullRequestEvent)
	if e == nil || e.PullRequest == nil || e.Repo == nil {
		return spec.Event{}, false, errors.New("pull_request event without pull request or repository")
	}
	repo := spec.Repo{Owner: e.Repo.GetOwner().GetLogin(), Name: e.Repo.GetName()}
	return spec.Event{
		DeliveryID:   header.Get("X-GitHub-Delivery"),
		Action:       e.GetAction(),
		Label:        e.GetLabel().GetName(),
		Sender:       e.GetSender().GetLogin(),
		SenderIsUser: e.GetSender().GetType() == "User",
		PR:           toSpec(repo, e.PullRequest),
	}, true, nil
}

// approval converts a new pull request comment that is an approval. GitHub
// describes the pull request as an issue there, without its head.
func approval(e *gh.IssueCommentEvent) (spec.Event, bool) {
	command := approveComment.FindStringSubmatch(strings.TrimSpace(e.GetComment().GetBody()))
	if e.GetAction() != "created" || command == nil || e.Issue == nil || !e.Issue.IsPullRequest() || e.Repo == nil {
		return spec.Event{}, false
	}
	repo := spec.Repo{Owner: e.Repo.GetOwner().GetLogin(), Name: e.Repo.GetName()}
	pr := spec.PullRequest{Ref: spec.PRRef{Repo: repo, Number: e.Issue.GetNumber()}, Open: e.Issue.GetState() == "open"}
	for _, l := range e.Issue.Labels {
		pr.Labels = append(pr.Labels, l.GetName())
	}
	return spec.Event{
		Action:       "approve",
		Approve:      strings.ToLower(command[1]),
		Sender:       e.GetSender().GetLogin(),
		SenderIsUser: e.GetSender().GetType() == "User",
		PR:           pr,
	}, true
}
