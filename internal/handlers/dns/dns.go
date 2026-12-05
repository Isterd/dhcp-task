package dns

import (
	"context"
	"errors"
	"log/slog"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/handlers/errmap"
)

type reader interface {
	List(ctx context.Context) dns.Observation
}

// nodeLister asks the cluster peers for their state; it has the local
// state already and never fails: an unreachable peer is a row.
type nodeLister interface {
	Nodes(ctx context.Context, local *dnsmgrv1.DnsState) []*dnsmgrv1.NodeState
}

type ReadService struct {
	dnsmgrv1.UnimplementedDnsReadServiceServer

	svc   reader
	nodes nodeLister
}

var _ dnsmgrv1.DnsReadServiceServer = (*ReadService)(nil)

// NewReadService takes a nil nodes on a standalone node.
func NewReadService(svc reader, nodes nodeLister) *ReadService {
	return &ReadService{svc: svc, nodes: nodes}
}

func (s *ReadService) ListServers(
	ctx context.Context,
	_ *dnsmgrv1.ListServersRequest,
) (*dnsmgrv1.ListServersResponse, error) {
	resp := &dnsmgrv1.ListServersResponse{State: ToProtoState(s.svc.List(ctx))}
	if s.nodes != nil {
		resp.Nodes = s.nodes.Nodes(ctx, resp.GetState())
	}

	return resp, nil
}

// writes is where a write goes: this node's service (Local) or, on a
// follower, the primary. The choice is made once, when the app is built.
type writes interface {
	Add(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error)
	Remove(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error)
}

type writer interface {
	Add(ctx context.Context, servers []string) (dns.Observation, error)
	Remove(ctx context.Context, servers []string) (dns.Observation, error)
}

// Local writes through this node's service.
type Local struct {
	svc writer
}

func NewLocal(svc writer) *Local { return &Local{svc: svc} }

func (l *Local) Add(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error) {
	o, err := l.svc.Add(ctx, servers)
	if err != nil {
		return nil, err //nolint:wrapcheck // the domain error is mapped by errmap
	}

	return ToProtoState(o), nil
}

func (l *Local) Remove(ctx context.Context, servers []string) (*dnsmgrv1.DnsState, error) {
	o, err := l.svc.Remove(ctx, servers)
	if err != nil {
		return nil, err //nolint:wrapcheck // the domain error is mapped by errmap
	}

	return ToProtoState(o), nil
}

type writeHealth interface {
	SetWriteServing(serving bool)
}

type WriteService struct {
	dnsmgrv1.UnimplementedDnsWriteServiceServer

	svc    writes
	health writeHealth
	log    *slog.Logger
}

var _ dnsmgrv1.DnsWriteServiceServer = (*WriteService)(nil)

func NewWriteService(svc writes, health writeHealth, log *slog.Logger) *WriteService {
	return &WriteService{
		svc:    svc,
		health: health,
		log:    log,
	}
}

func (s *WriteService) AddServers(
	ctx context.Context,
	req *dnsmgrv1.AddServersRequest,
) (*dnsmgrv1.AddServersResponse, error) {
	st, err := s.svc.Add(ctx, fromProtoServers(req.GetServers()))
	if err != nil {
		return nil, s.fail(ctx, "AddServers", err)
	}

	return &dnsmgrv1.AddServersResponse{State: st}, nil
}

func (s *WriteService) RemoveServers(
	ctx context.Context,
	req *dnsmgrv1.RemoveServersRequest,
) (*dnsmgrv1.RemoveServersResponse, error) {
	st, err := s.svc.Remove(ctx, fromProtoServers(req.GetServers()))
	if err != nil {
		return nil, s.fail(ctx, "RemoveServers", err)
	}

	return &dnsmgrv1.RemoveServersResponse{State: st}, nil
}

// A write that hit an unavailable backup or corrupted state takes write
// health down right away instead of at the next periodic check.
func (s *WriteService) fail(ctx context.Context, method string, err error) error {
	if errors.Is(err, dns.ErrStateCorrupted) || errors.Is(err, dns.ErrBackupUnavailable) {
		s.health.SetWriteServing(false)
	}

	return errmap.ToStatus(ctx, s.log, method, err)
}
