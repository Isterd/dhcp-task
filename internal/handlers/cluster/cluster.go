package cluster

import (
	"context"
	"errors"
	"log/slog"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
	dnshandler "github.com/yadro/dnsmgr/internal/handlers/dns"
	"github.com/yadro/dnsmgr/internal/handlers/errmap"
)

type replica interface {
	List(ctx context.Context) dns.Observation
	Adopt(ctx context.Context, st dns.State) (dns.Observation, error)
	Generation() uint64
}

// Server is ClusterService on the cluster listener.
type Server struct {
	dnsmgrv1.UnimplementedClusterServiceServer

	svc  replica
	self string
	role cluster.Role
	log  *slog.Logger
}

var _ dnsmgrv1.ClusterServiceServer = (*Server)(nil)

func NewServer(svc replica, self string, role cluster.Role, log *slog.Logger) *Server {
	return &Server{svc: svc, self: self, role: role, log: log}
}

func (s *Server) PushState(
	ctx context.Context,
	req *dnsmgrv1.PushStateRequest,
) (*dnsmgrv1.PushStateResponse, error) {
	if s.role != cluster.RoleFollower {
		return nil, errmap.ToStatus(ctx, s.log, "PushState", dns.ErrNotPrimary)
	}

	st, err := fromProtoReplicated(req.GetState())
	if err != nil {
		return nil, errmap.ToStatus(ctx, s.log, "PushState", err)
	}

	err = cluster.Take(ctx, s.svc, st, s.log)

	switch {
	case err == nil, errors.Is(err, dns.ErrApply):
		return &dnsmgrv1.PushStateResponse{Accepted: true, LocalGeneration: s.svc.Generation()}, nil
	case errors.Is(err, dns.ErrNotNewer), errors.Is(err, dns.ErrStateConflict):
		return &dnsmgrv1.PushStateResponse{LocalGeneration: s.svc.Generation()}, nil
	}

	return nil, errmap.ToStatus(ctx, s.log, "PushState", err)
}

func (s *Server) GetState(ctx context.Context, _ *dnsmgrv1.GetStateRequest) (*dnsmgrv1.GetStateResponse, error) {
	o := s.svc.List(ctx)

	return &dnsmgrv1.GetStateResponse{
		NodeId: s.self,
		Role:   ToProtoRole(s.role),
		State:  toProtoReplicated(o.Desired),
		Local:  dnshandler.ToProtoState(o),
	}, nil
}

// NotPrimary answers writes that reach a follower's cluster listener, so a
// misconfigured pair of followers cannot forward a write in a circle.
type NotPrimary struct{}

func (NotPrimary) Add(context.Context, []string) (*dnsmgrv1.DnsState, error) {
	return nil, dns.ErrNotPrimary
}

func (NotPrimary) Remove(context.Context, []string) (*dnsmgrv1.DnsState, error) {
	return nil, dns.ErrNotPrimary
}
