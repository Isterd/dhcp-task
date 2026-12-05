package grpc

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	dnshandler "github.com/yadro/dnsmgr/internal/handlers/dns"
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

// Service is what the read and write handlers need together.
type Service interface {
	List(ctx context.Context) dns.Observation
	Add(ctx context.Context, servers []string) (dns.Observation, error)
	Remove(ctx context.Context, servers []string) (dns.Observation, error)
}

type service struct {
	desc *grpc.ServiceDesc
	impl any
}

func newGRPCServer(
	reflectionEnabled bool,
	svc Service,
	h *health.Health,
	now func() time.Time,
	log *slog.Logger,
) (*grpc.Server, error) {
	chain, err := interceptors(now, log)
	if err != nil {
		return nil, err
	}

	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(chain...))

	services := []service{
		{desc: &dnsmgrv1.DnsReadService_ServiceDesc, impl: dnshandler.NewReadService(svc, nil)},
		{desc: &dnsmgrv1.DnsWriteService_ServiceDesc, impl: dnshandler.NewWriteService(dnshandler.NewLocal(svc), h, log)},
		{desc: &healthpb.Health_ServiceDesc, impl: h.Server()},
	}

	for _, s := range services {
		srv.RegisterService(s.desc, s.impl)

		log.Info("register grpc service", "name", s.desc.ServiceName)
	}

	if reflectionEnabled {
		reflection.Register(srv)
	}

	return srv, nil
}

// interceptors run in this order: recovery sees panics from all the rest.
func interceptors(now func() time.Time, log *slog.Logger) ([]grpc.UnaryServerInterceptor, error) {
	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("create validator: %w", err)
	}

	return []grpc.UnaryServerInterceptor{
		recoverInterceptor(log),
		logInterceptor(now, log),
		validateInterceptor(validator, log),
	}, nil
}
