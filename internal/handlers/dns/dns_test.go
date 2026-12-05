package dns_test

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	dnshandler "github.com/yadro/dnsmgr/internal/handlers/dns"
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

type fakeService struct {
	obs dns.Observation
	err error
	got []string
}

func (f *fakeService) List(context.Context) dns.Observation {
	return f.obs
}

func (f *fakeService) Add(_ context.Context, s []string) (dns.Observation, error) {
	f.got = s

	return f.obs, f.err
}

func (f *fakeService) Remove(_ context.Context, s []string) (dns.Observation, error) {
	f.got = s

	return f.obs, f.err
}

type handlers struct {
	read   *dnshandler.ReadService
	write  *dnshandler.WriteService
	health *health.Health
}

// newHandlers calls the handlers directly: the transport and the
// interceptors are tested in cmd/dnsmgrd/internal/grpc.
func newHandlers(svc *fakeService) *handlers {
	hs := health.New()

	return &handlers{
		read:   dnshandler.NewReadService(svc, nil),
		write:  dnshandler.NewWriteService(dnshandler.NewLocal(svc), hs, slog.New(slog.DiscardHandler)),
		health: hs,
	}
}

func servers(ss ...string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, 0, len(ss))

	for _, s := range ss {
		out = append(out, &dnsmgrv1.DnsServer{Address: s})
	}

	return out
}

var observation = dns.Observation{
	Desired: dns.State{
		Servers:    []netip.Addr{netip.MustParseAddr("10.0.0.1")},
		Generation: 4,
	},
	Applied:    []netip.Addr{netip.MustParseAddr("192.0.2.1")},
	Status:     dns.StatusDrifted,
	Reason:     "file has 192.0.2.1; expected 10.0.0.1",
	ObservedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
}

func TestReadService_List(t *testing.T) {
	t.Parallel()

	c := newHandlers(&fakeService{obs: observation})

	r, err := c.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})

	require.NoError(t, err)

	st := r.GetState()
	assert.Equal(t, "10.0.0.1", st.GetDesired()[0].GetAddress())
	assert.Equal(t, "192.0.2.1", st.GetApplied()[0].GetAddress())
	assert.Equal(t, dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED, st.GetStatus())
	assert.Equal(t, observation.Reason, st.GetStatusReason())
	assert.Equal(t, uint64(4), st.GetGeneration())
	assert.Nil(t, st.GetLastExternalChangeAt(), "no external change yet")
	assert.Equal(t, observation.ObservedAt, st.GetObservedAt().AsTime())
}

func TestWriteService_AddRemove(t *testing.T) {
	t.Parallel()

	svc := &fakeService{obs: observation}
	c := newHandlers(svc)

	ar, err := c.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "10.0.0.2")},
	)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.1", "10.0.0.2"}, svc.got)
	assert.Equal(t, uint64(4), ar.GetState().GetGeneration())

	rr, err := c.write.RemoveServers(
		t.Context(),
		&dnsmgrv1.RemoveServersRequest{Servers: servers("10.0.0.1")},
	)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.1"}, svc.got)
	assert.Equal(t, dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED, rr.GetState().GetStatus())
}

// A domain error reaches the client mapped, with its details.
func TestWriteService_error(t *testing.T) {
	t.Parallel()

	c := newHandlers(&fakeService{err: &dns.ApplyError{Generation: 7, Err: dns.ErrApply}})

	_, err := c.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
	)

	assert.Equal(t, codes.Internal, status.Code(err))

	var info *errdetails.ErrorInfo

	for _, d := range status.Convert(err).Details() {
		if i, ok := d.(*errdetails.ErrorInfo); ok {
			info = i
		}
	}

	require.NotNil(t, info)
	assert.Equal(t, dnsmgrv1.ErrorReason_APPLY_FAILED.String(), info.GetReason())
	assert.Equal(t, "7", info.GetMetadata()["generation"])
}

// An empty request rejected by the domain gets the same field
// violation as protovalidate gives.
func TestWriteService_noServers(t *testing.T) {
	t.Parallel()

	c := newHandlers(&fakeService{err: dns.ErrNoServers})

	_, err := c.write.RemoveServers(
		t.Context(),
		&dnsmgrv1.RemoveServersRequest{Servers: servers("10.0.0.1")},
	)

	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	var fields []string

	for _, d := range status.Convert(err).Details() {
		if br, ok := d.(*errdetails.BadRequest); ok {
			for _, v := range br.GetFieldViolations() {
				fields = append(fields, v.GetField())
			}
		}
	}

	assert.Equal(t, []string{"servers"}, fields)
}

// A write that meets an unavailable backup or corrupted state takes
// write health down at once, not at the next periodic check.
func TestWriteService_healthAfterFailure(t *testing.T) {
	t.Parallel()

	for _, failure := range []error{dns.ErrBackupUnavailable, dns.ErrStateCorrupted} {
		t.Run(failure.Error(), func(t *testing.T) {
			t.Parallel()

			c := newHandlers(&fakeService{err: failure})
			c.health.SetWriteServing(true)

			_, err := c.write.AddServers(
				t.Context(),
				&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
			)
			require.Error(t, err)

			r, err := c.health.Server().Check(
				t.Context(),
				&healthpb.HealthCheckRequest{Service: "dnsmgr.v1.DnsWriteService"},
			)
			require.NoError(t, err)
			assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, r.GetStatus())
		})
	}
}
