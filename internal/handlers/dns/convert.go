package dns

import (
	"net/netip"

	"google.golang.org/protobuf/types/known/timestamppb"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/dns"
)

func ToProtoState(o dns.Observation) *dnsmgrv1.DnsState {
	state := &dnsmgrv1.DnsState{
		Desired:      ToProtoServers(o.Desired.Servers),
		Applied:      ToProtoServers(o.Applied),
		Status:       toProtoStatus(o.Status),
		StatusReason: o.Reason,
		Generation:   o.Desired.Generation,
	}

	if !o.LastExternalChangeAt.IsZero() {
		state.LastExternalChangeAt = timestamppb.New(o.LastExternalChangeAt)
	}

	if !o.ObservedAt.IsZero() {
		state.ObservedAt = timestamppb.New(o.ObservedAt)
	}

	return state
}

func ToProtoServers(addrs []netip.Addr) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, 0, len(addrs))

	for _, a := range addrs {
		out = append(out, &dnsmgrv1.DnsServer{Address: a.String()})
	}

	return out
}

func fromProtoServers(servers []*dnsmgrv1.DnsServer) []string {
	out := make([]string, 0, len(servers))

	for _, s := range servers {
		out = append(out, s.GetAddress())
	}

	return out
}

func toProtoStatus(s dns.SyncStatus) dnsmgrv1.SyncStatus {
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
