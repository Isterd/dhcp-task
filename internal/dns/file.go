package dns

import (
	"context"
	"net/netip"
)

// Fingerprint is "sha256:<hex>" of the content, or Absent; a change of it
// is how an external rewrite of resolv.conf is noticed.
type Fingerprint string

const Absent Fingerprint = "absent"

type FileSnapshot struct {
	Exists      bool
	Symlink     bool
	Target      string
	Content     []byte
	Fingerprint Fingerprint
	Nameservers []netip.Addr
	Malformed   []string
}

type ResolvFile interface {
	Read(ctx context.Context) (FileSnapshot, error)
	// Apply writes base with its nameservers replaced by servers. It returns
	// ErrResolvConfUnmanaged only for a symlink seen before writing.
	Apply(ctx context.Context, base FileSnapshot, servers []netip.Addr) (Fingerprint, error)
}

type Store interface {
	Save(ctx context.Context, cur State, servers []netip.Addr) (State, error)
	// Commit writes next as is, keeping its generation.
	Commit(ctx context.Context, cur, next State) (State, error)
	HealBackup(ctx context.Context, cur State) error
}
