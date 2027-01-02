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
	// Failed are the "host:port" entries whose name could not be looked up. A
	// reload keeps the ones that were exempt before.
	Failed []string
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
			if r.Port != 0 {
				out.Failed = append(out.Failed, key)
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s could not be looked up, so a private address for it would be refused", key))
			}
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
	// now is the clock of the cache, and ttl and failTTL how long an answer and a
	// failure are kept.
	now     func() time.Time
	ttl     time.Duration
	failTTL time.Duration

	cmu   sync.Mutex
	cache map[string]*lookupEntry

	mu     sync.RWMutex
	carved map[netip.Addr]bool
	exempt map[string]bool
	host   map[netip.Addr]bool
}

// NewGuard makes a guard for the private hosts. A nil lookup is SystemLookup.
func NewGuard(h PrivateHosts, lookup LookupFunc) *Guard {
	if lookup == nil {
		lookup = SystemLookup
	}
	g := &Guard{lookup: lookup, now: time.Now, ttl: GuardCacheTTL, failTTL: GuardFailureTTL, cache: map[string]*lookupEntry{}}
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

// HostName is the name that a container has for the machine that runs it. Docker gives it to the
// proxy for a judge on the host, and on Apple's runtime a rule of the user's makes it, which sends
// the address to the loopback address of the Mac.
const HostName = "host.docker.internal"

// SetHost gives the guard the addresses that HostName has in this sidecar. They lead to the
// machine that runs the containers, and need not be in a range that iron-proxy refuses, so the
// guard refuses every name that leads to one, unless a rule of the user's allowed HostName itself.
func (g *Guard) SetHost(addrs []netip.Addr) {
	host := make(map[netip.Addr]bool, len(addrs))
	for _, a := range addrs {
		host[a.Unmap()] = true
	}
	g.mu.Lock()
	g.host = host
	g.mu.Unlock()
}

// Review is decisiond.Config.Review. It never allows what it was given a
// refusal for, and any trouble is a refusal.
func (g *Guard) Review(ctx context.Context, d netpolicy.Decision) netpolicy.Decision {
	g.mu.RLock()
	carved, exempt, host := g.carved, g.exempt, g.host
	g.mu.RUnlock()
	if !d.Allow || (len(carved) == 0 && len(host) == 0) || d.Host == "" {
		return d
	}
	if exempt[d.Host+":"+strconv.Itoa(d.Port)] {
		return d
	}
	if _, err := netip.ParseAddr(strings.Trim(d.Host, "[]")); err == nil {
		// An address as a host is refused before this, and is not a name.
		return d
	}
	addrs, err := g.resolve(ctx, d.Host)
	if err != nil || len(addrs) == 0 {
		// Still a refusal, but with a reason that says it is DNS and not policy.
		return netpolicy.Decision{Code: netpolicy.CodeLookupFailed, Host: d.Host, Port: d.Port}
	}
	// The user's own rule for the name of the host is their word. The judge and unknown = "allow"
	// are not.
	named := d.Rule != "" && strings.EqualFold(strings.TrimSuffix(d.Host, "."), HostName)
	for _, a := range addrs {
		if carved[a.Unmap()] || (host[a.Unmap()] && !named) {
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
//     server the first 16 MiB of a larger body and answers the client as if all of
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

// The guard keeps an answer for a short time, and joins lookups of one name that
// are in flight. Without it, once one private host is listed, every allowed
// request costs a lookup.
//
// The time is short on purpose. The guard and iron-proxy each look the name up,
// and the design already admits a gap between the two: a name that changes
// between them can reach a carved address. A cache that held an answer for
// long would widen that gap, and a name that turned to a carved address would
// stay allowed until the cache ran out. So an answer is kept for GuardCacheTTL,
// which is the order of the TTL that a name server gives for a name that is
// meant to change, and a failure for less, so a short outage of DNS does not
// refuse for long. iron-proxy still checks the address that it connects to
// against the ranges, so the guard matters only for the carved addresses, and
// nothing a cache does can open any other.
const (
	GuardCacheTTL   = 5 * time.Second
	GuardFailureTTL = 1 * time.Second
)

type lookupEntry struct {
	done  chan struct{}
	addrs []netip.Addr
	err   error
	at    time.Time
}

// resolve looks a name up through the cache.
func (g *Guard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	g.cmu.Lock()
	e, ok := g.cache[host]
	if ok {
		select {
		case <-e.done:
			ttl := g.ttl
			if e.err != nil || len(e.addrs) == 0 {
				ttl = g.failTTL
			}
			if g.now().Sub(e.at) >= ttl {
				ok = false
			}
		default: // in flight: join it
		}
	}
	if !ok {
		e = &lookupEntry{done: make(chan struct{})}
		g.cache[host] = e
		if len(g.cache) > 1024 {
			for k, v := range g.cache {
				select {
				case <-v.done:
					delete(g.cache, k)
				default:
				}
			}
			g.cache[host] = e
		}
		g.cmu.Unlock()
		// The lookup does not take the context of the first request, which may end
		// while others wait for the answer.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		e.addrs, e.err = g.lookup(lctx, host)
		cancel()
		e.at = g.now()
		close(e.done)
	} else {
		g.cmu.Unlock()
	}
	select {
	case <-e.done:
		return e.addrs, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Entries are the "host:port" entries that are exempt now.
func (g *Guard) Entries() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]string, 0, len(g.exempt))
	for e := range g.exempt {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}
