package proxysidecar

import (
	"net/netip"
)

// DenyCIDRs are the ranges that iron-proxy refuses to connect to, checked on
// the address that a name resolved to, when it connects. By default
// iron-proxy refuses only loopback and cloud metadata. This is every private,
// loopback, link local, carrier NAT, multicast, reserved and unique local
// range, for IPv4 and IPv6, so the proxy cannot be used to reach the user's
// network. A name that resolves to one of them is refused whatever the name
// is, which also stops DNS rebinding.
//
// iron-proxy unmaps an IPv4 mapped address before it compares, so the IPv4
// ranges cover those, and ::ffff:0:0/96 is not listed.
var DenyCIDRs = []string{
	// IPv4
	"0.0.0.0/8",        // this network
	"10.0.0.0/8",       // private
	"100.64.0.0/10",    // carrier grade NAT
	"127.0.0.0/8",      // loopback
	"169.254.0.0/16",   // link local, and cloud metadata
	"168.63.129.16/32", // the Azure host service, a public address that rawtcp also refuses
	"172.16.0.0/12",    // private
	"192.0.0.0/24",     // IETF protocol assignments
	"192.0.2.0/24",     // documentation
	"192.88.99.0/24",   // 6to4 relay anycast
	"192.168.0.0/16",   // private
	"198.18.0.0/15",    // benchmarking
	"198.51.100.0/24",  // documentation
	"203.0.113.0/24",   // documentation
	"224.0.0.0/4",      // multicast
	"240.0.0.0/4",      // reserved, and the broadcast address
	// IPv6
	"::/128",         // unspecified
	"::1/128",        // loopback
	"64:ff9b::/96",   // NAT64: reaches IPv4 addresses
	"64:ff9b:1::/48", // local NAT64
	"100::/64",       // discard
	"2001::/32",      // Teredo
	"2001:db8::/32",  // documentation
	"2002::/16",      // 6to4: carries an IPv4 address
	"fc00::/7",       // unique local, which includes fd00:ec2::254
	"fe80::/10",      // link local
	"ff00::/8",       // multicast
}

var denyPrefixes = func() []netip.Prefix {
	out := make([]netip.Prefix, len(DenyCIDRs))
	for i, c := range DenyCIDRs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}()

// Refused reports whether iron-proxy refuses to connect to the address.
func Refused(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	for _, p := range denyPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// DenyCIDRsExcept is DenyCIDRs with each of the addresses taken out. A range that
// holds one is replaced by the smaller ranges that cover everything else in
// it. An address that no range holds changes nothing.
func DenyCIDRsExcept(addrs []netip.Addr) []string {
	prefixes := append([]netip.Prefix(nil), denyPrefixes...)
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		var next []netip.Prefix
		for _, p := range prefixes {
			if p.Contains(a) {
				next = append(next, without(p, a)...)
			} else {
				next = append(next, p)
			}
		}
		prefixes = next
	}
	out := make([]string, len(prefixes))
	for i, p := range prefixes {
		out[i] = p.String()
	}
	return out
}

// without returns the prefixes that cover p except a, which p contains.
func without(p netip.Prefix, a netip.Addr) []netip.Prefix {
	var out []netip.Prefix
	for p.Bits() < a.BitLen() {
		lo, hi := halves(p)
		if lo.Contains(a) {
			out = append(out, hi)
			p = lo
		} else {
			out = append(out, lo)
			p = hi
		}
	}
	return out
}

// halves splits a prefix into its two halves.
func halves(p netip.Prefix) (lo, hi netip.Prefix) {
	bits := p.Bits() + 1
	base := p.Masked().Addr()
	b := base.AsSlice()
	idx, mask := (bits-1)/8, byte(0x80>>((bits-1)%8))
	b[idx] |= mask
	upper, _ := netip.AddrFromSlice(b)
	return netip.PrefixFrom(base, bits), netip.PrefixFrom(upper, bits)
}
