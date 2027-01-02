// Package rawtcp carries the connections of `tcp` entries, which are not
// inspected. Every name has the proxy's address in DNS, so two databases on
// port 5432 would look the same. So the agent container gets a loopback
// address for each listed host, a forwarder on it (`ccodolo-agent forward`)
// opens a connection to the proxy on port 7001 and sends the number of the
// entry, and the proxy connects to that entry's host. The proxy takes a
// number and never an address, so the agent can reach only what is listed.
//
// This package holds both halves and the layout that the two share. It
// imports the standard library only.
package rawtcp

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
)

// Port is where the proxy takes the connections of the forwarders.
const Port = 7001

// The first bytes of a connection to the proxy: Magic, then the number of the
// entry as two bytes, big endian. The proxy answers with one byte, Accepted or
// Refused, and the connection is then the stream itself. Anything else closes
// it with no reply.
const (
	Magic    byte = 0xC7
	Accepted byte = 0x00
	Refused  byte = 0x01
)

// MaxEntries is the most entries a session can have. Each name has an address
// of its own in 127.0.1.0/24.
const MaxEntries = 250

// Entry is one `tcp` entry: a raw connection to a host and port. Its number is
// its place in the list, from 1.
type Entry struct {
	// Host is a name, or an IPv4 address when IP is true.
	Host string `json:"host"`
	Port int    `json:"port"`
	IP   bool   `json:"ip,omitempty"`
}

// Bind is one address that the forwarder listens on, and the entry that a
// connection to it means.
type Bind struct {
	// Listen is "address:port" on the agent's loopback interface.
	Listen string
	// Number is the entry's number, from 1.
	Number int
}

// Record is a static DNS record that gives a name its loopback address.
type Record struct {
	Name string
	IP   string
}

// Layout is where each entry lives in the agent container.
type Layout struct {
	Binds   []Bind
	Records []Record
	// Addresses are the IP addresses that have to be added to the loopback
	// interface of the agent container, by something that holds NET_ADMIN.
	// Names have 127.0.1.x addresses, which Linux has on lo already.
	Addresses []string
}

// NameAddress is the loopback address of the n-th distinct name, from 1.
func NameAddress(n int) string { return fmt.Sprintf("127.0.1.%d", n) }

// LayoutOf places each entry. A name gets an address in 127.0.1.0/24, the same
// one for every port of that name, and an IP address is its own. Two entries
// on one port are told apart by their addresses. The same host and port twice
// is an error: the second could never be reached.
func LayoutOf(entries []Entry) (Layout, error) {
	var l Layout
	if len(entries) > MaxEntries {
		return l, fmt.Errorf("tcp has %d entries, and the most is %d", len(entries), MaxEntries)
	}
	names := map[string]string{}
	seen := map[string]bool{}
	for i, e := range entries {
		if e.Port < 1 || e.Port > 65535 {
			return l, fmt.Errorf("tcp entry %d has no usable port", i+1)
		}
		key := fmt.Sprintf("%s:%d", e.Host, e.Port)
		if seen[key] {
			return l, fmt.Errorf("tcp lists %s twice", key)
		}
		seen[key] = true
		addr := e.Host
		if e.IP {
			ip, err := netip.ParseAddr(e.Host)
			if err != nil || !ip.Is4() {
				return l, fmt.Errorf("tcp entry %d is not an IPv4 address", i+1)
			}
			if !contains(l.Addresses, addr) {
				l.Addresses = append(l.Addresses, addr)
			}
		} else {
			a, ok := names[e.Host]
			if !ok {
				a = NameAddress(len(names) + 1)
				names[e.Host] = a
				l.Records = append(l.Records, Record{Name: e.Host, IP: a})
			}
			addr = a
		}
		l.Binds = append(l.Binds, Bind{Listen: fmt.Sprintf("%s:%d", addr, e.Port), Number: i + 1})
	}
	sort.Strings(l.Addresses)
	return l, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ErrRefused is what a forwarder reports when the proxy refused an entry.
var ErrRefused = errors.New("the proxy refused the connection")
