package dns

import (
	"net/netip"
	"time"
)

// SyncStatus is how resolv.conf relates to desired.
type SyncStatus int

// Sync statuses.
const (
	StatusUnknown SyncStatus = iota
	StatusInSync
	StatusDrifted
	StatusUnmanaged
)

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

// Observation is the result of one look at resolv.conf.
type Observation struct {
	Desired State
	Applied []netip.Addr
	Status  SyncStatus
	Reason  string
	// FileExists is false only when there is no file; an unreadable file is
	// StatusUnknown with FileExists true and must not be overwritten.
	FileExists           bool
	ApplyPending         bool
	ExternalChange       bool
	LastExternalChangeAt time.Time
	ObservedAt           time.Time
}
