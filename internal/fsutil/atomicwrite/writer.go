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

const tempSuffix = ".tmp"

// Writer writes files through an FS.
type Writer struct {
	fsys FS
}

// New returns a Writer on fsys.
func New(fsys FS) *Writer {
	return &Writer{fsys: fsys}
}

// Replace keeps the mode and owner of an existing target. An error wrapping
// ErrNotDurable means the new content is already in place.
func (w *Writer) Replace(path string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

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
		// After the rename tmpName is cleared: the name may belong to another file now.
		if err != nil && tmpName != "" {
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

// WriteInPlace is for bind-mounted files that cannot be renamed over. Readers
// may see an empty or partial file while it runs.
func (w *Writer) WriteInPlace(path string, data []byte, perm fs.FileMode) error {
	info, statErr := w.fsys.Lstat(path)

	created := errors.Is(statErr, fs.ErrNotExist)
	if statErr == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("write %s in place (%s): %w", path, info.Mode().Type(), ErrNotRegular)
	}

	// O_NONBLOCK: a FIFO swapped in after Lstat fails the open instead of blocking.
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

// RemoveStale deletes temp files a crash left next to path.
func (w *Writer) RemoveStale(path string) ([]string, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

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

// TempPattern is the os.CreateTemp pattern Replace uses.
func TempPattern(base string) string {
	return "." + base + ".*" + tempSuffix
}

type fileOwner struct {
	uid, gid int
}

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

func fillTemp(tmp File, data []byte, mode fs.FileMode, owner *fileOwner) error {
	name := tmp.Name()
	fail := func(step string, err error) error {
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
		// Only root may chown; for others the owner already matches.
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

func fillInPlace(f File, data []byte, perm fs.FileMode, created bool) error {
	path := f.Name()

	fail := func(step string, err error) error {
		_ = f.Close()

		return fmt.Errorf("%s %s: %w", step, path, err)
	}
	if err := writeAll(f, data); err != nil {
		return fail("write", err)
	}

	if created {
		// OpenFile applies the umask.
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
