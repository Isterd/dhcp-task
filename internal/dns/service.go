package dns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/yadro/dnsmgr/internal/logattr"
)

// ApplyError means the change is committed at Generation but resolv.conf
// was not written; it matches ErrApply.
type ApplyError struct {
	Generation uint64
	Err        error
}

func (e *ApplyError) Error() string {
	return fmt.Sprintf(
		"generation %d committed, apply to resolv.conf failed: %v",
		e.Generation,
		e.Err,
	)
}

func (e *ApplyError) Unwrap() []error { return []error{ErrApply, e.Err} }

type Config struct {
	MaxServers     int
	BackupRequired bool
	// HoldWrites refuses writes until ReleaseWrites: a cluster primary first
	// takes any newer state from its followers.
	HoldWrites bool
}

// Service owns desired state and resolv.conf. Writes are serialized by mu,
// held across persist and apply.
type Service struct {
	cfg   Config
	store Store
	file  ResolvFile
	now   func() time.Time
	log   *slog.Logger

	mu           sync.Mutex
	state        State
	observed     bool
	ourHash      Fingerprint
	seenHash     Fingerprint
	seenServers  []netip.Addr
	lastExternal time.Time
	applyPending bool
	applyErr     string
	corrupted    bool
	holding      bool
}

func New(
	cfg Config,
	state State,
	store Store,
	file ResolvFile,
	now func() time.Time,
	log *slog.Logger,
) *Service {
	return &Service{
		cfg:     cfg,
		state:   state.Clone(),
		store:   store,
		file:    file,
		now:     now,
		log:     log,
		holding: cfg.HoldWrites,
	}
}

func (s *Service) Snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.state.Clone()
}

func (s *Service) Generation() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.state.Generation
}

// ReleaseWrites opens writes held by Config.HoldWrites.
func (s *Service) ReleaseWrites() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.holding = false
}

// Adopt stores a state written by the primary: it keeps the primary's
// generation instead of incrementing, and refuses anything not newer.
// A symlinked resolv.conf does not stop the commit: the state is kept and
// the file is left to its owner.
func (s *Service) Adopt(ctx context.Context, st State) (Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.adoptable(st); err != nil {
		return Observation{}, err
	}

	snap, err := s.file.Read(ctx)
	if err == nil {
		s.record(snap)
	}

	o, err := s.commitLocked(ctx, func(ctx context.Context, cur State) (State, error) {
		return s.store.Commit(ctx, cur, st)
	})
	if errors.Is(err, ErrApply) && o.Status == StatusUnmanaged {
		// The file belongs to another subsystem: nothing to retry.
		s.applyPending = false
		s.applyErr = ""
		o.ApplyPending = false

		return o, nil
	}

	return o, err
}

// List reads resolv.conf without holding the write lock.
func (s *Service) List(ctx context.Context) Observation {
	s.mu.Lock()
	state := s.state.Clone()
	pending := s.applyPending
	applyErr := s.applyErr
	last := s.lastExternal
	s.mu.Unlock()

	snap, err := s.file.Read(ctx)
	o := classify(state, snap, err, pending, applyErr)
	o.LastExternalChangeAt = last
	o.ObservedAt = s.now()

	return o
}

// Observe reads the file and records an external change if its
// fingerprint is new.
func (s *Service) Observe(ctx context.Context) (Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	snap, err := s.file.Read(ctx)
	if err != nil {
		return s.result(snap, err), fmt.Errorf("observe resolv.conf: %w", err)
	}

	external := s.record(snap)

	o := s.result(snap, nil)
	if s.applyPending && o.Status == StatusInSync {
		s.applyPending = false
		s.applyErr = ""
		o.ApplyPending = false
		o.Reason = ""
	}

	o.ExternalChange = external

	return o, nil
}

// Reapply re-checks the file under the lock and writes desired only if it
// still needs it.
func (s *Service) Reapply(ctx context.Context) (Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	snap, err := s.file.Read(ctx)
	switch {
	case snap.Symlink:
		return s.result(snap, err), nil
	case err != nil:
		return s.result(snap, err), fmt.Errorf("reapply: %w", err)
	}

	s.record(snap)

	o := s.result(snap, nil)
	switch {
	case s.state.Generation == 0, o.Status == StatusUnmanaged:
		return o, nil
	case len(s.state.Servers) == 0 && len(snap.Nameservers) > 0 && !s.applyPending && !s.state.ApplyEmpty:
		// Never wipe an unconfigured empty state (see drifted);
		// finishing an explicit remove-all that failed to apply is fine.
		return o, nil
	case o.Status == StatusInSync:
		s.applyPending = false
		s.applyErr = ""
		o.ApplyPending = false
		o.Reason = ""

		return o, nil
	}

	if err := s.apply(ctx, snap); err != nil {
		return s.observeLocked(ctx), err
	}

	return s.observeLocked(ctx), nil
}

// CheckWrites catches the backup up; nil means writes are accepted now.
func (s *Service) CheckWrites(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.corrupted {
		return ErrStateCorrupted
	}

	if s.holding {
		return fmt.Errorf("primary is syncing with followers: %w", ErrPrimaryUnavailable)
	}

	err := s.store.HealBackup(ctx, s.state)
	switch {
	case errors.Is(err, ErrStateCorrupted):
		s.corrupted = true

		return fmt.Errorf("check writes: %w", err)
	case errors.Is(err, ErrBackupUnavailable) && !s.cfg.BackupRequired:
		return nil
	case err != nil:
		return fmt.Errorf("check writes: %w", err)
	}

	return nil
}

// Add appends servers to desired, in request order.
func (s *Service) Add(ctx context.Context, raw []string) (Observation, error) {
	return s.write(ctx, raw, func(cur, req []netip.Addr) ([]netip.Addr, error) {
		for i, a := range req {
			if slices.Contains(cur, a) || slices.Contains(req[:i], a) {
				return nil, fmt.Errorf("add %s: %w", a, ErrServerAlreadyExists)
			}
		}

		next := append(slices.Clone(cur), req...)
		if len(next) > s.cfg.MaxServers {
			return nil, fmt.Errorf(
				"%d servers, max %d: %w",
				len(next),
				s.cfg.MaxServers,
				ErrTooManyServers,
			)
		}

		return next, nil
	})
}

func (s *Service) Remove(ctx context.Context, raw []string) (Observation, error) {
	return s.write(ctx, raw, func(cur, req []netip.Addr) ([]netip.Addr, error) {
		for i, a := range req {
			if slices.Contains(req[:i], a) {
				return nil, &InvalidServerError{
					Index:  i,
					Value:  a.String(),
					Reason: "repeated in the request",
				}
			}

			if !slices.Contains(cur, a) {
				return nil, fmt.Errorf("remove %s: %w", a, ErrServerNotFound)
			}
		}

		return slices.DeleteFunc(
			slices.Clone(cur),
			func(a netip.Addr) bool { return slices.Contains(req, a) },
		), nil
	})
}

// Bootstrap imports the file's nameservers as generation 1 without writing
// the file. It does nothing once desired is set.
func (s *Service) Bootstrap(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state.Generation > 0 {
		return
	}

	snap, servers, ok := s.importable(ctx)
	if !ok {
		return
	}

	st, err := s.store.Save(context.WithoutCancel(ctx), s.state, servers)
	if errors.Is(err, ErrStateCorrupted) {
		s.corrupted = true
		s.log.Warn("bootstrap import not saved, state corrupted", logattr.Err, err)

		return
	}

	s.state = st
	switch {
	case st.Generation == 0:
		s.log.Warn("bootstrap import not saved, starting without desired", logattr.Err, err)

		return
	case err != nil:
		s.log.Warn("bootstrap import rolled back", logattr.Generation, st.Generation, logattr.Err, err)
	default:
		s.log.Info(
			"bootstrapped desired servers from resolv.conf",
			logattr.Servers, list(st.Servers),
			logattr.Generation, st.Generation,
		)
	}
	// Bootstrap imports the file as is, so the first apply must not
	// rewrite it: accept it as our content.
	s.record(snap)
	s.ourHash = snap.Fingerprint
}

func (s *Service) importable(ctx context.Context) (FileSnapshot, []netip.Addr, bool) {
	snap, err := s.file.Read(ctx)
	switch {
	case err != nil:
		s.log.Warn("bootstrap skipped: cannot read resolv.conf", logattr.Err, err)

		return snap, nil, false
	case snap.Symlink || !snap.Exists || len(snap.Nameservers) == 0:
		s.log.Info(
			"bootstrap skipped: no nameservers to import",
			"symlink", snap.Symlink,
			"exists", snap.Exists,
		)

		return snap, nil, false
	}

	servers := snap.Nameservers
	if len(servers) > s.cfg.MaxServers {
		s.log.Warn(
			"bootstrap imports only the first servers",
			"max_servers", s.cfg.MaxServers,
			"found", list(servers),
		)
		servers = servers[:s.cfg.MaxServers]
	}

	return snap, servers, true
}

type mutation func(cur, req []netip.Addr) ([]netip.Addr, error)

// write runs the spec's write flow under the lock.
func (s *Service) write(ctx context.Context, raw []string, mutate mutation) (Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next, err := s.prepare(raw, mutate)
	if err != nil {
		return Observation{}, err
	}

	snap, err := s.file.Read(ctx)
	switch {
	case snap.Symlink:
		return Observation{}, fmt.Errorf("%s: %w", snap.Target, ErrResolvConfUnmanaged)
	case err == nil:
		// An external change still in the debounce window is recorded
		// before we overwrite it.
		s.record(snap)
	}

	return s.commitLocked(ctx, func(ctx context.Context, cur State) (State, error) {
		return s.store.Save(ctx, cur, next)
	})
}

// commitLocked persists the state returned by persist and applies it. The
// caller holds mu and has recorded any external change already.
func (s *Service) commitLocked(
	ctx context.Context,
	persist func(ctx context.Context, cur State) (State, error),
) (Observation, error) {
	if err := ctx.Err(); err != nil {
		return Observation{}, fmt.Errorf("before persist: %w", err)
	}

	// From here on the protocol runs to the end even if the client leaves.
	ctx = context.WithoutCancel(ctx)

	st, err := persist(ctx, s.state)
	if errors.Is(err, ErrStateCorrupted) {
		s.corrupted = true

		return Observation{}, fmt.Errorf("persist: %w", err)
	}

	s.state = st
	if err != nil {
		return s.observeLocked(ctx), fmt.Errorf("persist: %w", err)
	}

	snap, err := s.file.Read(ctx)
	if err != nil {
		// Never render over content we could not read.
		s.applyPending = true
		s.applyErr = err.Error()

		return s.observeLocked(ctx), &ApplyError{Generation: s.state.Generation, Err: err}
	}

	s.record(snap)

	if err := s.apply(ctx, snap); err != nil {
		return s.observeLocked(ctx), err
	}

	return s.observeLocked(ctx), nil
}

func (s *Service) adoptable(st State) error {
	cur := s.state

	switch {
	case s.corrupted:
		return ErrStateCorrupted
	case st.Generation < cur.Generation,
		st.Generation == cur.Generation && slices.Equal(st.Servers, cur.Servers) && st.ApplyEmpty == cur.ApplyEmpty:
		return fmt.Errorf("generation %d, this node has %d: %w", st.Generation, cur.Generation, ErrNotNewer)
	case st.Generation == cur.Generation:
		s.log.Error(
			"state conflicts with this node's at the same generation",
			logattr.Generation, cur.Generation,
			"theirs", list(st.Servers),
			"ours", list(cur.Servers),
			logattr.Node, st.NodeID,
		)

		return fmt.Errorf("generation %d: %w", st.Generation, ErrStateConflict)
	}

	return s.validateState(st)
}

func (s *Service) validateState(st State) error {
	if st.ApplyEmpty && (len(st.Servers) != 0 || st.Generation == 0) {
		return &InvalidServerError{Reason: "apply_empty requires a generation and no servers"}
	}

	if len(st.Servers) > s.cfg.MaxServers {
		return fmt.Errorf(
			"%d servers, max %d: %w",
			len(st.Servers),
			s.cfg.MaxServers,
			ErrTooManyServers,
		)
	}

	for i, a := range st.Servers {
		if _, reason, ok := ParseServer(a.String()); !ok {
			return &InvalidServerError{Index: i, Value: a.String(), Reason: reason}
		}

		if slices.Contains(st.Servers[:i], a) {
			return &InvalidServerError{Index: i, Value: a.String(), Reason: "repeated in the state"}
		}
	}

	return nil
}

// prepare runs the checks that need no I/O.
func (s *Service) prepare(raw []string, mutate mutation) ([]netip.Addr, error) {
	if s.corrupted {
		return nil, ErrStateCorrupted
	}

	if s.holding {
		return nil, fmt.Errorf("primary is syncing with followers: %w", ErrPrimaryUnavailable)
	}

	if len(raw) == 0 {
		return nil, ErrNoServers
	}

	req, err := parseServers(raw)
	if err != nil {
		return nil, err
	}

	next, err := mutate(s.state.Servers, req)
	if err != nil {
		return nil, err
	}

	for _, a := range req {
		if a.Zone() != "" {
			s.log.Warn(
				"nameserver has an ipv6 zone",
				"server", a,
				"hint", "zone support depends on the libc resolver",
			)
		}
	}

	return next, nil
}

// apply writes desired over snap; on success our write becomes the seen
// content, so DHCP writing the same old content again is noticed.
func (s *Service) apply(ctx context.Context, snap FileSnapshot) error {
	fp, err := s.file.Apply(ctx, snap, s.state.Servers)
	if err != nil {
		s.applyPending = true
		s.applyErr = err.Error()

		return &ApplyError{Generation: s.state.Generation, Err: err}
	}

	s.ourHash = fp
	s.seenHash = fp
	s.seenServers = slices.Clone(s.state.Servers)
	s.applyPending = false
	s.applyErr = ""

	return nil
}

// record handles fingerprints and returns whether snap is a new external
// change. The first look only learns the current content (startup).
func (s *Service) record(snap FileSnapshot) bool {
	fp := snap.Fingerprint

	if !s.observed {
		s.observed = true

		s.seenHash = fp

		s.seenServers = snap.Nameservers
		if classify(s.state, snap, nil, false, "").Status == StatusInSync {
			s.ourHash = fp
		}

		return false
	}

	if fp == s.ourHash || fp == s.seenHash {
		return false
	}

	s.lastExternal = s.now()

	o := classify(s.state, snap, nil, false, "")
	if fp == Absent {
		s.log.Info(
			"resolv.conf removed externally",
			"before", list(s.seenServers),
			logattr.Status, o.Status,
		)
	} else {
		s.log.Info(
			"resolv.conf changed externally",
			"before", list(s.seenServers),
			"after", list(snap.Nameservers),
			logattr.Status, o.Status,
			logattr.Reason, o.Reason,
		)
	}

	s.seenHash = fp
	s.seenServers = snap.Nameservers

	return true
}

func (s *Service) result(snap FileSnapshot, readErr error) Observation {
	o := classify(s.state, snap, readErr, s.applyPending, s.applyErr)
	o.LastExternalChangeAt = s.lastExternal
	o.ObservedAt = s.now()
	o.OwnContent = readErr == nil && snap.Exists && s.ourHash != "" && snap.Fingerprint == s.ourHash

	return o
}

// observeLocked reads the file again for the response, without recording.
func (s *Service) observeLocked(ctx context.Context) Observation {
	snap, err := s.file.Read(ctx)

	return s.result(snap, err)
}
