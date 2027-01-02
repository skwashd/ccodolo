package netpolicy

import (
	"net/url"
	"slices"
	"strings"
)

// checkPort is the first rule of the order. Port 22 is never for the proxy.
// A request that is not TLS, and not a CONNECT, is plain HTTP, and may be only a
// bare GET or HEAD with no credential header, cookie or body, on any port: the
// proxy cannot protect what it sends in the clear. Plain HTTP to port 443 is
// refused outright. Port 80 gets the same rule with or without TLS. Another port
// goes on: only an entry of allow that names it can let it through, and
// checkUnknown never does.
//
// TLS is true when the SNI is set, or the URL says https. iron-proxy sets the
// SNI from the connection it terminated, and a TLS connection with no SNI is
// refused before the pipeline, so an agent cannot make TLS look plain. It
// cannot make plain look TLS either: it sends no SNI on a plain connection, and
// an https URL with no SNI, or an http URL with one, is a host_mismatch.
func checkPort(c *Call) *Decision {
	if c.Port == 22 {
		return refuse(CodePort)
	}
	// A CONNECT only names the target. The request inside is the one that is
	// held to the plain HTTP rule.
	if c.Req.Method == "CONNECT" {
		return nil
	}
	plain := !c.TLS
	if plain && c.Port == 443 {
		return refuse(CodePlainHTTP)
	}
	if plain || c.Port == 80 {
		if (c.Req.Method != "GET" && c.Req.Method != "HEAD") || c.hasCredential() || c.hasBody() {
			return refuse(CodePlainHTTP)
		}
	}
	return nil
}

// hasBody reports whether the request has a body, or says that it will.
func (c *Call) hasBody() bool {
	if len(c.Req.Body) > 0 {
		return true
	}
	if _, ok := c.Header["transfer-encoding"]; ok {
		return true
	}
	for _, v := range c.Header["content-length"] {
		if strings.Trim(strings.TrimSpace(v), "0") != "" || strings.TrimSpace(v) == "" {
			return true
		}
	}
	return false
}

// credentialWords are the parts of a header name that say it carries a
// credential. It is deliberately wide: it only decides what may go in the
// clear on port 80, and what an unlisted Git repository may be fetched with.
var credentialWords = []string{"auth", "token", "secret", "key", "cookie", "credential", "password", "passwd", "session", "signature", "bearer", "jwt"}

// hasCredential reports whether a header looks like it carries a credential,
// or a cookie. A header with no value does not count.
func (c *Call) hasCredential() bool {
	for name, values := range c.Header {
		if !slices.ContainsFunc(values, func(v string) bool { return v != "" }) {
			continue
		}
		for _, w := range credentialWords {
			if strings.Contains(name, w) {
				return true
			}
		}
	}
	return false
}

// checkIPAddress refuses an address where a name should be, in any form that a
// resolver reads as one. An address in tcp never gets here, because tcp is
// raw and not decided by this service.
func checkIPAddress(c *Call) *Decision {
	if c.IP {
		return refuse(CodeIPAddress)
	}
	return nil
}

// dohHosts are DNS over HTTPS servers that are well known. It is not complete:
// the content type and the path catch the rest.
var dohHosts = []string{
	"cloudflare-dns.com", "one.one.one.one", "1dot1dot1dot1.cloudflare-dns.com",
	"dns.google", "dns.google.com", "dns64.dns.google",
	"dns.quad9.net", "dns9.quad9.net", "dns10.quad9.net", "dns11.quad9.net", "doh.quad9.net",
	"doh.opendns.com", "doh.familyshield.opendns.com", "dns.adguard.com", "dns.adguard-dns.com",
	"dns-family.adguard.com", "dns-unfiltered.adguard.com", "dns.nextdns.io",
	"doh.cleanbrowsing.org", "dns.sb", "doh.dns.sb", "doh.pub", "dns.alidns.com",
	"doh.libredns.gr", "dns.mullvad.net", "doh.mullvad.net", "adblock.dns.mullvad.net",
	"doh.applied-privacy.net", "dns.digitale-gesellschaft.ch", "doh.li", "dns.switch.ch",
	"ordns.he.net", "dnsforge.de", "doh.centraleu.pi-dns.com", "dns.twnic.tw", "public.dns.iij.jp",
	"dns.rubyfish.cn", "doh.360.cn", "dns.containerpi.com",
}

// checkDNSOverHTTPS refuses DNS over HTTPS, which would let the agent resolve
// names, and carry data in them, through a host that allow may name.
func checkDNSOverHTTPS(c *Call) *Decision {
	for _, h := range dohHosts {
		if c.Host == h || strings.HasSuffix(c.Host, "."+h) {
			return refuse(CodeDNSOverHTTPS)
		}
	}
	for _, name := range []string{"content-type", "accept"} {
		for _, v := range c.Header[name] {
			v = strings.ToLower(v)
			if strings.Contains(v, "dns-message") || strings.Contains(v, "dns-json") {
				return refuse(CodeDNSOverHTTPS)
			}
		}
	}
	// The path, as written and as decoded. Both are looked at, so that
	// "/dns%2Dquery" and "/dns-query/" and "/DNS-Query" are all caught.
	for _, p := range []string{c.Path, rawPath(c.Req.URL)} {
		if slices.ContainsFunc(strings.Split(strings.ToLower(p), "/"), func(s string) bool { return s == "dns-query" }) {
			return refuse(CodeDNSOverHTTPS)
		}
	}
	return nil
}

// rawPath returns the path of a request target as it was written and then
// decoded once, or "" when it cannot be read.
func rawPath(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	p, err := url.PathUnescape(u.EscapedPath())
	if err != nil {
		return u.EscapedPath()
	}
	return p
}

// checkSecrets is where task 13 refuses a request that carries a secret that
// ccodolo passed in, unless it goes to that secret's own host. It comes before
// deny. It does nothing yet, and nothing swaps a credential yet either.
func checkSecrets(*Call) *Decision { return nil }

// checkDeny refuses what an entry of deny names, on any port that it names.
func checkDeny(c *Call) *Decision {
	if c.State.Policy.Denied(c.Host, c.Port) {
		return refuse(CodeDenied)
	}
	return nil
}

// checkLists is where task 16 refuses what a bad site or repository list names.
// It comes after deny. It does nothing yet.
func checkLists(*Call) *Decision { return nil }

// checkBodyLimit refuses a body that may have been cut, unless the host is in
// allow. iron-proxy shows this service only the first part of a large body and
// still sends the rest, so the part after the cut is never checked. To a host
// in allow that cannot be helped, because a Git push or an upload needs it,
// and checkAllow marks it. To any other host it is refused.
func checkBodyLimit(c *Call) *Decision {
	if !c.Truncated {
		return nil
	}
	if _, ok := c.State.Policy.Allowed(c.Host, c.Port); ok {
		return nil
	}
	return refuse(CodeBodyCut)
}

// checkAllow lets through the hosts in allow: the entries the user wrote, the
// presets, and the hosts of the agent and of the MCP servers.
func checkAllow(c *Call) *Decision {
	r, ok := c.State.Policy.Allowed(c.Host, c.Port)
	if !ok {
		return nil
	}
	return &Decision{Allow: true, Code: CodeAllowed, Rule: r.pattern(), NotFullyChecked: c.Truncated}
}

// checkUnknown decides what no rule names, by the unknown setting. "judge"
// goes on to the budget and the judge. Anything else that the policy says is
// "deny": the policy came from a file, and what it does not say is no.
func checkUnknown(c *Call) *Decision {
	switch c.State.Policy.Unknown {
	case "allow":
		// Only the web ports. Another port needs an entry in allow that
		// names it, whatever unknown is.
		if c.Port == 443 || c.Port == 80 {
			return &Decision{Allow: true, Code: CodeUnknownAllowed, NotFullyChecked: c.Truncated}
		}
		return &Decision{Code: CodePort, Hint: true}
	case "judge":
		return nil
	}
	return &Decision{Code: CodeNotAllowed, Hint: true}
}

// checkBudget is where task 17 limits what the agent can send to a host that no
// rule names. It comes after unknown. It does nothing yet.
func checkBudget(*Call) *Decision { return nil }

// checkJudge is where task 18 asks the judge about a host that no rule names.
// Until it exists, "judge" refuses every such host with its own code, and
// never allows one.
func checkJudge(*Call) *Decision {
	return &Decision{Code: CodeJudgeUnavailable, Hint: true}
}
