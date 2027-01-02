package netpolicy

import (
	"net/netip"
	"net/url"
	"strings"
)

// authority is a host and an optional port, as written in a Host header, a
// URL or a CONNECT target.
type authority struct {
	host    string // a name as NormalizeHost returns it, or the text of an address
	ip      bool
	port    int // 0 when none was written
	hasPort bool
}

// parseAuthority reads "host", "host:port", "[v6]" or "[v6]:port". It refuses
// everything else: user parts, spaces, control characters, anything that is
// not ASCII, percent escapes, a bare IPv6 address, an empty or zero port, and
// a port over 65535. The host name is normalised.
func parseAuthority(s string) (authority, bool) {
	var a authority
	if s == "" || len(s) > 300 {
		return a, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`/\@?#%`, c) >= 0 {
			return a, false
		}
	}
	host, portText, hasPort := s, "", false
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return a, false
		}
		host = s[1:end]
		switch rest := s[end+1:]; {
		case rest == "":
		case rest[0] == ':':
			portText, hasPort = rest[1:], true
		default:
			return a, false
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() {
			return a, false
		}
		a.host, a.ip = addr.String(), true
	} else {
		if strings.Count(s, ":") > 1 {
			return a, false
		}
		if i := strings.IndexByte(s, ':'); i >= 0 {
			host, portText, hasPort = s[:i], s[i+1:], true
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			a.host, a.ip = addr.String(), true
		} else {
			n, err := NormalizeHost(host)
			if err != nil {
				return a, false
			}
			a.host, a.ip = n, AddressLike(n)
		}
	}
	if hasPort {
		p, err := ParsePort(portText)
		if err != nil {
			return a, false
		}
		a.port, a.hasPort = p, true
	}
	return a, true
}

// checkRequest reads the request: the host and port it reaches, and whether
// the URL, the Host header, the TLS server name and the tunnel target agree
// about them. They are four places for one fact, and a proxy that checked one
// and dialled another would let the agent name an allowed host and reach a
// different one. It refuses a request in which any of them disagrees.
func checkRequest(c *Call) *Decision {
	req := c.Req
	connect := req.Method == "CONNECT"

	hostAuth, ok := parseAuthority(req.Host)
	if !ok {
		return refuse(CodeBadRequest)
	}

	u := &url.URL{}
	if connect && req.URL != "" {
		// iron-proxy builds the URL of a CONNECT as url.URL{Host: target}, which
		// Go prints as "//host:port". A target written "host:port" is read the
		// same, so a change upstream does not refuse every tunnel. url.Parse is
		// not used: it reads "example.com:443" as a scheme and refuses
		// "1example.com:443". Either way, the authority must be the Host.
		u.Host = strings.TrimPrefix(req.URL, "//")
	} else if req.URL != "" {
		var err error
		u, err = url.Parse(req.URL)
		if err != nil || u.Opaque != "" || u.User != nil {
			return refuse(CodeBadRequest)
		}
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return refuse(CodeBadRequest)
	}

	// Whether the request came through TLS: the server name says so, and so
	// does an https URL. A CONNECT is not either: it only names a target.
	tls := req.SNI != ""
	if !connect {
		switch {
		case u.Scheme == "https" && !tls, u.Scheme == "http" && tls:
			return refuse(CodeHostMismatch)
		case u.Scheme == "https":
			tls = true
		}
	}

	port := hostAuth.port
	if !hostAuth.hasPort {
		switch {
		case connect:
			return refuse(CodeBadRequest)
		case tls:
			port = 443
		default:
			port = 80
		}
	}

	same := func(a authority) bool {
		return a.host == hostAuth.host && (!a.hasPort || a.port == port)
	}
	if u.Host != "" {
		a, ok := parseAuthority(u.Host)
		if !ok {
			return refuse(CodeBadRequest)
		}
		if !same(a) {
			return refuse(CodeHostMismatch)
		}
		if !a.hasPort && hostAuth.hasPort && !connect {
			// The URL has no port and so means the default of its scheme.
			def := 80
			if tls {
				def = 443
			}
			if port != def {
				return refuse(CodeHostMismatch)
			}
		}
	}
	if req.SNI != "" {
		a, ok := parseAuthority(req.SNI)
		if !ok || a.hasPort {
			return refuse(CodeBadRequest)
		}
		if a.host != hostAuth.host {
			return refuse(CodeHostMismatch)
		}
	}
	if req.Target != "" {
		a, ok := parseAuthority(req.Target)
		if !ok || !a.hasPort {
			return refuse(CodeBadRequest)
		}
		if a.host != hostAuth.host || a.port != port {
			return refuse(CodeHostMismatch)
		}
	}

	// Headers: a Host header that the server left in the map must say the
	// same, and so must any other that is there.
	c.Header = make(map[string][]string, len(req.Headers))
	for k, vs := range req.Headers {
		lk := strings.ToLower(k)
		c.Header[lk] = append(c.Header[lk], vs...)
	}
	for _, v := range c.Header["host"] {
		a, ok := parseAuthority(v)
		if !ok {
			return refuse(CodeBadRequest)
		}
		if !same(a) {
			return refuse(CodeHostMismatch)
		}
	}

	c.Host, c.Port, c.TLS, c.IP = hostAuth.host, port, tls, hostAuth.ip
	c.Path, c.Query = u.Path, u.RawQuery
	c.Truncated = len(req.Body) >= c.bodyLimit()
	return nil
}
