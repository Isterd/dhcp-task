package atomicwrite

import (
	"fmt"
	"io/fs"
	"os"
)

// File is the subset of *os.File the writer needs.
type File interface {
	Name() string
	Write(p []byte) (int, error)
	Chmod(mode fs.FileMode) error
	Chown(uid, gid int) error
	Sync() error
	Close() error
	Stat() (fs.FileInfo, error)
}

// FS is the file system the writer works on. OS is the production
// implementation; tests wrap it to inject faults.
type FS interface {
	CreateTemp(dir, pattern string) (File, error)
	OpenFile(name string, flag int, perm fs.FileMode) (File, error)
	Lstat(name string) (fs.FileInfo, error)
	Rename(oldpath, newpath string) error
	Remove(name string) error
	ReadDir(name string) ([]fs.DirEntry, error)
	SyncDir(dir string) error
}

// OS implements FS with the os package. It also has Open, OpenRead, Stat,
// Mkdir, MkdirAll and Readlink, so consumers that need more than the writer does (the state
// store) can declare a wider interface and still use OS and the
// atomicwritetest double.
type OS struct{}

var _ FS = OS{}

// CreateTemp creates a temp file, see os.CreateTemp.
func (OS) CreateTemp(dir, pattern string) (File, error) {
	return os.CreateTemp(dir, pattern) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// OpenFile opens a file, see os.OpenFile.
func (OS) OpenFile(name string, flag int, perm fs.FileMode) (File, error) {
	return os.OpenFile(name, flag, perm) //nolint:wrapcheck,gosec // thin adapter; the path comes from config
}

// Open opens a file for reading, see os.Open.
func (OS) Open(name string) (fs.File, error) {
	return os.Open(name) //nolint:wrapcheck,gosec // thin adapter; the path comes from config
}

// Stat describes a file, following symlinks.
func (OS) Stat(name string) (fs.FileInfo, error) {
	return os.Stat(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Mkdir creates a directory, see os.Mkdir.
func (OS) Mkdir(name string, perm fs.FileMode) error {
	return os.Mkdir(name, perm) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// MkdirAll creates a directory and its parents, see os.MkdirAll.
func (OS) MkdirAll(name string, perm fs.FileMode) error {
	return os.MkdirAll(name, perm) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// OpenRead opens a file read-only with extra flags (O_NONBLOCK,
// O_NOFOLLOW), see os.OpenFile.
func (OS) OpenRead(name string, flag int) (fs.File, error) {
	return os.OpenFile(name, os.O_RDONLY|flag, 0) //nolint:wrapcheck,gosec // thin adapter; the path comes from config
}

// Readlink returns the target of a symlink, see os.Readlink.
func (OS) Readlink(name string) (string, error) {
	return os.Readlink(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Lstat describes a file without following a final symlink.
func (OS) Lstat(name string) (fs.FileInfo, error) {
	return os.Lstat(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Rename renames a file, see os.Rename.
func (OS) Rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Remove removes a file, see os.Remove.
func (OS) Remove(name string) error {
	return os.Remove(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// ReadDir lists a directory, see os.ReadDir.
func (OS) ReadDir(name string) ([]fs.DirEntry, error) {
	return os.ReadDir(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// SyncDir fsyncs a directory so that a rename inside it survives power loss.
func (OS) SyncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the directory comes from config
	if err != nil {
		return fmt.Errorf("open dir %s: %w", dir, err)
	}

	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return fmt.Errorf("sync dir %s: %w", dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close dir %s: %w", dir, closeErr)
	}

	return nil
}
