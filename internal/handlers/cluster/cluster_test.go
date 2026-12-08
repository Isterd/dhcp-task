package cluster_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
	clusterhandler "github.com/yadro/dnsmgr/internal/handlers/cluster"
	dnshandler "github.com/yadro/dnsmgr/internal/handlers/dns"
	"github.com/yadro/dnsmgr/internal/handlers/errmap"
)

const (
	nodeA = "ctrl-a"
	nodeB = "ctrl-b"
	srv1  = "10.0.0.1"
)

var (
	errNoStreams = errors.New("streams are not used")
	discard      = slog.New(slog.DiscardHandler)
)

// memConn calls the handlers of one node directly, as a connection to it
// would, with the request and answer cloned.
type memConn struct {
	cluster dnsmgrv1.ClusterServiceServer
	write   dnsmgrv1.DnsWriteServiceServer
	err     error // a transport failure for every call
	hang    bool  // a peer that never answers
}

func (c *memConn) Invoke(ctx context.Context, method string, args, reply any, _ ...grpc.CallOption) error {
	if c.err != nil {
		return c.err
	}

	if c.hang {
		<-ctx.Done()

		return status.FromContextError(ctx.Err()).Err() //nolint:wrapcheck // what the transport returns
	}

	req := proto.Clone(args.(proto.Message)) //nolint:forcetypeassert // gRPC stubs pass proto messages

	var (
		resp proto.Message
		err  error
	)

	switch method {
	case dnsmgrv1.ClusterService_PushState_FullMethodName:
		resp, err = c.cluster.PushState(ctx, req.(*dnsmgrv1.PushStateRequest)) //nolint:forcetypeassert // by method
	case dnsmgrv1.ClusterService_GetState_FullMethodName:
		resp, err = c.cluster.GetState(ctx, req.(*dnsmgrv1.GetStateRequest)) //nolint:forcetypeassert // by method
	case dnsmgrv1.DnsWriteService_AddServers_FullMethodName:
		resp, err = c.write.AddServers(ctx, req.(*dnsmgrv1.AddServersRequest)) //nolint:forcetypeassert // by method
	case dnsmgrv1.DnsWriteService_RemoveServers_FullMethodName:
		resp, err = c.write.RemoveServers(ctx, req.(*dnsmgrv1.RemoveServersRequest)) //nolint:forcetypeassert // by method
	default:
		return status.Error(codes.Unimplemented, method)
	}

	if err != nil {
		return err //nolint:wrapcheck // the handler's status is what the transport delivers
	}

	proto.Merge(reply.(proto.Message), resp) //nolint:forcetypeassert // gRPC stubs pass proto messages

	return nil
}

//nolint:ireturn // grpc.ClientConnInterface fixes the signature
func (*memConn) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	return nil, errNoStreams
}

// replica is a node's dns.Service as the cluster handlers see it.
type replica struct {
	mu       sync.Mutex
	st       dns.State
	adoptErr error
	addErr   error
}

func (r *replica) List(context.Context) dns.Observation {
	r.mu.Lock()
	defer r.mu.Unlock()

	return dns.Observation{Desired: r.st, Applied: r.st.Servers, Status: dns.StatusInSync}
}

func (r *replica) Adopt(_ context.Context, st dns.State) (dns.Observation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case r.adoptErr != nil:
		return dns.Observation{}, r.adoptErr
	case st.Generation <= r.st.Generation:
		return dns.Observation{}, fmt.Errorf("adopt: %w", dns.ErrNotNewer)
	}

	r.st = st

	return dns.Observation{Desired: st}, nil
}

func (r *replica) Generation() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.st.Generation
}

func (r *replica) Add(_ context.Context, servers []string) (dns.Observation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.addErr != nil {
		return dns.Observation{}, r.addErr
	}

	r.st = state(r.st.Generation+1, servers...)

	return dns.Observation{Desired: r.st, Status: dns.StatusInSync}, nil
}

func (r *replica) Remove(ctx context.Context, servers []string) (dns.Observation, error) {
	return r.Add(ctx, servers)
}

func reason(err error) string {
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}

	return ""
}

func state(gen uint64, servers ...string) dns.State {
	st := dns.State{Generation: gen, NodeID: nodeA}
	for _, s := range servers {
		st.Servers = append(st.Servers, netip.MustParseAddr(s))
	}

	return st
}

type health struct{}

func (health) SetWriteServing(bool) {}

type writes interface {
	Add(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error)
	Remove(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error)
}

type nodeLister interface {
	Nodes(ctx context.Context, local *dnsmgrv1.DnsState) []*dnsmgrv1.NodeState
}

// node is one node's cluster listener over an in-memory connection.
func node(svc *replica, role cluster.Role, w writes) *memConn {
	return &memConn{
		cluster: clusterhandler.NewServer(svc, nodeB, role, discard),
		write:   dnshandler.NewWriteService(w, health{}, discard),
	}
}

func TestClusterHandler_PushState(t *testing.T) {
	t.Parallel()

	push := func(t *testing.T, conn *memConn, st dns.State) (cluster.PushResult, error) {
		t.Helper()

		return clusterhandler.NewPeer(nodeB, cluster.RoleFollower, conn).Push(t.Context(), st)
	}

	t.Run("accepted", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(2, srv1)}

		res, err := push(t, node(svc, cluster.RoleFollower, nil), state(5, "10.0.0.5"))

		require.NoError(t, err)
		assert.Equal(t, cluster.PushResult{Accepted: true, LocalGeneration: 5}, res)
		assert.Equal(t, state(5, "10.0.0.5"), svc.st, "generation and node kept as sent")
	})

	t.Run("not_newer", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(5, srv1)}

		res, err := push(t, node(svc, cluster.RoleFollower, nil), state(4, "10.0.0.4"))

		require.NoError(t, err)
		assert.Equal(t, cluster.PushResult{LocalGeneration: 5}, res)
		assert.Equal(t, state(5, srv1), svc.st)
	})

	t.Run("backup_unavailable", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(2), adoptErr: dns.ErrBackupUnavailable}

		_, err := push(t, node(svc, cluster.RoleFollower, nil), state(5, srv1))

		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Equal(t, "BACKUP_UNAVAILABLE", reason(err))
	})

	t.Run("corrupted", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(2), adoptErr: dns.ErrStateCorrupted}

		_, err := push(t, node(svc, cluster.RoleFollower, nil), state(5, srv1))

		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Equal(t, "STATE_CORRUPTED", reason(err))
	})

	t.Run("on_primary", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(2, srv1)}

		_, err := push(t, node(svc, cluster.RolePrimary, nil), state(5, "10.0.0.5"))

		require.ErrorIs(t, err, dns.ErrNotPrimary, "NOT_PRIMARY is told apart from a follower that is down")
		assert.Equal(t, uint64(2), svc.st.Generation)
	})

	t.Run("apply_failed", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(2, srv1), adoptErr: &dns.ApplyError{Generation: 5, Err: errNoStreams}}

		res, err := push(t, node(svc, cluster.RoleFollower, nil), state(5, "10.0.0.5"))

		require.NoError(t, err, "the state is committed, only resolv.conf failed")
		assert.True(t, res.Accepted)
	})

	t.Run("conflict", func(t *testing.T) {
		t.Parallel()

		svc := &replica{st: state(5, srv1), adoptErr: fmt.Errorf("adopt: %w", dns.ErrStateConflict)}

		res, err := push(t, node(svc, cluster.RoleFollower, nil), state(5, "10.0.0.5"))

		require.NoError(t, err)
		assert.Equal(t, cluster.PushResult{LocalGeneration: 5}, res)
	})
}

func TestClusterHandler_GetState(t *testing.T) {
	t.Parallel()

	svc := &replica{st: state(3, srv1)}

	r, err := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, node(svc, cluster.RoleFollower, nil)).
		GetState(t.Context())

	require.NoError(t, err)
	assert.Equal(t, cluster.Remote{NodeID: nodeB, Role: cluster.RoleFollower, State: state(3, srv1)}, r)
}

func TestForward_passesPrimaryError(t *testing.T) {
	t.Parallel()

	primary := &replica{st: state(1, srv1), addErr: fmt.Errorf("add %s: %w", srv1, dns.ErrServerAlreadyExists)}
	conn := node(primary, cluster.RolePrimary, dnshandler.NewLocal(primary))

	_, err := clusterhandler.NewPeer(nodeA, cluster.RolePrimary, conn).Add(t.Context(), []string{srv1})

	// The follower's handler maps it again: it must stay ALREADY_EXISTS.
	err = errmap.ToStatus(t.Context(), discard, "AddServers", err)
	assert.Equal(t, codes.AlreadyExists, status.Code(err))
	assert.Equal(t, "SERVER_ALREADY_EXISTS", reason(err))
}

func TestForward_success(t *testing.T) {
	t.Parallel()

	primary := &replica{st: state(1, srv1)}
	conn := node(primary, cluster.RolePrimary, dnshandler.NewLocal(primary))

	st, err := clusterhandler.NewPeer(nodeA, cluster.RolePrimary, conn).Add(t.Context(), []string{"10.0.0.2"})

	require.NoError(t, err)
	assert.Equal(t, uint64(2), st.GetGeneration(), "the primary's state comes back")
}

func TestForward_unreachable(t *testing.T) {
	t.Parallel()

	conn := &memConn{err: status.Error(codes.Unavailable, "connection refused")}

	_, err := clusterhandler.NewPeer(nodeA, cluster.RolePrimary, conn).Remove(t.Context(), []string{srv1})

	require.ErrorIs(t, err, dns.ErrPrimaryUnavailable)
	err = errmap.ToStatus(t.Context(), discard, "RemoveServers", err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, "PRIMARY_UNAVAILABLE", reason(err))
}

// A write that reached the primary but got no answer in time may have
// been done: the client learns that, not "nothing changed".
func TestForward_deadlineAfterSend(t *testing.T) {
	t.Parallel()

	conn := &memConn{err: status.Error(codes.DeadlineExceeded, "context deadline exceeded")}

	_, err := clusterhandler.NewPeer(nodeA, cluster.RolePrimary, conn).Add(t.Context(), []string{srv1})

	require.NotErrorIs(t, err, dns.ErrPrimaryUnavailable)
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
}

func TestForwardTarget_onFollower(t *testing.T) {
	t.Parallel()

	follower := &replica{st: state(1, srv1)}
	conn := node(follower, cluster.RoleFollower, clusterhandler.NotPrimary{})

	_, err := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, conn).Add(t.Context(), []string{srv1})

	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, "NOT_PRIMARY", reason(err))
	assert.Equal(t, uint64(1), follower.st.Generation)
}

func TestHandler_ListServers_nodes(t *testing.T) {
	t.Parallel()

	list := func(t *testing.T, nodes nodeLister) *dnsmgrv1.ListServersResponse {
		t.Helper()

		read := dnshandler.NewReadService(&replica{st: state(2, srv1)}, nodes)

		resp, err := read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})
		require.NoError(t, err)

		return resp
	}

	t.Run("all_reachable", func(t *testing.T) {
		t.Parallel()

		follower := &replica{st: state(2, srv1)}
		peer := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, node(follower, cluster.RoleFollower, nil))

		resp := list(t, clusterhandler.NewNodes(nodeA, cluster.RolePrimary, []*clusterhandler.Peer{peer}, time.Second))

		require.Len(t, resp.GetNodes(), 2)
		assert.Equal(t, nodeA, resp.GetNodes()[0].GetNodeId())
		assert.Equal(t, dnsmgrv1.Role_ROLE_PRIMARY, resp.GetNodes()[0].GetRole())
		assert.True(t, proto.Equal(resp.GetState(), resp.GetNodes()[0].GetState()))
		assert.Equal(t, nodeB, resp.GetNodes()[1].GetNodeId())
		assert.True(t, resp.GetNodes()[1].GetReachable())
		assert.Equal(t, uint64(2), resp.GetNodes()[1].GetState().GetGeneration())
	})

	t.Run("peer_down", func(t *testing.T) {
		t.Parallel()

		peer := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, &memConn{err: status.Error(codes.Unavailable, "down")})

		resp := list(t, clusterhandler.NewNodes(nodeA, cluster.RolePrimary, []*clusterhandler.Peer{peer}, time.Second))

		require.Len(t, resp.GetNodes(), 2)
		down := resp.GetNodes()[1]
		assert.False(t, down.GetReachable())
		assert.Equal(t, dnsmgrv1.Role_ROLE_FOLLOWER, down.GetRole(), "the role comes from the config")
		assert.Nil(t, down.GetState())
		assert.Equal(t, uint64(2), resp.GetState().GetGeneration(), "the local part does not depend on peers")
	})

	t.Run("role_from_answer", func(t *testing.T) {
		t.Parallel()
		// Configured as a follower, but the node says it is a primary.
		other := &replica{st: state(2, srv1)}
		peer := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, node(other, cluster.RolePrimary, nil))

		resp := list(t, clusterhandler.NewNodes(nodeA, cluster.RolePrimary, []*clusterhandler.Peer{peer}, time.Second))

		assert.Equal(t, dnsmgrv1.Role_ROLE_PRIMARY, resp.GetNodes()[1].GetRole())
	})

	t.Run("peer_hangs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			peer := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, &memConn{hang: true})
			start := time.Now()

			resp := list(t, clusterhandler.NewNodes(nodeA, cluster.RolePrimary, []*clusterhandler.Peer{peer}, 2*time.Second))

			assert.Equal(t, 2*time.Second, time.Since(start), "list waits no longer than push_timeout")
			assert.False(t, resp.GetNodes()[1].GetReachable())
		})
	})

	t.Run("standalone_empty", func(t *testing.T) {
		t.Parallel()

		assert.Empty(t, list(t, nil).GetNodes())
	})
}

// Exercise both conversion directions through the peer and handlers.
func TestClusterHandler_emptyIntent(t *testing.T) {
	t.Parallel()

	st := state(2)
	st.ApplyEmpty = true
	svc := &replica{st: state(1, srv1)}
	conn := node(svc, cluster.RoleFollower, nil)
	peer := clusterhandler.NewPeer(nodeB, cluster.RoleFollower, conn)
	result, err := peer.Push(t.Context(), st)
	require.NoError(t, err)
	require.True(t, result.Accepted)
	remote, err := peer.GetState(t.Context())
	require.NoError(t, err)
	assert.True(t, remote.State.ApplyEmpty)
	assert.Empty(t, remote.State.Servers)
}
