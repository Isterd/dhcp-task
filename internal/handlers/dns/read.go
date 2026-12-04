package dns

import (
	"context"
	"log/slog"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
)

type reader interface {
	List(ctx context.Context) dns.Observation
}

type ReadService struct {
	dnsmgrv1.UnimplementedDnsReadServiceServer

	svc reader
	log *slog.Logger
}

var _ dnsmgrv1.DnsReadServiceServer = (*ReadService)(nil)

func NewReadService(svc reader, log *slog.Logger) *ReadService {
	return &ReadService{
		svc: svc,
		log: log,
	}
}

func (s *ReadService) ListServers(
	ctx context.Context,
	_ *dnsmgrv1.ListServersRequest,
) (*dnsmgrv1.ListServersResponse, error) {
	o := s.svc.List(ctx)

	return &dnsmgrv1.ListServersResponse{State: toProtoState(o)}, nil
}
