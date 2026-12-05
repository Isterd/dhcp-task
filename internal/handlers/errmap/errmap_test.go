package errmap_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/handlers/errmap"
)

var errInjected = errors.New("injected")

func toStatus(t *testing.T, err error) error {
	t.Helper()

	return errmap.ToStatus(t.Context(), slog.New(slog.DiscardHandler), "AddServers", err)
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

// Every row of the spec's error table.
func TestToStatus_reasons(t *testing.T) {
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
			err:        &dns.ApplyError{Generation: 7, Err: errInjected},
			code:       codes.Internal,
			reason:     dnsmgrv1.ErrorReason_APPLY_FAILED,
			generation: "7",
		},
		{err: dns.ErrStateCorrupted, code: codes.Internal, reason: dnsmgrv1.ErrorReason_STATE_CORRUPTED},
		{err: dns.ErrPrimaryUnavailable, code: codes.Unavailable, reason: dnsmgrv1.ErrorReason_PRIMARY_UNAVAILABLE},
		{err: dns.ErrNotPrimary, code: codes.FailedPrecondition, reason: dnsmgrv1.ErrorReason_NOT_PRIMARY},
	}
	for _, tt := range tests {
		t.Run(tt.reason.String(), func(t *testing.T) {
			t.Parallel()

			err := toStatus(t, fmt.Errorf("wrapped: %w", tt.err))

			assert.Equal(t, tt.code, status.Code(err))

			info := errorInfo(t, err)
			require.NotNil(t, info)
			assert.Equal(t, tt.reason.String(), info.GetReason())
			assert.Equal(t, "dnsmgr.yadro.com", info.GetDomain())
			assert.Equal(t, tt.generation, info.GetMetadata()["generation"])
		})
	}
}

// The shapes storage and the service really produce.
func TestToStatus_composite(t *testing.T) {
	t.Parallel()

	tests := []struct {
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
			code:   codes.Internal,
			reason: dnsmgrv1.ErrorReason_STATE_CORRUPTED,
		},
		{
			name: "symlink_after_persist",
			err: &dns.ApplyError{
				Generation: 2,
				Err:        fmt.Errorf("%w: /etc/x", dns.ErrResolvConfUnmanaged),
			},
			code:   codes.Internal,
			reason: dnsmgrv1.ErrorReason_APPLY_FAILED,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := toStatus(t, tt.err)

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
}

func TestToStatus_unknown(t *testing.T) {
	t.Parallel()

	err := toStatus(t, errors.New("secret detail /etc/x"))

	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Equal(t, "internal error", status.Convert(err).Message(), "no raw error leaks")
}

func TestToStatus_canceled(t *testing.T) {
	t.Parallel()

	assert.Equal(t, codes.Canceled, status.Code(toStatus(t, fmt.Errorf("persist: %w", context.Canceled))))
	assert.Equal(
		t,
		codes.DeadlineExceeded,
		status.Code(toStatus(t, fmt.Errorf("persist: %w", context.DeadlineExceeded))),
	)
}

// Domain rejections get the same field violations as protovalidate.
func TestToStatus_invalidArgument(t *testing.T) {
	t.Parallel()

	err := toStatus(t, &dns.InvalidServerError{Index: 1, Value: "224.0.0.1", Reason: "multicast address"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers[1].address"}, fieldViolations(err))

	err = toStatus(t, dns.ErrNoServers)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, []string{"servers"}, fieldViolations(err))
}

// A primary's answer forwarded by a follower keeps its code and reason.
func TestToStatus_passesStatus(t *testing.T) {
	t.Parallel()

	primary := toStatus(t, fmt.Errorf("add 10.0.0.1: %w", dns.ErrServerAlreadyExists))

	err := toStatus(t, primary)

	assert.Equal(t, codes.AlreadyExists, status.Code(err))
	assert.Equal(t, "SERVER_ALREADY_EXISTS", errorInfo(t, err).GetReason())
	assert.Equal(t, status.Convert(primary).Message(), status.Convert(err).Message())
}
