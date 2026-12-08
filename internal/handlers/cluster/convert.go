package cluster

import (
	"net/netip"

	"google.golang.org/protobuf/types/known/timestamppb"

	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
)

func toProtoReplicated(st dns.State) *dnsmgrv1.ReplicatedState {
	out := &dnsmgrv1.ReplicatedState{
		Generation: st.Generation,
		ApplyEmpty: st.ApplyEmpty,
		NodeId:     st.NodeID,
		Servers:    make([]string, 0, len(st.Servers)),
	}

	if !st.UpdatedAt.IsZero() {
		out.UpdatedAt = timestamppb.New(st.UpdatedAt)
	}

	for _, a := range st.Servers {
		out.Servers = append(out.Servers, a.String())
	}

	return out
}

func fromProtoReplicated(p *dnsmgrv1.ReplicatedState) (dns.State, error) {
	st := dns.State{
		Generation: p.GetGeneration(),
		ApplyEmpty: p.GetApplyEmpty(),
		NodeID:     p.GetNodeId(),
		Servers:    make([]netip.Addr, 0, len(p.GetServers())),
	}

	if p.GetUpdatedAt() != nil {
		st.UpdatedAt = p.GetUpdatedAt().AsTime()
	}

	for i, raw := range p.GetServers() {
		a, reason, ok := dns.ParseServer(raw)
		if !ok {
			return dns.State{}, &dns.InvalidServerError{Index: i, Value: raw, Reason: reason}
		}

		st.Servers = append(st.Servers, a)
	}

	return st, nil
}

func ToProtoRole(r cluster.Role) dnsmgrv1.Role {
	switch r {
	case cluster.RoleStandalone:
		return dnsmgrv1.Role_ROLE_STANDALONE
	case cluster.RolePrimary:
		return dnsmgrv1.Role_ROLE_PRIMARY
	case cluster.RoleFollower:
		return dnsmgrv1.Role_ROLE_FOLLOWER
	case cluster.RoleUnknown:
	}

	return dnsmgrv1.Role_ROLE_UNSPECIFIED
}

func fromProtoRole(r dnsmgrv1.Role) cluster.Role {
	switch r {
	case dnsmgrv1.Role_ROLE_STANDALONE:
		return cluster.RoleStandalone
	case dnsmgrv1.Role_ROLE_PRIMARY:
		return cluster.RolePrimary
	case dnsmgrv1.Role_ROLE_FOLLOWER:
		return cluster.RoleFollower
	case dnsmgrv1.Role_ROLE_UNSPECIFIED:
	}

	return cluster.RoleUnknown
}
