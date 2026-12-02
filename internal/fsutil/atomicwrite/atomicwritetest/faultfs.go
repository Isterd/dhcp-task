// Package atomicwritetest provides a fault-injecting atomicwrite.FS for tests.
package atomicwritetest

import (
	"io/fs"
	"sync"

	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
)

// Op names an operation that FaultFS can fail.
type Op string

// Operations FaultFS counts and can fail.
const (
	OpCreateTemp Op = "CreateTemp"
	OpOpenFile   Op = "OpenFile"
	OpLstat      Op = "Lstat"
	OpRename     Op = "Rename"
	OpRemove     Op = "Remove"
	OpReadDir    Op = "ReadDir"
	OpSyncDir    Op = "SyncDir"
	OpWrite      Op = "Write"
	OpChmod      Op = "Chmod"
	OpChown      Op = "Chown"
	OpSync       Op = "Sync"
	OpClose      Op = "Close"
)

// FaultFS wraps a real FS and fails chosen calls.
//
// Fail(op, n, err) makes the n-th call (1-based) of op return err. Calls are
// counted per op over the lifetime of the FaultFS. ShortWrite makes Write
// report fewer bytes than requested. It is safe for concurrent use.
type FaultFS struct {
	base atomicwrite.FS

	mu         sync.Mutex
	calls      map[Op]int
	faults     map[Op]map[int]error
	shortWrite bool
}

// New wraps base; pass atomicwrite.OS{} to work on t.TempDir().
func New(base atomicwrite.FS) *FaultFS {
	return &FaultFS{
		base:   base,
		calls:  map[Op]int{},
		faults: map[Op]map[int]error{},
	}
}

// Fail makes the n-th call of op return err.
func (f *FaultFS) Fail(op Op, n int, err error) *FaultFS {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.faults[op] == nil {
		f.faults[op] = map[int]error{}
	}
	f.faults[op][n] = err

	return f
}

// ShortWrite makes every Write report one byte less than it was given.
func (f *FaultFS) ShortWrite() *FaultFS {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.shortWrite = true

	return f
}

// Calls returns how many times op was called.
func (f *FaultFS) Calls(op Op) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls[op]
}

// CreateTemp implements atomicwrite.FS.
func (f *FaultFS) CreateTemp(dir, pattern string) (atomicwrite.File, error) {
	if err := f.hit(OpCreateTemp); err != nil {
		return nil, err
	}
	file, err := f.base.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err //nolint:wrapcheck // test double passes errors through unchanged
	}

	return &faultFile{File: file, fs: f}, nil
}

// OpenFile implements atomicwrite.FS.
func (f *FaultFS) OpenFile(name string, flag int, perm fs.FileMode) (atomicwrite.File, error) {
	if err := f.hit(OpOpenFile); err != nil {
		return nil, err
	}
	file, err := f.base.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err //nolint:wrapcheck // test double passes errors through unchanged
	}

	return &faultFile{File: file, fs: f}, nil
}

// Lstat implements atomicwrite.FS.
func (f *FaultFS) Lstat(name string) (fs.FileInfo, error) {
	if err := f.hit(OpLstat); err != nil {
		return nil, err
	}

	return f.base.Lstat(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// Rename implements atomicwrite.FS.
func (f *FaultFS) Rename(oldpath, newpath string) error {
	if err := f.hit(OpRename); err != nil {
		return err
	}

	return f.base.Rename(oldpath, newpath) //nolint:wrapcheck // test double passes errors through unchanged
}

// Remove implements atomicwrite.FS.
func (f *FaultFS) Remove(name string) error {
	if err := f.hit(OpRemove); err != nil {
		return err
	}

	return f.base.Remove(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// ReadDir implements atomicwrite.FS.
func (f *FaultFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := f.hit(OpReadDir); err != nil {
		return nil, err
	}

	return f.base.ReadDir(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// SyncDir implements atomicwrite.FS.
func (f *FaultFS) SyncDir(dir string) error {
	if err := f.hit(OpSyncDir); err != nil {
		return err
	}

	return f.base.SyncDir(dir) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *FaultFS) hit(op Op) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls[op]++

	return f.faults[op][f.calls[op]]
}

type faultFile struct {
	atomicwrite.File

	fs *FaultFS
}

func (f *faultFile) Write(p []byte) (int, error) {
	if err := f.fs.hit(OpWrite); err != nil {
		return 0, err
	}

	f.fs.mu.Lock()
	short := f.fs.shortWrite
	f.fs.mu.Unlock()

	if short && len(p) > 0 {
		return f.File.Write(p[:len(p)-1]) //nolint:wrapcheck // test double passes errors through unchanged
	}

	return f.File.Write(p) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Chmod(mode fs.FileMode) error {
	if err := f.fs.hit(OpChmod); err != nil {
		return err
	}

	return f.File.Chmod(mode) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Chown(uid, gid int) error {
	if err := f.fs.hit(OpChown); err != nil {
		return err
	}

	return f.File.Chown(uid, gid) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Sync() error {
	if err := f.fs.hit(OpSync); err != nil {
		return err
	}

	return f.File.Sync() //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Close() error {
	if err := f.fs.hit(OpClose); err != nil {
		// Still release the descriptor, like a real failed close does.
		_ = f.File.Close()

		return err
	}

	return f.File.Close() //nolint:wrapcheck // test double passes errors through unchanged
}
