package grpc

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	dnshandler "github.com/yadro/dnsmgr/internal/handlers/dns"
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

func newTestServer(t *testing.T, svc *fakeService, reflectionEnabled bool) *grpc.Server {
	t.Helper()

	log := slog.New(slog.DiscardHandler)
	hs := health.New()
	h := Handlers{
		Read:  dnshandler.NewReadService(svc, nil),
		Write: dnshandler.NewWriteService(dnshandler.NewLocal(svc), hs, log),
	}

	srv, err := newGRPCServer(reflectionEnabled, clientServices(h, hs), time.Now, log)
	require.NoError(t, err)

	return srv
}

// call runs req through the production interceptor chain into handler,
// the way grpc.Server does, without a transport.
func call(t *testing.T, req any, handler grpc.UnaryHandler) error {
	t.Helper()

	chain, err := interceptors(time.Now, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	next := handler
	for _, ic := range slices.Backward(chain) {
		inner := next
		next = func(ctx context.Context, req any) (any, error) {
			return ic(ctx, req, &grpc.UnaryServerInfo{FullMethod: "/test"}, inner)
		}
	}

	_, err = next(t.Context(), req)

	return err
}

func addServers(t *testing.T, svc *fakeService) grpc.UnaryHandler {
	t.Helper()

	h := dnshandler.NewWriteService(dnshandler.NewLocal(svc), health.New(), slog.New(slog.DiscardHandler))

	return func(ctx context.Context, req any) (any, error) {
		r, ok := req.(*dnsmgrv1.AddServersRequest)
		require.True(t, ok)

		return h.AddServers(ctx, r)
	}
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

// protovalidate and domain rejections share InvalidArgument and a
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
	add := addServers(t, svc)

	err := call(t, &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "foo")}, add)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))
	assert.Nil(t, svc.got, "protovalidate rejects before the service")

	err = call(t, &dnsmgrv1.AddServersRequest{
		Servers: servers("10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"),
	}, add)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))

	err = call(t, &dnsmgrv1.AddServersRequest{}, add)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{fieldServers}, fieldViolations(err))

	err = call(t, &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1", "224.0.0.1")}, add)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))
}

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

func TestClusterServices(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.DiscardHandler)
	write := dnshandler.NewWriteService(dnshandler.NewLocal(&fakeService{}), health.New(), log)

	srv, err := newGRPCServer(false, clusterServices(&dnsmgrv1.UnimplementedClusterServiceServer{}, write), time.Now, log)
	require.NoError(t, err)

	info := srv.GetServiceInfo()
	assert.Contains(t, info, "dnsmgr.v1.ClusterService")
	assert.Contains(t, info, "dnsmgr.v1.DnsWriteService", "followers forward writes here")
	assert.NotContains(t, info, "dnsmgr.v1.DnsReadService")
}

func TestRecovery(t *testing.T) {
	t.Parallel()

	read := dnshandler.NewReadService(&fakeService{panic: true}, nil)

	err := call(t, &dnsmgrv1.ListServersRequest{}, func(ctx context.Context, req any) (any, error) {
		r, ok := req.(*dnsmgrv1.ListServersRequest)
		require.True(t, ok)

		return read.ListServers(ctx, r)
	})

	assert.Equal(t, codes.Internal, status.Code(err))
}
