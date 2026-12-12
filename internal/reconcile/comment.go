package reconcile

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/spec"
)

const (
	deletedBody  = "🗑️ Preview deleted."
	maxErrorText = 4 << 10
)

func short(sha string) string { return sha[:min(len(sha), 7)] }

func (r *Reconciler) readyBody(p spec.Preview, pr spec.PullRequest) string {
	return fmt.Sprintf("✅ Preview of `%s` is ready: %s", short(p.HeadSHA), p.URL) + r.approvalHint(p, pr)
}

func (r *Reconciler) failedBody(p spec.Preview, pr spec.PullRequest) string {
	next := fmt.Sprintf("Push a fix, or remove and re-add the `%s` label to try this commit again.", r.o.Label)
	switch {
	case p.Retry:
		next = "previewd tries again by itself within a few minutes."
	case p.ApprovedSHA != "": // removing the label would discard the approval
		next = fmt.Sprintf("Somebody with write access can try this commit again by commenting `%s %s`. A fix is a new commit and needs its own approval.",
			github.ApproveCommand, p.ApprovedSHA)
	}
	return fmt.Sprintf("❌ Preview of `%s` failed.\n\n%s\n\n%s", short(p.HeadSHA), codeBlock(p.Error), next) + r.approvalHint(p, pr)
}

func (r *Reconciler) blockedBody(p spec.Preview, pr spec.PullRequest) string {
	return "⏸️ Not deployed: " + p.Error + "." + r.approvalHint(p, pr)
}

// approvalHint says how to approve the newest commit of a fork, or nothing if
// there is nothing to approve.
func (r *Reconciler) approvalHint(p spec.Preview, pr spec.PullRequest) string {
	if !r.o.AllowForks || pr.HeadSHA == "" || !pr.FromFork() || pr.HeadSHA == p.ApprovedSHA {
		return ""
	}
	return fmt.Sprintf("\n\nThe newest commit of this fork, `%s`, is not approved. If you have write access and reviewed that commit, run it by commenting:\n\n```text\n%s %s\n```",
		short(pr.HeadSHA), github.ApproveCommand, pr.HeadSHA)
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// codeBlock renders untrusted text (build output, compose errors) so that
// nothing in it is interpreted as Markdown or as a mention. It keeps the end,
// where the cause of a failure is.
func codeBlock(s string) string {
	s = ansiEscape.ReplaceAllString(s, "")
	s = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) && c != '\n' && c != '\t' {
			return -1
		}
		return c
	}, s)
	if over := len(s) - maxErrorText; over > 0 {
		s = "…" + strings.ToValidUTF8(s[over:], "")
	}
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	return fence + "text\n" + strings.TrimSpace(s) + "\n" + fence
}

// redact removes host paths from an error.
func (r *Reconciler) redact(s string) string {
	for _, path := range append([]string{r.o.WorkDir}, r.o.Redact...) {
		if path != "" {
			s = strings.ReplaceAll(s, path, "…")
		}
	}
	return s
}

// comment makes body previewd's comment on the pull request and remembers
// its id. A failure is logged, not returned: the preview itself is fine, and
// the next pass tries again.
func (r *Reconciler) comment(ctx context.Context, p *spec.Preview, body string) {
	r.memoryMu.Lock()
	same := r.said[p.Ref] == body
	r.memoryMu.Unlock()
	if same {
		return
	}
	id, err := r.o.GitHub.UpsertComment(ctx, p.Ref, p.CommentID, body)
	if err != nil {
		r.log.Warn("comment", "pr", p.Ref.String(), "err", err)
		return
	}
	r.memoryMu.Lock()
	r.said[p.Ref] = body
	r.memoryMu.Unlock()
	if id == p.CommentID {
		return
	}
	p.CommentID = id
	stored, err := r.o.Store.Put(ctx, *p)
	if err != nil {
		r.log.Warn("store comment id", "pr", p.Ref.String(), "err", err)
		return
	}
	*p = stored
}

func (r *Reconciler) forget(ref spec.PRRef) {
	r.memoryMu.Lock()
	defer r.memoryMu.Unlock()
	delete(r.said, ref)
	delete(r.revived, ref)
	delete(r.kept, ref)
}
