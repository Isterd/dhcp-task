package grpc

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/yadro/dnsmgr/internal/handlers/errmap"
	"github.com/yadro/dnsmgr/internal/logattr"
)

func recoverInterceptor(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		next grpc.UnaryHandler,
	) (_ any, err error) {
		defer func() {
			if r := recover(); r != nil {
				log.ErrorContext(
					ctx,
					"panic in handler",
					logattr.Method, info.FullMethod,
					"panic", r,
					"stack", string(debug.Stack()),
				)

				err = status.Error(codes.Internal, "internal error")
			}
		}()

		return next(ctx, req)
	}
}

func logInterceptor(now func() time.Time, log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		next grpc.UnaryHandler,
	) (any, error) {
		start := now()

		resp, err := next(ctx, req)

		log.DebugContext(
			ctx,
			"rpc",
			logattr.Method, info.FullMethod,
			"code", status.Code(err).String(),
			"took", now().Sub(start),
		)

		return resp, err
	}
}

func validateInterceptor(v protovalidate.Validator, log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		next grpc.UnaryHandler,
	) (any, error) {
		msg, ok := req.(proto.Message)
		if !ok {
			return next(ctx, req)
		}

		err := v.Validate(msg)
		if valErr, ok := errors.AsType[*protovalidate.ValidationError](err); ok {
			violations := make([]*errdetails.BadRequest_FieldViolation, 0, len(valErr.Violations))

			for _, viol := range valErr.Violations {
				violations = append(violations, &errdetails.BadRequest_FieldViolation{
					Field:       protovalidate.FieldPathString(viol.Proto.GetField()),
					Description: viol.Proto.GetMessage(),
				})
			}

			return nil, errmap.BadRequest(valErr.Error(), violations...)
		}

		if err != nil {
			log.ErrorContext(ctx, "validate request", logattr.Method, info.FullMethod, logattr.Err, err)

			return nil, status.Error(codes.Internal, "validate request")
		}

		return next(ctx, req)
	}
}
