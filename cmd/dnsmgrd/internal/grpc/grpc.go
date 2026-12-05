package grpc

import (
	"fmt"
	"log/slog"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

// Handlers are the service implementations the app builds for its role.
type Handlers struct {
	Read  dnsmgrv1.DnsReadServiceServer
	Write dnsmgrv1.DnsWriteServiceServer
}

type service struct {
	desc *grpc.ServiceDesc
	impl any
}

func clientServices(h Handlers, hs *health.Health) []service {
	return []service{
		{desc: &dnsmgrv1.DnsReadService_ServiceDesc, impl: h.Read},
		{desc: &dnsmgrv1.DnsWriteService_ServiceDesc, impl: h.Write},
		{desc: &healthpb.Health_ServiceDesc, impl: hs.Server()},
	}
}

// clusterServices: a follower forwards writes to DnsWriteService on the
// primary's cluster listener.
func clusterServices(c dnsmgrv1.ClusterServiceServer, write dnsmgrv1.DnsWriteServiceServer) []service {
	return []service{
		{desc: &dnsmgrv1.ClusterService_ServiceDesc, impl: c},
		{desc: &dnsmgrv1.DnsWriteService_ServiceDesc, impl: write},
	}
}

func newGRPCServer(
	reflectionEnabled bool,
	services []service,
	now func() time.Time,
	log *slog.Logger,
) (*grpc.Server, error) {
	chain, err := interceptors(now, log)
	if err != nil {
		return nil, err
	}

	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(chain...))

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
