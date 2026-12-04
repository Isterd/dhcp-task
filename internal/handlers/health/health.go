package health

import (
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

// Health reports reads and writes separately: reads keep working while
// writes are refused (no backup, corrupted state).
type Health struct {
	srv *health.Server
}

func New() *Health {
	h := &Health{srv: health.NewServer()}

	h.srv.SetServingStatus(
		dnsmgrv1.DnsReadService_ServiceDesc.ServiceName,
		healthpb.HealthCheckResponse_SERVING,
	)

	// Writes stay off until the first backup check passes.
	h.SetWriteServing(false)

	return h
}

func (h *Health) Server() *health.Server { return h.srv }

func (h *Health) SetWriteServing(serving bool) {
	st := healthpb.HealthCheckResponse_NOT_SERVING
	if serving {
		st = healthpb.HealthCheckResponse_SERVING
	}

	h.srv.SetServingStatus(dnsmgrv1.DnsWriteService_ServiceDesc.ServiceName, st)
}

// Shutdown reports NOT_SERVING for everything, before a graceful stop.
func (h *Health) Shutdown() { h.srv.Shutdown() }
