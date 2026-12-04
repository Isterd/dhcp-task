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
	// ModeAuto falls back to an in-place write for a bind-mounted file.
	ModeAuto    Mode = "auto"
	ModeRename  Mode = "rename"
	ModeInPlace Mode = "inplace"
)

// MaxSize bounds what Read accepts.
const (
	MaxSize     = 1 << 20
	newFilePerm = 0o644
)

// Fingerprint is "sha256:<hex>" of the content, or Absent.
type Fingerprint string

// Absent is the fingerprint of a missing file.
const Absent Fingerprint = "absent"

// Errors of Read, Apply and New.
var (
	ErrSymlink     = errors.New("resolv.conf is a symlink")
	ErrNotRegular  = errors.New("resolv.conf is not a regular file")
	ErrTooLarge    = errors.New("resolv.conf exceeds the size limit")
	ErrUnknownMode = errors.New("unknown apply mode")
)

// Of returns the fingerprint of content.
func Of(content []byte) Fingerprint {
	sum := sha256.Sum256(content)

	return Fingerprint("sha256:" + hex.EncodeToString(sum[:]))
}

// FS is the writer's FS plus reads.
type FS interface {
	atomicwrite.FS
	OpenRead(name string, flag int) (fs.File, error)
	Readlink(name string) (string, error)
}

// Snapshot is the file at one moment.
type Snapshot struct {
	// Exists is false for no file or a dangling symlink.
	Exists      bool
	Content     []byte
	Fingerprint Fingerprint
	// Content of a symlink is read through it.
	Symlink bool
	Target  string
}

// File is safe for concurrent use; callers serialize Apply themselves.
type File struct {
	path     string
	mode     Mode
	fsys     FS
	w        *atomicwrite.Writer
	log      *slog.Logger
	warnOnce sync.Once
}

// New returns a File for path.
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

// Read keeps Symlink and Target in the snapshot it returns with an error,
// so an unreadable link target is still reported as someone else's file.
// Read opens with O_NONBLOCK, and O_NOFOLLOW unless Lstat saw a symlink, and
// checks the type on the descriptor: it runs under the service lock, so a
// swapped-in FIFO must not block it.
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
			return snap, fmt.Errorf("read link %s: %w", f.path, err)
		}

		flags = syscall.O_NONBLOCK // applied is read through the link (REQ-9)
	}

	r, err := f.fsys.OpenRead(f.path, flags)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		snap.Fingerprint = Absent

		return snap, nil
	case err != nil:
		// ELOOP: the path became a symlink after Lstat.
		return snap, fmt.Errorf("open %s: %w", f.path, err)
	}

	defer func() { _ = r.Close() }()

	content, err := readRegular(r, f.path)
	if err != nil {
		return snap, err
	}

	snap.Exists = true
	snap.Content = content
	snap.Fingerprint = Of(content)

	return snap, nil
}

// Apply refuses a symlink (ErrSymlink). One that appears after the check fails
// as ErrNotRegular or ELOOP, an ordinary apply failure. A write whose dir
// fsync failed counts as done.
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
		f.log.Warn(
			"resolv.conf written but its directory entry was not synced",
			"path", f.path,
			"err", err,
		)
		err = nil
	}

	if err != nil {
		return "", fmt.Errorf("apply %s: %w", f.path, err)
	}

	return Of(content), nil
}

// RemoveStale deletes temp files a crash left next to the file.
func (f *File) RemoveStale() ([]string, error) {
	removed, err := f.w.RemoveStale(f.path)
	if err != nil {
		return removed, fmt.Errorf("clean temp files next to %s: %w", f.path, err)
	}

	return removed, nil
}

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
	// After ErrNotDurable the content is in place whatever the errno: no fallback.
	if f.mode == ModeRename || errors.Is(err, atomicwrite.ErrNotDurable) || !bindMounted(err) {
		return err //nolint:wrapcheck // wrapped by Apply
	}

	f.warnOnce.Do(func() {
		f.log.Warn(
			"cannot replace resolv.conf, falling back to in-place writes (bind mount or read-only directory?)",
			"path", f.path,
			"err", err,
		)
	})

	return f.w.WriteInPlace(f.path, content, newFilePerm) //nolint:wrapcheck // wrapped by Apply
}

// EROFS: docker --read-only leaves the bind-mounted file writable.
func bindMounted(err error) bool {
	return errors.Is(
		err,
		syscall.EBUSY,
	) || errors.Is(
		err,
		syscall.EXDEV,
	) || errors.Is(
		err,
		syscall.EROFS,
	)
}
