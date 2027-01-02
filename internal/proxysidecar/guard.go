package proxysidecar

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// badAddress is rawtcp.BadAddress. A test replaces it, from a _test.go file only,
// so that a Go test server on loopback can stand in for a private host. Nothing
// in the shipped program sets it.
var badAddress = rawtcp.BadAddress

// LookupFunc resolves a name to its addresses.
type LookupFunc func(ctx context.Context, host string) ([]netip.Addr, error)

// SystemLookup resolves with the system resolver.
func SystemLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// PrivateHosts are the hosts of allow that the user gave with a port and that
// resolve to a private address. The user named them, so they may be reached.
type PrivateHosts struct {
	// Entries are the "host:port" entries, sorted.
	Entries []string
	// Addresses are every address that those names resolved to and iron-proxy
	// refuses, so the ones that come out of the refused ranges.
	Addresses []netip.Addr
	// Warnings are for the launch to print.
	Warnings []string
}

// FindPrivateHosts resolves the names in allow. A name with a port that
// resolves to a refused address is a private host. A name with no port that
// does is a warning: it cannot be reached, and the user can add its port.
// A wildcard cannot be resolved and is left out. A name that does not resolve
// is left out too, and is refused when the agent asks for it.
func FindPrivateHosts(ctx context.Context, p *netpolicy.Policy, lookup LookupFunc) PrivateHosts {
	var out PrivateHosts
	seenAddr := map[netip.Addr]bool{}
	seen := map[string]bool{}
	for _, r := range p.Allow {
		if r.Wildcard || r.Host == "" {
			continue
		}
		key := r.Host + ":" + strconv.Itoa(r.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		addrs, err := lookup(lctx, r.Host)
		cancel()
		if err != nil {
			continue
		}
		var private []netip.Addr
		var never []string
		for _, a := range addrs {
			if !Refused(a) {
				continue
			}
			// Loopback, link local, unspecified, multicast and cloud metadata
			// addresses are never cut out, whatever the user wrote: they are the ones
			// that rawtcp refuses for a name in tcp, and listing a host with a port is
			// not the user's word for them.
			if why := badAddress(a); why != "" {
				never = append(never, why)
				continue
			}
			private = append(private, a.Unmap())
		}
		if len(never) > 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s resolves to a %s address, which stays refused whatever allow says", r.Host, never[0]))
		}
		if len(private) == 0 {
			continue
		}
		if r.Port == 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s resolves to a private address, and the proxy refuses private addresses. To use it, write its port in allow, as %s:443", r.Host, r.Host))
			continue
		}
		out.Entries = append(out.Entries, key)
		for _, a := range private {
			if !seenAddr[a] {
				seenAddr[a] = true
				out.Addresses = append(out.Addresses, a)
			}
		}
	}
	sort.Strings(out.Entries)
	sort.Slice(out.Addresses, func(i, j int) bool { return out.Addresses[i].Less(out.Addresses[j]) })
	return out
}

// Guard refuses a name that leads to the address of a private host that the
// user listed under another name.
//
// iron-proxy's list of refused ranges has the addresses of the private hosts
// cut out, and that opens each address for every name. So for any other name,
// the decision service looks it up and refuses it when it gives one of those
// addresses. With no private host the list has nothing cut out, iron-proxy
// refuses every private address on its own, and this does nothing.
//
// What is left: a name whose answer changes between this lookup and
// iron-proxy's own, from a public address to a listed private one, gets through
// when `unknown` is not "deny", and reaches that one host. The same happens
// when the name's DNS server answers each lookup differently on purpose. The
// agent cannot reach any other private address this way.
type Guard struct {
	lookup LookupFunc

	mu     sync.RWMutex
	carved map[netip.Addr]bool
	exempt map[string]bool
}

// NewGuard makes a guard for the private hosts. A nil lookup is SystemLookup.
func NewGuard(h PrivateHosts, lookup LookupFunc) *Guard {
	if lookup == nil {
		lookup = SystemLookup
	}
	g := &Guard{lookup: lookup}
	g.Set(h)
	return g
}

// Set replaces the private hosts.
func (g *Guard) Set(h PrivateHosts) {
	carved := make(map[netip.Addr]bool, len(h.Addresses))
	for _, a := range h.Addresses {
		carved[a.Unmap()] = true
	}
	exempt := make(map[string]bool, len(h.Entries))
	for _, e := range h.Entries {
		exempt[e] = true
	}
	g.mu.Lock()
	g.carved, g.exempt = carved, exempt
	g.mu.Unlock()
}

// Review is decisiond.Config.Review. It never allows what it was given a
// refusal for, and any trouble is a refusal.
func (g *Guard) Review(ctx context.Context, d netpolicy.Decision) netpolicy.Decision {
	g.mu.RLock()
	carved, exempt := g.carved, g.exempt
	g.mu.RUnlock()
	if !d.Allow || len(carved) == 0 || d.Host == "" {
		return d
	}
	if exempt[d.Host+":"+strconv.Itoa(d.Port)] {
		return d
	}
	if _, err := netip.ParseAddr(strings.Trim(d.Host, "[]")); err == nil {
		// An address as a host is refused before this, and is not a name.
		return d
	}
	addrs, err := g.lookup(ctx, d.Host)
	if err != nil || len(addrs) == 0 {
		return netpolicy.Decision{Code: netpolicy.CodeInternal, Host: d.Host, Port: d.Port}
	}
	for _, a := range addrs {
		if carved[a.Unmap()] {
			return netpolicy.Decision{Code: netpolicy.CodePrivateAddress, Host: d.Host, Port: d.Port}
		}
	}
	return d
}

// Review is decisiond.Config.Review for the proxy: the checks that need what
// only the sidecar knows, in order. It never allows what it was given a refusal
// for.
//
//  1. A body that may have been cut is refused when this iron-proxy would cut it
//     in silence (ironpin.ForwardsBodyRemainder). Release 0.65.0 sends the
//     server the first 8 MiB of a larger body and answers the client as if all of
//     it had gone, which would corrupt an upload to an allowed host with no
//     error. A refusal says why.
//  2. A name that leads to a private host that the user listed under another
//     name is refused (Guard).
func Review(g *Guard, forwardsRemainder bool) func(ctx context.Context, d netpolicy.Decision) netpolicy.Decision {
	return func(ctx context.Context, d netpolicy.Decision) netpolicy.Decision {
		if d.Allow && d.NotFullyChecked && !forwardsRemainder {
			return netpolicy.Decision{Code: netpolicy.CodeBodyTooLarge, Host: d.Host, Port: d.Port}
		}
		return g.Review(ctx, d)
	}
}
