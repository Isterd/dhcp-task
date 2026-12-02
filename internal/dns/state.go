package dns

import (
	"net/netip"
	"slices"
	"time"
)

// State is the committed desired configuration.
type State struct {
	// Servers in resolution order, normalized by netip.
	Servers []netip.Addr
	// Generation grows by one on every committed change (by two on a
	// compensating write) and never decreases; 0 means "never set".
	Generation uint64
	// NodeID identifies the controller that wrote this state.
	NodeID string
	// UpdatedAt is when this state was written.
	UpdatedAt time.Time
}

// Clone returns a copy that shares no memory with s.
func (s State) Clone() State {
	s.Servers = slices.Clone(s.Servers)

	return s
}
