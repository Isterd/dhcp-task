package dnsclienttest

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

type Failure struct {
	Code       codes.Code
	Reason     string
	Message    string
	Field      string
	Generation uint64
}

// Server is an in-process dnsmgrd stand-in.
type Server struct {
	dnsmgrv1.UnimplementedDnsReadServiceServer
	dnsmgrv1.UnimplementedDnsWriteServiceServer

	mu      sync.Mutex
	state   dnsclient.State
	failure *Failure
	got     []string
}

var errNoStreams = errors.New("dnsclienttest: streams are not supported")

// Conn hands calls straight to the stand-in, with no transport: the client
// sees the same responses and status errors as over gRPC.
type Conn struct {
	s *Server
}

func (s *Server) Conn() *Conn { return &Conn{s: s} }

func (c *Conn) Invoke(ctx context.Context, method string, args, reply any, _ ...grpc.CallOption) error {
	var (
		resp proto.Message
		err  error
	)

	switch method {
	case dnsmgrv1.DnsReadService_ListServers_FullMethodName:
		resp, err = handle(ctx, args, c.s.ListServers)
	case dnsmgrv1.DnsWriteService_AddServers_FullMethodName:
		resp, err = handle(ctx, args, c.s.AddServers)
	case dnsmgrv1.DnsWriteService_RemoveServers_FullMethodName:
		resp, err = handle(ctx, args, c.s.RemoveServers)
	default:
		return status.Errorf(codes.Unimplemented, "method %s", method)
	}

	if err != nil {
		return err
	}

	out, ok := reply.(proto.Message)
	if !ok {
		return status.Errorf(codes.Internal, "reply %T is not a proto message", reply)
	}

	proto.Merge(out, resp)

	return nil
}

func handle[Req, Resp proto.Message](
	ctx context.Context,
	args any,
	fn func(context.Context, Req) (Resp, error),
) (Resp, error) {
	req, ok := args.(Req)
	if !ok {
		var zero Resp

		return zero, status.Errorf(codes.Internal, "request %T", args)
	}

	return fn(ctx, req)
}

//nolint:ireturn // grpc.ClientConnInterface fixes the signature
func (*Conn) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	return nil, errNoStreams
}

func (*Conn) Close() error { return nil }

// Set makes the server answer with st, or fail with f if it is not nil.
func (s *Server) Set(st dnsclient.State, f *Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state = st
	s.failure = f
}

func (s *Server) Got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.got
}

func (s *Server) ListServers(
	context.Context,
	*dnsmgrv1.ListServersRequest,
) (*dnsmgrv1.ListServersResponse, error) {
	st, err := s.answer(nil)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	resp := &dnsmgrv1.ListServersResponse{State: st}

	for _, n := range s.state.Nodes {
		pn := &dnsmgrv1.NodeState{
			NodeId:    n.NodeID,
			Role:      dnsmgrv1.Role(dnsmgrv1.Role_value["ROLE_"+strings.ToUpper(n.Role)]),
			Reachable: n.Reachable,
		}
		if n.State != nil {
			pn.State = protoState(*n.State)
		}

		resp.Nodes = append(resp.Nodes, pn)
	}

	return resp, nil
}

func (s *Server) AddServers(
	_ context.Context,
	r *dnsmgrv1.AddServersRequest,
) (*dnsmgrv1.AddServersResponse, error) {
	st, err := s.answer(r.GetServers())
	if err != nil {
		return nil, err
	}

	return &dnsmgrv1.AddServersResponse{State: st}, nil
}

func (s *Server) RemoveServers(
	_ context.Context,
	r *dnsmgrv1.RemoveServersRequest,
) (*dnsmgrv1.RemoveServersResponse, error) {
	st, err := s.answer(r.GetServers())
	if err != nil {
		return nil, err
	}

	return &dnsmgrv1.RemoveServersResponse{State: st}, nil
}

func (s *Server) answer(req []*dnsmgrv1.DnsServer) (*dnsmgrv1.DnsState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req != nil {
		s.got = nil
		for _, r := range req {
			s.got = append(s.got, r.GetAddress())
		}
	}

	if f := s.failure; f != nil {
		return nil, f.status()
	}

	return protoState(s.state), nil
}

func protoState(s dnsclient.State) *dnsmgrv1.DnsState {
	st := &dnsmgrv1.DnsState{
		Desired:      servers(s.Desired),
		Applied:      servers(s.Applied),
		StatusReason: s.StatusReason,
		Generation:   s.Generation,
		Status:       dnsmgrv1.SyncStatus(dnsmgrv1.SyncStatus_value["SYNC_STATUS_"+s.Status]),
	}

	if !s.LastExternalChangeAt.IsZero() {
		st.LastExternalChangeAt = timestamppb.New(s.LastExternalChangeAt)
	}

	if !s.ObservedAt.IsZero() {
		st.ObservedAt = timestamppb.New(s.ObservedAt)
	}

	return st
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
