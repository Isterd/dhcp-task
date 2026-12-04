package health_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/yadro/dnsmgr/internal/handlers/health"
)

// REQ-6, REQ-12: read and write health are separate.
func TestHealth_write(t *testing.T) {
	t.Parallel()

	h := health.New()
	check := func(svc string) healthpb.HealthCheckResponse_ServingStatus {
		r, err := h.Server().Check(t.Context(), &healthpb.HealthCheckRequest{Service: svc})
		require.NoError(t, err)

		return r.GetStatus()
	}

	assert.Equal(
		t,
		healthpb.HealthCheckResponse_NOT_SERVING,
		check("dnsmgr.v1.DnsWriteService"),
		"not serving writes before the first backup check",
	)

	h.SetWriteServing(true)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check("dnsmgr.v1.DnsWriteService"))

	h.SetWriteServing(false)
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, check("dnsmgr.v1.DnsWriteService"))
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check("dnsmgr.v1.DnsReadService"))
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check(""))

	h.SetWriteServing(true)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check("dnsmgr.v1.DnsWriteService"))

	h.Shutdown()
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, check("dnsmgr.v1.DnsReadService"))
}
