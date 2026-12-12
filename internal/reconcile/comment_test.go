package reconcile

import (
	"strings"
	"testing"

	"github.com/z-ph/previewd/internal/spec"
)

func TestCodeBlock(t *testing.T) {
	for name, tt := range map[string]struct{ in, want string }{
		"plain":       {"hi @everyone\n", "```text\nhi @everyone\n```"},
		"fence":       {"a ```` b", "`````text\na ```` b\n`````"},
		"ansi":        {"\x1b[31mred\x1b[0m\r\tx\x00", "```text\nred\tx\n```"},
		"invalid utf": {"a\xffb", "```text\na\uFFFDb\n```"},
	} {
		if got := codeBlock(tt.in); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
	long := codeBlock(strings.Repeat("é", maxErrorText) + "THE END")
	if len(long) > maxErrorText+50 || !strings.Contains(long, "THE END") || strings.ContainsRune(long, '\uFFFD') {
		t.Errorf("long text: %d bytes", len(long))
	}
}

func TestErrorsAreRedacted(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.Redact = []string{"/var/lib/previewd"} })
	w.gh.set(labeled(ref, sha1))
	w.backend.UpErr = &stepError{what: "open " + w.opts.WorkDir + "/x", err: &stepError{what: "/var/lib/previewd/compose", err: errText("no")}}
	if err := w.sync(request{}); err == nil {
		t.Fatal("no error")
	}
	p := w.wantStatus(spec.StatusFailed)
	if want := "deploy failed: open …/x: …/compose: no"; p.Error != want || !strings.Contains(w.gh.last(), want) {
		t.Errorf("error %q, comment %q", p.Error, w.gh.last())
	}
}

type errText string

func (e errText) Error() string { return string(e) }
