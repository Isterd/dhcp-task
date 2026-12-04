package dns_test

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/yadro/dnsmgr/internal/dns"
)

func TestState_Clone(t *testing.T) {
	t.Parallel()

	orig := dns.State{Servers: []netip.Addr{netip.MustParseAddr("1.1.1.1")}, Generation: 3}

	clone := orig.Clone()
	clone.Servers[0] = netip.MustParseAddr("8.8.8.8")

	assert.Equal(
		t,
		netip.MustParseAddr("1.1.1.1"),
		orig.Servers[0],
		"clone must not share the slice",
	)
	assert.Equal(t, uint64(3), clone.Generation)
}

func TestSyncStatus_String(t *testing.T) {
	t.Parallel()

	for s, want := range map[dns.SyncStatus]string{
		dns.StatusUnknown:   "UNKNOWN",
		dns.StatusInSync:    "IN_SYNC",
		dns.StatusDrifted:   "DRIFTED",
		dns.StatusUnmanaged: "UNMANAGED",
	} {
		assert.Equal(t, want, s.String())
	}
}
