package dnsclient

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

// State is what dnsmgrd reports for list, add and remove.
type State struct {
	Desired              []string  `json:"desired"`
	Applied              []string  `json:"applied"`
	Status               string    `json:"status"`
	StatusReason         string    `json:"status_reason,omitempty"`
	Generation           uint64    `json:"generation"`
	LastExternalChangeAt time.Time `json:"last_external_change_at,omitzero"`
	ObservedAt           time.Time `json:"observed_at,omitzero"`
}

// Status values of State.Status.
const (
	StatusInSync    = "IN_SYNC"
	StatusDrifted   = "DRIFTED"
	StatusUnknown   = "UNKNOWN"
	StatusUnmanaged = "UNMANAGED"
)

// Error is a failed call, decoded from the gRPC status details.
type Error struct {
	Code    codes.Code
	Reason  string
	Message string
	// Field is set for InvalidArgument with a field violation.
	Field string
	// Generation is set for APPLY_FAILED: the change is saved at it.
	Generation uint64
}

func (e *Error) Error() string { return e.Message }

// Client calls dnsmgrd.
type Client struct {
	read  dnsmgrv1.DnsReadServiceClient
	write dnsmgrv1.DnsWriteServiceClient
}

// New returns a Client on conn.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{
		read:  dnsmgrv1.NewDnsReadServiceClient(conn),
		write: dnsmgrv1.NewDnsWriteServiceClient(conn),
	}
}

// List returns the current state.
func (c *Client) List(ctx context.Context) (State, error) {
	r, err := c.read.ListServers(ctx, &dnsmgrv1.ListServersRequest{})
	if err != nil {
		return State{}, decode(err)
	}

	return state(
		r.GetDesired(),
		r.GetApplied(),
		r.GetStatus(),
		r.GetStatusReason(),
		r.GetGeneration(),
		r.GetLastExternalChangeAt(),
		r.GetObservedAt(),
	), nil
}

// Add appends servers.
func (c *Client) Add(ctx context.Context, servers []string) (State, error) {
	r, err := c.write.AddServers(ctx, &dnsmgrv1.AddServersRequest{Servers: toProto(servers)})
	if err != nil {
		return State{}, decode(err)
	}

	return state(
		r.GetDesired(),
		r.GetApplied(),
		r.GetStatus(),
		r.GetStatusReason(),
		r.GetGeneration(),
		r.GetLastExternalChangeAt(),
		r.GetObservedAt(),
	), nil
}

// Remove deletes servers.
func (c *Client) Remove(ctx context.Context, servers []string) (State, error) {
	r, err := c.write.RemoveServers(ctx, &dnsmgrv1.RemoveServersRequest{Servers: toProto(servers)})
	if err != nil {
		return State{}, decode(err)
	}

	return state(
		r.GetDesired(),
		r.GetApplied(),
		r.GetStatus(),
		r.GetStatusReason(),
		r.GetGeneration(),
		r.GetLastExternalChangeAt(),
		r.GetObservedAt(),
	), nil
}

func decode(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf("call dnsmgrd: %w", err)
	}

	e := &Error{Code: st.Code(), Message: st.Message()}
	for _, d := range st.Details() {
		switch d := d.(type) {
		case *errdetails.ErrorInfo:
			e.Reason = d.GetReason()
			if g, err := strconv.ParseUint(d.GetMetadata()["generation"], 10, 64); err == nil {
				e.Generation = g
			}
		case *errdetails.BadRequest:
			if v := d.GetFieldViolations(); len(v) > 0 {
				e.Field = v[0].GetField()
				e.Message = v[0].GetDescription()
			}
		}
	}

	return e
}

// AsError returns the decoded call error, if err is one.
func AsError(err error) (*Error, bool) {
	return errors.AsType[*Error](err)
}

func toProto(servers []string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, len(servers))
	for i, s := range servers {
		out[i] = &dnsmgrv1.DnsServer{Address: s}
	}

	return out
}

func fromProto(servers []*dnsmgrv1.DnsServer) []string {
	out := make([]string, len(servers))
	for i, s := range servers {
		out[i] = s.GetAddress()
	}

	return out
}

func state(
	desired, applied []*dnsmgrv1.DnsServer,
	st dnsmgrv1.SyncStatus,
	reason string,
	gen uint64,
	lastExternal, observed *timestamppb.Timestamp,
) State {
	s := State{
		Desired:      fromProto(desired),
		Applied:      fromProto(applied),
		StatusReason: reason,
		Generation:   gen,
		Status:       StatusUnknown,
	}

	switch st {
	case dnsmgrv1.SyncStatus_SYNC_STATUS_IN_SYNC:
		s.Status = StatusInSync
	case dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED:
		s.Status = StatusDrifted
	case dnsmgrv1.SyncStatus_SYNC_STATUS_UNMANAGED:
		s.Status = StatusUnmanaged
	case dnsmgrv1.SyncStatus_SYNC_STATUS_UNKNOWN, dnsmgrv1.SyncStatus_SYNC_STATUS_UNSPECIFIED:
	}

	if lastExternal != nil {
		s.LastExternalChangeAt = lastExternal.AsTime()
	}

	if observed != nil {
		s.ObservedAt = observed.AsTime()
	}

	return s
}
