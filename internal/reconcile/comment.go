package reconcile

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/z-ph/previewd/internal/spec"
)

const (
	deletedBody  = "🗑️ Preview deleted."
	maxErrorText = 4 << 10
)

func short(sha string) string { return sha[:min(len(sha), 7)] }

func (r *Reconciler) readyBody(p spec.Preview, pr spec.PullRequest) string {
	body := fmt.Sprintf("✅ Preview of `%s` is ready: %s", short(p.HeadSHA), p.URL)
	if pr.HeadSHA != p.HeadSHA {
		body += fmt.Sprintf("\n\nThe newer commit `%s` comes from a fork and is not deployed. Remove and re-add the `%s` label to approve it.",
			short(pr.HeadSHA), r.o.Label)
	}
	return body
}

func (r *Reconciler) failedBody(p spec.Preview) string {
	next := fmt.Sprintf("Push a fix, or remove and re-add the `%s` label to try this commit again.", r.o.Label)
	if p.Retry {
		next = "previewd tries again by itself within a few minutes."
	}
	return fmt.Sprintf("❌ Preview of `%s` failed.\n\n%s\n\n%s", short(p.HeadSHA), codeBlock(p.Error), next)
}

func blockedBody(p spec.Preview) string { return "⏸️ Not deployed: " + p.Error + "." }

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
}
