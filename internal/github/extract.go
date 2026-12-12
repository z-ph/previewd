package github

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ErrRejected marks an archive previewd refuses to extract. Unlike a broken
// download, trying the same commit again gives the same result.
var ErrRejected = errors.New("source archive rejected")

func rejectf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrRejected}, args...)...)
}

// ExtractLimits bound what a source archive may contain.
type ExtractLimits struct {
	MaxFiles int   // entries of any kind; default 100000
	MaxBytes int64 // total size of regular files; default 2 GiB
}

func (l ExtractLimits) withDefaults() ExtractLimits {
	if l.MaxFiles <= 0 {
		l.MaxFiles = 100_000
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = 2 << 30
	}
	return l
}

// ExtractTarGz extracts a GitHub source tarball into dest, which must not
// exist yet. The archive's single top-level directory is stripped. The
// archive is untrusted:
//   - every write goes through an os.Root on dest, so neither "../" names nor
//     previously extracted symbolic links can reach outside it;
//   - only directories, regular files and symbolic links whose target stays
//     inside the tree are accepted; hard links, devices and FIFOs fail;
//   - entry count, total size and the decompressed stream are bounded;
//   - permissions are normalised to 0644/0755 (no setuid, no world-write).
func ExtractTarGz(r io.Reader, dest string, limits ExtractLimits) error {
	limits = limits.withDefaults()
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer zr.Close()
	if err := os.Mkdir(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()

	// archive/tar consumes extended headers without returning them, so the
	// per-entry limits below cannot see them: cap the whole stream as well.
	overhead := int64(limits.MaxFiles)*entryOverhead + streamSlack
	tr := tar.NewReader(&cappedReader{r: zr, left: limits.MaxBytes + overhead})
	var files int
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return verifyLinks(dest)
		}
		if err != nil {
			return err
		}
		if files++; files > limits.MaxFiles {
			return rejectf("more than %d entries", limits.MaxFiles)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // GitHub's pax header carrying the commit id
		}
		name, err := entryName(h.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue // the top-level directory itself
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			// Compare before adding: a forged size could overflow total.
			if h.Size > limits.MaxBytes-total {
				return rejectf("larger than %d bytes", limits.MaxBytes)
			}
			total += h.Size
			if err := writeFile(root, name, h, tr); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := symlink(root, name, h.Linkname); err != nil {
				return err
			}
		default:
			return rejectf("entry %q: type %q is not allowed", name, h.Typeflag)
		}
	}
}

const (
	entryOverhead = 4 << 10  // headers, long path names and padding of one entry
	streamSlack   = 64 << 10 // global header and end-of-archive padding
)

var errStreamTooLarge = rejectf("too large when decompressed")

// cappedReader fails, rather than reporting EOF, once left bytes were read.
type cappedReader struct {
	r    io.Reader
	left int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errStreamTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// entryName strips the top-level directory and validates the rest.
func entryName(raw string) (string, error) {
	_, rest, _ := strings.Cut(strings.TrimPrefix(raw, "./"), "/")
	if rest == "" {
		return "", nil
	}
	clean := path.Clean(rest)
	if path.IsAbs(rest) || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsRune(rest, 0) || strings.Contains(rest, `\`) {
		return "", rejectf("entry %q: invalid path", raw)
	}
	return clean, nil
}

func writeFile(root *os.Root, name string, h *tar.Header, r io.Reader) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	mode := fs.FileMode(0o644)
	if h.FileInfo().Mode()&0o111 != 0 {
		mode = 0o755
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, h.Size); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func symlink(root *os.Root, name, target string) error {
	resolved := path.Clean(path.Join(path.Dir(name), target))
	if target == "" || path.IsAbs(target) || resolved == ".." || strings.HasPrefix(resolved, "../") {
		return rejectf("entry %q: symbolic link to %q leaves the repository", name, target)
	}
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return root.Symlink(target, name)
}

// verifyLinks resolves every symbolic link in the extracted tree. The
// lexical check in symlink cannot see through links created earlier (a -> .
// then a/l -> ../x), so this is the authoritative check: a link that
// resolves outside dest fails the extraction; a dangling or looping link is
// removed (nothing writes into the tree, so it can do no harm, but it is
// useless too).
func verifyLinks(dest string) error {
	realDest, err := filepath.EvalSymlinks(dest)
	if err != nil {
		return err
	}
	return filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return os.Remove(p)
		}
		rel, err := filepath.Rel(realDest, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			name, _ := filepath.Rel(dest, p)
			return rejectf("entry %q: symbolic link resolves outside the repository", filepath.ToSlash(name))
		}
		return nil
	})
}
