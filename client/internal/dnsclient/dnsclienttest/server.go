package dnsclienttest

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

const bufSize = 1 << 20

// Failure is the error the fake server returns.
type Failure struct {
	Code       codes.Code
	Reason     string
	Message    string
	Field      string
	Generation uint64
}

// Server is an in-process dnsmgrd stand-in over bufconn.
type Server struct {
	dnsmgrv1.UnimplementedDnsReadServiceServer
	dnsmgrv1.UnimplementedDnsWriteServiceServer

	mu      sync.Mutex
	state   dnsclient.State
	failure *Failure
	got     []string
}

// Start serves s and returns a connection to it.
func Start(t *testing.T, s *Server) *grpc.ClientConn {
	t.Helper()

	srv := grpc.NewServer()
	dnsmgrv1.RegisterDnsReadServiceServer(srv, s)
	dnsmgrv1.RegisterDnsWriteServiceServer(srv, s)

	lis := bufconn.Listen(bufSize)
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
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

// Set makes the server answer with st, or fail with f if it is not nil.
func (s *Server) Set(st dnsclient.State, f *Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state = st
	s.failure = f
}

// Got returns the servers of the last write.
func (s *Server) Got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.got
}

// ListServers implements DnsReadServiceServer.
func (s *Server) ListServers(
	context.Context,
	*dnsmgrv1.ListServersRequest,
) (*dnsmgrv1.ListServersResponse, error) {
	st, err := s.answer(nil)
	if err != nil {
		return nil, err
	}

	return &dnsmgrv1.ListServersResponse{
		Desired:              st.desired,
		Applied:              st.applied,
		Status:               st.status,
		StatusReason:         st.reason,
		Generation:           st.generation,
		LastExternalChangeAt: st.lastExternal,
		ObservedAt:           st.observed,
	}, nil
}

// AddServers implements DnsWriteServiceServer.
func (s *Server) AddServers(
	_ context.Context,
	r *dnsmgrv1.AddServersRequest,
) (*dnsmgrv1.AddServersResponse, error) {
	st, err := s.answer(r.GetServers())
	if err != nil {
		return nil, err
	}

	return &dnsmgrv1.AddServersResponse{
		Desired:              st.desired,
		Applied:              st.applied,
		Status:               st.status,
		StatusReason:         st.reason,
		Generation:           st.generation,
		LastExternalChangeAt: st.lastExternal,
		ObservedAt:           st.observed,
	}, nil
}

// RemoveServers implements DnsWriteServiceServer.
func (s *Server) RemoveServers(
	_ context.Context,
	r *dnsmgrv1.RemoveServersRequest,
) (*dnsmgrv1.RemoveServersResponse, error) {
	st, err := s.answer(r.GetServers())
	if err != nil {
		return nil, err
	}

	return &dnsmgrv1.RemoveServersResponse{
		Desired:              st.desired,
		Applied:              st.applied,
		Status:               st.status,
		StatusReason:         st.reason,
		Generation:           st.generation,
		LastExternalChangeAt: st.lastExternal,
		ObservedAt:           st.observed,
	}, nil
}

type answer struct {
	desired, applied       []*dnsmgrv1.DnsServer
	status                 dnsmgrv1.SyncStatus
	reason                 string
	generation             uint64
	lastExternal, observed *timestamppb.Timestamp
}

func (s *Server) answer(req []*dnsmgrv1.DnsServer) (answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req != nil {
		s.got = nil
		for _, r := range req {
			s.got = append(s.got, r.GetAddress())
		}
	}

	if f := s.failure; f != nil {
		return answer{}, f.status()
	}

	a := answer{
		desired:    servers(s.state.Desired),
		applied:    servers(s.state.Applied),
		reason:     s.state.StatusReason,
		generation: s.state.Generation,
		status:     dnsmgrv1.SyncStatus(dnsmgrv1.SyncStatus_value["SYNC_STATUS_"+s.state.Status]),
	}
	if !s.state.LastExternalChangeAt.IsZero() {
		a.lastExternal = timestamppb.New(s.state.LastExternalChangeAt)
	}

	if !s.state.ObservedAt.IsZero() {
		a.observed = timestamppb.New(s.state.ObservedAt)
	}

	return a, nil
}

func (f *Failure) status() error {
	st := status.New(f.Code, f.Message)
	if f.Reason != "" {
		info := &errdetails.ErrorInfo{Reason: f.Reason, Domain: "dnsmgr.yadro.com"}
		if f.Generation > 0 {
			info.Metadata = map[string]string{"generation": strconv.FormatUint(f.Generation, 10)}
		}

		st, _ = st.WithDetails(info)
	}

	if f.Field != "" {
		st, _ = st.WithDetails(&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{
			{Field: f.Field, Description: f.Message},
		}})
	}

	return st.Err() //nolint:wrapcheck // a gRPC status goes to the client as is
}

func servers(ss []string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, len(ss))
	for i, s := range ss {
		out[i] = &dnsmgrv1.DnsServer{Address: s}
	}

	return out
}
