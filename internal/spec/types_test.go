package spec

import (
	"strings"
	"testing"
)

func TestParseRepo(t *testing.T) {
	r, err := ParseRepo("z-ph/previewd")
	if err != nil || r != (Repo{Owner: "z-ph", Name: "previewd"}) || r.String() != "z-ph/previewd" {
		t.Fatalf("got %+v, %v", r, err)
	}
	for _, bad := range []string{"", "a", "a/", "/b", "a/b/c"} {
		if _, err := ParseRepo(bad); err == nil {
			t.Errorf("ParseRepo(%q) succeeded", bad)
		}
	}
}

func TestPRRefNames(t *testing.T) {
	tests := []struct {
		repo    Repo
		n       int
		project string
		host    string
	}{
		{Repo{"z-ph", "previewd"}, 12, "z-ph-previewd-pr-12", "pr-12-previewd.preview.example.com"},
		{Repo{"Acme.Corp", "My_App"}, 3, "acme-corp-my-app-pr-3", "pr-3-my-app.preview.example.com"},
		{Repo{"-x-", "..."}, 1, "x-pr-1", "pr-1-x.preview.example.com"},
	}
	for _, tt := range tests {
		ref := PRRef{Repo: tt.repo, Number: tt.n}
		if got := ref.Project(); got != tt.project {
			t.Errorf("%v.Project() = %q, want %q", ref, got, tt.project)
		}
		if got := ref.Host("Preview.Example.com."); got != tt.host {
			t.Errorf("%v.Host() = %q, want %q", ref, got, tt.host)
		}
	}
	if got := (PRRef{Repo{"o", "r"}, 7}).String(); got != "o/r#7" {
		t.Errorf("String() = %q", got)
	}
}

func TestHostLabelLimit(t *testing.T) {
	ref := PRRef{Repo: Repo{"o", strings.Repeat("a", 70) + "-b"}, Number: 12345}
	host := ref.Host("example.com")
	label, _, _ := strings.Cut(host, ".")
	if len(label) > 63 || !strings.HasPrefix(label, "pr-12345-") || strings.HasSuffix(label, "-") {
		t.Fatalf("label %q (len %d)", label, len(label))
	}
	// A cut that lands on a separator must not leave a trailing dash.
	ref = PRRef{Repo: Repo{"o", strings.Repeat("a", 53) + "-bbbb"}, Number: 1}
	label, _, _ = strings.Cut(ref.Host("example.com"), ".")
	if strings.HasSuffix(label, "-") || len(label) > 63 {
		t.Fatalf("label %q", label)
	}
}

func TestPullRequestWanted(t *testing.T) {
	pr := PullRequest{Open: true, Labels: []string{"bug", "Preview"}}
	if !pr.HasLabel("preview") || !pr.Wanted("preview") {
		t.Fatal("labeled open PR should be wanted")
	}
	if pr.Wanted("deploy") {
		t.Fatal("missing label should not be wanted")
	}
	pr.Open = false
	if pr.Wanted("preview") {
		t.Fatal("closed PR should not be wanted")
	}
}

func TestStatusValid(t *testing.T) {
	for _, s := range []Status{StatusDeploying, StatusReady, StatusFailed, StatusDeleting} {
		if !s.Valid() {
			t.Errorf("%q not valid", s)
		}
	}
	if Status("bogus").Valid() {
		t.Error("bogus status valid")
	}
}
