package atomicwrite

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// tempSuffix ends every temp file name, so leftovers can be found.
const tempSuffix = ".tmp"

// Writer writes files through an FS.
type Writer struct {
	fsys FS
}

// New returns a Writer on fsys. Use OS{} in production.
func New(fsys FS) *Writer {
	return &Writer{fsys: fsys}
}

// Replace atomically replaces path with data.
//
// The mode and, when possible, the owner of an existing target are kept;
// a new target gets perm. A target that is not a regular file (a symlink
// owned by another subsystem) is refused with ErrNotRegular. A crash at any
// point leaves either the old or the new content at path. On error the temp
// file is removed; an error wrapping ErrNotDurable means the new content is
// already in place.
func (w *Writer) Replace(path string, data []byte, perm fs.FileMode) (err error) {
	dir, base := filepath.Dir(path), filepath.Base(path)

	mode, owner, err := w.targetAttrs(path, perm)
	if err != nil {
		return err
	}

	tmp, err := w.fsys.CreateTemp(dir, TempPattern(base))
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", path, err)
	}
	tmpName := tmp.Name()

	defer func() {
		// Once the rename is done tmpName is cleared: the temp file no
		// longer exists and removing the name could hit an unrelated file.
		if err != nil && tmpName != "" {
			// Best effort: the original error is what matters.
			_ = w.fsys.Remove(tmpName)
		}
	}()

	if err := fillTemp(tmp, data, mode, owner); err != nil {
		return err
	}
	if err := w.fsys.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpName, path, err)
	}
	tmpName = ""
	if err := w.fsys.SyncDir(dir); err != nil {
		return fmt.Errorf("%w: sync dir after replacing %s: %w", ErrNotDurable, path, err)
	}

	return nil
}

// WriteInPlace truncates path and writes data with a single write call.
//
// It refuses a target that is not a regular file (ErrNotRegular) and never
// follows a symlink at path. Readers may observe an empty or partial
// file while it runs; use it only where Replace cannot work (bind mounts).
// A missing target is created with perm.
func (w *Writer) WriteInPlace(path string, data []byte, perm fs.FileMode) error {
	info, statErr := w.fsys.Lstat(path)
	created := errors.Is(statErr, fs.ErrNotExist)
	if statErr == nil && !info.Mode().IsRegular() {
		// A FIFO would block the open; a symlink belongs to someone else.
		// O_NOFOLLOW below still guards the race with a new symlink.
		return fmt.Errorf("write %s in place (%s): %w", path, info.Mode().Type(), ErrNotRegular)
	}

	// O_NONBLOCK: a FIFO swapped in after Lstat fails the open (ENXIO)
	// instead of blocking it; the type is then checked on the descriptor.
	// O_TRUNC does not apply to a FIFO, so nothing is lost before the check.
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	f, err := w.fsys.OpenFile(path, flags, perm)
	if err != nil {
		return fmt.Errorf("open %s for in-place write: %w", path, err)
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("stat %s: %w", path, err)
		}

		return fmt.Errorf("write %s in place (%s): %w", path, st.Mode().Type(), ErrNotRegular)
	}
	if err := fillInPlace(f, data, perm, created); err != nil {
		return err
	}
	if created {
		if err := w.fsys.SyncDir(filepath.Dir(path)); err != nil {
			return fmt.Errorf("%w: sync dir after creating %s: %w", ErrNotDurable, path, err)
		}
	}

	return nil
}

// RemoveStale deletes temp files that Replace left next to path after a
// crash, and returns their names.
func (w *Writer) RemoveStale(path string) ([]string, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)

	entries, err := w.fsys.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list %s for stale temp files: %w", dir, err)
	}

	prefix, _, _ := strings.Cut(TempPattern(base), "*")
	var removed []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, tempSuffix) {
			continue
		}
		full := filepath.Join(dir, name)
		if err := w.fsys.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("remove stale temp file %s: %w", full, err)
		}
		removed = append(removed, full)
	}

	return removed, nil
}

// TempPattern is the os.CreateTemp pattern Replace uses for base.
func TempPattern(base string) string {
	return "." + base + ".*" + tempSuffix
}

type fileOwner struct {
	uid, gid int
}

// targetAttrs returns the mode to give the new file and the owner to copy,
// if the target exists.
func (w *Writer) targetAttrs(path string, perm fs.FileMode) (fs.FileMode, *fileOwner, error) {
	info, err := w.fsys.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return perm, nil, nil
	case err != nil:
		return 0, nil, fmt.Errorf("stat %s: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		return 0, nil, fmt.Errorf("replace %s (%s): %w", path, info.Mode().Type(), ErrNotRegular)
	}

	var owner *fileOwner
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		owner = &fileOwner{uid: int(st.Uid), gid: int(st.Gid)}
	}

	return info.Mode().Perm(), owner, nil
}

// fillTemp writes data to tmp, sets its mode and owner, fsyncs and closes it.
func fillTemp(tmp File, data []byte, mode fs.FileMode, owner *fileOwner) error {
	name := tmp.Name()
	fail := func(step string, err error) error {
		// The step already failed; the close error adds nothing.
		_ = tmp.Close()

		return fmt.Errorf("%s %s: %w", step, name, err)
	}

	if err := writeAll(tmp, data); err != nil {
		return fail("write", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail("chmod", err)
	}
	if owner != nil {
		// Only root may chown; for anyone else the owner already matches or
		// cannot be changed, which is not a reason to fail the write.
		if err := tmp.Chown(owner.uid, owner.gid); err != nil && !errors.Is(err, syscall.EPERM) {
			return fail("chown", err)
		}
	}
	if err := tmp.Sync(); err != nil {
		return fail("sync", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}

	return nil
}

// fillInPlace writes data to an opened target, sets perm if it was just
// created, fsyncs and closes it.
func fillInPlace(f File, data []byte, perm fs.FileMode, created bool) error {
	path := f.Name()
	fail := func(step string, err error) error {
		// The step already failed; the close error adds nothing.
		_ = f.Close()

		return fmt.Errorf("%s %s: %w", step, path, err)
	}
	if err := writeAll(f, data); err != nil {
		return fail("write", err)
	}
	if created {
		// OpenFile applies the umask; a new file must get exactly perm.
		if err := f.Chmod(perm); err != nil {
			return fail("chmod", err)
		}
	}
	if err := f.Sync(); err != nil {
		return fail("sync", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}

	return nil
}

func writeAll(f File, data []byte) error {
	n, err := f.Write(data)
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller with the file name
	}
	if n != len(data) {
		return io.ErrShortWrite
	}

	return nil
}
