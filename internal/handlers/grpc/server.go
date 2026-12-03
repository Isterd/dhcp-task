package grpchandler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

// Health publishes per-service health; it implements reconciler.Health.
type Health struct {
	srv *health.Server
}

// SetWriteServing sets the health of DnsWriteService.
func (h *Health) SetWriteServing(serving bool) {
	st := healthpb.HealthCheckResponse_NOT_SERVING
	if serving {
		st = healthpb.HealthCheckResponse_SERVING
	}
	h.srv.SetServingStatus(dnsmgrv1.DnsWriteService_ServiceDesc.ServiceName, st)
}

// Shutdown reports NOT_SERVING for everything, before a graceful stop.
func (h *Health) Shutdown() { h.srv.Shutdown() }

// Options of the gRPC server.
type Options struct {
	Reflection bool
}

// NewServer builds the gRPC server with all dnsmgr services registered.
func NewServer(svc Service, opts Options, now func() time.Time, log *slog.Logger) (*grpc.Server, *Health, error) {
	validator, err := protovalidate.New()
	if err != nil {
		return nil, nil, fmt.Errorf("create validator: %w", err)
	}
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		recoverer(log),
		logger(now, log),
		validating(validator),
	))
	dnsmgrv1.RegisterDnsReadServiceServer(srv, &readHandler{svc: svc})
	dnsmgrv1.RegisterDnsWriteServiceServer(srv, &writeHandler{svc: svc, log: log})

	hs := health.NewServer()
	names := []string{
		"", dnsmgrv1.DnsReadService_ServiceDesc.ServiceName, dnsmgrv1.DnsWriteService_ServiceDesc.ServiceName,
	}
	for _, name := range names {
		hs.SetServingStatus(name, healthpb.HealthCheckResponse_SERVING)
	}
	healthpb.RegisterHealthServer(srv, hs)
	if opts.Reflection {
		reflection.Register(srv)
	}

	return srv, &Health{srv: hs}, nil
}

func recoverer(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (_ any, err error) {
		defer func() {
			if r := recover(); r != nil {
				log.ErrorContext(ctx, "panic in handler", "method", info.FullMethod, "panic", r, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}
		}()

		return next(ctx, req)
	}
}

func logger(now func() time.Time, log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		start := now()
		resp, err := next(ctx, req)
		log.DebugContext(ctx, "rpc", "method", info.FullMethod, "code", status.Code(err).String(), "took", now().Sub(start))

		return resp, err
	}
}

func validating(v protovalidate.Validator) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		msg, ok := req.(proto.Message)
		if !ok {
			return next(ctx, req)
		}
		err := v.Validate(msg)
		if valErr, ok := errors.AsType[*protovalidate.ValidationError](err); ok {
			br := &errdetails.BadRequest{}
			for _, viol := range valErr.Violations {
				br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{
					Field:       protovalidate.FieldPathString(viol.Proto.GetField()),
					Description: viol.Proto.GetMessage(),
				})
			}

			return nil, withDetails(status.New(codes.InvalidArgument, valErr.Error()), br)
		}
		if err != nil {
			return nil, status.Error(codes.Internal, "validate request")
		}

		return next(ctx, req)
	}
}
