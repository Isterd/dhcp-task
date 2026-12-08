package cluster

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/logattr"
)

type starter interface {
	adopter
	Snapshot() dns.State
	Bootstrap(ctx context.Context)
	ReleaseWrites()
}

type StartupConfig struct {
	// Timeout bounds the wait for all followers (startup_peer_timeout).
	Timeout time.Duration
	// CallTimeout bounds one GetState and the pause before asking again.
	CallTimeout time.Duration
	// Retry is the pause between failed adopts (sync_interval).
	Retry time.Duration
	// Bootstrap imports resolv.conf when no follower has a state either.
	Bootstrap bool
}

// Startup keeps the primary's writes closed until it has asked every
// follower for its state, like corosync's wait_for_all, so a primary that
// lost its system disk does not write over a newer configuration.
type Startup struct {
	svc   starter
	peers []Peer
	cfg   StartupConfig
	log   *slog.Logger
}

func NewStartup(svc starter, peers []Peer, cfg StartupConfig, log *slog.Logger) *Startup {
	return &Startup{svc: svc, peers: peers, cfg: cfg, log: log}
}

// Run returns once writes are open, or when ctx ends: then they stay closed.
func (s *Startup) Run(ctx context.Context) error {
	answers := s.poll(ctx)
	if ctx.Err() != nil {
		return nil //nolint:nilerr // a stop during the poll is not a failure; writes stay closed
	}

	best, missing, conflict := s.newest(answers)
	if conflict {
		s.log.Error("conflicting states at startup, writes remain closed")
		<-ctx.Done()

		return nil
	}

	// A newer state must not be lost to the timeout: keep trying.
	if best.Generation > s.svc.Generation() && !s.adopt(ctx, best) {
		return nil
	}

	if len(missing) > 0 {
		s.log.Warn("startup without followers", "missing", missing, logattr.Generation, s.svc.Generation())
	}

	if s.cfg.Bootstrap && best.Generation == 0 {
		s.svc.Bootstrap(ctx)
	}

	s.svc.ReleaseWrites()
	s.log.Info("writes open after polling followers", logattr.Generation, s.svc.Generation())

	return nil
}

// poll asks every follower until it answers or the timeout ends; nil marks
// one that never answered.
func (s *Startup) poll(ctx context.Context) []*Remote {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()

	answers := make([]*Remote, len(s.peers))

	var wg sync.WaitGroup

	for i, p := range s.peers {
		wg.Go(func() { answers[i] = s.ask(ctx, p) })
	}

	wg.Wait()

	return answers
}

func (s *Startup) ask(ctx context.Context, p Peer) *Remote {
	t := time.NewTimer(0)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}

		callCtx, cancel := context.WithTimeout(ctx, s.cfg.CallTimeout)
		r, err := p.GetState(callCtx)

		cancel()

		if err == nil {
			return &r
		}

		s.log.Debug("follower not reachable yet", logattr.Node, p.NodeID(), logattr.Err, err)
		t.Reset(s.cfg.CallTimeout)
	}
}

func (s *Startup) newest(answers []*Remote) (dns.State, []string, bool) {
	var (
		best    dns.State
		missing []string
	)

	for i, r := range answers {
		switch {
		case r == nil:
			missing = append(missing, s.peers[i].NodeID())
		case r.Role != RoleFollower:
			s.log.Error("peer is not a follower", logattr.Node, s.peers[i].NodeID(), "role", r.Role.String())
		case r.State.Generation > best.Generation:
			best = r.State
		}
	}

	reference := s.svc.Snapshot()
	if best.Generation > reference.Generation {
		reference = best
	}

	return best, missing, startupConflict(reference, answers)
}

func startupConflict(reference dns.State, answers []*Remote) bool {
	for _, r := range answers {
		if r != nil && r.Role == RoleFollower && r.State.Generation == reference.Generation &&
			(!slices.Equal(r.State.Servers, reference.Servers) || r.State.ApplyEmpty != reference.ApplyEmpty) {
			return true
		}
	}

	return false
}

func (s *Startup) adopt(ctx context.Context, st dns.State) bool {
	t := time.NewTicker(s.cfg.Retry)
	defer t.Stop()

	for {
		err := Take(ctx, s.svc, st, s.log)
		if err == nil || errors.Is(err, dns.ErrApply) || errors.Is(err, dns.ErrNotNewer) {
			return true
		}

		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
}
