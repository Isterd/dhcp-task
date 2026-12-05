package cluster

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/logattr"
)

type writer interface {
	Add(ctx context.Context, servers []string) (dns.Observation, error)
	Remove(ctx context.Context, servers []string) (dns.Observation, error)
	Generation() uint64
}

// Replicator writes on the primary and then pushes the committed state to
// every follower. A follower that misses a push catches up on its own, so
// a failed push never fails the write.
type Replicator struct {
	svc     writer
	peers   []Peer
	timeout time.Duration
	log     *slog.Logger
}

func NewReplicator(svc writer, peers []Peer, timeout time.Duration, log *slog.Logger) *Replicator {
	return &Replicator{svc: svc, peers: peers, timeout: timeout, log: log}
}

func (r *Replicator) Add(ctx context.Context, servers []string) (dns.Observation, error) {
	o, err := r.svc.Add(ctx, servers)
	r.afterWrite(ctx, o, err)

	return o, err //nolint:wrapcheck // the service's error is the answer, mapped by errmap
}

func (r *Replicator) Remove(ctx context.Context, servers []string) (dns.Observation, error) {
	o, err := r.svc.Remove(ctx, servers)
	r.afterWrite(ctx, o, err)

	return o, err //nolint:wrapcheck // the service's error is the answer, mapped by errmap
}

// Push sends st to all followers in parallel and waits for them.
func (r *Replicator) Push(ctx context.Context, st dns.State) {
	var wg sync.WaitGroup

	for _, p := range r.peers {
		wg.Go(func() { r.pushOne(ctx, p, st) })
	}

	wg.Wait()
}

// afterWrite pushes only a committed state: success, or a failed apply.
func (r *Replicator) afterWrite(ctx context.Context, o dns.Observation, err error) {
	if err != nil && !errors.Is(err, dns.ErrApply) {
		return
	}

	// The followers get the state even if the client has gone.
	r.Push(context.WithoutCancel(ctx), o.Desired)
}

func (r *Replicator) pushOne(ctx context.Context, p Peer, st dns.State) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	res, err := p.Push(ctx, st)
	cur := r.svc.Generation()

	switch {
	case errors.Is(err, dns.ErrNotPrimary):
		// Two primaries: each writes its own history.
		r.log.Error("peer is not a follower", logattr.Node, p.NodeID(), logattr.Generation, st.Generation)
	case err != nil:
		r.log.Warn(
			"follower did not take the state",
			logattr.Node, p.NodeID(),
			logattr.Generation, st.Generation,
			logattr.Err, err,
		)
	case res.Accepted:
	// Compared with the generation now, not the pushed one: a later write's
	// push may have arrived first.
	case res.LocalGeneration > cur:
		r.log.Error(
			"follower is ahead of primary",
			logattr.Node, p.NodeID(),
			"follower_generation", res.LocalGeneration,
			logattr.Generation, cur,
		)
	}
}
