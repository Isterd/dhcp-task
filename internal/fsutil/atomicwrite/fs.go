package atomicwrite

import (
	"fmt"
	"io/fs"
	"os"
)

// File is the part of *os.File the writer needs.
type File interface {
	Name() string
	Write(p []byte) (int, error)
	Chmod(mode fs.FileMode) error
	Chown(uid, gid int) error
	Sync() error
	Close() error
	Stat() (fs.FileInfo, error)
}

// FS is the file system the writer works on.
type FS interface {
	CreateTemp(dir, pattern string) (File, error)
	OpenFile(name string, flag int, perm fs.FileMode) (File, error)
	Lstat(name string) (fs.FileInfo, error)
	Rename(oldpath, newpath string) error
	Remove(name string) error
	ReadDir(name string) ([]fs.DirEntry, error)
	SyncDir(dir string) error
}

// OS implements FS. Its extra methods (Open, Stat, Mkdir, Readlink, ...) serve
// consumers that declare a wider FS, such as storage and resolvfile.
type OS struct{}

var _ FS = OS{}

// CreateTemp is the os package call of the same name.
func (OS) CreateTemp(dir, pattern string) (File, error) {
	return os.CreateTemp(dir, pattern) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// OpenFile is the os package call of the same name.
func (OS) OpenFile(name string, flag int, perm fs.FileMode) (File, error) {
	return os.OpenFile(name, flag, perm) //nolint:wrapcheck,gosec // thin adapter; the path comes from config
}

// Open is the os package call of the same name.
func (OS) Open(name string) (fs.File, error) {
	return os.Open(name) //nolint:wrapcheck,gosec // thin adapter; the path comes from config
}

// Stat is the os package call of the same name.
func (OS) Stat(name string) (fs.FileInfo, error) {
	return os.Stat(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Mkdir is the os package call of the same name.
func (OS) Mkdir(name string, perm fs.FileMode) error {
	return os.Mkdir(name, perm) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// MkdirAll is the os package call of the same name.
func (OS) MkdirAll(name string, perm fs.FileMode) error {
	return os.MkdirAll(name, perm) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// OpenRead opens read-only with extra flags.
func (OS) OpenRead(name string, flag int) (fs.File, error) {
	return os.OpenFile(name, os.O_RDONLY|flag, 0) //nolint:wrapcheck,gosec // thin adapter; the path comes from config
}

// Readlink is the os package call of the same name.
func (OS) Readlink(name string) (string, error) {
	return os.Readlink(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Lstat is the os package call of the same name.
func (OS) Lstat(name string) (fs.FileInfo, error) {
	return os.Lstat(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Rename is the os package call of the same name.
func (OS) Rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// Remove is the os package call of the same name.
func (OS) Remove(name string) error {
	return os.Remove(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// ReadDir is the os package call of the same name.
func (OS) ReadDir(name string) ([]fs.DirEntry, error) {
	return os.ReadDir(name) //nolint:wrapcheck // thin adapter; callers wrap with context
}

// SyncDir fsyncs a directory so a rename inside it survives power loss.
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
