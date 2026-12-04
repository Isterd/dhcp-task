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

	return &dnsmgrv1.ListServersResponse{State: state(o)}, nil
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

	return &dnsmgrv1.AddServersResponse{State: state(o)}, nil
}

func (h *writeHandler) RemoveServers(
	ctx context.Context,
	req *dnsmgrv1.RemoveServersRequest,
) (*dnsmgrv1.RemoveServersResponse, error) {
	o, err := h.svc.Remove(ctx, addresses(req.GetServers()))
	if err != nil {
		return nil, h.fail(ctx, "RemoveServers", err)
	}

	return &dnsmgrv1.RemoveServersResponse{State: state(o)}, nil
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

func state(o dns.Observation) *dnsmgrv1.DnsState {
	st := &dnsmgrv1.DnsState{
		Desired:      servers(o.Desired.Servers),
		Applied:      servers(o.Applied),
		Status:       syncStatus(o.Status),
		StatusReason: o.Reason,
		Generation:   o.Desired.Generation,
	}

	if !o.LastExternalChangeAt.IsZero() {
		st.LastExternalChangeAt = timestamppb.New(o.LastExternalChangeAt)
	}

	if !o.ObservedAt.IsZero() {
		st.ObservedAt = timestamppb.New(o.ObservedAt)
	}

	return st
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
