package github

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v93/github"

	"github.com/z-ph/previewd/internal/spec"
)

// ErrSignature means the webhook was not signed with the shared secret.
var ErrSignature = errors.New("webhook signature mismatch")

// ParseWebhook verifies a webhook delivery (X-Hub-Signature-256, compared in
// constant time) and converts pull_request events into a spec.Event. ok is
// false for other events (ping, push, ...), which callers acknowledge and
// ignore. The caller bounds the body size.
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
	if kind != "pull_request" {
		return spec.Event{}, false, nil
	}
	payload, err := gh.ParseWebHook(kind, body)
	if err != nil {
		return spec.Event{}, false, fmt.Errorf("parse %s event: %w", kind, err)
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
