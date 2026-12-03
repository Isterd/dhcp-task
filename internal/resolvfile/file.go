package resolvfile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"sync"
	"syscall"

	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
)

// Mode is how Apply writes the file.
type Mode string

// Apply modes, as in the apply_mode config key.
const (
	// ModeAuto renames over the file and falls back to an in-place write
	// when rename fails with EBUSY or EXDEV, or the temp file cannot be
	// created in a read-only directory (EROFS): a bind-mounted file.
	ModeAuto Mode = "auto"
	// ModeRename only renames.
	ModeRename Mode = "rename"
	// ModeInPlace always truncates and writes the file itself.
	ModeInPlace Mode = "inplace"
)

const (
	// MaxSize bounds what Read accepts; a larger file is not a resolv.conf.
	MaxSize = 1 << 20
	// newFilePerm is the mode of a resolv.conf that did not exist.
	newFilePerm = 0o644
)

// Fingerprint identifies file content: "sha256:<hex>", or Absent.
type Fingerprint string

// Absent is the fingerprint of a missing file.
const Absent Fingerprint = "absent"

var (
	// ErrSymlink means the path is a symlink: another subsystem owns the
	// file and Apply refuses to write it.
	ErrSymlink = errors.New("resolv.conf is a symlink")
	// ErrNotRegular means the path is neither a regular file nor a symlink.
	ErrNotRegular = errors.New("resolv.conf is not a regular file")
	// ErrTooLarge means the file exceeds MaxSize.
	ErrTooLarge = errors.New("resolv.conf exceeds the size limit")
	// ErrUnknownMode is returned by New for an unsupported Mode.
	ErrUnknownMode = errors.New("unknown apply mode")
)

// Of returns the fingerprint of content.
func Of(content []byte) Fingerprint {
	sum := sha256.Sum256(content)

	return Fingerprint("sha256:" + hex.EncodeToString(sum[:]))
}

// FS is the file system the package works on. atomicwrite.OS implements it;
// tests use atomicwritetest.FaultFS.
type FS interface {
	atomicwrite.FS
	OpenRead(name string, flag int) (fs.File, error)
	Readlink(name string) (string, error)
}

// Snapshot is the state of the file at one moment.
type Snapshot struct {
	// Exists is false when nothing readable is at the path (no file, or a
	// dangling symlink). Content is nil then and Fingerprint is Absent.
	Exists      bool
	Content     []byte
	Fingerprint Fingerprint
	// Symlink is true when the path itself is a symlink; Target is where it
	// points. Content is read through the link.
	Symlink bool
	Target  string
}

// File is the managed resolv.conf. It is safe for concurrent use, but
// callers serialize Apply with their own write lock.
type File struct {
	path     string
	mode     Mode
	fsys     FS
	w        *atomicwrite.Writer
	log      *slog.Logger
	warnOnce sync.Once
}

// New returns a File for path. fsys is atomicwrite.OS{} in production.
func New(path string, mode Mode, fsys FS, log *slog.Logger) (*File, error) {
	switch mode {
	case ModeAuto, ModeRename, ModeInPlace:
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownMode, mode)
	}

	return &File{path: path, mode: mode, fsys: fsys, w: atomicwrite.New(fsys), log: log}, nil
}

// Path is the managed path.
func (f *File) Path() string { return f.path }

// Read returns what is at the path now.
//
// The file is opened with O_NONBLOCK, and with O_NOFOLLOW unless Lstat saw
// a symlink, and its type is checked on the open descriptor: a FIFO or a
// symlink swapped in after Lstat can neither block the read (which runs
// under the service's write lock) nor be read as if it were our file.
func (f *File) Read(ctx context.Context) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("read %s: %w", f.path, err)
	}

	info, err := f.fsys.Lstat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Snapshot{Fingerprint: Absent}, nil
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("stat %s: %w", f.path, err)
	}

	var snap Snapshot
	flags := syscall.O_NONBLOCK | syscall.O_NOFOLLOW
	if info.Mode().Type() == fs.ModeSymlink {
		snap.Symlink = true
		if snap.Target, err = f.fsys.Readlink(f.path); err != nil {
			return Snapshot{}, fmt.Errorf("read link %s: %w", f.path, err)
		}
		flags = syscall.O_NONBLOCK // applied is read through the link (REQ-9)
	}

	r, err := f.fsys.OpenRead(f.path, flags)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A dangling link, or the file was removed after Lstat.
		snap.Fingerprint = Absent

		return snap, nil
	case err != nil:
		// ELOOP here: the path became a symlink after Lstat; the next
		// observation sees it as such.
		return Snapshot{}, fmt.Errorf("open %s: %w", f.path, err)
	}
	defer func() { _ = r.Close() }()

	content, err := readRegular(r, f.path)
	if err != nil {
		return Snapshot{}, err
	}
	snap.Exists, snap.Content, snap.Fingerprint = true, content, Of(content)

	return snap, nil
}

// Apply writes content to the file according to the mode and returns its
// fingerprint. It refuses a symlink seen by its own check (ErrSymlink); a
// symlink or other non-regular file that appears after that check is
// refused by the writer (atomicwrite.ErrNotRegular, or ELOOP from
// O_NOFOLLOW). Callers map ErrSymlink to "unmanaged" and the late cases to
// an ordinary apply failure, as the spec's race row says. A write whose
// directory fsync failed has still replaced the content
// and counts as done.
func (f *File) Apply(ctx context.Context, content []byte) (Fingerprint, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("apply %s: %w", f.path, err)
	}

	info, err := f.fsys.Lstat(f.path)
	switch {
	case err == nil && info.Mode().Type() == fs.ModeSymlink:
		return "", fmt.Errorf("apply %s: %w", f.path, ErrSymlink)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("stat %s: %w", f.path, err)
	}

	err = f.write(content)
	if errors.Is(err, atomicwrite.ErrNotDurable) {
		f.log.Warn("resolv.conf written but its directory entry was not synced", "path", f.path, "err", err)
		err = nil
	}
	if err != nil {
		return "", fmt.Errorf("apply %s: %w", f.path, err)
	}

	return Of(content), nil
}

// RemoveStale deletes temp files a crash left next to the file; call it once
// at startup.
func (f *File) RemoveStale() ([]string, error) {
	removed, err := f.w.RemoveStale(f.path)
	if err != nil {
		return removed, fmt.Errorf("clean temp files next to %s: %w", f.path, err)
	}

	return removed, nil
}

// readRegular reads an opened file after checking that it is a regular one.
func readRegular(r fs.File, path string) ([]byte, error) {
	info, err := r.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s (%s): %w", path, info.Mode().Type(), ErrNotRegular)
	}

	content, err := io.ReadAll(io.LimitReader(r, MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(content) > MaxSize {
		return nil, fmt.Errorf("%s: %w", path, ErrTooLarge)
	}

	return content, nil
}

func (f *File) write(content []byte) error {
	if f.mode == ModeInPlace {
		return f.w.WriteInPlace(f.path, content, newFilePerm) //nolint:wrapcheck // wrapped by Apply
	}

	err := f.w.Replace(f.path, content, newFilePerm)
	// After ErrNotDurable the content is already in place, whatever errno
	// the dir fsync gave (EROFS after an ext4 remount-ro): no fallback.
	if f.mode == ModeRename || errors.Is(err, atomicwrite.ErrNotDurable) || !bindMounted(err) {
		return err //nolint:wrapcheck // wrapped by Apply
	}

	f.warnOnce.Do(func() {
		f.log.Warn("cannot replace resolv.conf, falling back to in-place writes (bind mount or read-only directory?)",
			"path", f.path, "err", err)
	})

	return f.w.WriteInPlace(f.path, content, newFilePerm) //nolint:wrapcheck // wrapped by Apply
}

// bindMounted reports a Replace failure that a bind-mounted file explains:
// rename onto it fails with EBUSY or EXDEV, and with a read-only directory
// (docker --read-only) the temp file cannot even be created (EROFS).
func bindMounted(err error) bool {
	return errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EROFS)
}
