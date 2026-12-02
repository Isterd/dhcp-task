package atomicwrite_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite/atomicwritetest"
)

var errInjected = errors.New("injected")

func writeFile(t *testing.T, path, content string, perm fs.FileMode) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), perm))
	// WriteFile is subject to umask; set the mode the test asked for.
	require.NoError(t, os.Chmod(path, perm))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // reads a file the test created under t.TempDir()
	require.NoError(t, err)

	return string(b)
}

// assertNoTemp checks that no temp file of the writer is left in dir.
func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasSuffix(e.Name(), ".tmp"), "temp file left behind: %s", e.Name())
	}
}

// REQ-5: a new target is created with the requested mode and content.
func TestWriter_Replace_newFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	require.NoError(t, atomicwrite.New(atomicwrite.OS{}).Replace(path, []byte("v1"), 0o640))

	assert.Equal(t, "v1", readFile(t, path))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o640), info.Mode().Perm())
	assertNoTemp(t, dir)
}

// REQ-7: replacing keeps the mode of the existing file and changes the inode.
func TestWriter_Replace_preservesMode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	writeFile(t, path, "old\n", 0o604)
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, atomicwrite.New(atomicwrite.OS{}).Replace(path, []byte("new\n"), 0o644))

	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, "new\n", readFile(t, path))
	assert.Equal(t, fs.FileMode(0o604), after.Mode().Perm())
	assert.False(t, os.SameFile(before, after), "rename must replace the inode")
}

// REQ-5: a failure at any step before the rename leaves the old content and
// no temp file; the error names the step.
func TestWriter_Replace_failureBeforeRename(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		op    atomicwritetest.Op
		short bool
		want  error
	}{
		{name: "create_temp", op: atomicwritetest.OpCreateTemp, want: errInjected},
		{name: "write", op: atomicwritetest.OpWrite, want: errInjected},
		{name: "short_write", short: true, want: io.ErrShortWrite},
		{name: "chmod", op: atomicwritetest.OpChmod, want: errInjected},
		{name: "chown", op: atomicwritetest.OpChown, want: errInjected},
		{name: "sync", op: atomicwritetest.OpSync, want: errInjected},
		{name: "close", op: atomicwritetest.OpClose, want: errInjected},
		{name: "rename", op: atomicwritetest.OpRename, want: errInjected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			writeFile(t, path, "old", 0o640)
			fsys := atomicwritetest.New(atomicwrite.OS{})
			if tt.short {
				fsys.ShortWrite()
			} else {
				fsys.Fail(tt.op, 1, tt.want)
			}

			err := atomicwrite.New(fsys).Replace(path, []byte("new"), 0o640)

			require.ErrorIs(t, err, tt.want)
			assert.Equal(t, "old", readFile(t, path))
			assertNoTemp(t, dir)
		})
	}
}

// REQ-5: a failed directory fsync is reported even though the rename is done.
func TestWriter_Replace_syncDirFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	writeFile(t, path, "old", 0o640)
	fsys := atomicwritetest.New(atomicwrite.OS{}).Fail(atomicwritetest.OpSyncDir, 1, errInjected)

	err := atomicwrite.New(fsys).Replace(path, []byte("new"), 0o640)

	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, "new", readFile(t, path))
	assertNoTemp(t, dir)
	assert.Equal(t, 0, fsys.Calls(atomicwritetest.OpRemove), "must not remove anything after the rename")
}

// REQ-10: EBUSY/EXDEV from rename stay matchable, so the caller can fall
// back to an in-place write.
func TestWriter_Replace_renameErrno(t *testing.T) {
	t.Parallel()
	for _, errno := range []syscall.Errno{syscall.EBUSY, syscall.EXDEV} {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "resolv.conf")
			writeFile(t, path, "old", 0o644)
			fsys := atomicwritetest.New(atomicwrite.OS{}).
				Fail(atomicwritetest.OpRename, 1, &os.LinkError{Op: "rename", Err: errno})

			err := atomicwrite.New(fsys).Replace(path, []byte("new"), 0o644)

			require.ErrorIs(t, err, errno)
			assertNoTemp(t, dir)
		})
	}
}

// REQ-10: an in-place write keeps the inode and the mode.
func TestWriter_WriteInPlace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	writeFile(t, path, "a much longer old content\n", 0o640)
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, atomicwrite.New(atomicwrite.OS{}).WriteInPlace(path, []byte("new\n"), 0o644))

	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, "new\n", readFile(t, path))
	assert.True(t, os.SameFile(before, after), "in-place write must keep the inode")
	assert.Equal(t, fs.FileMode(0o640), after.Mode().Perm())
}

// REQ-10: a missing target is created with the default mode.
func TestWriter_WriteInPlace_newFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "resolv.conf")

	require.NoError(t, atomicwrite.New(atomicwrite.OS{}).WriteInPlace(path, []byte("x\n"), 0o600))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm()&^0o022)
}

// REQ-9: the in-place write never writes through a symlink.
func TestWriter_WriteInPlace_noFollow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "stub-resolv.conf")
	writeFile(t, target, "owned by someone else\n", 0o644)
	link := filepath.Join(dir, "resolv.conf")
	require.NoError(t, os.Symlink(target, link))

	err := atomicwrite.New(atomicwrite.OS{}).WriteInPlace(link, []byte("ours\n"), 0o644)

	require.ErrorIs(t, err, syscall.ELOOP)
	assert.Equal(t, "owned by someone else\n", readFile(t, target))
}

// REQ-10: write and sync failures of the in-place path are reported.
func TestWriter_WriteInPlace_failures(t *testing.T) {
	t.Parallel()
	for _, op := range []atomicwritetest.Op{
		atomicwritetest.OpOpenFile, atomicwritetest.OpWrite, atomicwritetest.OpSync, atomicwritetest.OpClose,
	} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "resolv.conf")
			writeFile(t, path, "old\n", 0o644)
			fsys := atomicwritetest.New(atomicwrite.OS{}).Fail(op, 1, errInjected)

			err := atomicwrite.New(fsys).WriteInPlace(path, []byte("new\n"), 0o644)

			require.ErrorIs(t, err, errInjected)
		})
	}
}

// REQ-5, REQ-10: temp files left by a crash are found and removed; other
// files are not touched.
func TestWriter_RemoveStale(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	writeFile(t, path, "keep", 0o640)
	stale := filepath.Join(dir, ".state.json.123456.tmp")
	writeFile(t, stale, "half", 0o640)
	other := filepath.Join(dir, ".other.json.1.tmp")
	writeFile(t, other, "not ours", 0o640)
	corrupt := filepath.Join(dir, "state.json.corrupt-1")
	writeFile(t, corrupt, "kept for inspection", 0o640)

	removed, err := atomicwrite.New(atomicwrite.OS{}).RemoveStale(path)

	require.NoError(t, err)
	assert.Equal(t, []string{stale}, removed)
	assert.NoFileExists(t, stale)
	assert.FileExists(t, path)
	assert.FileExists(t, other)
	assert.FileExists(t, corrupt)
}
