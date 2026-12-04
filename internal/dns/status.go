package dns

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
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
	FileExists bool
	// OwnContent: the file is exactly what the service last wrote or
	// accepted (bootstrap), so a drift in it is no unfinished apply.
	OwnContent           bool
	ApplyPending         bool
	ExternalChange       bool
	LastExternalChangeAt time.Time
	ObservedAt           time.Time
}

const maxNS = 3

// classify applies the read-flow precedence of the spec to one file read.
func classify(
	desired State,
	snap FileSnapshot,
	readErr error,
	applyPending bool,
	applyErr string,
) Observation {
	o := Observation{
		Desired:      desired.Clone(),
		Applied:      snap.Nameservers,
		FileExists:   snap.Exists,
		ApplyPending: applyPending,
	}
	switch {
	case snap.Symlink:
		o.Status = StatusUnmanaged
		o.Reason = fmt.Sprintf(
			"resolv.conf is a symlink to %s; likely %s",
			snap.Target,
			owner(snap.Target),
		)
	case readErr != nil:
		o.Status = StatusUnknown
		o.FileExists = true
		o.Reason = "cannot read resolv.conf: " + readErr.Error()
	case !snap.Exists:
		o.Status = StatusUnknown
		o.Reason = "resolv.conf not found"
	case desired.Generation == 0:
		o.Status = StatusUnknown
		o.Reason = "desired list is not set"
	default:
		o.Status, o.Reason = compare(desired.Servers, snap)
		if applyPending {
			o.Reason = join(o.Reason, "last apply failed: "+applyErr)
		}
	}

	return o
}

func compare(desired []netip.Addr, snap FileSnapshot) (SyncStatus, string) {
	var reasons []string
	if !slices.Equal(snap.Nameservers, desired) {
		reasons = append(
			reasons,
			fmt.Sprintf("file has %s; expected %s", list(snap.Nameservers), list(desired)),
		)
	}

	if len(snap.Nameservers) > maxNS {
		reasons = append(
			reasons,
			fmt.Sprintf("%s ignored by glibc (MAXNS=%d)", list(snap.Nameservers[maxNS:]), maxNS),
		)
	}

	for _, m := range snap.Malformed {
		reasons = append(reasons, "malformed line: "+m)
	}

	if len(reasons) == 0 {
		return StatusInSync, ""
	}

	return StatusDrifted, strings.Join(reasons, "; ")
}

func owner(target string) string {
	switch {
	case strings.Contains(target, "systemd/resolve"):
		return "systemd-resolved"
	case strings.Contains(target, "NetworkManager"):
		return "NetworkManager"
	case strings.Contains(target, "resolvconf"):
		return "resolvconf"
	}

	return "another subsystem"
}

func list(addrs []netip.Addr) string {
	if len(addrs) == 0 {
		return "no servers"
	}

	s := make([]string, len(addrs))
	for i, a := range addrs {
		s[i] = a.String()
	}

	return strings.Join(s, ", ")
}

func join(a, b string) string {
	if a == "" {
		return b
	}

	return a + "; " + b
}
