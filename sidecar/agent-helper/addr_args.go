package main

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

var errAddrUsage = errors.New("addr needs at least one IPv4 address: ccodolo-agent addr <address> [<address>]")

// parseAddr reads the arguments after "addr": the IPv4 addresses to add to the
// loopback interface, which are the IP addresses of the `tcp` entries. Each is
// checked again here, although ccodolo checked them when it read the config,
// because this command runs with NET_ADMIN: it refuses a loopback, unspecified,
// multicast, link local, broadcast or "this network" address, and anything that
// is not an IPv4 address written in full. It never takes a prefix length: an
// address is added as one host, a /32. The result is sorted and has no
// repeats.
func parseAddr(args []string) ([]netip.Addr, error) {
	if len(args) == 0 {
		return nil, errAddrUsage
	}
	if len(args) > rawtcp.MaxEntries {
		return nil, fmt.Errorf("addr takes at most %d addresses", rawtcp.MaxEntries)
	}
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	for _, s := range args {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.Is4() || a.String() != s {
			return nil, fmt.Errorf("%q is not an IPv4 address written in full, such as 10.0.0.5", s)
		}
		if why := refuseAddr(a); why != "" {
			return nil, fmt.Errorf("%s: %s", s, why)
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out, nil
}

// refuseAddr says why an address must not be added, or returns "".
func refuseAddr(a netip.Addr) string {
	switch {
	case a.IsLoopback():
		return "a loopback address is the container itself already"
	case a.IsUnspecified() || a.As4()[0] == 0:
		return "this is not an address that a program can connect to"
	case a.IsLinkLocalUnicast():
		return "a link local address is not allowed: cloud metadata services are here"
	case a.IsMulticast(), a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return "a multicast or broadcast address is not allowed"
	}
	return ""
}
