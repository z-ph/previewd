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
	if r, err := ParseRepo("Z-PH/PreviewD"); err != nil || r.String() != "z-ph/previewd" {
		t.Errorf("not normalised: %v, %v", r, err)
	}
	for _, bad := range []string{"", "a", "a/", "/b", "a/b/c"} {
		if _, err := ParseRepo(bad); err == nil {
			t.Errorf("ParseRepo(%q) succeeded", bad)
		}
	}
}

func TestParsePRRef(t *testing.T) {
	ref, err := ParsePRRef("Acme/App#12")
	if err != nil || ref.String() != "acme/app#12" {
		t.Fatalf("got %v, %v", ref, err)
	}
	for _, bad := range []string{"", "12", "acme/app", "acme/app#", "acme/app#0", "acme/app#-1", "acme#1", "acme/app#1x"} {
		if _, err := ParsePRRef(bad); err == nil {
			t.Errorf("ParsePRRef(%q) succeeded", bad)
		}
	}
}

func TestPRRefNames(t *testing.T) {
	ref := PRRef{Repo: Repo{"z-ph", "previewd"}, Number: 12}
	h := ref.Repo.hash()
	if len(h) != 8 {
		t.Fatalf("hash %q", h)
	}
	if got, want := ref.Project(), "z-ph-previewd-"+h+"-pr-12"; got != want {
		t.Errorf("Project() = %q, want %q", got, want)
	}
	if got, want := ref.Host("Preview.Example.com."), "pr-12-previewd-"+h+".preview.example.com"; got != want {
		t.Errorf("Host() = %q, want %q", got, want)
	}
	if got := (PRRef{Repo{"Acme.Corp", "My_App"}, 3}).Project(); !strings.HasPrefix(got, "acme-corp-my-app-") {
		t.Errorf("Project() = %q", got)
	}
	if got := (PRRef{Repo{"-x-", "..."}, 1}).Host("d"); !strings.HasPrefix(got, "pr-1-x-") {
		t.Errorf("Host() = %q", got)
	}
	if got := (PRRef{Repo{"o", "r"}, 7}).String(); got != "o/r#7" {
		t.Errorf("String() = %q", got)
	}
}

func TestNamesDistinguishRepos(t *testing.T) {
	// Pairs whose readable parts collide after sanitising.
	pairs := [][2]Repo{
		{{"foo-bar", "baz"}, {"foo", "bar-baz"}},
		{{"o", "my.app"}, {"o", "my_app"}},
		{{"alice", "app"}, {"bob", "app"}},
	}
	for _, p := range pairs {
		a, b := PRRef{Repo: p[0], Number: 1}, PRRef{Repo: p[1], Number: 1}
		if a.Project() == b.Project() {
			t.Errorf("Project collision: %v and %v -> %q", a, b, a.Project())
		}
		if a.Host("d") == b.Host("d") {
			t.Errorf("Host collision: %v and %v -> %q", a, b, a.Host("d"))
		}
	}
	// GitHub names are case-insensitive: same repository, same names.
	a, b := PRRef{Repo{"Z-PH", "PreviewD"}, 1}, PRRef{Repo{"z-ph", "previewd"}, 1}
	if a.Project() != b.Project() || a.Host("d") != b.Host("d") {
		t.Errorf("case changed names: %q/%q vs %q/%q", a.Project(), a.Host("d"), b.Project(), b.Host("d"))
	}
}

func TestNormalizeHost(t *testing.T) {
	if got := NormalizeHost(" PR-1-App.Example.COM. "); got != "pr-1-app.example.com" {
		t.Fatalf("NormalizeHost = %q", got)
	}
}

func TestHostLabelLimit(t *testing.T) {
	for _, name := range []string{strings.Repeat("a", 70) + "-b", strings.Repeat("a", 44) + "-bbbbbbb"} {
		ref := PRRef{Repo: Repo{"o", name}, Number: 12345}
		label, _, _ := strings.Cut(ref.Host("example.com"), ".")
		if len(label) > 63 || !strings.HasPrefix(label, "pr-12345-") || strings.Contains(label, "--") {
			t.Errorf("label %q (len %d)", label, len(label))
		}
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
	for _, s := range []Status{StatusDeploying, StatusReady, StatusFailed, StatusDeleting, StatusBlocked} {
		if !s.Valid() {
			t.Errorf("%q not valid", s)
		}
	}
	if Status("bogus").Valid() {
		t.Error("bogus status valid")
	}
}

func TestFromFork(t *testing.T) {
	base := Repo{"z-ph", "previewd"}
	pr := PullRequest{Ref: PRRef{Repo: base, Number: 1}, HeadRepo: Repo{"Z-PH", "PreviewD"}}
	if pr.FromFork() {
		t.Fatal("same repository (different case) reported as fork")
	}
	pr.HeadRepo = Repo{"mallory", "previewd"}
	if !pr.FromFork() {
		t.Fatal("fork not detected")
	}
	pr.HeadRepo = Repo{}
	if !pr.FromFork() {
		t.Fatal("deleted head repository must count as fork")
	}
}
