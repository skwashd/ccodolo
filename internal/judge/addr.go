package judge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

var errNotPrivate = errors.New("not private")

// Names that are private whatever they resolve to, or to nothing on this machine.
// host.docker.internal is the host, as a container sees it: the sidecar gets the
// name from --add-host, and the machine that runs ccodolo may not know it.
func isPrivateName(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "localhost" || host == "host.docker.internal" || strings.HasSuffix(host, ".localhost")
}

// IsPrivateAddr reports whether an address is private (RFC 1918 and the IPv6
// equivalent) or loopback. A link local address is not: that is where the
// metadata services of the clouds are.
func IsPrivateAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLoopback()
}

// Resolver looks a name up. It is a seam for tests.
type Resolver func(ctx context.Context, host string) ([]netip.Addr, error)

// SystemResolver resolves with the system's resolver.
func SystemResolver(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// Reach is what CheckURL found out about the judge's address.
type Reach struct {
	Host string
	// Remote is true when the address is not private or loopback: the judge is on
	// a network that the user does not control, and sees every URL and body that
	// it is asked about.
	Remote bool
	// HostGateway is true when the judge is reached as host.docker.internal, which
	// the proxy's container needs --add-host for on Linux.
	HostGateway bool
}

// CheckURL decides whether the judge's URL may be used. https may go anywhere,
// and says so in Remote. Plain http may go only to an address that is private
// or loopback, because the question holds URLs and bodies: a name is classified
// by what it resolves to, and every address must be private or loopback.
// localhost and host.docker.internal are private without a lookup. It is called
// on the host at launch, and again by the proxy's sidecar, which may resolve
// differently. A name that cannot be resolved is refused over plain http.
func CheckURL(ctx context.Context, raw string, resolve Resolver) (Reach, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") {
		return Reach{}, errors.New("the judge's URL is not an http or https URL with a host and nothing else")
	}
	host := u.Hostname()
	r := Reach{Host: host, HostGateway: strings.EqualFold(strings.TrimSuffix(host, "."), "host.docker.internal")}
	private, known := false, true
	switch {
	case isPrivateName(host):
		private = true
	default:
		if a, err := netip.ParseAddr(host); err == nil {
			private = IsPrivateAddr(a)
		} else if resolve == nil {
			known = false
		} else {
			ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			addrs, err := resolve(ctx, host)
			cancel()
			if err != nil || len(addrs) == 0 {
				known = false
			} else {
				private = true
				for _, a := range addrs {
					if !IsPrivateAddr(a) {
						private = false
					}
				}
			}
		}
	}
	r.Remote = !private
	if u.Scheme == "http" && !private {
		if !known {
			return r, fmt.Errorf("the judge at %s is reached over plain http, and its address could not be looked up, so it cannot be shown to be private or loopback. Use https, or an address that is", u.Scheme+"://"+u.Host)
		}
		return r, fmt.Errorf("the judge at %s is reached over plain http, and its address is not private or loopback. The questions hold URLs and request bodies, so use https", u.Scheme+"://"+u.Host)
	}
	return r, nil
}

// newTransport makes the transport for the judge. For plain http it refuses to
// connect to an address that is not private or loopback, at the moment of the
// connection, so a name that resolved to a private address at launch and to a
// public one later is not used. A name that is private whatever it resolves to
// (isPrivateName) is not checked: the container runtime gives host.docker.internal
// its address, and that address need not be in a private range. OrbStack uses
// 0.250.250.254. It uses no proxy: the sidecar's call goes direct.
func newTransport(plain bool, host string) *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second}
	if plain && !isPrivateName(host) {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errNotPrivate
			}
			a, err := netip.ParseAddr(host)
			if err != nil || !IsPrivateAddr(a) {
				return errNotPrivate
			}
			return nil
		}
	}
	return &http.Transport{
		Proxy: nil, DialContext: d.DialContext, MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 0,
	}
}
