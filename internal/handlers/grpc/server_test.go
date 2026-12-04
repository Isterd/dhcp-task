package grpchandler_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	grpchandler "github.com/yadro/dnsmgr/internal/handlers/grpc"
)

var errInjected = errors.New("injected")

const fieldServers = "servers"

type fakeService struct {
	obs   dns.Observation
	err   error
	panic bool
	got   []string
}

func (f *fakeService) List(context.Context) dns.Observation {
	if f.panic {
		panic("boom")
	}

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

type client struct {
	read   dnsmgrv1.DnsReadServiceClient
	write  dnsmgrv1.DnsWriteServiceClient
	health healthpb.HealthClient
	hs     *grpchandler.Health
	srv    *grpc.Server
}

func start(t *testing.T, svc grpchandler.Service, opts grpchandler.Options) *client {
	t.Helper()

	srv, hs, err := grpchandler.NewServer(svc, opts, time.Now, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(
			ctx context.Context,
			_ string,
		) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return &client{
		read: dnsmgrv1.NewDnsReadServiceClient(conn), write: dnsmgrv1.NewDnsWriteServiceClient(conn),
		health: healthpb.NewHealthClient(conn), hs: hs, srv: srv,
	}
}

func servers(ss ...string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, len(ss))
	for i, s := range ss {
		out[i] = &dnsmgrv1.DnsServer{Address: s}
	}

	return out
}

var observation = dns.Observation{
	Desired:    dns.State{Servers: []netip.Addr{netip.MustParseAddr("10.0.0.1")}, Generation: 4},
	Applied:    []netip.Addr{netip.MustParseAddr("192.0.2.1")},
	Status:     dns.StatusDrifted,
	Reason:     "file has 192.0.2.1; expected 10.0.0.1",
	ObservedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
}

// REQ-2.
func TestReadHandler_List(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeService{obs: observation}, grpchandler.Options{})

	r, err := c.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})

	require.NoError(t, err)
	assert.Equal(t, "10.0.0.1", r.GetState().GetDesired()[0].GetAddress())
	assert.Equal(t, "192.0.2.1", r.GetState().GetApplied()[0].GetAddress())
	assert.Equal(t, dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED, r.GetState().GetStatus())
	assert.Equal(t, observation.Reason, r.GetState().GetStatusReason())
	assert.Equal(t, uint64(4), r.GetState().GetGeneration())
	assert.Nil(t, r.GetState().GetLastExternalChangeAt(), "no external change yet")
	assert.Equal(t, observation.ObservedAt, r.GetState().GetObservedAt().AsTime())
}

// REQ-1.
func TestWriteHandler_AddRemove(t *testing.T) {
	t.Parallel()

	svc := &fakeService{obs: observation}
	c := start(t, svc, grpchandler.Options{})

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

func errorInfo(t *testing.T, err error) *errdetails.ErrorInfo {
	t.Helper()

	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info
		}
	}

	return nil
}

// REQ-1, REQ-6, REQ-9: every row of the spec's error table.
func TestErrorMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err        error
		code       codes.Code
		reason     dnsmgrv1.ErrorReason
		generation string
	}{
		{err: dns.ErrServerAlreadyExists, code: codes.AlreadyExists, reason: dnsmgrv1.ErrorReason_SERVER_ALREADY_EXISTS},
		{err: dns.ErrServerNotFound, code: codes.NotFound, reason: dnsmgrv1.ErrorReason_SERVER_NOT_FOUND},
		{err: dns.ErrTooManyServers, code: codes.FailedPrecondition, reason: dnsmgrv1.ErrorReason_TOO_MANY_SERVERS},
		{err: dns.ErrBackupUnavailable, code: codes.FailedPrecondition, reason: dnsmgrv1.ErrorReason_BACKUP_UNAVAILABLE},
		{err: dns.ErrResolvConfUnmanaged, code: codes.FailedPrecondition, reason: dnsmgrv1.ErrorReason_RESOLV_CONF_UNMANAGED},
		{
			err: &dns.ApplyError{Generation: 7, Err: errInjected}, code: codes.Internal,
			reason: dnsmgrv1.ErrorReason_APPLY_FAILED, generation: "7",
		},
		{err: dns.ErrStateCorrupted, code: codes.Internal, reason: dnsmgrv1.ErrorReason_STATE_CORRUPTED},
	}
	for _, tt := range tests {
		t.Run(tt.reason.String(), func(t *testing.T) {
			t.Parallel()
			c := start(
				t,
				&fakeService{err: fmt.Errorf("wrapped: %w", tt.err)},
				grpchandler.Options{},
			)

			_, err := c.write.AddServers(
				t.Context(),
				&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
			)

			assert.Equal(t, tt.code, status.Code(err))
			info := errorInfo(t, err)
			require.NotNil(t, info)
			assert.Equal(t, tt.reason.String(), info.GetReason())
			assert.Equal(t, "dnsmgr.yadro.com", info.GetDomain())
			assert.Equal(t, tt.generation, info.GetMetadata()["generation"])
		})
	}

	// The shapes storage and the service really produce.
	composite := []struct {
		name   string
		err    error
		code   codes.Code
		reason dnsmgrv1.ErrorReason
	}{
		{
			name: "compensation_failed",
			err: fmt.Errorf("persist: %w", fmt.Errorf(
				"%w: %w; compensating write: %w",
				dns.ErrStateCorrupted,
				fmt.Errorf("%w: write backup: %w", dns.ErrBackupUnavailable, errInjected),
				errInjected,
			)),
			code: codes.Internal, reason: dnsmgrv1.ErrorReason_STATE_CORRUPTED,
		},
		{
			name: "symlink_after_persist",
			err: &dns.ApplyError{Generation: 2, Err: fmt.Errorf(
				"%w: /etc/x",
				dns.ErrResolvConfUnmanaged,
			)},
			code: codes.Internal, reason: dnsmgrv1.ErrorReason_APPLY_FAILED,
		},
	}
	for _, tt := range composite {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := start(t, &fakeService{err: tt.err}, grpchandler.Options{})

			_, err := c.write.AddServers(
				t.Context(),
				&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
			)

			assert.Equal(t, tt.code, status.Code(err))
			assert.Equal(t, tt.reason.String(), errorInfo(t, err).GetReason())
			assert.NotContains(
				t,
				status.Convert(err).Message(),
				"/etc/x",
				"no internals in the message",
			)
		})
	}

	t.Run("unknown", func(t *testing.T) {
		t.Parallel()
		c := start(t, &fakeService{err: errors.New("secret detail /etc/x")}, grpchandler.Options{})

		_, err := c.write.AddServers(
			t.Context(),
			&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
		)

		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Equal(t, "internal error", status.Convert(err).Message(), "no raw error leaks")
	})
}

func fieldViolations(err error) []string {
	var out []string

	for _, d := range status.Convert(err).Details() {
		if br, ok := d.(*errdetails.BadRequest); ok {
			for _, v := range br.GetFieldViolations() {
				out = append(out, v.GetField())
			}
		}
	}

	return out
}

// REQ-8: protovalidate and domain rejections share InvalidArgument and a
// field violation on servers[i].address.
func TestValidation(t *testing.T) {
	t.Parallel()

	svc := &fakeService{err: &dns.InvalidServerError{Index: 1, Value: "224.0.0.1", Reason: "multicast address"}}
	c := start(t, svc, grpchandler.Options{})

	_, err := c.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "foo")},
	)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))
	assert.Nil(t, svc.got, "protovalidate rejects before the service")

	_, err = c.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{
		Servers: servers("10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"),
	})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))

	_, err = c.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))

	_, err = c.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "224.0.0.1")},
	)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))
}

// REQ-6, REQ-12: read and write health are separate.
func TestHealth_write(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeService{}, grpchandler.Options{})
	check := func(svc string) healthpb.HealthCheckResponse_ServingStatus {
		r, err := c.health.Check(t.Context(), &healthpb.HealthCheckRequest{Service: svc})
		require.NoError(t, err)

		return r.GetStatus()
	}

	assert.Equal(
		t,
		healthpb.HealthCheckResponse_NOT_SERVING,
		check("dnsmgr.v1.DnsWriteService"),
		"not serving writes before the first backup check",
	)
	c.hs.SetWriteServing(true)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check("dnsmgr.v1.DnsWriteService"))

	c.hs.SetWriteServing(false)
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, check("dnsmgr.v1.DnsWriteService"))
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check("dnsmgr.v1.DnsReadService"))
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check(""))

	c.hs.SetWriteServing(true)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, check("dnsmgr.v1.DnsWriteService"))
}

// REQ-12.
func TestReflection_disabled(t *testing.T) {
	t.Parallel()

	const name = "grpc.reflection.v1.ServerReflection"

	_, ok := start(t, &fakeService{}, grpchandler.Options{}).srv.GetServiceInfo()[name]
	assert.False(t, ok)
	_, ok = start(
		t,
		&fakeService{},
		grpchandler.Options{Reflection: true},
	).srv.GetServiceInfo()[name]
	assert.True(t, ok)
}

func TestRecovery(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeService{panic: true}, grpchandler.Options{})

	_, err := c.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})

	assert.Equal(t, codes.Internal, status.Code(err))
}

// REQ-6: a write that meets an unavailable backup takes write health
// down at once, not at the next periodic check.
func TestHealth_afterWriteFailure(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeService{err: dns.ErrBackupUnavailable}, grpchandler.Options{})
	c.hs.SetWriteServing(true)

	_, err := c.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
	)
	require.Error(t, err)

	r, err := c.health.Check(
		t.Context(),
		&healthpb.HealthCheckRequest{Service: "dnsmgr.v1.DnsWriteService"},
	)
	require.NoError(t, err)
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, r.GetStatus())
}

// REQ-8: an empty request rejected by the domain gets the same field
// violation as protovalidate gives.
func TestValidation_noServers(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeService{err: dns.ErrNoServers}, grpchandler.Options{})

	_, err := c.write.RemoveServers(
		t.Context(),
		&dnsmgrv1.RemoveServersRequest{Servers: servers("10.0.0.1")},
	)

	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))
}
