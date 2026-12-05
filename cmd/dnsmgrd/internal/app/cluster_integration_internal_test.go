//go:build integration

package app

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

const (
	nodeA = "ctrl-a"
	nodeB = "ctrl-b"
	// closedAddr is a peer that is never there: port 1 is not listened on,
	// unlike a freed port another test may take.
	closedAddr = "127.0.0.1:1"
)

// freeAddr reserves a loopback port for a node that its peer must know
// before either starts. Between Close and the node's Listen another test
// may take it; on a loopback with ephemeral ports that is rare enough.
func freeAddr(t *testing.T) string {
	t.Helper()

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	addr := l.Addr().String()
	require.NoError(t, l.Close())

	return addr
}

type pair struct {
	a, b  *configv1.Config
	rootA string
	rootB string
	addrA string
	addrB string
}

// newPair: node A is the primary, node B its follower, each with its own
// resolv.conf, state and backup.
func newPair(t *testing.T) *pair {
	t.Helper()

	p := &pair{rootA: t.TempDir(), rootB: t.TempDir(), addrA: freeAddr(t), addrB: freeAddr(t)}
	p.a = clusterConfig(t, p.rootA, nodeA, configv1.Role_ROLE_PRIMARY, p.addrA, nodeB, p.addrB)
	p.b = clusterConfig(t, p.rootB, nodeB, configv1.Role_ROLE_FOLLOWER, p.addrB, nodeA, p.addrA)

	return p
}

func clusterConfig(
	t *testing.T,
	root, self string,
	role configv1.Role,
	listen, peerID, peerAddr string,
) *configv1.Config {
	t.Helper()

	cfg := testConfig(t, root)
	cfg.NodeId = self
	cfg.Cluster.Role = role
	cfg.Cluster.Listen = listen
	cfg.Cluster.Peers = []*configv1.Peer{{NodeId: peerID, Address: peerAddr}}
	cfg.Cluster.SyncInterval = durationpb.New(200 * time.Millisecond)
	cfg.Cluster.PushTimeout = durationpb.New(500 * time.Millisecond)
	cfg.Cluster.StartupPeerTimeout = durationpb.New(5 * time.Second)

	require.NoError(t, os.WriteFile(cfg.GetResolvConfPath(), []byte("nameserver 192.0.2.53\n"), 0o600))

	return cfg
}

func list(t *testing.T, r *running) *dnsmgrv1.ListServersResponse {
	t.Helper()

	resp, err := r.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})
	require.NoError(t, err)

	return resp
}

// tryList is list for Eventually conditions: they run in another goroutine,
// where require must not be called.
func tryList(t *testing.T, r *running) *dnsmgrv1.ListServersResponse {
	t.Helper()

	resp, err := r.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})
	if err != nil {
		return &dnsmgrv1.ListServersResponse{}
	}

	return resp
}

// waitPeer: the first calls may have failed before the peer was up; the
// connection retries within a second.
func waitPeer(t *testing.T, r *running) {
	t.Helper()

	require.Eventually(t, func() bool {
		nodes := tryList(t, r).GetNodes()

		return len(nodes) == 2 && nodes[1].GetReachable()
	}, eventually, tick)
}

func waitWritable(t *testing.T, r *running) {
	t.Helper()

	require.Eventually(t, func() bool {
		resp, err := r.health.Check(t.Context(), &healthpb.HealthCheckRequest{Service: "dnsmgr.v1.DnsWriteService"})

		return err == nil && resp.GetStatus() == healthpb.HealthCheckResponse_SERVING
	}, eventually, tick)
}

func add(t *testing.T, r *running, addrs ...string) *dnsmgrv1.DnsState {
	t.Helper()

	resp, err := r.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{Servers: servers(addrs...)})
	require.NoError(t, err)

	return resp.GetState()
}

func generation(t *testing.T, r *running) uint64 {
	t.Helper()

	return list(t, r).GetState().GetGeneration()
}

func reason(err error) string {
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}

	return ""
}

func TestCluster_standalone(t *testing.T) {
	t.Parallel()
	r := startApp(t, testConfig(t, t.TempDir()))

	assert.Empty(t, list(t, r).GetNodes())
}

func TestCluster_addOnPrimary(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	b := startApp(t, p.b)
	a := startApp(t, p.a)
	waitWritable(t, a)
	waitPeer(t, b)

	st := add(t, a, "10.0.0.1", "10.0.0.2")

	assert.Equal(t, uint64(1), st.GetGeneration())
	assert.Equal(t, uint64(1), generation(t, b), "pushed before the primary answered")
	assert.Equal(t, "nameserver 10.0.0.1\nnameserver 10.0.0.2\n", readFile(t, p.b.GetResolvConfPath()))

	nodes := list(t, b).GetNodes()
	require.Len(t, nodes, 2)
	assert.Equal(t, nodeB, nodes[0].GetNodeId())
	assert.Equal(t, dnsmgrv1.Role_ROLE_PRIMARY, nodes[1].GetRole())
	assert.True(t, nodes[1].GetReachable())
}

func TestCluster_addOnFollower(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	b := startApp(t, p.b)
	a := startApp(t, p.a)
	waitWritable(t, a)
	waitPeer(t, b)

	st := add(t, b, "10.0.0.1")

	assert.Equal(t, uint64(1), st.GetGeneration())
	assert.Equal(t, uint64(1), generation(t, a))
	assert.Equal(t, uint64(1), generation(t, b))
	assert.Equal(t, "nameserver 10.0.0.1\n", readFile(t, p.a.GetResolvConfPath()))
	assert.Equal(t, "nameserver 10.0.0.1\n", readFile(t, p.b.GetResolvConfPath()))

	_, err := b.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")})
	assert.Equal(t, codes.AlreadyExists, status.Code(err), "the primary's error comes back as is")
}

func TestCluster_primaryDown(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	p.b.Cluster.Peers[0].Address = closedAddr
	b := startApp(t, p.b)
	before := readFile(t, p.b.GetResolvConfPath())

	_, err := b.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")})

	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, "PRIMARY_UNAVAILABLE", reason(err))
	assert.Zero(t, generation(t, b))
	assert.Equal(t, before, readFile(t, p.b.GetResolvConfPath()))

	nodes := list(t, b).GetNodes()
	require.Len(t, nodes, 2)
	assert.False(t, nodes[1].GetReachable())
}

func TestCluster_followerCatchUp(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	b := startApp(t, p.b)
	a := startApp(t, p.a)
	waitWritable(t, a)
	waitPeer(t, b)

	add(t, a, "10.0.0.1")
	b.cancel()
	require.NoError(t, b.wait())

	add(t, a, "10.0.0.2")
	add(t, a, "10.0.0.3")

	b = startApp(t, p.b)

	require.Eventually(t, func() bool { return tryList(t, b).GetState().GetGeneration() == 3 }, eventually, tick)
	assert.Equal(
		t,
		"nameserver 10.0.0.1\nnameserver 10.0.0.2\nnameserver 10.0.0.3\n",
		readFile(t, p.b.GetResolvConfPath()),
	)
}

// A primary that lost both state copies takes the follower's newer state
// before it opens writes.
func TestCluster_primaryStartupAdopts(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	b := startApp(t, p.b)
	a := startApp(t, p.a)
	waitWritable(t, a)
	waitPeer(t, b)

	add(t, a, "10.0.0.1")
	add(t, a, "10.0.0.2")
	a.cancel()
	require.NoError(t, a.wait())

	require.NoError(t, os.RemoveAll(p.a.GetStateDir()))
	require.NoError(t, os.RemoveAll(filepath.Join(p.a.GetBackup().GetDir(), "dnsmgr")))

	a = startApp(t, p.a)
	waitWritable(t, a)

	assert.Equal(t, uint64(2), generation(t, a))
	assert.Equal(t, uint64(3), add(t, a, "10.0.0.3").GetGeneration(), "the next write continues the history")
	assert.Equal(t, uint64(3), generation(t, b))
}

func TestCluster_primaryStartupTimeout(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	p.a.Cluster.Peers[0].Address = closedAddr
	p.a.Cluster.StartupPeerTimeout = durationpb.New(3 * time.Second)
	a := startApp(t, p.a)

	_, err := a.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")})
	assert.Equal(t, "PRIMARY_UNAVAILABLE", reason(err), "closed while the follower is polled")

	waitWritable(t, a)
	assert.Equal(t, uint64(1), add(t, a, "10.0.0.1").GetGeneration())
}

func TestCluster_followerDrift(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	b := startApp(t, p.b)
	a := startApp(t, p.a)
	waitWritable(t, a)
	waitPeer(t, b)
	add(t, a, "10.0.0.1")

	path := p.b.GetResolvConfPath()
	require.NoError(t, os.WriteFile(path+".dhcp", []byte("nameserver 192.0.2.9\n"), 0o600))
	require.NoError(t, os.Rename(path+".dhcp", path))

	require.Eventually(t, func() bool {
		nodes := tryList(t, a).GetNodes()

		return len(nodes) == 2 && nodes[1].GetState().GetStatus() == dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED
	}, eventually, tick)

	assert.Equal(t, dnsmgrv1.SyncStatus_SYNC_STATUS_IN_SYNC, list(t, a).GetState().GetStatus())
	assert.Equal(t, dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED, list(t, b).GetState().GetStatus())
	assert.Equal(t, uint64(1), generation(t, b), "a drift does not change desired")
}

func TestCluster_bothFollower(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	p.a.Cluster.Role = configv1.Role_ROLE_FOLLOWER
	startApp(t, p.a)
	b := startApp(t, p.b)

	_, err := b.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")})

	assert.Equal(t, "NOT_PRIMARY", reason(err), "the write does not travel in a circle")
}

func TestCluster_bothPrimary(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	p.b.Cluster.Role = configv1.Role_ROLE_PRIMARY
	p.a.Cluster.StartupPeerTimeout = durationpb.New(500 * time.Millisecond)
	p.b.Cluster.StartupPeerTimeout = durationpb.New(500 * time.Millisecond)
	a := startApp(t, p.a)
	b := startApp(t, p.b)
	waitWritable(t, a)
	waitWritable(t, b)

	add(t, a, "10.0.0.1")

	assert.Zero(t, generation(t, b), "a primary never takes another primary's push")

	// b is up: the push was refused, not lost.
	waitPeer(t, a)
	assert.Equal(t, dnsmgrv1.Role_ROLE_PRIMARY, list(t, a).GetNodes()[1].GetRole())

	conn, err := grpc.NewClient(p.addrB, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, err = dnsmgrv1.NewClusterServiceClient(conn).PushState(t.Context(), &dnsmgrv1.PushStateRequest{
		State: &dnsmgrv1.ReplicatedState{Generation: 5, NodeId: nodeA, Servers: []string{"10.0.0.1"}},
	})
	assert.Equal(t, "NOT_PRIMARY", reason(err))
}

// bootstrap_from_resolv_conf: the follower ignores it, the primary imports
// its own file after the poll, and the follower then takes that.
func TestCluster_bootstrapByRole(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	p.a.BootstrapFromResolvConf = true
	p.b.BootstrapFromResolvConf = true
	require.NoError(t, os.WriteFile(p.b.GetResolvConfPath(), []byte("nameserver 192.0.2.9\n"), 0o600))

	b := startApp(t, p.b)
	assert.Zero(t, generation(t, b), "a follower never makes its own generation")

	a := startApp(t, p.a)
	waitWritable(t, a)

	st := list(t, a).GetState()
	assert.Equal(t, uint64(1), st.GetGeneration())
	assert.Equal(t, "192.0.2.53", st.GetDesired()[0].GetAddress())

	require.Eventually(t, func() bool { return tryList(t, b).GetState().GetGeneration() == 1 }, eventually, tick)
	assert.Equal(t, "nameserver 192.0.2.53\n", readFile(t, p.b.GetResolvConfPath()))
}
