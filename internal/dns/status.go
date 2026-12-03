package dns

import (
	"net/netip"
	"time"
)

// SyncStatus says how resolv.conf relates to the desired state.
type SyncStatus int

// Sync statuses, in the precedence order of the spec's read flow.
const (
	// StatusUnknown: the file is missing or unreadable, or desired is not
	// set yet (generation 0).
	StatusUnknown SyncStatus = iota
	// StatusInSync: the file's nameservers equal desired, in order.
	StatusInSync
	// StatusDrifted: the file differs from desired, has more than MAXNS
	// nameservers or a malformed nameserver line.
	StatusDrifted
	// StatusUnmanaged: resolv.conf is a symlink owned by another subsystem.
	StatusUnmanaged
)

// String returns the status name used in logs.
func (s SyncStatus) String() string {
	switch s {
	case StatusInSync:
		return "IN_SYNC"
	case StatusDrifted:
		return "DRIFTED"
	case StatusUnmanaged:
		return "UNMANAGED"
	case StatusUnknown:
		return "UNKNOWN"
	}

	return "UNKNOWN"
}

// Observation is the result of one look at resolv.conf against desired.
type Observation struct {
	// Desired is the committed state.
	Desired State
	// Applied are the valid nameservers in the file, in file order.
	Applied []netip.Addr
	Status  SyncStatus
	// Reason explains Status for humans; empty for a clean IN_SYNC.
	Reason string
	// FileExists is false only when there is no file: ENOENT or a dangling
	// symlink. A file that exists but cannot be read (EACCES, EIO, too
	// large, not a regular file) has FileExists true, StatusUnknown and the
	// error in Reason: it must not be overwritten as if it were missing.
	FileExists bool
	// ApplyPending: the last apply of desired failed and must be retried.
	ApplyPending bool
	// ExternalChange: this observation recorded a new external change.
	ExternalChange bool
	// LastExternalChangeAt is zero until an external change is seen.
	LastExternalChangeAt time.Time
	// ObservedAt is when the file was read.
	ObservedAt time.Time
}
