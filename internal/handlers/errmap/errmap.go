package errmap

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
	"github.com/yadro/dnsmgr/internal/logattr"
)

const errorDomain = "dnsmgr.yadro.com"

// reasonOf checks STATE_CORRUPTED and APPLY_FAILED first: their errors also
// wrap the cause (a failed backup write, a late symlink), and the client
// must learn that the change is committed or that writes are latched.
func reasonOf(err error) (codes.Code, dnsmgrv1.ErrorReason, bool) {
	switch {
	case errors.Is(err, dns.ErrStateCorrupted):
		return codes.Internal, dnsmgrv1.ErrorReason_STATE_CORRUPTED, true
	case errors.Is(err, dns.ErrApply):
		return codes.Internal, dnsmgrv1.ErrorReason_APPLY_FAILED, true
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
	case errors.Is(err, dns.ErrPrimaryUnavailable):
		return codes.Unavailable, dnsmgrv1.ErrorReason_PRIMARY_UNAVAILABLE, true
	case errors.Is(err, dns.ErrNotPrimary):
		return codes.FailedPrecondition, dnsmgrv1.ErrorReason_NOT_PRIMARY, true
	}

	return codes.Unknown, dnsmgrv1.ErrorReason_ERROR_REASON_UNSPECIFIED, false
}

// clientMessage keeps internals (paths, OS errors) out of server-side
// failures; request errors carry only the addresses the client sent.
func clientMessage(reason dnsmgrv1.ErrorReason, err error) string {
	switch reason {
	case dnsmgrv1.ErrorReason_STATE_CORRUPTED:
		return "state copies diverged; writes are blocked until restart"
	case dnsmgrv1.ErrorReason_APPLY_FAILED:
		return "change saved, applying it to resolv.conf failed"
	case dnsmgrv1.ErrorReason_BACKUP_UNAVAILABLE:
		return "backup copy unavailable"
	case dnsmgrv1.ErrorReason_RESOLV_CONF_UNMANAGED:
		return "resolv.conf is a symlink managed by another subsystem"
	case dnsmgrv1.ErrorReason_PRIMARY_UNAVAILABLE:
		return "primary node unavailable; a write cut off mid-way may still be applied"
	case dnsmgrv1.ErrorReason_NOT_PRIMARY:
		return "not possible in this node's cluster role"
	case dnsmgrv1.ErrorReason_SERVER_ALREADY_EXISTS, dnsmgrv1.ErrorReason_SERVER_NOT_FOUND,
		dnsmgrv1.ErrorReason_TOO_MANY_SERVERS, dnsmgrv1.ErrorReason_ERROR_REASON_UNSPECIFIED:
	}

	return err.Error()
}

// ToStatus is the single domain → gRPC error mapping; it logs the error once.
// An error that already is a gRPC status (a primary's answer forwarded by a
// follower) passes as is: mapping it again would turn it into Internal.
func ToStatus(ctx context.Context, log *slog.Logger, method string, err error) error {
	if st, ok := status.FromError(err); ok {
		log.InfoContext(
			ctx,
			"request failed upstream",
			logattr.Method, method,
			logattr.Reason, upstreamReason(st),
			logattr.Err, err,
		)

		return st.Err()
	}

	if inv, ok := errors.AsType[*dns.InvalidServerError](err); ok {
		return invalidArgument(fmt.Sprintf("servers[%d].address", inv.Index), inv.Reason)
	}

	if errors.Is(err, dns.ErrNoServers) {
		return invalidArgument("servers", err.Error())
	}

	if code, reason, ok := reasonOf(err); ok {
		return reasonStatus(ctx, log, method, err, code, reason)
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}

	log.ErrorContext(ctx, "request failed", logattr.Method, method, logattr.Err, err)

	return status.Error(codes.Internal, "internal error")
}

// BadRequest is InvalidArgument with field violations, the shape both
// protovalidate and domain rejections take.
func BadRequest(message string, violations ...*errdetails.BadRequest_FieldViolation) error {
	return withDetails(
		status.New(codes.InvalidArgument, message),
		&errdetails.BadRequest{FieldViolations: violations},
	)
}

func invalidArgument(field, description string) error {
	return BadRequest(
		field+": "+description,
		&errdetails.BadRequest_FieldViolation{
			Field:       field,
			Description: description,
		},
	)
}

func withDetails(st *status.Status, details ...protoadapt.MessageV1) error {
	if withD, err := st.WithDetails(details...); err == nil {
		return withD.Err()
	}

	return st.Err()
}

func reasonStatus(
	ctx context.Context,
	log *slog.Logger,
	method string,
	err error,
	code codes.Code,
	reason dnsmgrv1.ErrorReason,
) error {
	level := slog.LevelInfo

	switch {
	case code == codes.Internal:
		level = slog.LevelError
	case code == codes.Unavailable,
		code == codes.FailedPrecondition && reason != dnsmgrv1.ErrorReason_TOO_MANY_SERVERS:
		level = slog.LevelWarn
	}

	log.Log(
		ctx,
		level,
		"request failed",
		logattr.Method, method,
		logattr.Reason, reason.String(),
		logattr.Err, err,
	)

	info := &errdetails.ErrorInfo{Reason: reason.String(), Domain: errorDomain}
	if ae, ok := errors.AsType[*dns.ApplyError](err); ok {
		info.Metadata = map[string]string{"generation": strconv.FormatUint(ae.Generation, 10)}
	}

	return withDetails(status.New(code, clientMessage(reason, err)), info)
}

func upstreamReason(st *status.Status) string {
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}

	return st.Code().String()
}
