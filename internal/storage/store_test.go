package storage_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite/atomicwritetest"
	"github.com/yadro/dnsmgr/internal/resolvfile"
	"github.com/yadro/dnsmgr/internal/storage"
)

var (
	errInjected = errors.New("injected")
	fixedNow    = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	srvA        = netip.MustParseAddr("10.0.0.1")
	srvB        = netip.MustParseAddr("10.0.0.2")
	srvC        = netip.MustParseAddr("10.0.0.3")
)

type recorder struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (*recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.levels = append(r.levels, rec.Level)

	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) count(level slog.Level) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := 0

	for _, l := range r.levels {
		if l == level {
			n++
		}
	}

	return n
}

type env struct {
	cfg   storage.Config
	fsys  *atomicwritetest.FaultFS
	log   *recorder
	clock func() time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	backup := filepath.Join(root, "backup")
	require.NoError(t, os.Mkdir(backup, 0o750))

	return &env{
		cfg: storage.Config{
			NodeID:         "ctrl-a",
			StateDir:       filepath.Join(root, "state"),
			BackupDir:      backup,
			BackupRequired: true,
		},
		fsys:  atomicwritetest.New(atomicwrite.OS{}),
		log:   &recorder{},
		clock: func() time.Time { return fixedNow },
	}
}

func (e *env) store() *storage.Store {
	return storage.New(e.cfg, e.fsys, e.clock, slog.New(e.log))
}

func (e *env) primary() string   { return e.store().PrimaryPath() }
func (e *env) backup() string    { return e.store().BackupPath() }
func (e *env) backupSub() string { return filepath.Dir(e.backup()) }

func (e *env) load(t *testing.T) dns.State {
	t.Helper()
	st, err := e.store().Load(t.Context())
	require.NoError(t, err)

	return st
}

func (e *env) assertNoTemp(t *testing.T) {
	t.Helper()

	for _, dir := range []string{e.cfg.StateDir, e.backupSub()} {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}

		require.NoError(t, err)

		for _, en := range entries {
			assert.False(
				t,
				strings.HasSuffix(en.Name(), ".tmp"),
				"temp file left behind: %s/%s",
				dir,
				en.Name(),
			)
		}
	}
}

func (e *env) assertCopiesEqual(t *testing.T) {
	t.Helper()
	assert.Equal(t, readBytes(t, e.primary()), readBytes(t, e.backup()), "copies must be equal")
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()

	b, err := os.ReadFile(path)
	require.NoError(t, err)

	return b
}

func writeBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, b, 0o600))
}

func save(t *testing.T, s *storage.Store, cur dns.State, servers ...netip.Addr) dns.State {
	t.Helper()
	st, err := s.Save(t.Context(), cur, servers)
	require.NoError(t, err)

	return st
}

func corruptFiles(t *testing.T, path string) []string {
	t.Helper()

	m, err := filepath.Glob(path + ".corrupt-*")
	require.NoError(t, err)

	return m
}

func ioErr(errno syscall.Errno) error {
	return &os.PathError{Op: "open", Path: "state.json", Err: errno}
}

const nodeB = "ctrl-b"

var newerSchemaDoc = []byte(`{"schema_version": 3, "generation": 99}` + "\n")

// A committed change is in both copies before Save returns, stamped
// with the node id.
func TestStore_Save_writesBothCopies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur, err := s.Load(t.Context())
	require.NoError(t, err)

	st := save(t, s, cur, srvA, srvB)

	assert.Equal(t, uint64(1), st.Generation)
	assert.Equal(t, []netip.Addr{srvA, srvB}, st.Servers)
	assert.Equal(t, "ctrl-a", st.NodeID)
	assert.Equal(t, fixedNow, st.UpdatedAt)
	e.assertCopiesEqual(t)
	assert.Equal(t, st, e.load(t))
}

// No copies at all is a first start: generation 0.
func TestStore_Load_empty(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	st := e.load(t)

	assert.Equal(t, uint64(0), st.Generation)
	assert.Empty(t, st.Servers)
	assert.NoFileExists(t, e.primary())
	assert.DirExists(t, e.cfg.StateDir)
}

// Recovery picks the valid copy with the highest generation and
// heals the other; a damaged copy is set aside, never deleted.
func TestStore_Load(t *testing.T) {
	t.Parallel()

	both := []netip.Addr{srvA, srvB}

	tests := []struct {
		name        string
		damage      func(t *testing.T, e *env, gen1 []byte)
		wantGen     uint64
		wantServers []netip.Addr
		aside       []func(*env) string
		notHealed   bool
		wantErrLog  bool
	}{
		{name: "both_current", damage: nil, wantGen: 2, wantServers: both},
		{
			name: "primary_missing", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.Remove(e.primary()))
			},
		},
		{
			name: "state_dir_missing", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.RemoveAll(e.cfg.StateDir))
			},
		},
		{
			name: "backup_missing", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.Remove(e.backup()))
			},
		},
		{
			name: "backup_newer", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, gen1 []byte) {
				t.Helper()
				writeBytes(t, e.primary(), gen1)
			},
		},
		{
			name: "primary_newer", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, gen1 []byte) {
				t.Helper()
				writeBytes(t, e.backup(), gen1)
			},
		},
		{
			name: "primary_bad_checksum", wantGen: 2, wantServers: both, aside: []func(
				*env,
			) string{(*env).primary},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				b := strings.Replace(string(readBytes(t, e.primary())), "10.0.0.2", "10.0.0.9", 1)
				writeBytes(t, e.primary(), []byte(b))
			},
		},
		{
			name: "primary_truncated", wantGen: 2, wantServers: both, aside: []func(
				*env,
			) string{(*env).primary},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				b := readBytes(t, e.primary())
				writeBytes(t, e.primary(), b[:len(b)/2])
			},
		},
		{
			name: "primary_empty", wantGen: 2, wantServers: both, aside: []func(
				*env,
			) string{(*env).primary},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(t, e.primary(), nil)
			},
		},
		{
			name: "primary_unknown_field", wantGen: 2, wantServers: both, aside: []func(
				*env,
			) string{(*env).primary},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				b := strings.Replace(
					string(readBytes(t, e.primary())),
					`"node_id"`,
					`"extra": 1, "node_id"`,
					1,
				)
				writeBytes(t, e.primary(), []byte(b))
			},
		},
		{
			name: "primary_too_large", wantGen: 2, wantServers: both, aside: []func(
				*env,
			) string{(*env).primary},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(
					t,
					e.primary(),
					append(readBytes(t, e.primary()), make([]byte, 1<<20)...),
				)
			},
		},
		{
			name: "backup_garbage", wantGen: 2, wantServers: both, aside: []func(
				*env,
			) string{(*env).backup},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(t, e.backup(), []byte("\x00garbage"))
			},
		},
		{
			name: "equal_generation_conflict", wantGen: 2, wantServers: both,
			aside: []func(*env) string{(*env).backup}, wantErrLog: true,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				other := newEnv(t)
				s := other.store()
				save(t, s, save(t, s, dns.State{}, srvC), srvC)
				writeBytes(t, e.backup(), readBytes(t, other.primary()))
			},
		},
		{
			name: "leftover_tmp", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(
					t,
					filepath.Join(e.cfg.StateDir, ".state.json.1.tmp"),
					[]byte(`{"half":`),
				)
				writeBytes(t, filepath.Join(e.backupSub(), ".state.json.2.tmp"), nil)
				writeBytes(t, filepath.Join(e.backupSub(), ".probe.3.tmp"), nil)
			},
		},
		{
			name: "backup_read_only", wantGen: 2, wantServers: both,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.Remove(e.primary()))
				e.fsys.FailPath(atomicwritetest.OpCreateTemp, e.backupSub(), 1, errInjected)
			},
		},
		{
			name: "both_invalid", wantGen: 0, wantServers: nil, notHealed: true,
			aside: []func(*env) string{(*env).primary, (*env).backup},
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(t, e.primary(), []byte("{"))
				writeBytes(t, e.backup(), []byte("}"))
			},
		},
		{
			name: "heal_fails", wantGen: 2, wantServers: both, notHealed: true,
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.Remove(e.primary()))
				e.fsys.FailPath(atomicwritetest.OpRename, e.primary(), 1, errInjected)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.store()
			gen1 := save(t, s, dns.State{}, srvA)
			gen1Bytes := readBytes(t, e.primary())
			save(t, s, gen1, srvA, srvB)

			if tt.damage != nil {
				tt.damage(t, e, gen1Bytes)
			}

			st, err := e.store().Load(t.Context())

			require.NoError(t, err)
			assert.Equal(t, tt.wantGen, st.Generation)
			assert.Equal(t, tt.wantServers, st.Servers)

			if !tt.notHealed {
				e.assertCopiesEqual(t)
			}

			for _, path := range tt.aside {
				assert.Len(t, corruptFiles(t, path(e)), 1, "damaged copy must be kept aside")
			}

			if tt.wantErrLog {
				assert.Positive(t, e.log.count(slog.LevelError))
			}

			e.assertNoTemp(t)
		})
	}
}

// Load refuses to start rather than start empty when a copy may
// still hold the settings: a newer schema (downgrade) or an unreadable copy
// with no valid one. Nothing is renamed or overwritten.
func TestStore_Load_refuses(t *testing.T) {
	t.Parallel()

	eio := ioErr(syscall.EIO)

	tests := []struct {
		name   string
		damage func(t *testing.T, e *env)
	}{
		{
			name: "newer_schema_primary",
			damage: func(t *testing.T, e *env) {
				t.Helper()
				writeBytes(t, e.primary(), newerSchemaDoc)
			},
		},
		{
			name: "newer_schema_backup",
			damage: func(t *testing.T, e *env) {
				t.Helper()
				writeBytes(t, e.backup(), newerSchemaDoc)
			},
		},
		{
			name: "both_unreadable",
			damage: func(t *testing.T, e *env) {
				t.Helper()
				e.fsys.FailPath(atomicwritetest.OpOpen, e.primary(), 1, eio).
					FailPath(atomicwritetest.OpOpen, e.backup(), 1, eio)
			},
		},
		{
			name: "only_copy_read_eio",
			damage: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.Remove(e.backup()))
				e.fsys.FailPath(atomicwritetest.OpRead, e.primary(), 1, eio)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			save(t, e.store(), dns.State{}, srvA)
			tt.damage(t, e)
			before := readBytes(t, e.primary())
			beforeBackup, _ := os.ReadFile(e.backup())

			_, err := e.store().Load(t.Context())

			require.Error(t, err)
			assert.Equal(t, before, readBytes(t, e.primary()))

			if beforeBackup != nil {
				assert.Equal(t, beforeBackup, readBytes(t, e.backup()))
			}

			assert.Empty(t, corruptFiles(t, e.primary()))
			assert.Empty(t, corruptFiles(t, e.backup()))
		})
	}
}

// An unreadable copy is skipped but neither set aside nor
// overwritten: EIO or EACCES does not prove it is corrupt.
func TestStore_Load_unreadableCopy(t *testing.T) {
	t.Parallel()

	for _, op := range []atomicwritetest.Op{atomicwritetest.OpOpen, atomicwritetest.OpRead} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.store()
			gen1 := save(t, s, dns.State{}, srvA)
			gen1Bytes := readBytes(t, e.primary())
			gen2 := save(t, s, gen1, srvA, srvB)
			writeBytes(t, e.primary(), gen1Bytes)
			e.fsys.FailPath(op, e.primary(), 1, ioErr(syscall.EIO))

			st := e.load(t)

			assert.Equal(t, gen2, st)
			assert.Equal(
				t,
				gen1Bytes,
				readBytes(t, e.primary()),
				"unreadable copy must not be overwritten",
			)
			assert.Empty(t, corruptFiles(t, e.primary()))
		})
	}
}

// A backup that can be read but not written is used for recovery
// and left as it is.
func TestStore_Load_backupReadOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	gen1 := save(t, s, dns.State{}, srvA)
	gen1Bytes := readBytes(t, e.backup())
	gen2 := save(t, s, gen1, srvA, srvB)
	writeBytes(t, e.backup(), gen1Bytes) // stale
	e.fsys.FailPath(atomicwritetest.OpCreateTemp, e.backupSub(), 1, syscall.EROFS)

	st := e.load(t)

	assert.Equal(t, gen2, st)
	assert.Equal(t, gen1Bytes, readBytes(t, e.backup()), "a read-only backup must not be healed")
}

// A copy that could not be read at Load is not replaced by the next
// write either: it may hold a newer generation.
func TestStore_Save_primaryUnreadable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	gen1 := save(t, s, dns.State{}, srvA)
	gen1Bytes := readBytes(t, e.backup())
	save(t, s, gen1, srvA, srvB)
	primaryBytes := readBytes(t, e.primary())
	writeBytes(t, e.backup(), gen1Bytes) // backup behind, e.g. after a compensation

	eio := ioErr(syscall.EIO)
	e.fsys.FailPath(atomicwritetest.OpOpen, e.primary(), 1, eio).
		FailPath(atomicwritetest.OpOpen, e.primary(), 2, eio)

	s = e.store()
	cur, err := s.Load(t.Context())
	require.NoError(t, err)
	require.Equal(t, uint64(1), cur.Generation)
	_, err = s.Save(t.Context(), cur, []netip.Addr{srvC})

	require.Error(t, err)
	assert.Equal(t, primaryBytes, readBytes(t, e.primary()))
	assert.Equal(t, gen1Bytes, readBytes(t, e.backup()))
}

// A damaged or conflicting copy found right before a write is set
// aside, then both copies get the new generation.
func TestStore_Save_suspectCopy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		damage func(t *testing.T, e *env) string
	}{
		{
			name: "backup_invalid",
			damage: func(t *testing.T, e *env) string {
				t.Helper()
				writeBytes(t, e.backup(), []byte("garbage"))

				return e.backup()
			},
		},
		{
			name: "primary_invalid",
			damage: func(t *testing.T, e *env) string {
				t.Helper()
				writeBytes(t, e.primary(), []byte("garbage"))

				return e.primary()
			},
		},
		{
			name: "backup_conflict",
			damage: func(t *testing.T, e *env) string {
				t.Helper()
				other := newEnv(t)
				save(t, other.store(), dns.State{}, srvC)
				writeBytes(t, e.backup(), readBytes(t, other.backup()))

				return e.backup()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.store()
			cur := save(t, s, dns.State{}, srvA)
			aside := tt.damage(t, e)

			st := save(t, s, cur, srvB)

			assert.Equal(t, uint64(2), st.Generation)
			assert.Len(t, corruptFiles(t, aside), 1)
			e.assertCopiesEqual(t)
		})
	}
}

// With backup.required=false an unreadable backup copy is left
// alone and the primary is still written.
func TestStore_Save_optionalBackupUnreadable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.BackupRequired = false
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	before := readBytes(t, e.backup())
	e.fsys.FailPath(atomicwritetest.OpOpen, e.backup(), 1, ioErr(syscall.EACCES))

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvB})

	require.NoError(t, err)
	assert.Equal(t, uint64(2), st.Generation)
	assert.Equal(t, before, readBytes(t, e.backup()))
}

// A crash at any point of a write leaves a layout from which the
// highest valid generation wins and the copies are healed.
func TestStore_Load_crash(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		fail        func(e *env)
		wantGen     uint64
		wantServers []netip.Addr
	}{
		{
			name: "after_compensation", wantGen: 3, wantServers: []netip.Addr{srvA},
			fail: func(
				e *env,
			) {
				e.fsys.FailPath(
					atomicwritetest.OpRename,
					e.backup(),
					1,
					errInjected,
				)
			},
		},
		{
			name: "backup_renamed_dir_sync_lost", wantGen: 3, wantServers: []netip.Addr{srvA},
			fail: func(
				e *env,
			) {
				e.fsys.FailPath(
					atomicwritetest.OpSyncDir,
					e.backupSub(),
					1,
					errInjected,
				)
			},
		},
		{
			name: "primary_renamed_dir_sync_lost", wantGen: 3, wantServers: []netip.Addr{srvA},
			fail: func(
				e *env,
			) {
				e.fsys.FailPath(
					atomicwritetest.OpSyncDir,
					e.cfg.StateDir,
					1,
					errInjected,
				)
			},
		},
		{
			name: "compensation_lost", wantGen: 2, wantServers: []netip.Addr{srvA, srvB},
			fail: func(e *env) {
				e.fsys.FailPath(atomicwritetest.OpRename, e.backup(), 1, errInjected).
					FailPath(atomicwritetest.OpRename, e.primary(), 2, errInjected)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.store()
			cur := save(t, s, dns.State{}, srvA)

			tt.fail(e)

			_, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})
			require.Error(t, err)

			st := e.load(t)
			assert.Equal(t, tt.wantGen, st.Generation)
			assert.Equal(t, tt.wantServers, st.Servers)
			e.assertCopiesEqual(t)
			e.assertNoTemp(t)
		})
	}
}

// Setting a copy aside twice in the same second keeps both files.
func TestStore_Load_setAsideCollision(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	save(t, e.store(), dns.State{}, srvA)

	writeBytes(t, e.primary(), []byte("first"))
	e.load(t)
	writeBytes(t, e.primary(), []byte("second"))
	e.load(t)

	assert.Len(t, corruptFiles(t, e.primary()), 2)
}

// A backup that was not mounted at startup but holds a newer
// generation is never overwritten with a lower one; only a restart is safe.
func TestStore_Save_backupAhead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	save(t, s, save(t, s, dns.State{}, srvA), srvA, srvB)
	backupBytes := readBytes(t, e.backup())
	require.NoError(t, os.Remove(e.primary()))
	offline := e.cfg.BackupDir + ".offline"
	require.NoError(t, os.Rename(e.cfg.BackupDir, offline))

	empty := e.load(t) // system disk replaced, backup not mounted yet
	require.Equal(t, uint64(0), empty.Generation)
	require.NoError(t, os.Rename(offline, e.cfg.BackupDir)) // mounted late

	s = e.store()
	_, err := s.Save(t.Context(), empty, []netip.Addr{srvC})
	require.ErrorIs(t, err, dns.ErrStateCorrupted)
	assert.NoFileExists(t, e.primary(), "a rejected write must not touch the primary")
	require.ErrorIs(t, s.HealBackup(t.Context(), empty), dns.ErrStateCorrupted)
	assert.Equal(t, backupBytes, readBytes(t, e.backup()))

	st := e.load(t)
	assert.Equal(t, uint64(2), st.Generation)
	assert.Equal(t, []netip.Addr{srvA, srvB}, st.Servers)
}

// A backup from a newer schema is not overwritten by a write.
func TestStore_Save_backupNewerSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	writeBytes(t, e.backup(), newerSchemaDoc)

	_, err := s.Save(t.Context(), cur, []netip.Addr{srvB})

	require.ErrorIs(t, err, dns.ErrStateCorrupted)
	assert.Equal(t, newerSchemaDoc, readBytes(t, e.backup()))
}

// An unreadable backup copy rejects the write before anything
// changes.
func TestStore_Save_backupUnreadable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	before := readBytes(t, e.primary())
	e.fsys.FailPath(atomicwritetest.OpOpen, e.backup(), 1, ioErr(syscall.EACCES))

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvB})

	require.ErrorIs(t, err, dns.ErrBackupUnavailable)
	assert.Equal(t, cur, st)
	assert.Equal(t, before, readBytes(t, e.primary()))
}

// A write is rejected up front when the required backup is missing,
// and nothing changes on disk.
func TestStore_Save_backupRequiredMissing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	before := readBytes(t, e.primary())
	require.NoError(t, os.RemoveAll(e.cfg.BackupDir))

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, dns.ErrBackupUnavailable)
	assert.Equal(t, cur, st)
	assert.Equal(t, before, readBytes(t, e.primary()))
	assert.NoDirExists(t, e.cfg.BackupDir)
}

// With backup.required=false the change goes to the primary only,
// and the missing mount point is not created.
func TestStore_Save_backupOptional(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.BackupRequired = false
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	require.NoError(t, os.RemoveAll(e.cfg.BackupDir))

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.NoError(t, err)
	assert.Equal(t, uint64(2), st.Generation)
	assert.Equal(t, st, e.load(t))
	assert.NoDirExists(t, e.cfg.BackupDir, "the backup mount point is never created")
}

// The store never creates directories on the backup side beyond its
// own subdirectory.
func TestStore_Save_noMkdirAllOnBackup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.fsys.FailPath(atomicwritetest.OpMkdirAll, e.cfg.BackupDir, 1, errInjected)
	s := e.store()

	save(t, s, save(t, s, dns.State{}, srvA), srvB)

	e.assertCopiesEqual(t)
}

// A backup write failing at any step (ENOSPC included) is
// rolled back by a compensating write with generation cur+2; HealBackup
// then catches the backup up and a restart keeps the old servers.
func TestStore_Save_backupFails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		op   atomicwritetest.Op
		n    int
		err  error
	}{
		{name: "write_enospc", op: atomicwritetest.OpWrite, n: 1, err: syscall.ENOSPC},
		{name: "sync", op: atomicwritetest.OpSync, n: 1, err: errInjected},
		{name: "close", op: atomicwritetest.OpClose, n: 2, err: errInjected}, // 1 is the probe
		{name: "rename", op: atomicwritetest.OpRename, n: 1, err: errInjected},
		{name: "dir_sync", op: atomicwritetest.OpSyncDir, n: 1, err: errInjected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.store()
			cur := save(t, s, dns.State{}, srvA)

			e.fsys.FailPath(tt.op, e.backupSub(), tt.n, tt.err)

			st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

			require.ErrorIs(t, err, dns.ErrBackupUnavailable)
			require.ErrorIs(t, err, tt.err)
			assert.Equal(t, uint64(3), st.Generation)
			assert.Equal(t, []netip.Addr{srvA}, st.Servers)
			e.assertNoTemp(t)

			require.NoError(t, s.HealBackup(t.Context(), st))
			e.assertCopiesEqual(t)
			assert.Equal(t, st, e.load(t), "rejected servers must not come back")
		})
	}
}

// After a compensated failure the next write continues the
// generation: N+3 in both copies.
func TestStore_Save_afterCompensation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)

	e.fsys.FailPath(atomicwritetest.OpRename, e.backup(), 1, errInjected)

	back, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})
	require.ErrorIs(t, err, dns.ErrBackupUnavailable)

	st := save(t, s, back, srvB)

	assert.Equal(t, uint64(4), st.Generation)
	e.assertCopiesEqual(t)
	assert.Equal(t, st, e.load(t))
}

// When the compensating write fails too, the store reports
// corruption; the primary keeps the rejected change, the backup the old one.
func TestStore_Save_compensationFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	oldBackup := readBytes(t, e.backup())
	e.fsys.FailPath(atomicwritetest.OpRename, e.backup(), 1, errInjected).
		FailPath(atomicwritetest.OpRename, e.primary(), 2, errInjected)

	_, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, dns.ErrStateCorrupted)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, oldBackup, readBytes(t, e.backup()))
	e.assertNoTemp(t)
	assert.Positive(t, e.log.count(slog.LevelError))
}

// A primary write failing before its rename changes nothing.
func TestStore_Save_primaryFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	before := readBytes(t, e.primary())
	e.fsys.FailPath(atomicwritetest.OpRename, e.primary(), 1, errInjected)

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, errInjected)
	require.NotErrorIs(t, err, dns.ErrBackupUnavailable)
	assert.Equal(t, cur, st)
	assert.Equal(t, before, readBytes(t, e.primary()))
	assert.Equal(t, before, readBytes(t, e.backup()))
	e.assertNoTemp(t)
}

// A primary renamed but not durable is compensated like a failed
// backup write, so the rejected change cannot come back on restart.
func TestStore_Save_primaryNotDurable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)

	e.fsys.FailPath(atomicwritetest.OpSyncDir, e.cfg.StateDir, 1, errInjected)

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, atomicwrite.ErrNotDurable)
	require.NotErrorIs(t, err, dns.ErrBackupUnavailable, "maps to a plain Internal error")
	assert.Equal(t, uint64(3), st.Generation)
	assert.Equal(t, []netip.Addr{srvA}, st.Servers)
	assert.Equal(t, st, e.load(t))
}

// The generation, not updated_at, decides; a clock going backwards
// changes nothing.
func TestStore_Save_clockBackwards(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tick := fixedNow
	e.clock = func() time.Time {
		tick = tick.Add(-time.Hour)

		return tick
	}
	s := e.store()

	st := save(t, s, save(t, s, save(t, s, dns.State{}, srvA), srvB), srvC)

	got := e.load(t)
	assert.Equal(t, uint64(3), got.Generation)
	assert.Equal(t, st.Servers, got.Servers)
}

func TestStore_Save_canceledContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := e.store().Save(ctx, dns.State{}, []netip.Addr{srvA})

	require.ErrorIs(t, err, context.Canceled)
	assert.NoFileExists(t, e.primary())
}

// The backup counts as available only if its directory exists, is a
// directory, is a mount point when required, and is writable.
func TestStore_Available(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, e *env)
		wantErr bool
	}{
		{name: "ok", setup: func(*testing.T, *env) {}},
		{
			name: "missing", wantErr: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.RemoveAll(e.cfg.BackupDir))
			},
		},
		{
			name: "not_dir", wantErr: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.RemoveAll(e.cfg.BackupDir))
				writeBytes(t, e.cfg.BackupDir, nil)
			},
		},
		{
			name: "not_mountpoint", wantErr: true,
			setup: func(_ *testing.T, e *env) { e.cfg.RequireMountpoint = true },
		},
		{
			name: "subdir_is_file", wantErr: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				writeBytes(t, e.backupSub(), nil)
			},
		},
		{
			name: "read_only", wantErr: true,
			setup: func(_ *testing.T, e *env) {
				e.fsys.FailPath(atomicwritetest.OpCreateTemp, e.backupSub(), 1, syscall.EROFS)
			},
		},
		{
			name: "subdir_symlink", wantErr: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.Symlink(t.TempDir(), e.backupSub()))
			},
		},
		{
			name: "subdir_sync_fails", wantErr: true,
			setup: func(_ *testing.T, e *env) {
				e.fsys.FailPath(atomicwritetest.OpSyncDir, e.cfg.BackupDir, 1, errInjected)
			},
		},
		{
			name: "probe_remove_fails", wantErr: true,
			setup: func(_ *testing.T, e *env) {
				e.fsys.FailPath(atomicwritetest.OpRemove, e.backupSub(), 1, errInjected)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.setup(t, e)

			err := e.store().BackupAvailable(t.Context())

			if !tt.wantErr {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, dns.ErrBackupUnavailable)
			e.load(t)
			e.assertNoTemp(t)
		})
	}
}

// A backup that missed changes is caught up; one that is current is
// left alone; one that cannot be read or written is reported.
func TestStore_HealBackup(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) (*env, *storage.Store, dns.State, []byte) {
		t.Helper()
		e := newEnv(t)
		s := e.store()
		gen1 := save(t, s, dns.State{}, srvA)
		gen1Bytes := readBytes(t, e.backup())

		return e, s, save(t, s, gen1, srvA, srvB), gen1Bytes
	}

	t.Run("stale", func(t *testing.T) {
		t.Parallel()
		e, s, cur, gen1 := setup(t)
		writeBytes(t, e.backup(), gen1)

		require.NoError(t, s.HealBackup(t.Context(), cur))

		e.assertCopiesEqual(t)
		assert.Empty(t, corruptFiles(t, e.backup()), "an older valid copy is not corruption")
	})
	t.Run("up_to_date", func(t *testing.T) {
		t.Parallel()
		e, s, cur, _ := setup(t)
		before, err := os.Stat(e.backup())
		require.NoError(t, err)

		require.NoError(t, s.HealBackup(t.Context(), cur))

		after, err := os.Stat(e.backup())
		require.NoError(t, err)
		assert.True(t, os.SameFile(before, after), "must not rewrite a current copy")
	})
	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		e, s, cur, _ := setup(t)
		writeBytes(t, e.backup(), []byte("garbage"))

		require.NoError(t, s.HealBackup(t.Context(), cur))

		e.assertCopiesEqual(t)
		assert.Len(t, corruptFiles(t, e.backup()), 1)
	})
	t.Run("never_set", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)

		require.NoError(t, e.store().HealBackup(t.Context(), dns.State{}))

		assert.NoFileExists(t, e.backup())
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		e, s, cur, gen1 := setup(t)
		writeBytes(t, e.backup(), gen1)
		e.fsys.FailPath(atomicwritetest.OpOpen, e.backup(), 1, ioErr(syscall.EIO))

		require.ErrorIs(t, s.HealBackup(t.Context(), cur), dns.ErrBackupUnavailable)

		assert.Equal(t, gen1, readBytes(t, e.backup()))
	})
	t.Run("unavailable", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, os.RemoveAll(e.cfg.BackupDir))

		err := e.store().HealBackup(t.Context(), dns.State{Generation: 1})

		require.ErrorIs(t, err, dns.ErrBackupUnavailable)
	})
}

func TestStore_Commit(t *testing.T) {
	t.Parallel()

	remote := dns.State{
		Servers:    []netip.Addr{srvA, srvB},
		Generation: 5,
		NodeID:     nodeB,
		UpdatedAt:  fixedNow.Add(-time.Hour),
	}

	t.Run("writes_as_is", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := e.store()
		cur := save(t, s, dns.State{}, srvA)

		st, err := s.Commit(t.Context(), cur, remote)

		require.NoError(t, err)
		assert.Equal(t, remote, st)
		e.assertCopiesEqual(t)
		assert.Equal(t, remote, e.load(t))
	})

	t.Run("not_newer", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := e.store()
		cur := save(t, s, dns.State{}, srvA)
		before := readBytes(t, e.primary())

		st, err := s.Commit(t.Context(), cur, dns.State{Servers: []netip.Addr{srvB}, Generation: 1})

		require.Error(t, err)
		assert.Equal(t, cur, st)
		assert.Equal(t, before, readBytes(t, e.primary()))
	})

	t.Run("crash_between_copies", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := e.store()
		cur := save(t, s, dns.State{}, srvA)
		_, err := s.Commit(t.Context(), cur, remote)
		require.NoError(t, err)

		// The process died after the primary copy: the backup is still cur.
		old := newEnv(t)
		oldStore := old.store()
		save(t, oldStore, dns.State{}, srvA)
		writeBytes(t, e.backup(), readBytes(t, old.backup()))

		assert.Equal(t, remote, e.load(t))
		e.assertCopiesEqual(t)
	})
}

// A follower never creates a generation of its own: a failed commit
// puts the previous state back in both copies.
func TestStore_Commit_backupWriteFailsRestoresPrevious(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		op   atomicwritetest.Op
		err  error
	}{
		{name: "write_enospc", op: atomicwritetest.OpWrite, err: syscall.ENOSPC},
		{name: "rename", op: atomicwritetest.OpRename, err: errInjected},
		{name: "dir_sync", op: atomicwritetest.OpSyncDir, err: errInjected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.store()
			cur := save(t, s, dns.State{}, srvA)
			next := dns.State{Servers: []netip.Addr{srvB}, Generation: 7, NodeID: nodeB, UpdatedAt: fixedNow}

			e.fsys.FailPath(tt.op, e.backupSub(), 1, tt.err)

			st, err := s.Commit(t.Context(), cur, next)

			require.ErrorIs(t, err, dns.ErrBackupUnavailable)
			assert.Equal(t, cur, st)
			assert.Equal(t, cur, e.load(t))
			e.assertCopiesEqual(t)
			e.assertNoTemp(t)

			again, err := s.Commit(t.Context(), cur, next)
			require.NoError(t, err, "the same state must commit once the disk is back")
			assert.Equal(t, next, again)
		})
	}
}

func TestStore_Commit_primaryNotDurable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)

	e.fsys.FailPath(atomicwritetest.OpSyncDir, e.cfg.StateDir, 1, errInjected)

	st, err := s.Commit(t.Context(), cur, dns.State{Servers: []netip.Addr{srvB}, Generation: 4})

	require.ErrorIs(t, err, atomicwrite.ErrNotDurable)
	assert.Equal(t, cur, st)
	assert.Equal(t, cur, e.load(t))
}

// When the restore fails too, the store reports corruption: the primary
// holds the newer state, which is only the primary node's state, so a
// restart that loads it is safe.
func TestStore_Commit_restoreFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	next := dns.State{Servers: []netip.Addr{srvB}, Generation: 7, NodeID: nodeB, UpdatedAt: fixedNow}

	e.fsys.FailPath(atomicwritetest.OpRename, e.backup(), 1, errInjected).
		FailPath(atomicwritetest.OpRename, e.primary(), 2, errInjected)

	_, err := s.Commit(t.Context(), cur, next)

	require.ErrorIs(t, err, dns.ErrStateCorrupted)
	e.assertNoTemp(t)
	assert.Equal(t, next, e.load(t))
}

func TestStore_Save_backupReplacedThenPrimaryLost(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)

	e.fsys.FailPath(atomicwritetest.OpSyncDir, e.backupSub(), 1, errInjected)

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvB})

	require.ErrorIs(t, err, dns.ErrBackupUnavailable)
	require.NotErrorIs(t, err, dns.ErrStateCorrupted)
	require.NoError(t, os.RemoveAll(e.cfg.StateDir))
	assert.Equal(t, st, e.load(t))
	assert.Equal(t, []netip.Addr{srvA}, st.Servers)
	assert.Equal(t, uint64(3), st.Generation)
}

func TestStore_Save_backupCompensationFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)

	e.fsys.FailPath(atomicwritetest.OpSyncDir, e.backupSub(), 1, errInjected).
		FailPath(atomicwritetest.OpRename, e.backup(), 2, errInjected)

	_, err := s.Save(t.Context(), cur, []netip.Addr{srvB})

	require.ErrorIs(t, err, dns.ErrStateCorrupted)
}

// A failed final removal must remain distinguishable from an unconfigured
// empty list, including when only the backup disk survives the restart.
func TestStore_removeAllRestart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	store := e.store()
	initial := save(t, store, e.load(t), srvA)
	path := filepath.Join(t.TempDir(), "resolv.conf")
	require.NoError(t, os.WriteFile(path, []byte("search corp\nnameserver 10.0.0.1\n"), 0o600))
	rf, err := resolvfile.New(path, resolvfile.ModeAuto, atomicwrite.OS{}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	failing := &failedApply{ResolvFile: rf}
	cfg := dns.Config{MaxServers: 3, BackupRequired: true}
	svc := dns.New(cfg, initial, store, failing, time.Now, slog.New(slog.DiscardHandler))
	_, err = svc.Remove(t.Context(), []string{srvA.String()})
	require.ErrorIs(t, err, dns.ErrApply)
	require.True(t, svc.Snapshot().ApplyEmpty)
	require.NoError(t, os.RemoveAll(e.cfg.StateDir))
	restored := e.load(t)
	require.True(t, restored.ApplyEmpty)
	restarted := dns.New(cfg, restored, e.store(), rf, time.Now, slog.New(slog.DiscardHandler))
	obs, err := restarted.Reapply(t.Context())
	require.NoError(t, err)
	assert.Equal(t, dns.StatusInSync, obs.Status)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "search corp\n", string(raw))
}

type failedApply struct{ dns.ResolvFile }

func (*failedApply) Apply(context.Context, dns.FileSnapshot, []netip.Addr) (dns.Fingerprint, error) {
	return "", errInjected
}

func TestStore_compensatePreservesEmptyIntent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cur := save(t, e.store(), e.load(t), srvA)
	cleared := save(t, e.store(), cur)
	require.True(t, cleared.ApplyEmpty)
	e.fsys.FailPath(atomicwritetest.OpRename, e.backupSub(), 1, errInjected)
	back, err := e.store().Save(t.Context(), cleared, []netip.Addr{srvB})
	require.ErrorIs(t, err, dns.ErrBackupUnavailable)
	assert.True(t, back.ApplyEmpty)
	assert.Empty(t, back.Servers)
	restored := e.load(t)
	assert.Equal(t, back.Generation, restored.Generation)
	assert.True(t, restored.ApplyEmpty)
	assert.Empty(t, restored.Servers)
}
