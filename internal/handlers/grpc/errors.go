package grpchandler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
)

const errorDomain = "dnsmgr.yadro.com"

func reasonOf(err error) (codes.Code, dnsmgrv1.ErrorReason, bool) {
	switch {
	case errors.Is(err, dns.ErrServerAlreadyExists):
		return codes.AlreadyExists, dnsmgrv1.ErrorReason_SERVER_ALREADY_EXISTS, true
	case errors.Is(err, dns.ErrServerNotFound):
		return codes.NotFound, dnsmgrv1.ErrorReason_SERVER_NOT_FOUND, true
	case errors.Is(err, dns.ErrTooManyServers):
		return codes.FailedPrecondition, dnsmgrv1.ErrorReason_TOO_MANY_SERVERS, true
	case errors.Is(err, dns.ErrBackupUnavailable):
		return codes.FailedPrecondition, dnsmgrv1.ErrorReason_BACKUP_UNAVAILABLE, true
	case errors.Is(err, dns.ErrResolvConfUnmanaged):
		return codes.FailedPrecondition, dnsmgrv1.ErrorReason_RESOLV_CONF_UNMANAGED, true
	case errors.Is(err, dns.ErrApply):
		return codes.Internal, dnsmgrv1.ErrorReason_APPLY_FAILED, true
	case errors.Is(err, dns.ErrStateCorrupted):
		return codes.Internal, dnsmgrv1.ErrorReason_STATE_CORRUPTED, true
	}

	return codes.Unknown, dnsmgrv1.ErrorReason_ERROR_REASON_UNSPECIFIED, false
}

// toStatus is the single domain → gRPC error mapping; it logs the error once.
func toStatus(ctx context.Context, log *slog.Logger, method string, err error) error {
	if inv, ok := errors.AsType[*dns.InvalidServerError](err); ok {
		return invalidArgument(fmt.Sprintf("servers[%d].address", inv.Index), inv.Reason)
	}
	if code, reason, ok := reasonOf(err); ok {
		level := slog.LevelWarn
		if code == codes.Internal {
			level = slog.LevelError
		}
		log.Log(ctx, level, "request failed", "method", method, "reason", reason.String(), "err", err)
		info := &errdetails.ErrorInfo{Reason: reason.String(), Domain: errorDomain}
		if ae, ok := errors.AsType[*dns.ApplyError](err); ok {
			info.Metadata = map[string]string{"generation": strconv.FormatUint(ae.Generation, 10)}
		}

		return withDetails(status.New(code, err.Error()), info)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err() //nolint:wrapcheck // a gRPC status goes to the client as is
	}
	log.ErrorContext(ctx, "request failed", "method", method, "err", err)

	return status.Error(codes.Internal, "internal error")
}

func invalidArgument(field, description string) error {
	return withDetails(status.New(codes.InvalidArgument, field+": "+description),
		&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{
			{Field: field, Description: description},
		}})
}

func withDetails(st *status.Status, details ...protoadapt.MessageV1) error {
	if withD, err := st.WithDetails(details...); err == nil {
		return withD.Err() //nolint:wrapcheck // a gRPC status goes to the client as is
	}

	return st.Err() //nolint:wrapcheck // a gRPC status goes to the client as is
}
