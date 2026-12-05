package cluster

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
)

// Peer is another node over gRPC: cluster.Peer for the cluster logic and,
// for a follower's primary, the target of forwarded writes.
type Peer struct {
	id      string
	role    cluster.Role
	cluster dnsmgrv1.ClusterServiceClient
	write   dnsmgrv1.DnsWriteServiceClient
}

var _ cluster.Peer = (*Peer)(nil)

// NewPeer takes the role the config gives the peer: it names the peer in
// ListServers when it does not answer.
func NewPeer(id string, role cluster.Role, conn grpc.ClientConnInterface) *Peer {
	return &Peer{
		id:      id,
		role:    role,
		cluster: dnsmgrv1.NewClusterServiceClient(conn),
		write:   dnsmgrv1.NewDnsWriteServiceClient(conn),
	}
}

// reconnectMax caps gRPC's reconnect backoff (120s by default): while a
// connection waits to retry, every call fails at once, so a primary that
// came back would stay "unavailable" to its follower for minutes.
const reconnectMax = time.Second

// Dial connects lazily: an unreachable peer does not stop the start.
func Dial(address string) (*grpc.ClientConn, error) {
	bo := backoff.DefaultConfig
	bo.MaxDelay = reconnectMax

	conn, err := grpc.NewClient(
		address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: bo, MinConnectTimeout: reconnectMax}),
	)
	if err != nil {
		return nil, fmt.Errorf("dial peer %s: %w", address, err)
	}

	return conn, nil
}

func (p *Peer) NodeID() string { return p.id }

func (p *Peer) Push(ctx context.Context, st dns.State) (cluster.PushResult, error) {
	resp, err := p.cluster.PushState(ctx, &dnsmgrv1.PushStateRequest{State: toProtoReplicated(st)})
	if hasReason(status.Convert(err), dnsmgrv1.ErrorReason_NOT_PRIMARY) {
		return cluster.PushResult{}, fmt.Errorf("push to %s: %w", p.id, dns.ErrNotPrimary)
	}

	if err != nil {
		return cluster.PushResult{}, fmt.Errorf("push to %s: %w", p.id, err)
	}

	return cluster.PushResult{
		Accepted:        resp.GetAccepted(),
		LocalGeneration: resp.GetLocalGeneration(),
	}, nil
}

func (p *Peer) GetState(ctx context.Context) (cluster.Remote, error) {
	resp, err := p.cluster.GetState(ctx, &dnsmgrv1.GetStateRequest{})
	if err != nil {
		return cluster.Remote{}, fmt.Errorf("get state of %s: %w", p.id, err)
	}

	st, err := fromProtoReplicated(resp.GetState())
	if err != nil {
		return cluster.Remote{}, fmt.Errorf("state of %s: %w", p.id, err)
	}

	return cluster.Remote{NodeID: resp.GetNodeId(), Role: fromProtoRole(resp.GetRole()), State: st}, nil
}

// Add forwards a write to the primary. Its answer, success or status, goes
// back as is; only a write that never reached it is PRIMARY_UNAVAILABLE.
func (p *Peer) Add(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error) {
	resp, err := p.write.AddServers(ctx, &dnsmgrv1.AddServersRequest{Servers: toProtoServers(servers)})
	if err != nil {
		return nil, forwardErr(err)
	}

	return resp.GetState(), nil
}

func (p *Peer) Remove(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error) {
	resp, err := p.write.RemoveServers(ctx, &dnsmgrv1.RemoveServersRequest{Servers: toProtoServers(servers)})
	if err != nil {
		return nil, forwardErr(err)
	}

	return resp.GetState(), nil
}

// forwardErr tells a transport failure (Unavailable with no ErrorInfo: the
// primary never answered) from the primary's own answer.
func forwardErr(err error) error {
	st := status.Convert(err)
	if st.Code() != codes.Unavailable || hasReason(st, dnsmgrv1.ErrorReason_ERROR_REASON_UNSPECIFIED) {
		return err
	}

	return fmt.Errorf("forward to primary: %s: %w", st.Message(), dns.ErrPrimaryUnavailable)
}

// hasReason: the status carries ErrorInfo with reason; UNSPECIFIED matches
// any ErrorInfo, that is, an answer of dnsmgrd rather than of the transport.
func hasReason(st *status.Status, reason dnsmgrv1.ErrorReason) bool {
	return slices.ContainsFunc(st.Details(), func(d any) bool {
		info, ok := d.(*errdetails.ErrorInfo)

		return ok && (reason == dnsmgrv1.ErrorReason_ERROR_REASON_UNSPECIFIED || info.GetReason() == reason.String())
	})
}

func toProtoServers(servers []string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, 0, len(servers))
	for _, s := range servers {
		out = append(out, &dnsmgrv1.DnsServer{Address: s})
	}

	return out
}

// Nodes lists this node and its peers for ListServers.
type Nodes struct {
	self    string
	role    cluster.Role
	peers   []*Peer
	timeout time.Duration
}

func NewNodes(self string, role cluster.Role, peers []*Peer, timeout time.Duration) *Nodes {
	return &Nodes{self: self, role: role, peers: peers, timeout: timeout}
}

func (n *Nodes) Nodes(ctx context.Context, local *dnsmgrv1.DnsState) []*dnsmgrv1.NodeState {
	out := make([]*dnsmgrv1.NodeState, 1+len(n.peers))
	out[0] = &dnsmgrv1.NodeState{NodeId: n.self, Role: ToProtoRole(n.role), Reachable: true, State: local}

	var wg sync.WaitGroup

	for i, p := range n.peers {
		wg.Go(func() { out[i+1] = n.peerState(ctx, p) })
	}

	wg.Wait()

	return out
}

func (n *Nodes) peerState(ctx context.Context, p *Peer) *dnsmgrv1.NodeState {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()

	resp, err := p.cluster.GetState(ctx, &dnsmgrv1.GetStateRequest{})
	if err != nil {
		return &dnsmgrv1.NodeState{NodeId: p.id, Role: ToProtoRole(p.role)}
	}

	return &dnsmgrv1.NodeState{
		NodeId:    p.id,
		Role:      resp.GetRole(),
		Reachable: true,
		State:     resp.GetLocal(),
	}
}
