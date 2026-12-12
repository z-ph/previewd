package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func extract(t *testing.T, limits ExtractLimits, entries ...tar.Header) (string, error) {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "src")
	return dest, ExtractTarGz(bytes.NewReader(tarGz(t, entries...)), dest, limits)
}

func TestExtractOK(t *testing.T) {
	dest, err := extract(t, ExtractLimits{},
		tar.Header{Name: "top/", Typeflag: tar.TypeDir},
		file("top/a/b/c.txt", "hello"),
		tar.Header{Name: "top/run.sh", Typeflag: tar.TypeReg, Mode: 0o4777, Linkname: "#!/bin/sh"},
		tar.Header{Name: "top/link", Typeflag: tar.TypeSymlink, Linkname: "a/b/c.txt"},
		tar.Header{Name: "top/a/up", Typeflag: tar.TypeSymlink, Linkname: "../run.sh"},
		tar.Header{Name: "top/dangling", Typeflag: tar.TypeSymlink, Linkname: "nope"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "link")); string(b) != "hello" {
		t.Errorf("link reads %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(dest, "run.sh")); fi.Mode().Perm() != 0o755 || fi.Mode()&os.ModeSetuid != 0 {
		t.Errorf("run.sh mode %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Join(dest, "a", "b", "c.txt")); fi.Mode().Perm() != 0o644 {
		t.Errorf("c.txt mode %v", fi.Mode())
	}
	if _, err := os.Lstat(filepath.Join(dest, "dangling")); !os.IsNotExist(err) {
		t.Errorf("dangling link kept: %v", err)
	}
}

var globalHeader = tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": sha}}

func TestExtractRejects(t *testing.T) {
	outside := t.TempDir()
	tests := []struct {
		name    string
		entries []tar.Header
		limits  ExtractLimits
		want    string
	}{
		{"dot dot", []tar.Header{file("top/../../evil", "x")}, ExtractLimits{}, "invalid path"},
		{"absolute", []tar.Header{file("top//etc/x", "x")}, ExtractLimits{}, "invalid path"},
		{"backslash", []tar.Header{file(`top/a\..\..\x`, "x")}, ExtractLimits{}, "invalid path"},
		{"hard link", []tar.Header{file("top/a", "x"), {Name: "top/b", Typeflag: tar.TypeLink, Linkname: "top/a"}}, ExtractLimits{}, "not allowed"},
		{"device", []tar.Header{{Name: "top/dev", Typeflag: tar.TypeChar}}, ExtractLimits{}, "not allowed"},
		{"fifo", []tar.Header{{Name: "top/p", Typeflag: tar.TypeFifo}}, ExtractLimits{}, "not allowed"},
		{"absolute link", []tar.Header{{Name: "top/l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}}, ExtractLimits{}, "leaves the repository"},
		{"escaping link", []tar.Header{{Name: "top/a/l", Typeflag: tar.TypeSymlink, Linkname: "../../x"}}, ExtractLimits{}, "leaves the repository"},
		{"empty link", []tar.Header{{Name: "top/l", Typeflag: tar.TypeSymlink, Linkname: ""}}, ExtractLimits{}, "leaves the repository"},
		{"write through escaping link", []tar.Header{
			{Name: "top/d", Typeflag: tar.TypeSymlink, Linkname: "."},
			{Name: "top/d/l", Typeflag: tar.TypeSymlink, Linkname: "../" + filepath.Base(outside)},
		}, ExtractLimits{}, "resolves outside"},
		{"too many files", []tar.Header{file("top/a", ""), file("top/b", ""), file("top/c", "")}, ExtractLimits{MaxFiles: 2}, "more than 2 entries"},
		{"too large", []tar.Header{file("top/a", "12345"), file("top/b", "67890")}, ExtractLimits{MaxBytes: 8}, "larger than 8 bytes"},
		{"too many global headers", []tar.Header{globalHeader, globalHeader, globalHeader}, ExtractLimits{MaxFiles: 2}, "more than 2 entries"},
		{"huge metadata", []tar.Header{{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader,
			PAXRecords: map[string]string{"comment": strings.Repeat("x", 200<<10)}}}, ExtractLimits{MaxFiles: 2, MaxBytes: 8}, "too large when decompressed"},
		{"duplicate file", []tar.Header{file("top/a", "1"), file("top/a", "2")}, ExtractLimits{}, "exists"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Put the destination next to "outside" so the escape target exists.
			dest := filepath.Join(filepath.Dir(outside), "dest-"+strings.ReplaceAll(tt.name, " ", "-"))
			err := ExtractTarGz(bytes.NewReader(tarGz(t, tt.entries...)), dest, tt.limits)
			t.Cleanup(func() { os.RemoveAll(dest) })
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if permanent := tt.name != "duplicate file"; errors.Is(err, ErrRejected) != permanent {
				t.Errorf("rejected = %v, want %v: %v", !permanent, permanent, err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(dest), "evil")); err == nil {
				t.Fatal("file written outside dest")
			}
		})
	}
}

// A header may claim any size; the running total must not wrap around.
func TestExtractForgedSize(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "top/a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "top/b", Typeflag: tar.TypeReg, Mode: 0o644, Size: math.MaxInt64}); err != nil {
		t.Fatal(err)
	}
	zw.Close() // the claimed content never follows
	err := ExtractTarGz(&buf, filepath.Join(t.TempDir(), "src"), ExtractLimits{MaxBytes: 8})
	if err == nil || !strings.Contains(err.Error(), "larger than 8 bytes") {
		t.Fatalf("err = %v", err)
	}
}

func TestExtractDestMustNotExist(t *testing.T) {
	dest := t.TempDir()
	if err := ExtractTarGz(bytes.NewReader(tarGz(t, file("top/a", "x"))), dest, ExtractLimits{}); err == nil {
		t.Fatal("extracted into an existing directory")
	}
	if err := ExtractTarGz(strings.NewReader("junk"), filepath.Join(dest, "x"), ExtractLimits{}); err == nil {
		t.Fatal("junk accepted")
	}
}

func TestEntryName(t *testing.T) {
	for in, want := range map[string]string{
		"top":         "",
		"top/":        "",
		"./top/a/./b": "a/b",
		"top/a/../b":  "b",
		"top/a/b/":    "a/b",
	} {
		if got, err := entryName(in); err != nil || got != want {
			t.Errorf("entryName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
