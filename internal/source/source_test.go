package source

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/z-ph/previewd/internal/spec"
)

var ref = spec.PRRef{Repo: spec.Repo{Owner: "acme", Name: "app"}, Number: 1}

func TestDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sources")
	d, err := Open(path, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	receive := func(content string) Archive {
		t.Helper()
		a, err := d.Receive(bytes.NewReader(tarGz(t, file("top/f", content))))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	extract := func(sha string) error { return d.Extract(ref, sha, filepath.Join(t.TempDir(), "src")) }
	for _, sha := range []string{"one", "two"} {
		a := receive(sha)
		if err := d.Keep(ref, sha, a); err != nil {
			t.Fatal(err)
		}
		if err := d.Discard(a); err != nil {
			t.Errorf("discard after keep: %v", err)
		}
		dest := filepath.Join(t.TempDir(), "src")
		if err := d.Extract(ref, sha, dest); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dest, "f")); string(b) != sha {
			t.Errorf("extracted %q, want %q", b, sha)
		}
	}
	if err := extract("one"); err != nil {
		t.Errorf("replaced sources before Prune: %v", err)
	}
	if err := d.Prune(ref, "two"); err != nil {
		t.Fatal(err)
	}
	if err := extract("one"); !errors.Is(err, ErrMissing) {
		t.Errorf("replaced sources: %v", err)
	}
	other := spec.PRRef{Repo: ref.Repo, Number: 2}
	if err := d.Keep(other, "one", receive("one")); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExcept([]spec.PRRef{ref}); err != nil {
		t.Fatal(err)
	}
	if err := d.Extract(other, "one", filepath.Join(t.TempDir(), "src")); !errors.Is(err, ErrMissing) {
		t.Errorf("orphaned sources: %v", err)
	}

	uploads := func() int {
		entries, err := os.ReadDir(filepath.Join(path, incoming))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	cut := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := d.Receive(cut); !errors.Is(err, io.ErrUnexpectedEOF) || uploads() != 0 {
		t.Errorf("broken upload: %v, %d files left", err, uploads())
	}
	receive("crash")
	if d, err = Open(path, Limits{}); err != nil || uploads() != 0 {
		t.Errorf("reopen: %v, %d files left", err, uploads())
	}
	if err := d.Extract(ref, "two", filepath.Join(t.TempDir(), "src")); err != nil {
		t.Errorf("kept sources after reopening: %v", err)
	}
	for range 2 {
		if err := d.Delete(ref); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Extract(ref, "two", filepath.Join(t.TempDir(), "src")); !errors.Is(err, ErrMissing) {
		t.Errorf("deleted sources: %v", err)
	}
}
