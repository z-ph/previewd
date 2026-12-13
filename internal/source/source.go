// Package source keeps the source archives that clients upload, one per
// preview, and unpacks them. An archive stays until its preview goes away, so
// that a deployment can be repeated without asking the client again.
//
// Adapter layer: may import spec only.
package source

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/z-ph/previewd/internal/spec"
)

// ErrMissing is returned when the archive of a commit is not there.
var ErrMissing = errors.New("source archive is gone")

// incoming holds uploads in progress. No project name starts with a dot.
const incoming = ".incoming"

// Dir is a directory of source archives. It is safe for concurrent use on
// different previews; callers serialise calls for the same preview.
type Dir struct {
	path   string
	limits Limits
}

// Open prepares the directory at path, which belongs to one process, and
// deletes uploads that an earlier process did not finish.
func Open(path string, limits Limits) (*Dir, error) {
	in := filepath.Join(path, incoming)
	if err := os.RemoveAll(in); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(in, 0o700); err != nil {
		return nil, err
	}
	return &Dir{path: path, limits: limits}, nil
}

// Archive is an upload that no preview owns yet. Pass it to Keep or Discard.
type Archive struct{ path string }

// Receive saves r. The caller bounds its size.
func (d *Dir) Receive(r io.Reader) (Archive, error) {
	f, err := os.CreateTemp(filepath.Join(d.path, incoming), "*.tar.gz")
	if err != nil {
		return Archive{}, err
	}
	a := Archive{f.Name()}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return Archive{}, errors.Join(err, d.Discard(a))
	}
	return a, nil
}

// Discard deletes a. It does nothing after Keep.
func (d *Dir) Discard(a Archive) error {
	if err := os.Remove(a.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Dir) dir(ref spec.PRRef) string { return filepath.Join(d.path, ref.Project()) }

func (d *Dir) file(ref spec.PRRef, sha string) string {
	return filepath.Join(d.dir(ref), sha+".tar.gz")
}

// Keep makes a the sources of ref at commit sha. Those of other commits stay
// until Prune, so that there is no moment without the sources of the commit on
// record.
func (d *Dir) Keep(ref spec.PRRef, sha string, a Archive) error {
	if err := os.MkdirAll(d.dir(ref), 0o700); err != nil {
		return err
	}
	return os.Rename(a.path, d.file(ref, sha))
}

// Prune deletes the sources of ref at commits other than sha.
func (d *Dir) Prune(ref spec.PRRef, sha string) error {
	return deleteExcept(d.dir(ref), filepath.Base(d.file(ref, sha)))
}

// DeleteExcept deletes the sources of all previews but refs.
func (d *Dir) DeleteExcept(refs []spec.PRRef) error {
	keep := []string{incoming}
	for _, ref := range refs {
		keep = append(keep, ref.Project())
	}
	return deleteExcept(d.path, keep...)
}

func deleteExcept(dir string, keep ...string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !slices.Contains(keep, e.Name()) {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// Extract unpacks the sources of ref at commit sha into dest, which must not
// exist yet. It returns ErrMissing or ErrRejected if trying again is useless.
// On error dest may be partially filled; the caller removes it.
func (d *Dir) Extract(ref spec.PRRef, sha, dest string) error {
	f, err := os.Open(d.file(ref, sha))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err := extractTarGz(f, dest, d.limits); err != nil {
		return fmt.Errorf("extract sources: %w", err)
	}
	return nil
}

// Delete removes the sources of ref, if there are any.
func (d *Dir) Delete(ref spec.PRRef) error { return os.RemoveAll(d.dir(ref)) }
