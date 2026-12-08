package dns

import (
	"net/netip"
	"slices"
	"time"
)

// State is the committed desired configuration.
type State struct {
	Servers []netip.Addr
	// ApplyEmpty records an explicit removal of the last server.
	// Unlike an unconfigured empty state, it may clear resolv.conf after restart.
	ApplyEmpty bool
	// Generation never decreases; 0 means desired was never set.
	Generation uint64
	NodeID     string
	UpdatedAt  time.Time
}

func (s State) Clone() State {
	s.Servers = slices.Clone(s.Servers)

	return s
}
