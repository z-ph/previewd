package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
)

var repo = spec.Repo{Owner: "o", Name: "r"}
var ref = spec.PRRef{Repo: repo, Number: 1}

const sha = "0123456789abcdef0123456789abcdef01234567"

// fakeGitHub serves the REST endpoints previewd uses.
type fakeGitHub struct {
	mu       sync.Mutex
	comments map[int64]map[string]any
	nextID   int64
	requests []string
	tarball  []byte
	dlDelay  time.Duration
	apiDelay time.Duration // before answering with the archive link
	srv      *httptest.Server
}

func newFake(t *testing.T) (*fakeGitHub, *Client) {
	t.Helper()
	f := &fakeGitHub{comments: map[int64]map[string]any{}, nextID: 100}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	c, err := New(Options{Token: "t0ken", BaseURL: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	c.pageSize = 2
	return f, c
}

func pr(n int, state, headOwner string, labels ...string) map[string]any {
	ls := []map[string]any{}
	for _, l := range labels {
		ls = append(ls, map[string]any{"name": l})
	}
	head := map[string]any{"sha": fmt.Sprintf("%040d", n)}
	if headOwner != "" {
		head["repo"] = map[string]any{"name": "r", "owner": map[string]any{"login": headOwner}}
	}
	return map[string]any{"number": n, "state": state, "head": head, "labels": ls}
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if strings.HasPrefix(r.URL.Path, "/dl/") {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "token sent to the download host", http.StatusBadRequest)
			return
		}
	} else if r.Header.Get("Authorization") != "Bearer t0ken" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	page := r.URL.Query().Get("page")
	link := func(next string) {
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=%s>; rel="next"`, f.srv.URL, r.URL.Path, next))
	}
	writeJSON := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/pulls/1":
		writeJSON(pr(1, "open", "mallory", "preview"))
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/pulls":
		if page == "" {
			link("2")
			writeJSON([]any{pr(1, "open", "o", "Preview"), pr(2, "open", "o", "bug")})
			return
		}
		writeJSON([]any{pr(3, "open", "o", "preview", "x")})
	case r.Method == "GET" && r.URL.Path == "/user":
		writeJSON(map[string]any{"login": "previewd-bot"})
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/1/labels/"):
		if strings.HasSuffix(r.URL.Path, "/missing") {
			http.Error(w, `{"message":"Label does not exist"}`, http.StatusNotFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/boom") {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
			return
		}
		writeJSON([]any{})
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/1/comments":
		var list []any
		for id, c := range f.comments {
			list = append(list, map[string]any{"id": id, "body": c["body"], "user": map[string]any{"login": c["login"]}})
		}
		if page == "" {
			link("2")
			writeJSON([]any{map[string]any{"id": 1, "body": "hello", "user": map[string]any{"login": "alice"}}})
			return
		}
		writeJSON(list)
	case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues/1/comments":
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		f.nextID++
		f.comments[f.nextID] = map[string]any{"body": req["body"], "login": "previewd-bot"}
		writeJSON(map[string]any{"id": f.nextID})
	case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/comments/"):
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues/comments/"), 10, 64)
		c, ok := f.comments[id]
		if err != nil || !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		c["body"] = req["body"]
		writeJSON(map[string]any{"id": id})
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/"):
		permission, ok := map[string]string{"ann": "admin", "will": "write", "rita": "read", "nora": "none"}[strings.Split(r.URL.Path, "/")[5]]
		switch {
		case ok && strings.HasSuffix(r.URL.Path, "/permission"):
			writeJSON(map[string]any{"permission": permission})
		case strings.Contains(r.URL.Path, "stranger"):
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		default:
			http.Error(w, `{"message":"oops"}`, http.StatusInternalServerError)
		}
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/tarball/"+sha:
		time.Sleep(f.apiDelay)
		http.Redirect(w, r, f.srv.URL+"/dl/archive.tgz?token=SECRET", http.StatusFound)
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/tarball/"+strings.Repeat("f", 40):
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/tarball/"+strings.Repeat("e", 40):
		http.Redirect(w, r, "http://127.0.0.1:1/dl/x.tgz?token=SECRET", http.StatusFound)
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/tarball/"+strings.Repeat("d", 40):
		http.Redirect(w, r, f.srv.URL+"/dl/gone?token=SECRET", http.StatusFound)
	case r.Method == "GET" && r.URL.Path == "/dl/archive.tgz":
		time.Sleep(f.dlDelay)
		_, _ = w.Write(f.tarball)
	default:
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

func TestNew(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("missing token accepted")
	}
	if _, err := New(Options{Token: "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestPullRequest(t *testing.T) {
	_, c := newFake(t)
	got, err := c.PullRequest(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != ref || !got.Open || got.HeadSHA != fmt.Sprintf("%040d", 1) || !got.FromFork() || !got.HasLabel("preview") {
		t.Fatalf("got %+v", got)
	}
	_, err = c.PullRequest(context.Background(), spec.PRRef{Repo: repo, Number: 9})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing PR: %v", err)
	}
}

func TestCanWrite(t *testing.T) {
	_, c := newFake(t)
	for user, want := range map[string]bool{"ann": true, "will": true, "rita": false, "nora": false, "stranger": false} {
		if got, err := c.CanWrite(context.Background(), repo, user); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %v", user, got, err, want)
		}
	}
	if ok, err := c.CanWrite(context.Background(), repo, "broken"); err == nil || ok {
		t.Errorf("server error: %v, %v", ok, err)
	}
}

func TestListLabeled(t *testing.T) {
	_, c := newFake(t)
	prs, err := c.ListLabeled(context.Background(), repo, "preview")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 2 || prs[0].Ref.Number != 1 || prs[1].Ref.Number != 3 || prs[0].FromFork() {
		t.Fatalf("got %+v", prs)
	}
	if _, err := c.ListLabeled(context.Background(), spec.Repo{Owner: "x", Name: "y"}, "preview"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing repo: %v", err)
	}
}

func TestRemoveLabel(t *testing.T) {
	_, c := newFake(t)
	ctx := context.Background()
	if err := c.RemoveLabel(ctx, ref, "preview"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveLabel(ctx, ref, "missing"); err != nil {
		t.Fatalf("missing label: %v", err)
	}
	if err := c.RemoveLabel(ctx, ref, "boom"); err == nil {
		t.Fatal("server error swallowed")
	}
}

func TestUpsertComment(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()

	id, err := c.UpsertComment(ctx, ref, 0, "first")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.comments[id]["body"]; got != Marker+"\nfirst" {
		t.Fatalf("body %q", got)
	}
	if id2, err := c.UpsertComment(ctx, ref, id, "second"); err != nil || id2 != id {
		t.Fatalf("edit: %d %v", id2, err)
	}
	// State lost: previewd finds its own comment (marker + its login) again.
	if id3, err := c.UpsertComment(ctx, ref, 0, "third"); err != nil || id3 != id || len(f.comments) != 1 {
		t.Fatalf("rediscover: %d %v %d", id3, err, len(f.comments))
	}
	if f.comments[id]["body"] != Marker+"\nthird" {
		t.Fatalf("body %q", f.comments[id]["body"])
	}
	// Someone else's comment with the marker is not ours.
	f.comments[id]["login"] = "mallory"
	if id4, err := c.UpsertComment(ctx, ref, 0, "fourth"); err != nil || id4 == id {
		t.Fatalf("took over another user's comment: %d %v", id4, err)
	}
	// Our comment was deleted: create a new one.
	delete(f.comments, id)
	if id5, err := c.UpsertComment(ctx, ref, id, "fifth"); err != nil || id5 == id {
		t.Fatalf("recreate: %d %v", id5, err)
	}
	if _, err := c.UpsertComment(ctx, spec.PRRef{Repo: repo, Number: 9}, 0, "x"); err == nil {
		t.Fatal("comment on missing PR succeeded")
	}
}

func tarGz(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		h := h
		var data []byte
		if h.Typeflag == tar.TypeReg {
			data = []byte(h.Linkname) // content smuggled via Linkname for brevity
			h.Linkname = ""
			h.Size = int64(len(data))
		}
		if h.Mode == 0 && h.Typeflag != tar.TypeXGlobalHeader {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func file(name, content string) tar.Header {
	return tar.Header{Name: name, Typeflag: tar.TypeReg, Linkname: content}
}

func TestDownload(t *testing.T) {
	f, c := newFake(t)
	f.tarball = tarGz(t,
		tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": sha}},
		tar.Header{Name: "o-r-0123456/", Typeflag: tar.TypeDir, Mode: 0o755},
		file("o-r-0123456/.preview/compose.yml", "services: {}"),
	)
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "src")
	if err := c.Download(ctx, repo, sha, dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, ".preview", "compose.yml")); err != nil || string(b) != "services: {}" {
		t.Fatalf("extracted: %q %v", b, err)
	}

	for name, s := range map[string]string{
		"not a sha":   "main",
		"missing":     strings.Repeat("f", 40),
		"unreachable": strings.Repeat("e", 40),
		"gone":        strings.Repeat("d", 40),
	} {
		err := c.Download(ctx, repo, s, filepath.Join(t.TempDir(), "src"))
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: error leaks the signed URL: %v", name, err)
		}
		if missing := name == "missing" || name == "gone"; errors.Is(err, ErrNotFound) != missing {
			t.Errorf("%s: is ErrNotFound = %v: %v", name, !missing, err)
		}
	}
	f.tarball = []byte("not gzip")
	if err := c.Download(ctx, repo, sha, filepath.Join(t.TempDir(), "src")); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("a garbled download must fail and stay retryable: %v", err)
	}
}

func TestDownloadHasItsOwnTimeout(t *testing.T) {
	f, _ := newFake(t)
	f.tarball = tarGz(t, file("o-r-0123456/a", "x"))
	f.dlDelay = time.Second
	for name, tt := range map[string]struct {
		download time.Duration
		ok       bool
	}{
		"slower than an API call may be": {time.Minute, true},
		"too slow":                       {100 * time.Millisecond, false},
	} {
		c, err := New(Options{Token: "t0ken", BaseURL: f.srv.URL,
			HTTPClient: &http.Client{Timeout: 500 * time.Millisecond}, DownloadTimeout: tt.download})
		if err != nil {
			t.Fatal(err)
		}
		err = c.Download(context.Background(), repo, sha, filepath.Join(t.TempDir(), "src"))
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestDownloadBoundsArchiveLink(t *testing.T) {
	f, _ := newFake(t)
	f.apiDelay = time.Second
	c, err := New(Options{Token: "t0ken", BaseURL: f.srv.URL, DownloadTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	err = c.Download(context.Background(), repo, sha, filepath.Join(t.TempDir(), "src"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}
