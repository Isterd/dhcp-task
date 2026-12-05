package cluster

import (
	"context"

	"github.com/yadro/dnsmgr/internal/dns"
)

type Role int

const (
	RoleUnknown Role = iota
	RoleStandalone
	RolePrimary
	RoleFollower
)

func (r Role) String() string {
	switch r {
	case RoleStandalone:
		return "standalone"
	case RolePrimary:
		return "primary"
	case RoleFollower:
		return "follower"
	case RoleUnknown:
	}

	return "unknown"
}

// Peer is another node of the cluster, in domain types; the gRPC client
// lives with the handlers.
type Peer interface {
	NodeID() string
	Push(ctx context.Context, st dns.State) (PushResult, error)
	GetState(ctx context.Context) (Remote, error)
}

type PushResult struct {
	Accepted        bool
	LocalGeneration uint64
}

// Remote is what a peer reports about itself.
type Remote struct {
	NodeID string
	Role   Role
	State  dns.State
	Local  dns.Observation
}
