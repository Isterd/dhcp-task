package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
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
	// probeBase names the write probe; its temp files match
	// atomicwrite.TempPattern(probeBase) and are swept on Load.
	probeBase = "probe"
	dirPerm   = 0o750
	filePerm  = 0o640
	// maxAsideTries bounds the search for a free .corrupt-<ts> name.
	maxAsideTries = 100
)

var (
	errNotDir        = errors.New("not a directory")
	errNotMountpoint = errors.New("not a mount point")
	errNoStatT       = errors.New("cannot tell whether it is a mount point")
	// errCopyAhead: a copy holds a newer generation than the state in
	// memory, e.g. the backup disk was mounted after a start with an empty
	// system disk. Writing would lower the generation on disk.
	errCopyAhead = errors.New("state copy is ahead of the loaded state")
	// errCopyUnreadable: a copy that a write would replace cannot be read,
	// so it is unknown what the write would destroy.
	errCopyUnreadable = errors.New("state copy unreadable")
	// errUnreadable: a copy could not be read (EIO, EACCES) and no valid copy
	// exists. Starting empty could later overwrite it.
	errUnreadable = errors.New("state copy unreadable and no valid copy found")
	// errDowngrade: a copy was written by a newer schema; this build must
	// not load it or overwrite it.
	errDowngrade = errors.New("state copy written by a newer dnsmgr")
	// errConflict marks a copy set aside because it has the same generation
	// as the chosen one but different content.
	errConflict   = errors.New("same generation, different content")
	errNoFreeName = errors.New("no free name to set the copy aside")
)

// FS is the file system the store works on: the writer's FS plus reads and
// directory creation. atomicwrite.OS implements it; tests use
// atomicwritetest.FaultFS.
type FS interface {
	atomicwrite.FS
	Open(name string) (fs.File, error)
	Stat(name string) (fs.FileInfo, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
}

// Config locates the two copies.
type Config struct {
	// NodeID is stamped into every written copy.
	NodeID string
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
	fsys FS
	w    *atomicwrite.Writer
	now  func() time.Time
	log  *slog.Logger
}

// New returns a Store. fsys is atomicwrite.OS{} in production.
func New(cfg Config, fsys FS, now func() time.Time, log *slog.Logger) *Store {
	return &Store{cfg: cfg, fsys: fsys, w: atomicwrite.New(fsys), now: now, log: log}
}

// PrimaryPath is the path of the primary copy.
func (s *Store) PrimaryPath() string { return filepath.Join(s.cfg.StateDir, stateFile) }

// BackupPath is the path of the backup copy.
func (s *Store) BackupPath() string { return filepath.Join(s.backupSub(), stateFile) }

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
// state.json.corrupt-<unix-ts>. The backup is read whenever it can be
// opened; it is healed only if it is also writable.
//
// With no copy at all it returns an empty state with generation 0. It
// refuses to load (returns an error) when a copy has a newer schema, or
// when no copy is valid and one of them could not be read: starting empty
// then would let the next write overwrite settings that may still exist.
func (s *Store) Load(ctx context.Context) (dns.State, error) {
	if err := ctx.Err(); err != nil {
		return dns.State{}, fmt.Errorf("load state: %w", err)
	}

	if err := s.ensureStateDir(); err != nil {
		s.log.Warn("cannot create state dir", "path", s.cfg.StateDir, "err", err)
	}
	backupWritable := s.BackupAvailable(ctx) == nil
	s.removeStale(filepath.Join(s.backupSub(), probeBase))

	primary := s.readCopy(s.PrimaryPath(), true)
	backup := s.readCopy(s.BackupPath(), true)

	if err := refuseLoad(primary, backup); err != nil {
		return dns.State{}, fmt.Errorf("primary %s, backup %s: %w", primary.describe(), backup.describe(), err)
	}

	chosen, conflict, ok := pick(primary, backup, s.log)
	if !ok {
		s.log.Warn("no valid state copy, starting with empty desired state",
			"primary", primary.describe(), "backup", backup.describe())
		s.setAside(primary)
		s.setAside(backup)

		return dns.State{}, nil
	}
	if conflict {
		backup.valid, backup.err = false, errConflict
	}

	s.heal(primary, chosen, true)
	s.heal(backup, chosen, backupWritable)

	return chosen, nil
}

// Save commits servers as the next generation after cur (fs-durability §5).
//
// It always returns the state that is on disk now, error or not, and the
// caller must adopt it (except after dns.ErrStateCorrupted):
//   - success: generation cur+1 with servers, in both copies;
//   - backup write failed: a compensating write put cur's servers into the
//     primary with generation cur+2; the error wraps dns.ErrBackupUnavailable;
//   - primary renamed but not durable: the same compensating write;
//   - the compensating write failed too, or the backup is ahead of cur or
//     from a newer schema: the error wraps dns.ErrStateCorrupted and the
//     returned state must not be used;
//   - rejected before writing (backup unavailable or unreadable, primary
//     write failed before its rename): cur unchanged.
//
// With BackupRequired false an unavailable backup is skipped with a warning.
func (s *Store) Save(ctx context.Context, cur dns.State, servers []netip.Addr) (dns.State, error) {
	if err := ctx.Err(); err != nil {
		return cur, fmt.Errorf("save state: %w", err)
	}

	skip, err := s.precheck(ctx, cur)
	if err != nil {
		return cur, err
	}

	next := s.stamp(servers, cur.Generation+1)
	if err := s.ensureStateDir(); err != nil {
		return cur, fmt.Errorf("write primary state: %w", err)
	}
	if err := s.writeCopy(s.PrimaryPath(), next); err != nil {
		err = fmt.Errorf("write primary state: %w", err)
		if errors.Is(err, atomicwrite.ErrNotDurable) {
			return s.compensate(cur, next, err)
		}

		return cur, err
	}

	if skip != nil {
		s.log.Warn("backup unavailable, state written to primary only",
			"generation", next.Generation, "err", skip)

		return next, nil
	}

	if err := s.writeCopy(s.BackupPath(), next); err != nil {
		return s.compensate(cur, next, fmt.Errorf("%w: write backup: %w", dns.ErrBackupUnavailable, err))
	}

	return next, nil
}

// HealBackup rewrites the backup copy from cur if it is missing, invalid or
// older. It fails with dns.ErrBackupUnavailable while the backup cannot be
// written or read, and with dns.ErrStateCorrupted if the backup is ahead
// of cur: then only a restart (which loads the backup) is safe.
func (s *Store) HealBackup(ctx context.Context, cur dns.State) error {
	if err := s.BackupAvailable(ctx); err != nil {
		return err
	}

	c, err := s.inspect(s.BackupPath(), cur)
	if err != nil {
		return backupErr(err)
	}
	switch {
	case c.missing && cur.Generation == 0:
		return nil
	case c.valid && !c.suspect && c.state.Generation == cur.Generation:
		return nil
	}

	if c.suspect {
		s.setAside(c.copyResult)
	}
	if err := s.writeCopy(s.BackupPath(), cur); err != nil {
		return fmt.Errorf("%w: heal backup copy: %w", dns.ErrBackupUnavailable, err)
	}
	s.log.Info("backup copy healed", "path", s.BackupPath(), "generation", cur.Generation, "was", c.describe())

	return nil
}

func (s *Store) backupSub() string { return filepath.Join(s.cfg.BackupDir, backupSubdir) }

// precheck decides whether a write may start. It reads both copies first:
// a write must never replace a copy that is unreadable, from a newer
// schema or ahead of cur. skip is why the backup will not be written (nil:
// it will be); err rejects the write. Suspect copies are set aside only
// once the write is allowed.
func (s *Store) precheck(ctx context.Context, cur dns.State) (skip, err error) {
	skip = s.BackupAvailable(ctx)
	if skip != nil && s.cfg.BackupRequired {
		return nil, skip
	}

	primary, err := s.inspect(s.PrimaryPath(), cur)
	if err != nil {
		return nil, fmt.Errorf("primary copy: %w", err)
	}

	var backup backupCheck
	if skip == nil {
		backup, err = s.inspect(s.BackupPath(), cur)
		switch {
		case errors.Is(err, errCopyUnreadable) && !s.cfg.BackupRequired:
			// Optional backup: leave the unreadable copy alone, write the
			// primary only (REQ-6).
			skip, backup = backupErr(err), backupCheck{}
		case err != nil:
			return nil, backupErr(err)
		}
	}

	for _, c := range []backupCheck{primary, backup} {
		if c.suspect {
			s.setAside(c.copyResult)
		}
	}

	return skip, nil
}

// backupErr classifies an inspect error of the backup copy: unreadable
// means the backup is unavailable; anything else passes through.
func backupErr(err error) error {
	if errors.Is(err, errCopyUnreadable) {
		return fmt.Errorf("%w: backup copy: %w", dns.ErrBackupUnavailable, err)
	}

	return err
}

// backupCheck is a read copy plus whether it must be set aside before it
// is overwritten.
type backupCheck struct {
	copyResult

	suspect bool
}

// inspect reads a copy that a write is about to replace and refuses the
// write when that could lose data.
func (s *Store) inspect(path string, cur dns.State) (backupCheck, error) {
	c := s.readCopy(path, false)
	switch {
	case c.unreadable:
		return backupCheck{}, fmt.Errorf("%w: %w", errCopyUnreadable, c.err)
	case c.newer:
		return backupCheck{}, fmt.Errorf("%w: %w: %w", dns.ErrStateCorrupted, errDowngrade, c.err)
	case c.valid && c.state.Generation > cur.Generation:
		return backupCheck{}, fmt.Errorf("%w: %w: %s at generation %d, loaded %d; restart to recover from it",
			dns.ErrStateCorrupted, errCopyAhead, path, c.state.Generation, cur.Generation)
	case c.valid && c.state.Generation == cur.Generation && !sameState(c.state, cur):
		s.log.Error("state copy has the loaded generation but different content",
			"path", path, "generation", cur.Generation, "copy", c.state.Servers, "loaded", cur.Servers)
		c.err = errConflict

		return backupCheck{copyResult: c, suspect: true}, nil
	case !c.valid && !c.missing:
		return backupCheck{copyResult: c, suspect: true}, nil
	}

	return backupCheck{copyResult: c}, nil
}

// compensate puts the previous servers back into the primary with a
// generation above the rejected one, so a restart cannot resurrect it.
// cause is returned on success.
func (s *Store) compensate(cur, rejected dns.State, cause error) (dns.State, error) {
	back := s.stamp(cur.Servers, rejected.Generation+1)
	if err := s.writeCopy(s.PrimaryPath(), back); err != nil {
		s.log.Error("compensating write failed, state copies diverged",
			"rejected_generation", rejected.Generation, "cause", cause, "err", err)

		return dns.State{}, fmt.Errorf("%w: %w; compensating write: %w", dns.ErrStateCorrupted, cause, err)
	}
	s.log.Warn("write failed, change rolled back",
		"rejected_generation", rejected.Generation, "generation", back.Generation, "err", cause)

	return back, cause
}

func (s *Store) stamp(servers []netip.Addr, gen uint64) dns.State {
	return dns.State{
		Servers:    slices.Clone(servers),
		Generation: gen,
		NodeID:     s.cfg.NodeID,
		UpdatedAt:  s.now().UTC(),
	}
}

// heal rewrites c from chosen unless it already matches, cannot be read
// (unreadable is not proof of corruption) or may not be written.
func (s *Store) heal(c copyResult, chosen dns.State, writable bool) {
	if !writable || c.unreadable || (c.valid && sameState(c.state, chosen)) {
		return
	}
	s.setAside(c)
	if err := s.writeCopy(c.path, chosen); err != nil {
		s.log.Warn("cannot heal state copy", "path", c.path, "generation", chosen.Generation, "err", err)

		return
	}
	s.log.Info("state copy healed", "path", c.path, "generation", chosen.Generation, "was", c.describe())
}

func (s *Store) checkBackupDir() error {
	info, err := s.fsys.Stat(s.cfg.BackupDir)
	if err != nil {
		return fmt.Errorf("stat backup dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("backup dir %s: %w", s.cfg.BackupDir, errNotDir)
	}
	if s.cfg.RequireMountpoint {
		if err := s.checkMountpoint(info); err != nil {
			return err
		}
	}

	if err := s.ensureBackupSub(); err != nil {
		return err
	}

	probe, err := s.fsys.CreateTemp(s.backupSub(), atomicwrite.TempPattern(probeBase))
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

// ensureBackupSub creates our subdirectory inside the backup mount point
// and checks that it is a real directory.
func (s *Store) ensureBackupSub() error {
	sub := s.backupSub()
	switch err := s.fsys.Mkdir(sub, dirPerm); {
	case err == nil:
		if err := s.fsys.SyncDir(s.cfg.BackupDir); err != nil {
			return fmt.Errorf("sync backup dir after creating %s: %w", sub, err)
		}
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("create backup subdir: %w", err)
	default:
		// A symlink here could point back to the system disk.
		info, err := s.fsys.Lstat(sub)
		if err != nil {
			return fmt.Errorf("stat backup subdir: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("backup subdir %s: %w", sub, errNotDir)
		}
	}

	return nil
}

func (s *Store) checkMountpoint(info fs.FileInfo) error {
	dir := s.cfg.BackupDir
	parent, err := s.fsys.Stat(filepath.Dir(filepath.Clean(dir)))
	if err != nil {
		return fmt.Errorf("stat parent of backup dir: %w", err)
	}
	st, ok1 := info.Sys().(*syscall.Stat_t)
	pst, ok2 := parent.Sys().(*syscall.Stat_t)
	switch {
	case !ok1 || !ok2:
		return fmt.Errorf("backup dir %s: %w", dir, errNoStatT)
	case st.Dev == pst.Dev:
		return fmt.Errorf("backup dir %s: %w", dir, errNotMountpoint)
	}

	return nil
}

// ensureStateDir creates StateDir and makes its entry durable. The backup
// side never goes through here: its mount point must not be created.
func (s *Store) ensureStateDir() error {
	if _, err := s.fsys.Stat(s.cfg.StateDir); err == nil {
		return nil
	}
	// Only the immediate parent is fsynced; deeper new levels are assumed
	// to exist already (the systemd StateDirectory does).
	if err := s.fsys.MkdirAll(s.cfg.StateDir, dirPerm); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	if err := s.fsys.SyncDir(filepath.Dir(filepath.Clean(s.cfg.StateDir))); err != nil {
		return fmt.Errorf("sync parent of state dir: %w", err)
	}

	return nil
}

// writeCopy replaces one copy. It creates no directories.
func (s *Store) writeCopy(path string, st dns.State) error {
	data, err := encode(st)
	if err != nil {
		return err
	}
	if err := s.w.Replace(path, data, filePerm); err != nil {
		return fmt.Errorf("write state copy: %w", err)
	}

	return nil
}

// copyResult is what reading one copy produced. At most one of valid,
// missing, unreadable, newer is set; none means the copy is invalid.
type copyResult struct {
	path       string
	state      dns.State
	valid      bool
	missing    bool
	unreadable bool
	newer      bool
	err        error
}

func (c copyResult) describe() string {
	switch {
	case c.missing:
		return "missing"
	case c.valid:
		return "generation " + strconv.FormatUint(c.state.Generation, 10)
	case c.unreadable:
		return "unreadable: " + c.err.Error()
	case c.newer:
		return "newer schema: " + c.err.Error()
	default:
		return "invalid: " + c.err.Error()
	}
}

func (s *Store) readCopy(path string, removeStale bool) copyResult {
	if removeStale {
		s.removeStale(path)
	}

	f, err := s.fsys.Open(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return copyResult{path: path, missing: true}
	case err != nil:
		return copyResult{path: path, unreadable: true, err: err}
	}
	defer func() { _ = f.Close() }()

	st, err := decode(f)
	switch {
	case errors.Is(err, errRead):
		return copyResult{path: path, unreadable: true, err: err}
	case errors.Is(err, errNewerSchema):
		return copyResult{path: path, newer: true, err: err}
	case err != nil:
		return copyResult{path: path, err: err}
	}

	return copyResult{path: path, state: st, valid: true}
}

// removeStale deletes temp files of path left by a crash.
func (s *Store) removeStale(path string) {
	removed, err := s.w.RemoveStale(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		s.log.Warn("cannot remove stale temp files", "path", path, "err", err)
	case len(removed) > 0:
		s.log.Info("removed stale temp files", "files", removed)
	}
}

// setAside renames a copy that is about to be overwritten to
// state.json.corrupt-<unix-ts>[-N], never replacing an earlier one.
func (s *Store) setAside(c copyResult) {
	if c.missing || c.unreadable {
		return
	}
	base := c.path + ".corrupt-" + strconv.FormatInt(s.now().Unix(), 10)
	for i := range maxAsideTries {
		dst := base
		if i > 0 {
			dst += "-" + strconv.Itoa(i)
		}
		if _, err := s.fsys.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := s.fsys.Rename(c.path, dst); err != nil {
			s.log.Warn("cannot set aside state copy", "path", c.path, "err", err)

			return
		}
		s.log.Warn("state copy set aside", "path", c.path, "moved_to", dst, "reason", c.err)

		return
	}
	s.log.Warn("cannot set aside state copy", "path", c.path, "err", errNoFreeName)
}

// refuseLoad returns an error when loading could later destroy data.
func refuseLoad(primary, backup copyResult) error {
	if primary.newer || backup.newer {
		return fmt.Errorf("load state: %w", errDowngrade)
	}
	if !primary.valid && !backup.valid && (primary.unreadable || backup.unreadable) {
		return fmt.Errorf("load state: %w", errUnreadable)
	}

	return nil
}

// pick chooses the copy to trust: the valid one with the highest
// generation. Equal generations with different content cannot happen by
// construction; if they do, the primary is kept and conflict is true.
func pick(primary, backup copyResult, log *slog.Logger) (dns.State, bool, bool) {
	switch {
	case primary.valid && backup.valid:
		if primary.state.Generation == backup.state.Generation && !sameState(primary.state, backup.state) {
			log.Error("state copies have the same generation but different content, keeping primary",
				"generation", primary.state.Generation,
				"primary", primary.state.Servers, "backup", backup.state.Servers)

			return primary.state, true, true
		}
		if backup.state.Generation > primary.state.Generation {
			return backup.state, false, true
		}

		return primary.state, false, true
	case primary.valid:
		return primary.state, false, true
	case backup.valid:
		return backup.state, false, true
	default:
		return dns.State{}, false, false
	}
}

func sameState(a, b dns.State) bool {
	return a.Generation == b.Generation && a.NodeID == b.NodeID &&
		a.UpdatedAt.Equal(b.UpdatedAt) && slices.Equal(a.Servers, b.Servers)
}
