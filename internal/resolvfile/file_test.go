package resolvfile_test

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite/atomicwritetest"
	"github.com/yadro/dnsmgr/internal/resolvconf"
	"github.com/yadro/dnsmgr/internal/resolvfile"
)

var errInjected = errors.New("injected")

type recorder struct {
	mu     sync.Mutex
	levels map[slog.Level]int
}

func (*recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.levels == nil {
		r.levels = map[slog.Level]int{}
	}

	r.levels[rec.Level]++

	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) count(l slog.Level) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.levels[l]
}

type env struct {
	dir  string
	path string
	fsys *atomicwritetest.FaultFS
	log  *recorder
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()

	return &env{
		dir:  dir,
		path: filepath.Join(dir, "resolv.conf"),
		fsys: atomicwritetest.New(atomicwrite.OS{}),
		log:  &recorder{},
	}
}

func (e *env) file(t *testing.T, mode resolvfile.Mode) *resolvfile.File {
	t.Helper()

	f, err := resolvfile.New(e.path, mode, e.fsys, slog.New(e.log))
	require.NoError(t, err)

	return f
}

func (e *env) write(t *testing.T, content string, perm fs.FileMode) {
	t.Helper()
	require.NoError(t, os.WriteFile(e.path, []byte(content), perm))
	require.NoError(t, os.Chmod(e.path, perm))
}

func (e *env) read(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile(e.path)
	require.NoError(t, err)

	return string(b)
}

func (e *env) assertNoTemp(t *testing.T) {
	t.Helper()

	entries, err := os.ReadDir(e.dir)
	require.NoError(t, err)

	for _, en := range entries {
		assert.False(
			t,
			strings.HasSuffix(en.Name(), ".tmp"),
			"temp file left behind: %s",
			en.Name(),
		)
	}
}

func renameErr(errno syscall.Errno) error {
	return &os.LinkError{Op: "rename", Old: "tmp", New: "resolv.conf", Err: errno}
}

// REQ-2, REQ-9: Read reports what is on disk right now, including a missing
// file, a symlink owned by another subsystem and a dangling symlink.
func TestRead(t *testing.T) {
	t.Parallel()

	const content = "nameserver 10.0.0.1\n"

	servers := []netip.Addr{netip.MustParseAddr("10.0.0.1")}

	tests := []struct {
		name  string
		setup func(t *testing.T, e *env)
		want  dns.FileSnapshot
	}{
		{
			name:  "absent",
			setup: func(*testing.T, *env) {},
			want:  dns.FileSnapshot{Fingerprint: dns.Absent},
		},
		{
			name: "regular",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				e.write(t, content, 0o644)
			},
			want: dns.FileSnapshot{
				Exists:      true,
				Content:     []byte(content),
				Fingerprint: resolvfile.Of([]byte(content)),
				Nameservers: servers,
			},
		},
		{
			name: "empty",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				e.write(t, "", 0o644)
			},
			want: dns.FileSnapshot{Exists: true, Content: []byte{}, Fingerprint: resolvfile.Of(nil)},
		},
		{
			name: "symlink",
			setup: func(t *testing.T, e *env) {
				t.Helper()

				target := filepath.Join(e.dir, "stub-resolv.conf")
				require.NoError(t, os.WriteFile(target, []byte(content), 0o600))
				require.NoError(t, os.Symlink("stub-resolv.conf", e.path))
			},
			want: dns.FileSnapshot{
				Exists:      true,
				Content:     []byte(content),
				Fingerprint: resolvfile.Of([]byte(content)),
				Nameservers: servers,
				Symlink:     true,
				Target:      "stub-resolv.conf",
			},
		},
		{
			name: "dangling_symlink",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.Symlink("/nonexistent/stub-resolv.conf", e.path))
			},
			want: dns.FileSnapshot{
				Fingerprint: dns.Absent, Symlink: true, Target: "/nonexistent/stub-resolv.conf",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.setup(t, e)

			snap, err := e.file(t, resolvfile.ModeAuto).Read(t.Context())

			require.NoError(t, err)
			assert.Equal(t, tt.want, snap)
		})
	}
}

func TestRead_errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(t *testing.T, e *env)
		want  error
	}{
		{
			name: "directory",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.Mkdir(e.path, 0o750))
			},
			want: resolvfile.ErrNotRegular,
		},
		{
			name: "fifo",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, syscall.Mkfifo(e.path, 0o644))
			},
			want: resolvfile.ErrNotRegular,
		},
		{
			name: "unreadable_symlink_target",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(e.dir, "target-dir"), 0o750))
				require.NoError(t, os.Symlink("target-dir", e.path))
			},
			want: resolvfile.ErrNotRegular,
		},
		{
			name: "fifo_behind_symlink",
			setup: func(t *testing.T, e *env) {
				t.Helper()

				fifo := filepath.Join(e.dir, "fifo")
				require.NoError(t, syscall.Mkfifo(fifo, 0o644))
				require.NoError(t, os.Symlink(fifo, e.path))
			},
			want: resolvfile.ErrNotRegular,
		},
		{
			name: "too_large",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				e.write(t, strings.Repeat("#", resolvfile.MaxSize+1), 0o644)
			},
			want: resolvfile.ErrTooLarge,
		},
		{
			name: "read_eio",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				e.write(t, "x", 0o644)
				e.fsys.FailPath(atomicwritetest.OpRead, e.path, 1, syscall.EIO)
			},
			want: syscall.EIO,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.setup(t, e)

			snap, err := e.file(t, resolvfile.ModeAuto).Read(t.Context())

			require.ErrorIs(t, err, tt.want)

			if strings.Contains(tt.name, "symlink") {
				assert.True(
					t,
					snap.Symlink,
					"a link stays reported even if its target is unreadable",
				)
			}
		})
	}
}

func TestNew_unknownMode(t *testing.T) {
	t.Parallel()

	_, err := resolvfile.New("x", "copy", atomicwrite.OS{}, slog.New(slog.DiscardHandler))

	require.ErrorIs(t, err, resolvfile.ErrUnknownMode)
}

// REQ-7, REQ-10: rename replaces the inode, in-place keeps it; rename mode
// with EBUSY fails instead of falling back.
func TestApply_modes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		mode      resolvfile.Mode
		sameInode bool
	}{
		{mode: resolvfile.ModeAuto, sameInode: false},
		{mode: resolvfile.ModeRename, sameInode: false},
		{mode: resolvfile.ModeInPlace, sameInode: true},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.write(t, "search example.com\nnameserver 10.0.0.1\n", 0o644)
			before, err := os.Stat(e.path)
			require.NoError(t, err)

			const content = "search example.com\nnameserver 10.0.0.2\n"

			fp, err := apply(t, e.file(t, tt.mode), content)

			require.NoError(t, err)
			assert.Equal(t, resolvfile.Of([]byte(content)), fp)
			assert.Equal(t, content, e.read(t))
			after, err := os.Stat(e.path)
			require.NoError(t, err)
			assert.Equal(t, tt.sameInode, os.SameFile(before, after))
			e.assertNoTemp(t)
		})
	}

	t.Run("rename_ebusy", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.write(t, "nameserver 10.0.0.1\n", 0o644)
		e.fsys.FailPath(atomicwritetest.OpRename, e.path, 1, renameErr(syscall.EBUSY))

		_, err := apply(t, e.file(t, resolvfile.ModeRename), "nameserver 10.0.0.2\n")

		require.ErrorIs(t, err, syscall.EBUSY)
		assert.Equal(t, "nameserver 10.0.0.1\n", e.read(t))
		e.assertNoTemp(t)
	})
}

// REQ-10: in auto mode a bind-mounted file falls back to an in-place
// write: rename fails with EBUSY or EXDEV, or under docker --read-only the
// temp file cannot be created (EROFS). One Warn for the process lifetime.
func TestApply_renameFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		op   atomicwritetest.Op
		err  func(e *env) (string, error)
	}{
		{name: "ebusy", op: atomicwritetest.OpRename, err: func(e *env) (string, error) {
			return e.path, renameErr(syscall.EBUSY)
		}},
		{name: "exdev", op: atomicwritetest.OpRename, err: func(e *env) (string, error) {
			return e.path, renameErr(syscall.EXDEV)
		}},
		{name: "erofs", op: atomicwritetest.OpCreateTemp, err: func(e *env) (string, error) {
			return e.dir, &os.PathError{Op: "open", Path: e.dir, Err: syscall.EROFS}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.write(t, "nameserver 10.0.0.1\n", 0o640)

			at, injected := tt.err(e)
			for n := 1; n <= 3; n++ {
				e.fsys.FailPath(tt.op, at, n, injected)
			}

			f := e.file(t, resolvfile.ModeAuto)
			before, err := os.Stat(e.path)
			require.NoError(t, err)

			for _, ns := range []string{"10.0.0.2", "10.0.0.3", "10.0.0.4"} {
				content := "nameserver " + ns + "\n"
				_, err := apply(t, f, content)
				require.NoError(t, err)
				assert.Equal(t, content, e.read(t))
			}

			after, err := os.Stat(e.path)
			require.NoError(t, err)
			assert.True(
				t,
				os.SameFile(before, after),
				"fallback writes the bind-mounted inode itself",
			)
			assert.Equal(t, fs.FileMode(0o640), after.Mode().Perm())
			assert.Equal(t, 1, e.log.count(slog.LevelWarn))
			e.assertNoTemp(t)
		})
	}
}

// REQ-10: a dir fsync that fails with EROFS after the rename is "not
// durable", not a bind mount: success with a Warn, no in-place rewrite.
func TestApply_notDurableEROFS(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.write(t, "nameserver 10.0.0.1\n", 0o644)
	e.fsys.FailPath(atomicwritetest.OpSyncDir, e.dir, 1, syscall.EROFS)

	_, err := apply(t, e.file(t, resolvfile.ModeAuto), "nameserver 10.0.0.2\n")

	require.NoError(t, err)
	assert.Equal(t, "nameserver 10.0.0.2\n", e.read(t))
	assert.Equal(t, 0, e.fsys.Calls(atomicwritetest.OpOpenFile))
}

// REQ-9: a regular file is read with O_NOFOLLOW (a symlink swapped in after
// Lstat fails the open); a symlink seen by Lstat is read through.
func TestRead_flags(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.write(t, "nameserver 10.0.0.1\n", 0o644)
	f := e.file(t, resolvfile.ModeAuto)
	_, err := f.Read(t.Context())
	require.NoError(t, err)

	require.NoError(t, os.Remove(e.path))
	target := filepath.Join(e.dir, "stub")
	require.NoError(t, os.WriteFile(target, []byte("x"), 0o600))
	require.NoError(t, os.Symlink(target, e.path))
	_, err = f.Read(t.Context())
	require.NoError(t, err)

	flags := e.fsys.ReadFlags()
	require.Len(t, flags, 2)
	assert.NotZero(t, flags[0]&syscall.O_NOFOLLOW)
	assert.NotZero(t, flags[0]&syscall.O_NONBLOCK)
	assert.Zero(t, flags[1]&syscall.O_NOFOLLOW)
	assert.NotZero(t, flags[1]&syscall.O_NONBLOCK)
}

// REQ-10: other rename errors are not a bind mount: no fallback, no Warn.
func TestApply_noFallback(t *testing.T) {
	t.Parallel()

	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM, syscall.ENOSPC} {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.write(t, "nameserver 10.0.0.1\n", 0o644)
			e.fsys.FailPath(atomicwritetest.OpRename, e.path, 1, renameErr(errno))

			_, err := apply(t, e.file(t, resolvfile.ModeAuto), "nameserver 10.0.0.2\n")

			require.ErrorIs(t, err, errno)
			assert.Equal(t, "nameserver 10.0.0.1\n", e.read(t))
			assert.Equal(t, 0, e.fsys.Calls(atomicwritetest.OpOpenFile))
			assert.Equal(t, 0, e.log.count(slog.LevelWarn))
			e.assertNoTemp(t)
		})
	}
}

// REQ-10: an in-place fallback that fails after the truncate is reported
// as a failed apply (the caller retries); see the spec's limitations for
// the truncated file it can leave.
func TestApply_fallbackFails(t *testing.T) {
	t.Parallel()

	for _, op := range []atomicwritetest.Op{atomicwritetest.OpOpenFile, atomicwritetest.OpWrite, atomicwritetest.OpSync} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.write(t, "nameserver 10.0.0.1\n", 0o644)
			e.fsys.FailPath(atomicwritetest.OpRename, e.path, 1, renameErr(syscall.EBUSY)).
				FailPath(op, e.path, 1, syscall.EIO)

			fp, err := apply(t, e.file(t, resolvfile.ModeAuto), "nameserver 10.0.0.2\n")

			require.ErrorIs(t, err, syscall.EIO)
			assert.Empty(t, fp)
			e.assertNoTemp(t)
		})
	}
}

// REQ-7: mode and owner of the existing file survive both write styles; a
// new file gets 0644.
func TestApply_preservesMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []resolvfile.Mode{resolvfile.ModeRename, resolvfile.ModeInPlace} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.write(t, "nameserver 10.0.0.1\n", 0o640)
			before, err := os.Stat(e.path)
			require.NoError(t, err)

			st, ok := before.Sys().(*syscall.Stat_t)
			require.True(t, ok)

			_, err = apply(t, e.file(t, mode), "nameserver 10.0.0.2\n")

			require.NoError(t, err)
			after, err := os.Stat(e.path)
			require.NoError(t, err)
			assert.Equal(t, fs.FileMode(0o640), after.Mode().Perm())
			ast, ok := after.Sys().(*syscall.Stat_t)
			require.True(t, ok)
			assert.Equal(t, [2]uint32{st.Uid, st.Gid}, [2]uint32{ast.Uid, ast.Gid})

			if mode == resolvfile.ModeRename {
				want := atomicwritetest.Owner{UID: int(st.Uid), GID: int(st.Gid)}
				assert.Equal(t, []atomicwritetest.Owner{want}, e.fsys.Chowns())
			}
		})
		t.Run(string(mode)+"_new_file", func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)

			_, err := apply(t, e.file(t, mode), "nameserver 10.0.0.2\n")

			require.NoError(t, err)
			info, err := os.Stat(e.path)
			require.NoError(t, err)
			assert.Equal(t, fs.FileMode(0o644), info.Mode().Perm())
		})
	}
}

// REQ-9: a symlink is never written, in any mode.
func TestApply_symlink(t *testing.T) {
	t.Parallel()

	for _, mode := range []resolvfile.Mode{resolvfile.ModeAuto, resolvfile.ModeRename, resolvfile.ModeInPlace} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			target := filepath.Join(e.dir, "stub-resolv.conf")
			require.NoError(t, os.WriteFile(target, []byte("nameserver 127.0.0.53\n"), 0o600))
			require.NoError(t, os.Symlink(target, e.path))

			_, err := apply(t, e.file(t, mode), "nameserver 10.0.0.2\n")

			require.ErrorIs(t, err, resolvfile.ErrSymlink)
			b, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, "nameserver 127.0.0.53\n", string(b))
		})
	}
}

// REQ-9: a symlink that appears after Apply's check is not written: the
// writer's own check catches it (rename and in-place), and O_NOFOLLOW
// catches one that appears even after that (in-place). For rename the
// window between the writer's Lstat and rename(2) remains: see the spec's
// limitations.
func TestApply_inplaceNoFollow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mode   resolvfile.Mode
		hidden int // how many Lstat calls do not see the link yet
		want   error
	}{
		{name: "rename_after_check", mode: resolvfile.ModeRename, hidden: 1, want: atomicwrite.ErrNotRegular},
		{name: "inplace_after_check", mode: resolvfile.ModeInPlace, hidden: 1, want: atomicwrite.ErrNotRegular},
		{name: "inplace_before_open", mode: resolvfile.ModeInPlace, hidden: 2, want: syscall.ELOOP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			target := filepath.Join(e.dir, "stub-resolv.conf")
			require.NoError(t, os.WriteFile(target, []byte("nameserver 127.0.0.53\n"), 0o600))
			require.NoError(t, os.Symlink(target, e.path))

			for n := 1; n <= tt.hidden; n++ {
				e.fsys.FailPath(atomicwritetest.OpLstat, e.path, n, fs.ErrNotExist)
			}

			_, err := apply(t, e.file(t, tt.mode), "nameserver 10.0.0.2\n")

			require.ErrorIs(t, err, tt.want)
			b, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, "nameserver 127.0.0.53\n", string(b))

			info, err := os.Lstat(e.path)
			require.NoError(t, err)
			assert.Equal(t, fs.ModeSymlink, info.Mode().Type(), "the link must stay a link")
			e.assertNoTemp(t)
		})
	}
}

// REQ-10: no temp file is left after a failed write or a fallback, and
// leftovers of a crash are removed at startup.
func TestApply_noTmpLeft(t *testing.T) {
	t.Parallel()
	t.Run("write_fails", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.write(t, "nameserver 10.0.0.1\n", 0o644)
		e.fsys.FailPath(atomicwritetest.OpSync, e.dir, 1, errInjected)

		_, err := apply(t, e.file(t, resolvfile.ModeAuto), "nameserver 10.0.0.2\n")

		require.ErrorIs(t, err, errInjected)
		assert.Equal(t, "nameserver 10.0.0.1\n", e.read(t))
		e.assertNoTemp(t)
	})
	t.Run("leftover_from_crash", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.write(t, "nameserver 10.0.0.1\n", 0o644)
		stale := filepath.Join(e.dir, ".resolv.conf.12345.tmp")
		require.NoError(t, os.WriteFile(stale, []byte("half"), 0o600))

		removed, err := e.file(t, resolvfile.ModeAuto).RemoveStale()

		require.NoError(t, err)
		assert.Equal(t, []string{stale}, removed)
		e.assertNoTemp(t)
	})
}

// REQ-10: a write whose dir fsync failed has replaced the content: it is
// reported as done, with a Warn.
func TestApply_notDurable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.write(t, "nameserver 10.0.0.1\n", 0o644)
	e.fsys.FailPath(atomicwritetest.OpSyncDir, e.dir, 1, errInjected)

	fp, err := apply(t, e.file(t, resolvfile.ModeRename), "nameserver 10.0.0.2\n")

	require.NoError(t, err)
	assert.Equal(t, resolvfile.Of([]byte("nameserver 10.0.0.2\n")), fp)
	assert.Equal(t, 1, e.log.count(slog.LevelWarn))
}

func TestApply_canceledContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := e.file(t, resolvfile.ModeAuto).Apply(ctx, dns.FileSnapshot{Content: []byte("x")}, nil)

	require.ErrorIs(t, err, context.Canceled)
	assert.NoFileExists(t, e.path)
}

// apply writes content through Apply: its nameservers go back over the
// content itself, which leaves it byte for byte when they are contiguous.
func apply(t *testing.T, f *resolvfile.File, content string) (dns.Fingerprint, error) {
	t.Helper()

	parsed, err := resolvconf.Parse([]byte(content))
	require.NoError(t, err)

	return f.Apply( //nolint:wrapcheck // tests match the error itself
		t.Context(),
		dns.FileSnapshot{Content: []byte(content)},
		parsed.Nameservers(),
	)
}

// REQ-2, REQ-8: Read parses the nameservers and reports the lines
// resolvers ignore.
func TestRead_parsed(t *testing.T) {
	t.Parallel()

	const content = "nameserver 10.0.0.1\nnameserver foo\n"

	e := newEnv(t)
	e.write(t, content, 0o644)

	snap, err := e.file(t, resolvfile.ModeAuto).Read(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("10.0.0.1")}, snap.Nameservers)
	assert.Equal(t, []string{`line 2 nameserver "foo": not an IP address`}, snap.Malformed)
	assert.Equal(t, resolvfile.Of([]byte(content)), snap.Fingerprint)
}

// REQ-7, REQ-9: Apply replaces only the nameserver block; a symlink is
// reported as unmanaged.
func TestApply_nameserverBlock(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.write(t, "search a\nnameserver 10.0.0.1\n", 0o644)
	f := e.file(t, resolvfile.ModeAuto)

	snap, err := f.Read(t.Context())
	require.NoError(t, err)

	_, err = f.Apply(t.Context(), snap, []netip.Addr{netip.MustParseAddr("10.0.0.2")})
	require.NoError(t, err)
	assert.Equal(t, "search a\nnameserver 10.0.0.2\n", e.read(t))

	require.NoError(t, os.Remove(e.path))
	require.NoError(t, os.Symlink(filepath.Join(e.dir, "stub"), e.path))

	_, err = f.Apply(t.Context(), dns.FileSnapshot{}, nil)
	require.ErrorIs(t, err, dns.ErrResolvConfUnmanaged)
	require.ErrorIs(t, err, resolvfile.ErrSymlink)
}
