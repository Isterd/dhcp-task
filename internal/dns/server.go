package dns

import (
	"fmt"
	"net/netip"
)

// InvalidServerError rejects the address at Index of a request.
type InvalidServerError struct {
	Index  int
	Value  string
	Reason string
}

func (e *InvalidServerError) Error() string {
	return fmt.Sprintf("server %d %q: %s", e.Index, e.Value, e.Reason)
}

// ParseServer also rejects addresses that parse but never work as a
// resolver: unspecified, multicast and IPv4-mapped.
func ParseServer(raw string) (netip.Addr, string, bool) {
	a, err := netip.ParseAddr(raw)
	switch {
	case err != nil:
		return netip.Addr{}, "not an IP address", false
	case a.IsUnspecified():
		return netip.Addr{}, "unspecified address", false
	case a.IsMulticast():
		return netip.Addr{}, "multicast address", false
	case a.Is4In6():
		return netip.Addr{}, "IPv4-mapped IPv6 address, use the IPv4 form", false
	}

	return a, "", true
}

func parseServers(raw []string) ([]netip.Addr, error) {
	out := make([]netip.Addr, 0, len(raw))
	for i, r := range raw {
		a, reason, ok := ParseServer(r)
		if !ok {
			return nil, &InvalidServerError{Index: i, Value: r, Reason: reason}
		}

		out = append(out, a)
	}

	return out, nil
}
