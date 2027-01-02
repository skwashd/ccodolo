package docker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"net/netip"
)

// subnetPools are where the agent's network is chosen from, in order, as /24
// networks. Docker's own default pools are in the first two, so a network that
// Docker made for something else may be in the way: usedSubnets says which
// ones, and they are skipped. The 10.0.0.0/8 range comes last because it is the
// range that VPNs and offices use for the hosts a tcp entry names.
var subnetPools = []netip.Prefix{
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("10.0.0.0/8"),
}

// ChooseInsideSubnet picks a /24 for the agent's network that holds none of
// the IP addresses in tcp, and overlaps none of the subnets in use. A listed IP
// address inside the agent's own subnet would be a neighbour of the agent
// and not a host that the holder stands in for. The choice starts at a point
// that depends on id, so two launches at once do not both start at the same
// place, and it is a pure function of its arguments, so a test pins it.
func ChooseInsideSubnet(id string, tcpIPs []netip.Addr, used []netip.Prefix) (netip.Prefix, error) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	start := h.Sum32()
	for _, pool := range subnetPools {
		n := uint32(1) << (24 - pool.Bits()) // how many /24 networks
		base := pool.Masked().Addr().As4()
		baseN := binary.BigEndian.Uint32(base[:])
		for i := range n {
			idx := (start + i) % n
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], baseN+idx<<8)
			cand := netip.PrefixFrom(netip.AddrFrom4(b), 24)
			if subnetFree(cand, tcpIPs, used) {
				return cand, nil
			}
		}
	}
	return netip.Prefix{}, errors.New("no /24 network is free for the agent: every one in the private ranges holds a listed tcp address or overlaps a network that Docker has")
}

func subnetFree(cand netip.Prefix, tcpIPs []netip.Addr, used []netip.Prefix) bool {
	for _, ip := range tcpIPs {
		if cand.Contains(ip) {
			return false
		}
	}
	for _, u := range used {
		if cand.Overlaps(u) {
			return false
		}
	}
	return true
}

// insideAddresses is the one plan of the agent's network. Every container on it has
// an address that ccodolo gives, and none is left to Docker: Docker hands out the
// lowest free address, so one that is left to it can take the place that another
// is about to be given, and the second then fails with "Address already in use".
//
//	.1  First: nothing. The gateway's address on an ordinary bridge, and the
//	    address that the agent's proof connects to, which must fail.
//	.2  Proxy
//	.3  Holder, when a tcp entry makes one
//	.4  Gateway, when [git] is on
//	.5  Agent, when there is no holder (with one, the agent has the holder's network)
type insideAddresses struct {
	First, Proxy, Holder, Gateway, Agent netip.Addr
}

func insideAddressesOf(subnet netip.Prefix) (insideAddresses, error) {
	if subnet.Bits() != 24 || !subnet.Addr().Is4() {
		return insideAddresses{}, fmt.Errorf("the agent's subnet %s is not a /24", subnet)
	}
	b := subnet.Masked().Addr().As4()
	at := func(host byte) netip.Addr { return netip.AddrFrom4([4]byte{b[0], b[1], b[2], host}) }
	return insideAddresses{First: at(1), Proxy: at(2), Holder: at(3), Gateway: at(4), Agent: at(5)}, nil
}
