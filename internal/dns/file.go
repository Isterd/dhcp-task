package dns

import (
	"context"
	"net/netip"
)

// Absent is the fingerprint of a missing resolv.conf.
const Absent = "absent"

// FileSnapshot is resolv.conf at one moment, parsed.
type FileSnapshot struct {
	Exists      bool
	Symlink     bool
	Target      string
	Content     []byte
	Fingerprint string
	Nameservers []netip.Addr
	// Malformed describes nameserver lines resolvers ignore.
	Malformed []string
}

// ResolvFile reads and writes resolv.conf.
type ResolvFile interface {
	Read(ctx context.Context) (FileSnapshot, error)
	// Apply writes base with its nameservers replaced by servers. It returns
	// ErrResolvConfUnmanaged only for a symlink seen before writing.
	Apply(ctx context.Context, base FileSnapshot, servers []netip.Addr) (string, error)
}

// Store persists the desired state; see storage.Store.
type Store interface {
	Save(ctx context.Context, cur State, servers []netip.Addr) (State, error)
	HealBackup(ctx context.Context, cur State) error
}
