package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Repo identifies a repository.
type Repo struct {
	Owner string
	Name  string
}

// String returns "owner/name".
func (r Repo) String() string { return r.Owner + "/" + r.Name }

// nameRE matches what GitHub allows in names of accounts and repositories.
var nameRE = regexp.MustCompile(`^[a-z0-9._-]{1,100}$`)

// ParseRepo parses "owner/name". GitHub names are case-insensitive; the
// result is lower-cased so that one repository has one identity.
func ParseRepo(s string) (Repo, error) {
	owner, name, _ := strings.Cut(strings.ToLower(s), "/")
	if !nameRE.MatchString(owner) || !nameRE.MatchString(name) {
		return Repo{}, fmt.Errorf("invalid repository %q: want owner/name", s)
	}
	return Repo{Owner: owner, Name: name}, nil
}

// PRRef identifies one pull request.
type PRRef struct {
	Repo   Repo
	Number int
}

// String returns "owner/name#n".
func (p PRRef) String() string { return p.Repo.String() + "#" + strconv.Itoa(p.Number) }

// ParsePRRef parses "owner/name#n".
func ParsePRRef(s string) (PRRef, error) {
	repo, number, _ := strings.Cut(s, "#")
	r, err := ParseRepo(repo)
	n, nerr := strconv.Atoi(number)
	if err != nil || nerr != nil || n <= 0 {
		return PRRef{}, fmt.Errorf("invalid pull request %q: want owner/name#number", s)
	}
	return PRRef{Repo: r, Number: n}, nil
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ValidCommit reports whether sha is a complete commit id.
func ValidCommit(sha string) bool { return commitRE.MatchString(sha) }

// Project returns the compose project name for the pull request:
// "<owner>-<repo>-<hash>-pr-<n>", lower-cased and restricted to the
// characters compose accepts ([a-z0-9-]). The readable part is lossy
// ("foo-bar/baz" and "foo/bar-baz" read the same), so it carries a short hash
// of the repository's identity.
func (p PRRef) Project() string {
	return sanitize(p.Repo.Owner+"-"+p.Repo.Name, '-', 180) + "-" + p.Repo.hash() + "-pr-" + strconv.Itoa(p.Number)
}

// Host returns the preview host name "pr-<n>-<repo>-<hash>.<domain>", where
// hash identifies the repository including its owner, so alice/app#1 and
// bob/app#1 get different hosts. The first DNS label is limited to 63
// characters, so long repository names are truncated.
func (p PRRef) Host(domain string) string {
	prefix := "pr-" + strconv.Itoa(p.Number) + "-"
	suffix := "-" + p.Repo.hash()
	name := sanitize(p.Repo.Name, '-', 63-len(prefix)-len(suffix))
	return prefix + name + suffix + "." + NormalizeHost(domain)
}

// NormalizeHost lower-cases a host name and strips a trailing dot, the form
// previewd stores and compares hosts in.
func NormalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// hash is a short, stable identifier of the repository. GitHub owner and
// repository names are case-insensitive, so it hashes the lower-cased name.
func (r Repo) hash() string {
	sum := sha256.Sum256([]byte(strings.ToLower(r.String())))
	return hex.EncodeToString(sum[:4])
}

// sanitize lower-cases s, maps every character outside [a-z0-9] to sep,
// collapses runs of sep, trims sep from both ends and cuts to max bytes.
func sanitize(s string, sep byte, maxLen int) string {
	var b strings.Builder
	lastSep := true // suppress a leading separator
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastSep = false
		case !lastSep:
			b.WriteByte(sep)
			lastSep = true
		}
	}
	out := b.String()
	if len(out) > maxLen {
		out = out[:maxLen]
	}
	out = strings.Trim(out, string(sep))
	if out == "" {
		return "x"
	}
	return out
}

// Status is the lifecycle state of a preview.
type Status string

// Preview states.
const (
	StatusDeploying Status = "deploying" // build and start in progress
	StatusReady     Status = "ready"     // running and served
	StatusFailed    Status = "failed"    // last deploy failed, see Preview.Error
	StatusDeleting  Status = "deleting"  // teardown in progress
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusDeploying, StatusReady, StatusFailed, StatusDeleting:
		return true
	}
	return false
}

// Endpoint is the service and container port a preview is reachable on.
type Endpoint struct {
	Service string
	Port    int
}

// Preview is the actual state previewd keeps for one pull request.
type Preview struct {
	Ref      PRRef
	HeadSHA  string // commit currently deployed or being deployed
	Status   Status
	Host     string // e.g. pr-12-app.preview.example.com, empty while it holds no resources
	URL      string // e.g. https://pr-12-app.preview.example.com
	Upstream string // "host:port" that serves Host, empty while nothing does
	Error    string // why it failed, empty when healthy
	// Initialized is set once the init hook has run on the current volumes.
	Initialized bool
	PushedAt    time.Time // when the sources of HeadSHA arrived
	CreatedAt   time.Time
	UpdatedAt   time.Time
}
