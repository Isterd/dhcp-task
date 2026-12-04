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

type writer interface {
	Add(ctx context.Context, servers []string) (dns.Observation, error)
	Remove(ctx context.Context, servers []string) (dns.Observation, error)
}

type writeHealth interface {
	SetWriteServing(serving bool)
}

type WriteService struct {
	dnsmgrv1.UnimplementedDnsWriteServiceServer

	svc    writer
	health writeHealth
	log    *slog.Logger
}

var _ dnsmgrv1.DnsWriteServiceServer = (*WriteService)(nil)

func NewWriteService(svc writer, health writeHealth, log *slog.Logger) *WriteService {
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
	o, err := s.svc.Add(ctx, fromProtoServers(req.GetServers()))
	if err != nil {
		return nil, s.fail(ctx, "AddServers", err)
	}

	return &dnsmgrv1.AddServersResponse{State: toProtoState(o)}, nil
}

func (s *WriteService) RemoveServers(
	ctx context.Context,
	req *dnsmgrv1.RemoveServersRequest,
) (*dnsmgrv1.RemoveServersResponse, error) {
	o, err := s.svc.Remove(ctx, fromProtoServers(req.GetServers()))
	if err != nil {
		return nil, s.fail(ctx, "RemoveServers", err)
	}

	return &dnsmgrv1.RemoveServersResponse{State: toProtoState(o)}, nil
}

// A write that hit an unavailable backup or corrupted state takes write
// health down right away instead of at the next periodic check.
func (s *WriteService) fail(ctx context.Context, method string, err error) error {
	if errors.Is(err, dns.ErrStateCorrupted) || errors.Is(err, dns.ErrBackupUnavailable) {
		s.health.SetWriteServing(false)
	}

	return errmap.ToStatus(ctx, s.log, method, err)
}
