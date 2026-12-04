package grpc

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

const fieldServers = "servers"

type fakeService struct {
	err   error
	panic bool
	got   []string
}

func (f *fakeService) List(context.Context) dns.Observation {
	if f.panic {
		panic("boom")
	}

	return dns.Observation{}
}

func (f *fakeService) Add(_ context.Context, s []string) (dns.Observation, error) {
	f.got = s

	return dns.Observation{}, f.err
}

func (f *fakeService) Remove(_ context.Context, s []string) (dns.Observation, error) {
	f.got = s

	return dns.Observation{}, f.err
}

func newTestServer(t *testing.T, svc Service, reflectionEnabled bool) *grpc.Server {
	t.Helper()

	srv, err := newGRPCServer(
		reflectionEnabled,
		svc,
		health.New(),
		time.Now,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)

	return srv
}

func dial(t *testing.T, srv *grpc.Server) *grpc.ClientConn {
	t.Helper()

	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

func servers(ss ...string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, 0, len(ss))

	for _, s := range ss {
		out = append(out, &dnsmgrv1.DnsServer{Address: s})
	}

	return out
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

	svc := &fakeService{
		err: &dns.InvalidServerError{
			Index:  1,
			Value:  "224.0.0.1",
			Reason: "multicast address",
		},
	}
	write := dnsmgrv1.NewDnsWriteServiceClient(dial(t, newTestServer(t, svc, false)))

	_, err := write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "foo")},
	)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))
	assert.Nil(t, svc.got, "protovalidate rejects before the service")

	_, err = write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{
		Servers: servers("10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"),
	})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))

	_, err = write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))

	_, err = write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "224.0.0.1")},
	)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))
}

// REQ-12.
func TestReflection_disabled(t *testing.T) {
	t.Parallel()

	const name = "grpc.reflection.v1.ServerReflection"

	_, ok := newTestServer(t, &fakeService{}, false).GetServiceInfo()[name]
	assert.False(t, ok)

	_, ok = newTestServer(t, &fakeService{}, true).GetServiceInfo()[name]
	assert.True(t, ok)
}

func TestServices(t *testing.T) {
	t.Parallel()

	info := newTestServer(t, &fakeService{}, false).GetServiceInfo()

	for _, name := range []string{
		"dnsmgr.v1.DnsReadService",
		"dnsmgr.v1.DnsWriteService",
		"grpc.health.v1.Health",
	} {
		assert.Contains(t, info, name)
	}
}

func TestRecovery(t *testing.T) {
	t.Parallel()

	read := dnsmgrv1.NewDnsReadServiceClient(dial(t, newTestServer(t, &fakeService{panic: true}, false)))

	_, err := read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})

	assert.Equal(t, codes.Internal, status.Code(err))
}
