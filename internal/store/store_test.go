package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func open(t *testing.T, path string, opts ...Option) *Store {
	t.Helper()
	s, err := Open(context.Background(), path, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var ref = spec.PRRef{Repo: spec.Repo{Owner: "o", Name: "app"}, Number: 7}

func TestPutGetDelete(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	s := open(t, ":memory:", WithClock(c.now))

	if _, err := s.Get(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get on empty store: %v", err)
	}

	p := spec.Preview{Ref: ref, HeadSHA: "abc", Status: spec.StatusDeploying, Host: "pr-7-app.example.com"}
	got, err := s.Put(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if !got.CreatedAt.Equal(c.t) || !got.UpdatedAt.Equal(c.t) {
		t.Fatalf("timestamps on insert: %+v", got)
	}

	c.t = c.t.Add(time.Minute)
	p.Status, p.URL, p.CommentID, p.HeadSHA = spec.StatusReady, "https://pr-7-app.example.com", 42, "def"
	p.ApprovedSHA, p.Initialized, p.Upstream, p.Retry = "def", true, "pv-1:80", true
	if _, err := s.Put(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	want := p
	want.CreatedAt = c.t.Add(-time.Minute)
	want.UpdatedAt = c.t
	if got != want {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}

	if err := s.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete: %v", err)
	}
	if err := s.Delete(ctx, ref); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

func TestPutRejectsInvalidStatus(t *testing.T) {
	s := open(t, ":memory:")
	if _, err := s.Put(context.Background(), spec.Preview{Ref: ref, Status: "bogus"}); err == nil {
		t.Fatal("Put accepted an invalid status")
	}
}

func TestListAndByHost(t *testing.T) {
	ctx := context.Background()
	s := open(t, ":memory:")

	if list, err := s.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("empty list: %v, %v", list, err)
	}
	for _, r := range []spec.PRRef{
		{Repo: spec.Repo{Owner: "o", Name: "b"}, Number: 2},
		{Repo: spec.Repo{Owner: "o", Name: "a"}, Number: 10},
		{Repo: spec.Repo{Owner: "o", Name: "a"}, Number: 9},
	} {
		if _, err := s.Put(ctx, spec.Preview{Ref: r, Status: spec.StatusReady, Host: fmt.Sprintf("pr-%d-%s.example.com", r.Number, r.Repo.Name)}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range list {
		got = append(got, p.Ref.String())
	}
	if strings.Join(got, " ") != "o/a#9 o/a#10 o/b#2" {
		t.Fatalf("order = %q", got)
	}

	for host, want := range map[string]bool{
		"pr-9-a.example.com":  true,
		"pr-2-b.example.com":  true,
		"pr-3-b.example.com":  false,
		"":                    false,
		"evil.example.com":    false,
		"pr-10-a.example.com": true,
		"PR-9-A.Example.com.": true,
	} {
		p, err := s.ByHost(ctx, host)
		if want && (err != nil || p.Host != spec.NormalizeHost(host)) || !want && !errors.Is(err, ErrNotFound) {
			t.Errorf("ByHost(%q) = %+v, %v; want found = %v", host, p, err, want)
		}
	}
}

func TestReopenKeepsDataAndSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "previewd.db")

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, spec.Preview{Ref: ref, Status: spec.StatusFailed, Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open(t, path) // migrations must be idempotent
	p, err := s.Get(ctx, ref)
	if err != nil || p.Error != "boom" {
		t.Fatalf("after reopen: %+v, %v", p, err)
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "previewd.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("Open = %v, want schema-too-new error", err)
	}
}

func TestOpenBadPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-dir", "previewd.db")
	if _, err := Open(context.Background(), path); err == nil {
		t.Fatal("Open in a missing directory succeeded")
	}
}

func TestClosedStoreErrors(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := s.Get(ctx, ref); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Get: %v", err)
	}
	if _, err := s.Put(ctx, spec.Preview{Ref: ref, Status: spec.StatusReady}); err == nil {
		t.Error("Put succeeded")
	}
	if err := s.Delete(ctx, ref); err == nil {
		t.Error("Delete succeeded")
	}
	if _, err := s.List(ctx); err == nil {
		t.Error("List succeeded")
	}
	if _, err := s.ByHost(ctx, "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("ByHost: %v", err)
	}
}

func TestConcurrentPuts(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "previewd.db"))
	var wg sync.WaitGroup
	for i := 1; i <= 20; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			r := spec.PRRef{Repo: ref.Repo, Number: n}
			if _, err := s.Put(ctx, spec.Preview{Ref: r, Status: spec.StatusDeploying}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if list, err := s.List(ctx); err != nil || len(list) != 20 {
		t.Fatalf("list: %d, %v", len(list), err)
	}
}

func TestHostIsUniqueAndNormalised(t *testing.T) {
	ctx := context.Background()
	s := open(t, ":memory:")
	other := spec.PRRef{Repo: ref.Repo, Number: ref.Number + 1}

	p, err := s.Put(ctx, spec.Preview{Ref: ref, Status: spec.StatusReady, Host: "PR-7-App.Example.com."})
	if err != nil {
		t.Fatal(err)
	}
	if p.Host != "pr-7-app.example.com" {
		t.Fatalf("stored host %q", p.Host)
	}
	if _, err := s.Put(ctx, spec.Preview{Ref: other, Status: spec.StatusReady, Host: "pr-7-app.example.com"}); err == nil {
		t.Fatal("two previews got the same host")
	}
	// Empty hosts are not unique.
	for _, r := range []spec.PRRef{other, {Repo: ref.Repo, Number: 99}} {
		if _, err := s.Put(ctx, spec.Preview{Ref: r, Status: spec.StatusDeploying}); err != nil {
			t.Fatal(err)
		}
	}
	// Re-putting the same preview with its own host is fine.
	if _, err := s.Put(ctx, p); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateFromVersion1(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "previewd.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(migrations[0] + `
		INSERT INTO previews (owner, repo, number, status, created_at, updated_at) VALUES ('o', 'app', 7, 'ready', 1, 2);
		PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	p, err := s.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != spec.StatusReady || p.ApprovedSHA != "" || p.Initialized || p.Upstream != "" || p.Retry {
		t.Fatalf("migrated row = %+v", p)
	}
}
