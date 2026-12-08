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
	"github.com/yadro/dnsmgr/internal/logattr"
)

const (
	stateFile     = "state.json"
	backupSubdir  = "dnsmgr"
	probeBase     = "probe"
	dirPerm       = 0o750
	filePerm      = 0o640
	maxAsideTries = 100
)

var (
	errNotDir        = errors.New("not a directory")
	errNotMountpoint = errors.New("not a mount point")
	errNoStatT       = errors.New("cannot tell whether it is a mount point")
	// The backup was mounted after a start with an empty system disk: writing
	// would lower the generation on disk.
	errCopyAhead      = errors.New("state copy is ahead of the loaded state")
	errCopyUnreadable = errors.New("state copy unreadable")
	errUnreadable     = errors.New("state copy unreadable and no valid copy found")
	errDowngrade      = errors.New("state copy written by a newer dnsmgr")
	errConflict       = errors.New("same generation, different content")
	errNoFreeName     = errors.New("no free name to set the copy aside")
	errNotNewer       = errors.New("committed state is not newer than the loaded one")
)

type FS interface {
	atomicwrite.FS
	Open(name string) (fs.File, error)
	Stat(name string) (fs.FileInfo, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
}

type Config struct {
	NodeID   string
	StateDir string
	// BackupDir is a mount point and is never created.
	BackupDir      string
	BackupRequired bool
	// RequireMountpoint: st_dev of BackupDir must differ from its parent's.
	RequireMountpoint bool
}

// Store is not safe for concurrent use; dns.Service serializes calls.
type Store struct {
	cfg  Config
	fsys FS
	w    *atomicwrite.Writer
	now  func() time.Time
	log  *slog.Logger
}

func New(cfg Config, fsys FS, now func() time.Time, log *slog.Logger) *Store {
	return &Store{cfg: cfg, fsys: fsys, w: atomicwrite.New(fsys), now: now, log: log}
}

func (s *Store) PrimaryPath() string { return filepath.Join(s.cfg.StateDir, stateFile) }

func (s *Store) BackupPath() string { return filepath.Join(s.backupSub(), stateFile) }

func (s *Store) BackupAvailable(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check backup: %w", err)
	}

	if err := s.checkBackupDir(); err != nil {
		return fmt.Errorf("%w: %w", dns.ErrBackupUnavailable, err)
	}

	return nil
}

// Load picks the valid copy with the highest generation and heals the other.
// It refuses to start empty when a copy is unreadable or from a newer schema:
// the next write could destroy it.
func (s *Store) Load(ctx context.Context) (dns.State, error) {
	if err := ctx.Err(); err != nil {
		return dns.State{}, fmt.Errorf("load state: %w", err)
	}

	if err := s.ensureStateDir(); err != nil {
		s.log.Warn("cannot create state dir", logattr.Path, s.cfg.StateDir, logattr.Err, err)
	}

	backupWritable := s.BackupAvailable(ctx) == nil
	s.removeStale(filepath.Join(s.backupSub(), probeBase))

	primary := s.readCopy(s.PrimaryPath(), true)
	backup := s.readCopy(s.BackupPath(), true)

	if err := refuseLoad(primary, backup); err != nil {
		return dns.State{}, fmt.Errorf(
			"primary %s, backup %s: %w",
			primary.describe(),
			backup.describe(),
			err,
		)
	}

	chosen, conflict, ok := pick(primary, backup, s.log)
	if !ok {
		s.log.Warn(
			"no valid state copy, starting with empty desired state",
			"primary", primary.describe(),
			"backup", backup.describe(),
		)
		s.setAside(primary)
		s.setAside(backup)

		return dns.State{}, nil
	}

	if conflict {
		backup.valid = false
		backup.err = errConflict
	}

	s.heal(primary, chosen, true)
	s.heal(backup, chosen, backupWritable)

	return chosen, nil
}

// Save returns the state now on disk, even with an error, and the caller adopts
// it; after dns.ErrStateCorrupted the state is unusable. A failed backup write
// is rolled back with generation cur+2.
func (s *Store) Save(ctx context.Context, cur dns.State, servers []netip.Addr) (dns.State, error) {
	next := s.stamp(servers, cur.Generation+1)
	next.ApplyEmpty = len(servers) == 0 && (len(cur.Servers) > 0 || cur.ApplyEmpty)

	return s.persist(ctx, cur, next, s.compensate)
}

// Commit writes next as is: a state committed by another node keeps its
// generation, node and time. A failed write puts cur back instead of
// compensating with a new generation, which this node must never create.
func (s *Store) Commit(ctx context.Context, cur, next dns.State) (dns.State, error) {
	if next.Generation <= cur.Generation {
		return cur, fmt.Errorf(
			"commit generation %d over %d: %w",
			next.Generation,
			cur.Generation,
			errNotNewer,
		)
	}

	return s.persist(ctx, cur, next.Clone(), s.restore)
}

// HealBackup catches the backup up with cur. dns.ErrStateCorrupted means the
// backup is ahead of cur and only a restart is safe.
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

	s.log.Info(
		"backup copy healed",
		logattr.Path, s.BackupPath(),
		logattr.Generation, cur.Generation,
		"was", c.describe(),
	)

	return nil
}

// rollback undoes a write that failed after the primary copy changed;
// backupReplaced means the backup holds next, though not durably.
type rollback func(cur, rejected dns.State, cause error, backupReplaced bool) (dns.State, error)

func (s *Store) persist(ctx context.Context, cur, next dns.State, undo rollback) (dns.State, error) {
	if err := ctx.Err(); err != nil {
		return cur, fmt.Errorf("save state: %w", err)
	}

	skip, err := s.precheck(ctx, cur)
	if err != nil {
		return cur, err
	}

	if err := s.ensureStateDir(); err != nil {
		return cur, fmt.Errorf("write primary state: %w", err)
	}

	if err := s.writeCopy(s.PrimaryPath(), next); err != nil {
		err = fmt.Errorf("write primary state: %w", err)
		if errors.Is(err, atomicwrite.ErrNotDurable) {
			return undo(cur, next, err, false)
		}

		return cur, err
	}

	if skip != nil {
		s.log.Warn(
			"backup unavailable, state written to primary only",
			logattr.Generation, next.Generation,
			logattr.Err, skip,
		)

		return next, nil
	}

	if err := s.writeCopy(s.BackupPath(), next); err != nil {
		return undo(
			cur,
			next,
			fmt.Errorf("%w: write backup: %w", dns.ErrBackupUnavailable, err),
			errors.Is(err, atomicwrite.ErrNotDurable),
		)
	}

	return next, nil
}

func (s *Store) backupSub() string { return filepath.Join(s.cfg.BackupDir, backupSubdir) }

// precheck reads both copies before a write: one that is unreadable, from a
// newer schema or ahead of cur must not be replaced.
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
			skip = backupErr(err)
			backup = backupCheck{}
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

func backupErr(err error) error {
	if errors.Is(err, errCopyUnreadable) {
		return fmt.Errorf("%w: backup copy: %w", dns.ErrBackupUnavailable, err)
	}

	return err
}

type backupCheck struct {
	copyResult

	suspect bool
}

func (s *Store) inspect(path string, cur dns.State) (backupCheck, error) {
	c := s.readCopy(path, false)
	switch {
	case c.unreadable:
		return backupCheck{}, fmt.Errorf("%w: %w", errCopyUnreadable, c.err)
	case c.newer:
		return backupCheck{}, fmt.Errorf("%w: %w: %w", dns.ErrStateCorrupted, errDowngrade, c.err)
	case c.valid && c.state.Generation > cur.Generation:
		return backupCheck{}, fmt.Errorf(
			"%w: %w: %s at generation %d, loaded %d; restart to recover from it",
			dns.ErrStateCorrupted,
			errCopyAhead,
			path,
			c.state.Generation,
			cur.Generation,
		)
	case c.valid && c.state.Generation == cur.Generation && !sameState(c.state, cur):
		s.log.Error(
			"state copy conflicts with the loaded state",
			logattr.Path, path,
			logattr.Generation, cur.Generation,
			"copy", c.state.Servers,
			"loaded", cur.Servers,
		)
		c.err = errConflict

		return backupCheck{copyResult: c, suspect: true}, nil
	case !c.valid && !c.missing:
		return backupCheck{copyResult: c, suspect: true}, nil
	}

	return backupCheck{copyResult: c}, nil
}

// compensate writes cur's servers with a generation above the rejected one,
// so a restart cannot bring the rejected change back.
func (s *Store) compensate(cur, rejected dns.State, cause error, backupReplaced bool) (dns.State, error) {
	back := s.stamp(cur.Servers, rejected.Generation+1)
	back.ApplyEmpty = cur.ApplyEmpty

	paths := []string{s.PrimaryPath()}
	if backupReplaced {
		// Restore the surviving backup first: the system disk may be lost
		// immediately after the client receives the rejection.
		paths = []string{s.BackupPath(), s.PrimaryPath()}
	}

	for _, path := range paths {
		if err := s.writeCopy(path, back); err != nil {
			s.log.Error(
				"compensating write failed, state copies diverged",
				logattr.Path, path,
				"rejected_generation", rejected.Generation,
				"cause", cause,
				logattr.Err, err,
			)

			return dns.State{}, fmt.Errorf(
				"%w: %w; compensating write to %s: %w",
				dns.ErrStateCorrupted,
				cause,
				path,
				err,
			)
		}
	}

	s.log.Warn(
		"write failed, change rolled back",
		"rejected_generation", rejected.Generation,
		logattr.Generation, back.Generation,
		logattr.Err, cause,
	)

	return back, cause
}

// restore puts cur back byte for byte. The rejected state is not wrong, only
// not written everywhere, so its generation may come again later.
func (s *Store) restore(cur, rejected dns.State, cause error, backupReplaced bool) (dns.State, error) {
	paths := []string{s.PrimaryPath()}
	if backupReplaced {
		paths = append(paths, s.BackupPath())
	}

	for _, path := range paths {
		if err := s.writeCopy(path, cur); err != nil {
			s.log.Error(
				"restoring a state copy failed, state copies diverged",
				logattr.Path, path,
				"rejected_generation", rejected.Generation,
				logattr.Err, err,
			)

			return dns.State{}, fmt.Errorf(
				"%w: %w; restore %s: %w",
				dns.ErrStateCorrupted,
				cause,
				path,
				err,
			)
		}
	}

	s.log.Warn(
		"write failed, previous state restored",
		"rejected_generation", rejected.Generation,
		logattr.Generation, cur.Generation,
		logattr.Err, cause,
	)

	return cur, cause
}

func (s *Store) stamp(servers []netip.Addr, gen uint64) dns.State {
	return dns.State{
		Servers:    slices.Clone(servers),
		Generation: gen,
		NodeID:     s.cfg.NodeID,
		UpdatedAt:  s.now().UTC(),
	}
}

// Unreadable is not proof of corruption: such a copy is not overwritten.
func (s *Store) heal(c copyResult, chosen dns.State, writable bool) {
	if !writable || c.unreadable || (c.valid && sameState(c.state, chosen)) {
		return
	}

	s.setAside(c)

	if err := s.writeCopy(c.path, chosen); err != nil {
		s.log.Warn(
			"cannot heal state copy",
			logattr.Path, c.path,
			logattr.Generation, chosen.Generation,
			logattr.Err, err,
		)

		return
	}

	s.log.Info(
		"state copy healed",
		logattr.Path, c.path,
		logattr.Generation, chosen.Generation,
		"was", c.describe(),
	)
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

func (s *Store) ensureStateDir() error {
	if _, err := s.fsys.Stat(s.cfg.StateDir); err == nil {
		return nil
	}
	// Only the immediate parent is fsynced; systemd creates the rest.
	if err := s.fsys.MkdirAll(s.cfg.StateDir, dirPerm); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	if err := s.fsys.SyncDir(filepath.Dir(filepath.Clean(s.cfg.StateDir))); err != nil {
		return fmt.Errorf("sync parent of state dir: %w", err)
	}

	return nil
}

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

func (s *Store) removeStale(path string) {
	removed, err := s.w.RemoveStale(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		s.log.Warn("cannot remove stale temp files", logattr.Path, path, logattr.Err, err)
	case len(removed) > 0:
		s.log.Info("removed stale temp files", logattr.Files, removed)
	}
}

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
			s.log.Warn("cannot set aside state copy", logattr.Path, c.path, logattr.Err, err)

			return
		}

		s.log.Warn("state copy set aside", logattr.Path, c.path, "moved_to", dst, logattr.Reason, c.err)

		return
	}

	s.log.Warn("cannot set aside state copy", logattr.Path, c.path, logattr.Err, errNoFreeName)
}

func refuseLoad(primary, backup copyResult) error {
	if primary.newer || backup.newer {
		return fmt.Errorf("load state: %w", errDowngrade)
	}

	if !primary.valid && !backup.valid && (primary.unreadable || backup.unreadable) {
		return fmt.Errorf("load state: %w", errUnreadable)
	}

	return nil
}

// Equal generations with different content cannot happen by construction;
// if they do, the primary wins and conflict is true.
func pick(primary, backup copyResult, log *slog.Logger) (dns.State, bool, bool) {
	switch {
	case primary.valid && backup.valid:
		if primary.state.Generation == backup.state.Generation && !sameState(
			primary.state,
			backup.state,
		) {
			log.Error(
				"state copies conflict, keeping primary",
				logattr.Generation, primary.state.Generation,
				"primary", primary.state.Servers,
				"backup", backup.state.Servers,
			)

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
	return a.Generation == b.Generation && a.ApplyEmpty == b.ApplyEmpty && a.NodeID == b.NodeID &&
		a.UpdatedAt.Equal(b.UpdatedAt) && slices.Equal(a.Servers, b.Servers)
}
