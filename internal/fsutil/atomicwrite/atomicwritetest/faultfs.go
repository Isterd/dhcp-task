// Package atomicwritetest provides a fault-injecting atomicwrite.FS for tests.
package atomicwritetest

import (
	"io/fs"
	"strings"
	"sync"

	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
)

// Op names an operation that FaultFS can fail.
type Op string

// Operations FaultFS counts and can fail.
const (
	OpCreateTemp Op = "CreateTemp"
	OpOpenFile   Op = "OpenFile"
	OpOpen       Op = "Open"
	OpLstat      Op = "Lstat"
	OpStat       Op = "Stat"
	OpMkdir      Op = "Mkdir"
	OpMkdirAll   Op = "MkdirAll"
	OpReadlink   Op = "Readlink"
	OpRename     Op = "Rename"
	OpRemove     Op = "Remove"
	OpReadDir    Op = "ReadDir"
	OpSyncDir    Op = "SyncDir"
	OpRead       Op = "Read"
	OpWrite      Op = "Write"
	OpChmod      Op = "Chmod"
	OpChown      Op = "Chown"
	OpSync       Op = "Sync"
	OpClose      Op = "Close"
)

// Base is the file system FaultFS wraps: the writer's FS plus the read and
// mkdir calls the state store uses. atomicwrite.OS implements it.
type Base interface {
	atomicwrite.FS
	Open(name string) (fs.File, error)
	Stat(name string) (fs.FileInfo, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Readlink(name string) (string, error)
	OpenRead(name string, flag int) (fs.File, error)
}

// Owner is the uid/gid passed to a Chown call.
type Owner struct {
	UID, GID int
}

type rule struct {
	op     Op
	prefix string
	n      int
	err    error
	seen   int
}

// FaultFS wraps a real FS and fails chosen calls.
//
// Every call is matched against the name it works on: the file or directory
// argument, the new path for Rename, the directory for CreateTemp and the
// file's own name for operations on an open file. FailPath(op, path, n,
// err) makes the n-th (1-based) call of op on path or anything below it
// (path + "/..."), counted from the moment the rule is added, return err;
// Fail matches every name. It is safe for concurrent use.
type FaultFS struct {
	base Base

	mu         sync.Mutex
	calls      map[Op]int
	rules      []*rule
	shortWrite bool
	chowns     []Owner
	readFlags  []int
}

// New wraps base; pass atomicwrite.OS{} to work on t.TempDir().
func New(base Base) *FaultFS {
	return &FaultFS{base: base, calls: map[Op]int{}}
}

// Fail makes the n-th call of op return err.
func (f *FaultFS) Fail(op Op, n int, err error) *FaultFS {
	return f.FailPath(op, "", n, err)
}

// FailPath makes the n-th call of op on a name with the given prefix
// return err.
func (f *FaultFS) FailPath(op Op, prefix string, n int, err error) *FaultFS {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.rules = append(f.rules, &rule{op: op, prefix: prefix, n: n, err: err})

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

// Chowns returns the arguments of every Chown call, in order.
func (f *FaultFS) Chowns() []Owner {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]Owner(nil), f.chowns...)
}

// CreateTemp implements atomicwrite.FS.
func (f *FaultFS) CreateTemp(dir, pattern string) (atomicwrite.File, error) {
	if err := f.hit(OpCreateTemp, dir); err != nil {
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
	if err := f.hit(OpOpenFile, name); err != nil {
		return nil, err
	}
	file, err := f.base.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err //nolint:wrapcheck // test double passes errors through unchanged
	}

	return &faultFile{File: file, fs: f}, nil
}

// Open implements atomicwrite.FS.
func (f *FaultFS) Open(name string) (fs.File, error) {
	if err := f.hit(OpOpen, name); err != nil {
		return nil, err
	}
	file, err := f.base.Open(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // test double passes errors through unchanged
	}

	return &faultReader{File: file, fs: f, name: name}, nil
}

// Lstat implements atomicwrite.FS.
func (f *FaultFS) Lstat(name string) (fs.FileInfo, error) {
	if err := f.hit(OpLstat, name); err != nil {
		return nil, err
	}

	return f.base.Lstat(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// Stat implements atomicwrite.FS.
func (f *FaultFS) Stat(name string) (fs.FileInfo, error) {
	if err := f.hit(OpStat, name); err != nil {
		return nil, err
	}

	return f.base.Stat(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// Mkdir implements atomicwrite.FS.
func (f *FaultFS) Mkdir(name string, perm fs.FileMode) error {
	if err := f.hit(OpMkdir, name); err != nil {
		return err
	}

	return f.base.Mkdir(name, perm) //nolint:wrapcheck // test double passes errors through unchanged
}

// MkdirAll implements atomicwrite.FS.
func (f *FaultFS) MkdirAll(name string, perm fs.FileMode) error {
	if err := f.hit(OpMkdirAll, name); err != nil {
		return err
	}

	return f.base.MkdirAll(name, perm) //nolint:wrapcheck // test double passes errors through unchanged
}

// ReadFlags returns the flag argument of every OpenRead call, in order.
func (f *FaultFS) ReadFlags() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]int(nil), f.readFlags...)
}

// OpenRead implements Base; it counts as OpOpen, and reads as OpRead.
func (f *FaultFS) OpenRead(name string, flag int) (fs.File, error) {
	f.mu.Lock()
	f.readFlags = append(f.readFlags, flag)
	f.mu.Unlock()
	if err := f.hit(OpOpen, name); err != nil {
		return nil, err
	}
	file, err := f.base.OpenRead(name, flag)
	if err != nil {
		return nil, err //nolint:wrapcheck // test double passes errors through unchanged
	}

	return &faultReader{File: file, fs: f, name: name}, nil
}

// Readlink implements Base.
func (f *FaultFS) Readlink(name string) (string, error) {
	if err := f.hit(OpReadlink, name); err != nil {
		return "", err
	}

	return f.base.Readlink(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// Rename implements atomicwrite.FS.
func (f *FaultFS) Rename(oldpath, newpath string) error {
	if err := f.hit(OpRename, newpath); err != nil {
		return err
	}

	return f.base.Rename(oldpath, newpath) //nolint:wrapcheck // test double passes errors through unchanged
}

// Remove implements atomicwrite.FS.
func (f *FaultFS) Remove(name string) error {
	if err := f.hit(OpRemove, name); err != nil {
		return err
	}

	return f.base.Remove(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// ReadDir implements atomicwrite.FS.
func (f *FaultFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := f.hit(OpReadDir, name); err != nil {
		return nil, err
	}

	return f.base.ReadDir(name) //nolint:wrapcheck // test double passes errors through unchanged
}

// SyncDir implements atomicwrite.FS.
func (f *FaultFS) SyncDir(dir string) error {
	if err := f.hit(OpSyncDir, dir); err != nil {
		return err
	}

	return f.base.SyncDir(dir) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *FaultFS) hit(op Op, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls[op]++
	// Every matching rule sees the call, even when an earlier one fires.
	var err error
	for _, r := range f.rules {
		if r.op != op || !under(name, r.prefix) {
			continue
		}
		r.seen++
		if r.seen == r.n && err == nil {
			err = r.err
		}
	}

	return err
}

// under reports whether name is path itself or inside it; "" matches all.
func under(name, path string) bool {
	return path == "" || name == path || strings.HasPrefix(name, strings.TrimSuffix(path, "/")+"/")
}

func (f *FaultFS) isShort() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.shortWrite
}

func (f *FaultFS) recordChown(uid, gid int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.chowns = append(f.chowns, Owner{UID: uid, GID: gid})
}

type faultFile struct {
	atomicwrite.File

	fs *FaultFS
}

func (f *faultFile) Write(p []byte) (int, error) {
	if err := f.fs.hit(OpWrite, f.Name()); err != nil {
		return 0, err
	}
	if f.fs.isShort() && len(p) > 0 {
		return f.File.Write(p[:len(p)-1]) //nolint:wrapcheck // test double passes errors through unchanged
	}

	return f.File.Write(p) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Chmod(mode fs.FileMode) error {
	if err := f.fs.hit(OpChmod, f.Name()); err != nil {
		return err
	}

	return f.File.Chmod(mode) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Chown(uid, gid int) error {
	f.fs.recordChown(uid, gid)
	if err := f.fs.hit(OpChown, f.Name()); err != nil {
		return err
	}

	return f.File.Chown(uid, gid) //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Sync() error {
	if err := f.fs.hit(OpSync, f.Name()); err != nil {
		return err
	}

	return f.File.Sync() //nolint:wrapcheck // test double passes errors through unchanged
}

func (f *faultFile) Close() error {
	if err := f.fs.hit(OpClose, f.Name()); err != nil {
		// Still release the descriptor, like a real failed close does.
		_ = f.File.Close()

		return err
	}

	return f.File.Close() //nolint:wrapcheck // test double passes errors through unchanged
}

type faultReader struct {
	fs.File

	fs   *FaultFS
	name string
}

func (r *faultReader) Read(p []byte) (int, error) {
	if err := r.fs.hit(OpRead, r.name); err != nil {
		return 0, err
	}

	return r.File.Read(p) //nolint:wrapcheck // test double passes errors through unchanged
}
