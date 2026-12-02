package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
)

const (
	stateFile    = "state.json"
	backupSubdir = "dnsmgr"
	dirPerm      = 0o750
	filePerm     = 0o640
)

var errNotDir = errors.New("not a directory")

// Config locates the two copies.
type Config struct {
	// StateDir holds the primary copy (system disk). Created if missing.
	StateDir string
	// BackupDir is the mount point of the backup disk. It is never created:
	// a missing mount point means the backup is unavailable.
	BackupDir string
	// BackupRequired rejects writes while the backup is unavailable.
	BackupRequired bool
	// RequireMountpoint treats BackupDir as available only if it is a mount
	// point (its st_dev differs from its parent's).
	RequireMountpoint bool
}

// Store keeps the desired state in a primary and a backup copy
// (fs-durability §4–§5).
//
// Store is not safe for concurrent use: dns.Service serializes all calls
// with its write mutex.
type Store struct {
	cfg  Config
	fsys atomicwrite.FS
	w    *atomicwrite.Writer
	now  func() time.Time
	log  *slog.Logger
}

// New returns a Store. fsys is atomicwrite.OS{} in production.
func New(cfg Config, fsys atomicwrite.FS, now func() time.Time, log *slog.Logger) *Store {
	return &Store{cfg: cfg, fsys: fsys, w: atomicwrite.New(fsys), now: now, log: log}
}

// PrimaryPath is the path of the primary copy.
func (s *Store) PrimaryPath() string { return filepath.Join(s.cfg.StateDir, stateFile) }

// BackupPath is the path of the backup copy.
func (s *Store) BackupPath() string {
	return filepath.Join(s.cfg.BackupDir, backupSubdir, stateFile)
}

// BackupAvailable reports whether the backup copy can be written. The error
// wraps dns.ErrBackupUnavailable and says why. It creates only our
// subdirectory inside BackupDir, never BackupDir itself.
func (s *Store) BackupAvailable(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check backup: %w", err)
	}
	if err := s.checkBackupDir(); err != nil {
		return fmt.Errorf("%w: %w", dns.ErrBackupUnavailable, err)
	}

	return nil
}

// Load reads both copies, picks the valid one with the highest generation
// and heals the other (fs-durability §4). Invalid copies are kept aside as
// state.json.corrupt-<unix-ts>. With no valid copy it returns an empty state
// with generation 0. It fails only if the context is done.
func (s *Store) Load(ctx context.Context) (dns.State, error) {
	if err := ctx.Err(); err != nil {
		return dns.State{}, fmt.Errorf("load state: %w", err)
	}

	backupOK := s.BackupAvailable(ctx) == nil
	if err := os.MkdirAll(s.cfg.StateDir, dirPerm); err != nil {
		s.log.Warn("cannot create state dir", "path", s.cfg.StateDir, "err", err)
	}

	primary := s.readCopy(s.PrimaryPath(), true)
	backup := copyResult{path: s.BackupPath(), unavailable: true}
	if backupOK {
		backup = s.readCopy(s.BackupPath(), true)
	}

	chosen, ok := pick(primary, backup, s.log)
	if !ok {
		s.log.Warn("no valid state copy, starting with empty desired state",
			"primary", primary.describe(), "backup", backup.describe())
		s.setAside(primary)
		s.setAside(backup)

		return dns.State{}, nil
	}

	for _, c := range []copyResult{primary, backup} {
		if c.unavailable || (c.valid && sameState(c.state, chosen)) {
			continue
		}
		s.setAside(c)
		if err := s.writeCopy(c.path, chosen); err != nil {
			s.log.Warn("cannot heal state copy", "path", c.path, "generation", chosen.Generation, "err", err)

			continue
		}
		s.log.Info("state copy healed", "path", c.path, "generation", chosen.Generation, "was", c.describe())
	}

	return chosen, nil
}

// Save commits servers as the next generation after cur (fs-durability §5).
//
// It returns the state actually on disk:
//   - success: generation cur+1 with servers, in both copies;
//   - backup write failed: a compensating write put cur's servers into the
//     primary with generation cur+2; the error wraps dns.ErrBackupUnavailable;
//   - the compensating write failed too: the error wraps dns.ErrStateCorrupted
//     and the returned state must not be used;
//   - primary write failed: cur unchanged.
//
// With BackupRequired false an unavailable backup is skipped with a warning.
func (s *Store) Save(ctx context.Context, cur dns.State, servers []netip.Addr) (dns.State, error) {
	if err := ctx.Err(); err != nil {
		return cur, fmt.Errorf("save state: %w", err)
	}

	backupErr := s.BackupAvailable(ctx)
	if backupErr != nil && s.cfg.BackupRequired {
		return cur, backupErr
	}

	next := dns.State{
		Servers:    slices.Clone(servers),
		Generation: cur.Generation + 1,
		NodeID:     cur.NodeID,
		UpdatedAt:  s.now().UTC(),
	}
	if err := s.writeCopy(s.PrimaryPath(), next); err != nil {
		return cur, fmt.Errorf("write primary state: %w", err)
	}

	if backupErr != nil {
		s.log.Warn("backup unavailable, state written to primary only",
			"generation", next.Generation, "err", backupErr)

		return next, nil
	}

	if err := s.writeCopy(s.BackupPath(), next); err != nil {
		return s.compensate(cur, next, err)
	}

	return next, nil
}

// HealBackup rewrites the backup copy from cur if it is missing, invalid or
// older. It is a no-op while the backup is unavailable.
func (s *Store) HealBackup(ctx context.Context, cur dns.State) error {
	if err := s.BackupAvailable(ctx); err != nil {
		return err
	}
	if cur.Generation == 0 {
		return nil
	}

	c := s.readCopy(s.BackupPath(), false)
	if c.valid && c.state.Generation >= cur.Generation {
		return nil
	}

	s.setAside(c)
	if err := s.writeCopy(s.BackupPath(), cur); err != nil {
		return fmt.Errorf("heal backup copy: %w", err)
	}
	s.log.Info("backup copy healed", "path", s.BackupPath(), "generation", cur.Generation, "was", c.describe())

	return nil
}

// compensate puts the previous servers back into the primary with a
// generation above the rejected one, so a restart cannot resurrect it.
func (s *Store) compensate(cur, rejected dns.State, backupErr error) (dns.State, error) {
	back := dns.State{
		Servers:    slices.Clone(cur.Servers),
		Generation: rejected.Generation + 1,
		NodeID:     cur.NodeID,
		UpdatedAt:  s.now().UTC(),
	}
	if err := s.writeCopy(s.PrimaryPath(), back); err != nil {
		s.log.Error("compensating write failed, state copies diverged",
			"rejected_generation", rejected.Generation, "backup_err", backupErr, "err", err)

		return dns.State{}, fmt.Errorf("%w: write backup: %w; compensating write: %w",
			dns.ErrStateCorrupted, backupErr, err)
	}
	s.log.Warn("backup write failed, change rolled back",
		"rejected_generation", rejected.Generation, "generation", back.Generation, "err", backupErr)

	return back, fmt.Errorf("%w: write backup: %w", dns.ErrBackupUnavailable, backupErr)
}

func (s *Store) checkBackupDir() error {
	info, err := os.Stat(s.cfg.BackupDir)
	if err != nil {
		return fmt.Errorf("stat backup dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("backup dir %s: %w", s.cfg.BackupDir, errNotDir)
	}
	if s.cfg.RequireMountpoint {
		if err := checkMountpoint(s.cfg.BackupDir, info); err != nil {
			return err
		}
	}

	sub := filepath.Join(s.cfg.BackupDir, backupSubdir)
	if err := os.Mkdir(sub, dirPerm); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create backup subdir: %w", err)
	}

	probe, err := s.fsys.CreateTemp(sub, ".probe.*.tmp")
	if err != nil {
		return fmt.Errorf("backup dir not writable: %w", err)
	}
	name := probe.Name()
	closeErr := probe.Close()
	removeErr := s.fsys.Remove(name)
	if err := errors.Join(closeErr, removeErr); err != nil {
		return fmt.Errorf("backup write probe: %w", err)
	}

	return nil
}

var errNotMountpoint = errors.New("not a mount point")

func checkMountpoint(dir string, info fs.FileInfo) error {
	parent, err := os.Stat(filepath.Dir(filepath.Clean(dir)))
	if err != nil {
		return fmt.Errorf("stat parent of backup dir: %w", err)
	}
	st, ok1 := info.Sys().(*syscall.Stat_t)
	pst, ok2 := parent.Sys().(*syscall.Stat_t)
	if ok1 && ok2 && st.Dev == pst.Dev {
		return fmt.Errorf("backup dir %s: %w", dir, errNotMountpoint)
	}

	return nil
}

func (s *Store) writeCopy(path string, st dns.State) error {
	if err := os.MkdirAll(filepath.Dir(path), dirPerm); err != nil {
		return fmt.Errorf("create dir for %s: %w", path, err)
	}
	data, err := encode(st)
	if err != nil {
		return err
	}
	if err := s.w.Replace(path, data, filePerm); err != nil {
		return fmt.Errorf("write state copy: %w", err)
	}

	return nil
}

// copyResult is what reading one copy produced.
type copyResult struct {
	path        string
	state       dns.State
	valid       bool
	missing     bool
	unavailable bool
	err         error
}

func (c copyResult) describe() string {
	switch {
	case c.unavailable:
		return "unavailable"
	case c.missing:
		return "missing"
	case c.valid:
		return "generation " + strconv.FormatUint(c.state.Generation, 10)
	default:
		return "invalid: " + c.err.Error()
	}
}

func (s *Store) readCopy(path string, removeStale bool) copyResult {
	if removeStale {
		if removed, err := s.w.RemoveStale(path); err != nil {
			s.log.Warn("cannot remove stale temp files", "path", path, "err", err)
		} else if len(removed) > 0 {
			s.log.Info("removed stale temp files", "files", removed)
		}
	}

	f, err := os.Open(path) //nolint:gosec // the path comes from config
	if errors.Is(err, fs.ErrNotExist) {
		return copyResult{path: path, missing: true}
	}
	if err != nil {
		// Unreadable (EIO on a dying disk, EACCES): unusable, but not proof
		// of corruption, so it is neither set aside nor overwritten.
		return copyResult{path: path, unavailable: true, err: err}
	}
	defer func() { _ = f.Close() }()

	st, err := decode(f)
	if err != nil {
		return copyResult{path: path, err: err}
	}

	return copyResult{path: path, state: st, valid: true}
}

// setAside renames an invalid copy to state.json.corrupt-<unix-ts>.
func (s *Store) setAside(c copyResult) {
	if c.valid || c.missing || c.unavailable {
		return
	}
	dst := c.path + ".corrupt-" + strconv.FormatInt(s.now().Unix(), 10)
	if err := s.fsys.Rename(c.path, dst); err != nil {
		s.log.Warn("cannot set aside invalid state copy", "path", c.path, "err", err)

		return
	}
	s.log.Warn("invalid state copy set aside", "path", c.path, "moved_to", dst, "err", c.err)
}

// pick chooses the copy to trust: the valid one with the highest
// generation. Equal generations with different content cannot happen by
// construction; if they do, both are suspect and the primary is kept.
func pick(primary, backup copyResult, log *slog.Logger) (dns.State, bool) {
	switch {
	case primary.valid && backup.valid:
		if primary.state.Generation == backup.state.Generation && !sameState(primary.state, backup.state) {
			log.Error("state copies have the same generation but different content, keeping primary",
				"generation", primary.state.Generation,
				"primary", primary.state.Servers, "backup", backup.state.Servers)

			return primary.state, true
		}
		if backup.state.Generation > primary.state.Generation {
			return backup.state, true
		}

		return primary.state, true
	case primary.valid:
		return primary.state, true
	case backup.valid:
		return backup.state, true
	default:
		return dns.State{}, false
	}
}

func sameState(a, b dns.State) bool {
	return a.Generation == b.Generation && a.NodeID == b.NodeID &&
		a.UpdatedAt.Equal(b.UpdatedAt) && slices.Equal(a.Servers, b.Servers)
}
