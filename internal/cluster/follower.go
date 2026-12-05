package cluster

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/logattr"
)

type adopter interface {
	Adopt(ctx context.Context, st dns.State) (dns.Observation, error)
	Generation() uint64
}

// Follower asks the primary for its state at start and every interval, so
// a missed push is caught up.
type Follower struct {
	svc      adopter
	primary  Peer
	interval time.Duration
	timeout  time.Duration
	log      *slog.Logger
}

func NewFollower(
	svc adopter,
	primary Peer,
	interval time.Duration,
	timeout time.Duration,
	log *slog.Logger,
) *Follower {
	return &Follower{svc: svc, primary: primary, interval: interval, timeout: timeout, log: log}
}

func (f *Follower) Run(ctx context.Context) error {
	t := time.NewTicker(f.interval)
	defer t.Stop()

	for {
		f.sync(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (f *Follower) sync(ctx context.Context) {
	callCtx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()

	remote, err := f.primary.GetState(callCtx)
	if err != nil {
		f.log.Debug("primary not reachable", logattr.Node, f.primary.NodeID(), logattr.Err, err)

		return
	}

	if remote.Role != RolePrimary {
		f.log.Error("peer is not a primary", logattr.Node, f.primary.NodeID(), "role", remote.Role.String())

		return
	}

	_ = Take(ctx, f.svc, remote.State, f.log)
}

// Take adopts st written by the primary and logs the outcome; an older
// state is an error worth seeing, an equal one is the normal case.
func Take(ctx context.Context, svc adopter, st dns.State, log *slog.Logger) error {
	_, err := svc.Adopt(ctx, st)

	switch {
	case ctx.Err() != nil:
		// A stop between asking and adopting is not worth a warning.
	case err == nil:
		log.Info(
			"replicated state taken",
			logattr.Node, st.NodeID,
			logattr.Generation, st.Generation,
			logattr.Servers, st.Servers,
		)
	case errors.Is(err, dns.ErrNotNewer) && st.Generation < svc.Generation():
		log.Error(
			"primary is behind follower",
			"primary_generation", st.Generation,
			logattr.Generation, svc.Generation(),
		)
	case errors.Is(err, dns.ErrNotNewer), errors.Is(err, dns.ErrStateConflict):
	case errors.Is(err, dns.ErrApply):
		log.Warn("replicated state taken, applying it failed", logattr.Generation, st.Generation, logattr.Err, err)
	default:
		log.Warn("cannot take the replicated state", logattr.Generation, st.Generation, logattr.Err, err)
	}

	return err //nolint:wrapcheck // the service's error, already wrapped with the action
}
