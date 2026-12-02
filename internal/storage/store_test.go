package storage_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite/atomicwritetest"
	"github.com/yadro/dnsmgr/internal/storage"
)

var (
	errInjected = errors.New("injected")
	fixedNow    = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	srvA        = netip.MustParseAddr("10.0.0.1")
	srvB        = netip.MustParseAddr("10.0.0.2")
)

type env struct {
	cfg  storage.Config
	fsys *atomicwritetest.FaultFS
}

// newEnv lays out a state dir and an existing backup mount point under
// t.TempDir(). Mount-point checking is off: a temp dir never is one.
func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	backup := filepath.Join(root, "backup")
	require.NoError(t, os.Mkdir(backup, 0o750))

	return &env{
		cfg: storage.Config{
			StateDir:       filepath.Join(root, "state"),
			BackupDir:      backup,
			BackupRequired: true,
		},
		fsys: atomicwritetest.New(atomicwrite.OS{}),
	}
}

func (e *env) store() *storage.Store {
	return storage.New(e.cfg, e.fsys, func() time.Time { return fixedNow }, slog.New(slog.DiscardHandler))
}

func (e *env) primary() string { return e.store().PrimaryPath() }
func (e *env) backup() string  { return e.store().BackupPath() }

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // reads a file the test created under t.TempDir()
	require.NoError(t, err)

	return b
}

func writeBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, b, 0o600))
}

// save commits servers on top of cur and fails the test on error.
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

// REQ-5: a committed change is in both copies before Save returns.
func TestStore_Save_writesBothCopies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur, err := s.Load(t.Context())
	require.NoError(t, err)

	st := save(t, s, cur, srvA, srvB)

	assert.Equal(t, uint64(1), st.Generation)
	assert.Equal(t, []netip.Addr{srvA, srvB}, st.Servers)
	assert.Equal(t, fixedNow, st.UpdatedAt)
	assert.Equal(t, readBytes(t, e.primary()), readBytes(t, e.backup()))

	loaded, err := e.store().Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, st, loaded)
}

// REQ-6: no copies at all is a first start: generation 0, empty desired.
func TestStore_Load_empty(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	st, err := e.store().Load(t.Context())

	require.NoError(t, err)
	assert.Equal(t, uint64(0), st.Generation)
	assert.Empty(t, st.Servers)
	assert.NoFileExists(t, e.primary())
}

// REQ-6: recovery picks the valid copy with the highest generation and
// heals the other; a damaged copy is set aside, not deleted.
func TestStore_Load_recovery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// damage turns the two-generation layout into the scenario.
		damage      func(t *testing.T, e *env, gen1 []byte)
		wantGen     uint64
		wantServers []netip.Addr
		wantAside   func(e *env) string
	}{
		{
			name:        "both_current",
			damage:      func(*testing.T, *env, []byte) {},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
		},
		{
			name: "primary_missing",
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.Remove(e.primary()))
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
		},
		{
			name: "backup_missing",
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				require.NoError(t, os.Remove(e.backup()))
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
		},
		{
			name: "backup_newer",
			damage: func(t *testing.T, e *env, gen1 []byte) {
				t.Helper()
				writeBytes(t, e.primary(), gen1)
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
		},
		{
			name: "primary_newer",
			damage: func(t *testing.T, e *env, gen1 []byte) {
				t.Helper()
				writeBytes(t, e.backup(), gen1)
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
		},
		{
			name: "primary_bad_checksum",
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				b := strings.Replace(string(readBytes(t, e.primary())), "10.0.0.2", "10.0.0.9", 1)
				writeBytes(t, e.primary(), []byte(b))
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
			wantAside:   (*env).primary,
		},
		{
			name: "primary_truncated",
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				b := readBytes(t, e.primary())
				writeBytes(t, e.primary(), b[:len(b)/2])
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
			wantAside:   (*env).primary,
		},
		{
			name: "backup_garbage",
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(t, e.backup(), []byte("\x00garbage"))
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
			wantAside:   (*env).backup,
		},
		{
			name: "backup_newer_primary_empty",
			damage: func(t *testing.T, e *env, _ []byte) {
				t.Helper()
				writeBytes(t, e.primary(), nil)
			},
			wantGen:     2,
			wantServers: []netip.Addr{srvA, srvB},
			wantAside:   (*env).primary,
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
			tt.damage(t, e, gen1Bytes)

			st, err := e.store().Load(t.Context())

			require.NoError(t, err)
			assert.Equal(t, tt.wantGen, st.Generation)
			assert.Equal(t, tt.wantServers, st.Servers)
			assert.Equal(t, readBytes(t, e.primary()), readBytes(t, e.backup()), "copies must be healed")
			if tt.wantAside != nil {
				assert.Len(t, corruptFiles(t, tt.wantAside(e)), 1, "damaged copy must be kept aside")
			}
		})
	}
}

// REQ-6: with both copies damaged the service starts empty and keeps both
// damaged files for inspection.
func TestStore_Load_bothCorrupt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	save(t, e.store(), dns.State{}, srvA)
	writeBytes(t, e.primary(), []byte("{"))
	writeBytes(t, e.backup(), []byte("}"))

	st, err := e.store().Load(t.Context())

	require.NoError(t, err)
	assert.Equal(t, uint64(0), st.Generation)
	assert.Len(t, corruptFiles(t, e.primary()), 1)
	assert.Len(t, corruptFiles(t, e.backup()), 1)
}

// REQ-6: a temp file left by a crash mid-write is removed and ignored.
func TestStore_Load_staleTemp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	st := save(t, e.store(), dns.State{}, srvA)
	stale := filepath.Join(e.cfg.StateDir, ".state.json.999.tmp")
	writeBytes(t, stale, []byte(`{"half":`))

	got, err := e.store().Load(t.Context())

	require.NoError(t, err)
	assert.Equal(t, st, got)
	assert.NoFileExists(t, stale)
}

// REQ-6: an unavailable backup at startup does not stop the load and is not
// created.
func TestStore_Load_backupUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	st := save(t, e.store(), dns.State{}, srvA)
	require.NoError(t, os.RemoveAll(e.cfg.BackupDir))

	got, err := e.store().Load(t.Context())

	require.NoError(t, err)
	assert.Equal(t, st, got)
	assert.NoDirExists(t, e.cfg.BackupDir, "the backup mount point is never created")
}

// REQ-5: a write is rejected up front when the required backup is missing,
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
}

// REQ-5: with backup.required=false the change goes to the primary only.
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
	loaded, err := e.store().Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, st, loaded)
}

// REQ-5: a failed backup write is rolled back by a compensating write with
// generation cur+2, so a restart cannot resurrect the rejected change.
func TestStore_Save_backupWriteFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA) // renames: primary 1, backup 2
	e.fsys.Fail(atomicwritetest.OpRename, 4, errInjected)

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, dns.ErrBackupUnavailable)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, uint64(3), st.Generation)
	assert.Equal(t, []netip.Addr{srvA}, st.Servers)

	loaded, err := e.store().Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, uint64(3), loaded.Generation)
	assert.Equal(t, []netip.Addr{srvA}, loaded.Servers, "rejected servers must not come back")
	assert.Equal(t, readBytes(t, e.primary()), readBytes(t, e.backup()))
}

// REQ-5: when the compensating write fails too, the store reports
// corruption instead of pretending either state is committed.
func TestStore_Save_compensationFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	e.fsys.Fail(atomicwritetest.OpRename, 4, errInjected).Fail(atomicwritetest.OpRename, 5, errInjected)

	_, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, dns.ErrStateCorrupted)
}

// REQ-5: a failed primary write leaves both copies and the state untouched.
func TestStore_Save_primaryWriteFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.store()
	cur := save(t, s, dns.State{}, srvA)
	before := readBytes(t, e.primary())
	e.fsys.Fail(atomicwritetest.OpRename, 3, errInjected)

	st, err := s.Save(t.Context(), cur, []netip.Addr{srvA, srvB})

	require.ErrorIs(t, err, errInjected)
	require.NotErrorIs(t, err, dns.ErrBackupUnavailable)
	assert.Equal(t, cur, st)
	assert.Equal(t, before, readBytes(t, e.primary()))
	assert.Equal(t, before, readBytes(t, e.backup()))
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

// REQ-5: a backup that came back after an outage is caught up.
func TestStore_HealBackup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.BackupRequired = false
	s := e.store()
	gen1 := save(t, s, dns.State{}, srvA)
	gen1Bytes := readBytes(t, e.backup())
	gen2 := save(t, s, gen1, srvA, srvB)
	writeBytes(t, e.backup(), gen1Bytes) // backup missed gen 2

	require.NoError(t, s.HealBackup(t.Context(), gen2))
	assert.Equal(t, readBytes(t, e.primary()), readBytes(t, e.backup()))

	// Up to date: nothing is rewritten.
	info, err := os.Stat(e.backup())
	require.NoError(t, err)
	require.NoError(t, s.HealBackup(t.Context(), gen2))
	again, err := os.Stat(e.backup())
	require.NoError(t, err)
	assert.True(t, os.SameFile(info, again))
}

func TestStore_HealBackup_unavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	require.NoError(t, os.RemoveAll(e.cfg.BackupDir))

	err := e.store().HealBackup(t.Context(), dns.State{Generation: 1})

	require.ErrorIs(t, err, dns.ErrBackupUnavailable)
}

// REQ-5: with require_mountpoint a plain directory is not a backup disk.
func TestStore_BackupAvailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	require.NoError(t, e.store().BackupAvailable(t.Context()))

	e.cfg.RequireMountpoint = true
	require.ErrorIs(t, e.store().BackupAvailable(t.Context()), dns.ErrBackupUnavailable)

	e.cfg.RequireMountpoint = false
	file := filepath.Join(t.TempDir(), "file")
	writeBytes(t, file, nil)
	e.cfg.BackupDir = file
	require.ErrorIs(t, e.store().BackupAvailable(t.Context()), dns.ErrBackupUnavailable)
}
