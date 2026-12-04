package grpchandler

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"

	"google.golang.org/protobuf/types/known/timestamppb"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
)

// Service is what the handlers need from dns.Service.
type Service interface {
	List(ctx context.Context) dns.Observation
	Add(ctx context.Context, servers []string) (dns.Observation, error)
	Remove(ctx context.Context, servers []string) (dns.Observation, error)
}

type readHandler struct {
	dnsmgrv1.UnimplementedDnsReadServiceServer

	svc Service
}

func (h *readHandler) ListServers(
	ctx context.Context,
	_ *dnsmgrv1.ListServersRequest,
) (*dnsmgrv1.ListServersResponse, error) {
	o := h.svc.List(ctx)
	r := &dnsmgrv1.ListServersResponse{}
	fill(
		o,
		&r.Desired,
		&r.Applied,
		&r.Status,
		&r.StatusReason,
		&r.Generation,
		&r.LastExternalChangeAt,
		&r.ObservedAt,
	)

	return r, nil
}

type writeHandler struct {
	dnsmgrv1.UnimplementedDnsWriteServiceServer

	svc    Service
	log    *slog.Logger
	health *Health
}

func (h *writeHandler) AddServers(
	ctx context.Context,
	req *dnsmgrv1.AddServersRequest,
) (*dnsmgrv1.AddServersResponse, error) {
	o, err := h.svc.Add(ctx, addresses(req.GetServers()))
	if err != nil {
		return nil, h.fail(ctx, "AddServers", err)
	}

	r := &dnsmgrv1.AddServersResponse{}
	fill(
		o,
		&r.Desired,
		&r.Applied,
		&r.Status,
		&r.StatusReason,
		&r.Generation,
		&r.LastExternalChangeAt,
		&r.ObservedAt,
	)

	return r, nil
}

func (h *writeHandler) RemoveServers(
	ctx context.Context,
	req *dnsmgrv1.RemoveServersRequest,
) (*dnsmgrv1.RemoveServersResponse, error) {
	o, err := h.svc.Remove(ctx, addresses(req.GetServers()))
	if err != nil {
		return nil, h.fail(ctx, "RemoveServers", err)
	}

	r := &dnsmgrv1.RemoveServersResponse{}
	fill(
		o,
		&r.Desired,
		&r.Applied,
		&r.Status,
		&r.StatusReason,
		&r.Generation,
		&r.LastExternalChangeAt,
		&r.ObservedAt,
	)

	return r, nil
}

// fail maps err; a write that met an unavailable backup or the latch takes
// write health down now instead of at the next periodic check.
func (h *writeHandler) fail(ctx context.Context, method string, err error) error {
	if errors.Is(err, dns.ErrStateCorrupted) || errors.Is(err, dns.ErrBackupUnavailable) {
		h.health.SetWriteServing(false)
	}

	return toStatus(ctx, h.log, method, err)
}

func addresses(servers []*dnsmgrv1.DnsServer) []string {
	out := make([]string, len(servers))
	for i, s := range servers {
		out[i] = s.GetAddress()
	}

	return out
}

// fill writes an observation into the fields shared by the three responses.
func fill(
	o dns.Observation,
	desired, applied *[]*dnsmgrv1.DnsServer,
	st *dnsmgrv1.SyncStatus,
	reason *string,
	generation *uint64,
	lastExternal, observed **timestamppb.Timestamp,
) {
	*desired = servers(o.Desired.Servers)
	*applied = servers(o.Applied)

	*st = syncStatus(o.Status)
	*reason = o.Reason

	*generation = o.Desired.Generation
	if !o.LastExternalChangeAt.IsZero() {
		*lastExternal = timestamppb.New(o.LastExternalChangeAt)
	}

	if !o.ObservedAt.IsZero() {
		*observed = timestamppb.New(o.ObservedAt)
	}
}

func servers(addrs []netip.Addr) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, len(addrs))
	for i, a := range addrs {
		out[i] = &dnsmgrv1.DnsServer{Address: a.String()}
	}

	return out
}

func syncStatus(s dns.SyncStatus) dnsmgrv1.SyncStatus {
	switch s {
	case dns.StatusInSync:
		return dnsmgrv1.SyncStatus_SYNC_STATUS_IN_SYNC
	case dns.StatusDrifted:
		return dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED
	case dns.StatusUnmanaged:
		return dnsmgrv1.SyncStatus_SYNC_STATUS_UNMANAGED
	case dns.StatusUnknown:
		return dnsmgrv1.SyncStatus_SYNC_STATUS_UNKNOWN
	}

	return dnsmgrv1.SyncStatus_SYNC_STATUS_UNKNOWN
}
