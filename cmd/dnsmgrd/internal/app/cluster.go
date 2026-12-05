package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	grpcserver "github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/grpc"
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
	clusterhandler "github.com/yadro/dnsmgr/internal/handlers/cluster"
	dnshandler "github.com/yadro/dnsmgr/internal/handlers/dns"
	"github.com/yadro/dnsmgr/internal/handlers/health"
	"github.com/yadro/dnsmgr/internal/reconciler"
)

var errUnknownRole = errors.New("unknown cluster role")

// initRole picks, once, where writes go and what runs next to the service:
// a primary writes and replicates, a follower forwards and catches up.
func (a *App) initRole(ctx context.Context, role cluster.Role, hs *health.Health) (grpcserver.Handlers, error) {
	if role == cluster.RoleStandalone {
		return grpcserver.Handlers{
			Read:  dnshandler.NewReadService(a.svc, nil),
			Write: dnshandler.NewWriteService(dnshandler.NewLocal(a.svc), hs, a.log),
		}, nil
	}

	c := a.cfg.GetCluster()
	timeout := c.GetPushTimeout().AsDuration()

	peers, err := a.dialPeers(role)
	if err != nil {
		return grpcserver.Handlers{}, err
	}

	asPeers := make([]cluster.Peer, 0, len(peers))
	for _, p := range peers {
		asPeers = append(asPeers, p)
	}

	h := grpcserver.Handlers{
		Read: dnshandler.NewReadService(a.svc, clusterhandler.NewNodes(a.cfg.GetNodeId(), role, peers, timeout)),
	}

	var clusterWrite *dnshandler.WriteService

	switch role { //nolint:exhaustive // standalone returned above
	case cluster.RolePrimary:
		rep := cluster.NewReplicator(a.svc, asPeers, timeout, a.log)
		clusterWrite = dnshandler.NewWriteService(dnshandler.NewLocal(rep), hs, a.log)
		h.Write = clusterWrite

		a.runners = append(a.runners, cluster.NewStartup(
			releaser{Service: a.svc, rec: a.reconciler},
			asPeers,
			cluster.StartupConfig{
				Timeout:     c.GetStartupPeerTimeout().AsDuration(),
				CallTimeout: timeout,
				Retry:       c.GetSyncInterval().AsDuration(),
				Bootstrap:   a.cfg.GetBootstrapFromResolvConf(),
			},
			a.log,
		).Run)
	case cluster.RoleFollower:
		h.Write = dnshandler.NewWriteService(peers[0], hs, a.log)
		clusterWrite = dnshandler.NewWriteService(clusterhandler.NotPrimary{}, hs, a.log)
		a.runners = append(a.runners, cluster.NewFollower(
			a.svc,
			asPeers[0],
			c.GetSyncInterval().AsDuration(),
			timeout,
			a.log,
		).Run)
	default:
		return grpcserver.Handlers{}, fmt.Errorf("%w: %v", errUnknownRole, role)
	}

	a.cluster, err = grpcserver.NewCluster(
		ctx,
		c.GetListen(),
		clusterhandler.NewServer(a.svc, a.cfg.GetNodeId(), role, a.log),
		clusterWrite,
		time.Now,
		a.log,
	)
	if err != nil {
		return grpcserver.Handlers{}, fmt.Errorf("init cluster listener: %w", err)
	}

	return h, nil
}

// dialPeers connects lazily: a peer that is down does not stop the start.
// A primary's peers are followers, a follower's peer is its primary.
func (a *App) dialPeers(role cluster.Role) ([]*clusterhandler.Peer, error) {
	peerRole := cluster.RoleFollower
	if role == cluster.RoleFollower {
		peerRole = cluster.RolePrimary
	}

	var peers []*clusterhandler.Peer

	for _, p := range a.cfg.GetCluster().GetPeers() {
		conn, err := clusterhandler.Dial(p.GetAddress())
		if err != nil {
			return nil, err //nolint:wrapcheck // Dial names the address
		}

		a.conns = append(a.conns, conn)
		peers = append(peers, clusterhandler.NewPeer(p.GetNodeId(), peerRole, conn))
	}

	return peers, nil
}

// releaser reports write health right after the startup poll opens writes.
type releaser struct {
	*dns.Service

	rec *reconciler.Reconciler
}

func (r releaser) ReleaseWrites() {
	r.Service.ReleaseWrites()
	r.rec.CheckWritesNow()
}
