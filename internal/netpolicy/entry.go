// Package netpolicy holds the rules of [network] that do not depend on the
// config file: how an entry of allow, tcp or deny is read and matched, the
// presets, and the policy that the proxy sidecar and the decision service
// load. It imports the standard library and golang.org/x/net only, so the
// sidecar can use it without the rest of ccodolo.
package netpolicy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Pattern is a host and port that an entry of allow or deny names. Host is in
// ASCII, in lower case, with no trailing dot. For a wildcard it is the part
// after "*.".
type Pattern struct {
	Host     string
	Wildcard bool
	// Port 0 means the entry names no port. For allow that is the web ports,
	// 443 and 80. For deny it is every port.
	Port int
}

// Entry is one entry of allow or deny: a preset, or a Pattern.
type Entry struct {
	// Preset is the name of a preset without the "@". It is empty for a
	// Pattern.
	Preset  string
	Pattern Pattern
}

// TCPEntry is one entry of tcp: an exact host name or IPv4 address, and a
// port.
type TCPEntry struct {
	Host string
	Port int
	IP   bool
}

// String writes the pattern the way ParseAllow reads it.
func (p Pattern) String() string {
	s := p.Host
	if p.Wildcard {
		s = "*." + s
	}
	if p.Port != 0 {
		s = net.JoinHostPort(s, strconv.Itoa(p.Port))
	}
	return s
}

// String writes the entry the way ParseAllow reads it.
func (e Entry) String() string {
	if e.Preset != "" {
		return "@" + e.Preset
	}
	return e.Pattern.String()
}

// String writes the entry the way ParseTCP reads it.
func (t TCPEntry) String() string {
	return net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
}

// ParseAllow reads an entry of allow: a host name, a host name with a port, a
// wildcard such as "*.example.com", or a preset such as "@github".
func ParseAllow(s string) (Entry, error) {
	return parseEntry(s, false)
}

// ParseDeny reads an entry of deny. It takes what allow takes, and an IPv4
// address too, so that a project can remove a global tcp entry that has no
// name.
func ParseDeny(s string) (Entry, error) {
	return parseEntry(s, true)
}

func parseEntry(s string, deny bool) (Entry, error) {
	list := "allow"
	if deny {
		list = "deny"
	}
	bad := func(why string) error {
		return fmt.Errorf("invalid %s entry %s: %s", list, shown(s), why)
	}
	if err := checkShape(s); err != nil {
		return Entry{}, bad(err.Error())
	}
	if name, ok := strings.CutPrefix(s, "@"); ok {
		if name == "" || strings.ContainsAny(name, ":*") {
			return Entry{}, bad(`a preset is "@" and a name, with no port or wildcard`)
		}
		if _, ok := presets[name]; !ok {
			return Entry{}, bad("there is no such preset. The presets are " + strings.Join(PresetNames(), ", "))
		}
		return Entry{Preset: name}, nil
	}
	host, port, err := splitHostPort(s)
	if err != nil {
		return Entry{}, bad(err.Error())
	}
	if deny {
		if ip, ok := parseIPv4(host); ok {
			return Entry{Pattern: Pattern{Host: ip.String(), Port: port}}, nil
		}
	}
	p, err := parseHostPattern(host)
	if err != nil {
		if err == errIsAddress {
			return Entry{}, bad("an IP address cannot be inspected, because HTTPS to one has no server name. Put it in tcp as \"address:port\"")
		}
		return Entry{}, bad(err.Error())
	}
	p.Port = port
	return Entry{Pattern: p}, nil
}

// ParseTCP reads an entry of tcp.
func ParseTCP(s string) (TCPEntry, error) {
	bad := func(why string) error {
		return fmt.Errorf("invalid tcp entry %s: %s", shown(s), why)
	}
	if err := checkShape(s); err != nil {
		return TCPEntry{}, bad(err.Error())
	}
	if strings.HasPrefix(s, "@") {
		return TCPEntry{}, bad("a preset is for allow, and tcp takes a host and a port")
	}
	if strings.Contains(s, "*") {
		return TCPEntry{}, bad("a wildcard is not allowed: list each host")
	}
	host, port, err := splitHostPort(s)
	if err != nil {
		return TCPEntry{}, bad(err.Error())
	}
	if port == 0 {
		return TCPEntry{}, bad(`it needs a port: write "host:port"`)
	}
	switch port {
	case 22:
		return TCPEntry{}, bad(`port 22 would go round the git gateway. Put a git server in [[git.hosts]]`)
	case 53:
		return TCPEntry{}, bad("port 53 would go round the DNS of the proxy")
	}
	if ip, ok := parseIPv4(host); ok {
		if why := unsafeIPv4(ip); why != "" {
			return TCPEntry{}, bad(why)
		}
		return TCPEntry{Host: ip.String(), Port: port, IP: true}, nil
	}
	p, err := parseHostPattern(host)
	if err != nil {
		if err == errIsAddress {
			return TCPEntry{}, bad("write an IPv4 address in full, such as 10.0.0.5. Other forms are read as addresses by some programs")
		}
		return TCPEntry{}, bad(err.Error())
	}
	if p.Wildcard {
		return TCPEntry{}, bad("a wildcard is not allowed: list each host")
	}
	if port == 80 || port == 443 {
		return TCPEntry{}, bad("allow inspects ports 80 and 443 for a name, so list it there. An IP address is accepted on these ports")
	}
	return TCPEntry{Host: p.Host, Port: port}, nil
}

// ParseCredentialHost reads a host of [network.credentials]: an exact host
// name, with no port, wildcard, preset or IP address. It returns the name as
// Pattern.Host would hold it.
func ParseCredentialHost(s string) (string, error) {
	bad := func(why string) error {
		return fmt.Errorf("invalid credentials host %s: %s", shown(s), why)
	}
	if err := checkShape(s); err != nil {
		return "", bad(err.Error())
	}
	switch {
	case strings.HasPrefix(s, "@"):
		return "", bad("a preset is not allowed: name the host")
	case strings.Contains(s, "*"):
		return "", bad("a wildcard is not allowed: a credential goes to hosts that you name")
	case strings.Contains(s, ":"):
		return "", bad("write the host name only, with no port")
	}
	p, err := parseHostPattern(s)
	if err != nil {
		if err == errIsAddress {
			return "", bad("an IP address is not allowed: a credential goes to a host name")
		}
		return "", bad(err.Error())
	}
	return p.Host, nil
}

// Showable reports whether an entry of allow, tcp, deny or a credential's hosts looks like a host
// name, a host and port, a wildcard or a preset name, so that a message or `ccodolo dump` may
// repeat it.
func Showable(s string) bool {
	return len(s) <= 100 && hostLike.MatchString(s)
}

// shown returns s for an error message, quoted, only when it looks like a
// host name, a host and port, a wildcard or a preset name. Anything else is
// described and not quoted: an entry is meant to be a host name, so a value
// that is not one may be a token or a URL with a password, pasted into the
// wrong place. The reason that follows says what is wrong.
func shown(s string) string {
	if !Showable(s) {
		return "(not shown: it is not a host name, so it may be a value pasted into the wrong place)"
	}
	return strconv.Quote(s)
}

// hostLike matches what an entry looks like when it is meant to be one: an
// optional @ or *., a host name with letters, digits, dots and hyphens, and an
// optional port. A value that does not look like that is not repeated.
var hostLike = regexp.MustCompile(`^(?:@|\*\.)?[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?\.?(?::[0-9]{1,5})?$`)

// checkShape refuses what is wrong with an entry before it is read as a host.
// Its messages never repeat the entry.
func checkShape(s string) error {
	switch {
	case s == "":
		return fmt.Errorf("it is empty")
	case strings.Contains(s, "://"):
		return fmt.Errorf("leave off the scheme. An entry is a host name, not a URL")
	case strings.ContainsAny(s, "/\\"):
		return fmt.Errorf("leave off the path. An entry is a host name, not a URL")
	case strings.ContainsAny(s, "?#"):
		return fmt.Errorf("leave off the query. An entry is a host name, not a URL")
	case strings.Contains(s[min(1, len(s)):], "@"):
		return fmt.Errorf("leave off the user name. An entry is a host name, not a URL")
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("it has a space or a control character")
		}
	}
	return nil
}

// splitHostPort splits "host" or "host:port". A port of 0 means none.
func splitHostPort(s string) (host string, port int, err error) {
	if strings.HasPrefix(s, "[") || strings.Count(s, ":") > 1 {
		return "", 0, fmt.Errorf("an IPv6 address is not supported yet")
	}
	host, portText, hasPort := strings.Cut(s, ":")
	if !hasPort {
		return host, 0, nil
	}
	port, err = ParsePort(portText)
	return host, port, err
}

// ParsePort reads a port: 1 to 65535, digits only, with no leading zero.
func ParsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 || strings.Trim(s, "0123456789") != "" || s[0] == '0' {
		return 0, fmt.Errorf("the port must be a number from 1 to 65535, with no leading zero")
	}
	return n, nil
}

// errIsAddress marks a host that is an address, or that a resolver can read as
// one.
var errIsAddress = errors.New("it is an IP address")

// parseHostPattern reads a host name, or a wildcard on one, with no port.
func parseHostPattern(s string) (Pattern, error) {
	wildcard := false
	if rest, ok := strings.CutPrefix(s, "*."); ok {
		wildcard, s = true, rest
	}
	if strings.Contains(s, "*") {
		if s == "*" {
			return Pattern{}, fmt.Errorf("a wildcard alone matches every host. Write the hosts, or a wildcard such as *.example.com")
		}
		return Pattern{}, fmt.Errorf("a wildcard is only allowed as the first part, as in *.example.com")
	}
	host, err := NormalizeHost(s)
	if err != nil {
		return Pattern{}, err
	}
	if AddressLike(host) {
		return Pattern{}, errIsAddress
	}
	if wildcard {
		if why := wildcardRefusal(host); why != "" {
			return Pattern{}, fmt.Errorf("%s", why)
		}
	}
	return Pattern{Host: host, Wildcard: wildcard}, nil
}

// NormalizeHost returns the form in which host names are compared: ASCII, in
// lower case, with international names as punycode, and no trailing dot. It
// refuses a name that is not valid, so the decision service can call it on
// the host of a request.
func NormalizeHost(s string) (string, error) {
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return "", fmt.Errorf("the host name is empty")
	}
	ascii, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return "", fmt.Errorf("it is not a valid host name")
	}
	ascii = strings.ToLower(ascii)
	if len(ascii) > 253 {
		return "", fmt.Errorf("the host name is too long")
	}
	for _, label := range strings.Split(ascii, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("it is not a valid host name")
		}
		for _, c := range []byte(label) {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return "", fmt.Errorf("it is not a valid host name")
			}
		}
	}
	return ascii, nil
}

// AddressLike reports whether host, in the form NormalizeHost returns, is an
// IP address, or a name that a resolver reads as one. The resolvers read one
// to four parts that are each a number in the forms of inet_aton: decimal,
// octal with a leading 0, or hex with 0x and hex digits only. So 127.1,
// 2130706433, 0x7f.1 and 017700000001 are addresses, and api.0x.org is a name.
// A top level name is never all digits, so a last part of digits is refused
// too.
func AddressLike(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil || strings.Contains(host, ":") {
		return true
	}
	labels := strings.Split(host, ".")
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return true
	}
	if len(labels) > 4 {
		return false
	}
	for _, l := range labels {
		if !inetAtonNumber(l) {
			return false
		}
	}
	return true
}

// inetAtonNumber reports whether l is a number in a form inet_aton reads.
func inetAtonNumber(l string) bool {
	digits, set := l, "0123456789"
	switch {
	case strings.HasPrefix(l, "0x"):
		digits, set = l[2:], "0123456789abcdef"
	case len(l) > 1 && l[0] == '0':
		digits, set = l[1:], "01234567"
	}
	return digits != "" && strings.Trim(digits, set) == ""
}

// sharedHosting are domains where anyone can publish for free under a shared
// name. A wildcard on one, or below one, would allow other people's content.
// List the exact host instead. This is a short list of well known ones, on top
// of the public suffix list, and it is not complete.
var sharedHosting = []string{
	"amazonaws.com", "cloudfront.net", "azurewebsites.net", "azureedge.net",
	"blob.core.windows.net", "googleusercontent.com", "githubusercontent.com",
	"appspot.com", "cloudfunctions.net", "run.app", "web.app", "firebaseapp.com",
	"github.io", "gitlab.io", "herokuapp.com", "vercel.app", "netlify.app",
	"pages.dev", "workers.dev", "r2.dev", "trycloudflare.com", "ngrok.io",
	"ngrok-free.app", "ngrok.app", "fly.dev", "onrender.com", "repl.co",
	"glitch.me", "surge.sh", "bitbucket.io", "gitpod.io", "codespaces.dev",
}

// SharedHosting returns the domains that a wildcard is refused on, for tests
// and docs.
func SharedHosting() []string { return append([]string(nil), sharedHosting...) }

// wildcardRefusal says why a wildcard on base is refused, or returns "".
func wildcardRefusal(base string) string {
	// AWS is the exception to the two rules below, by the maintainer's choice: its services are at
	// too many names to list. The names where its customers run servers of their own stay refused,
	// and a wildcard that is accepted never matches one (allowsHost).
	if isAWSDomain(base) {
		if AWSCustomerRun(base) {
			return "a wildcard on " + base + " would match servers that customers of AWS run there. Write the exact hosts you need"
		}
		return ""
	}
	if suffix, _ := publicsuffix.PublicSuffix(base); suffix == base {
		return "a wildcard on a public suffix would match every site below it. Write the hosts you need, or a wildcard on a domain that one organisation owns"
	}
	for _, d := range sharedHosting {
		if base == d || strings.HasSuffix(base, "."+d) {
			return "a wildcard on " + d + " would match content that anyone can publish there. Write the exact hosts you need"
		}
	}
	return ""
}

func parseIPv4(s string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(s)
	if err != nil || !ip.Is4() {
		return netip.Addr{}, false
	}
	return ip, true
}

// metadataAddresses are the addresses of cloud metadata services that are not
// in a range refused below.
var metadataAddresses = []string{"168.63.129.16", "100.100.100.200", "192.0.0.192"}

// unsafeIPv4 says why an IPv4 address cannot be in tcp, or returns "".
func unsafeIPv4(ip netip.Addr) string {
	switch {
	case ip.IsLoopback():
		return "a loopback address is the container itself"
	case ip.IsLinkLocalUnicast():
		return "a link local address is not allowed. Cloud metadata services are here"
	case ip.IsMulticast(), ip.IsUnspecified(), ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}), ip.As4()[0] == 0:
		return "this address is not one that a program can connect to"
	}
	for _, m := range metadataAddresses {
		if ip.String() == m {
			return "this is the address of a cloud metadata service"
		}
	}
	return ""
}

// Matches reports whether the pattern names host at port, for an entry of
// allow: a pattern with no port names ports 443 and 80. host must be in the
// form NormalizeHost returns.
func (p Pattern) Matches(host string, port int) bool {
	if !p.allowsHost(host) {
		return false
	}
	if p.Port == 0 {
		return port == 443 || port == 80
	}
	return port == p.Port
}

// MatchesDeny is Matches for an entry of deny: a pattern with no port names
// every port.
func (p Pattern) MatchesDeny(host string, port int) bool {
	return p.matchesHost(host) && (p.Port == 0 || p.Port == port)
}

func (p Pattern) matchesHost(host string) bool {
	if p.Wildcard {
		return strings.HasSuffix(host, "."+p.Host)
	}
	return host == p.Host
}

// allowsHost is matchesHost for an entry of allow. A wildcard on an AWS domain does not name a
// host where a customer of AWS runs the server: see AWSCustomerRun. An exact entry does.
func (p Pattern) allowsHost(host string) bool {
	if p.Wildcard && isAWSDomain(p.Host) && AWSCustomerRun(host) {
		return false
	}
	return p.matchesHost(host)
}

// Covers reports whether a deny pattern d refuses everything that the pattern
// or tcp entry x names, so x can be dropped from the policy. A deny pattern
// with no port covers every port, and one with a port covers only x with that
// port. x with no port names two ports, 443 and 80, and one deny port covers
// neither of them both.
func (d Pattern) Covers(x Pattern) bool {
	if d.Port != 0 && d.Port != x.Port {
		return false
	}
	switch {
	case d.Wildcard:
		return strings.HasSuffix(x.Host, "."+d.Host) || (x.Wildcard && x.Host == d.Host)
	case x.Wildcard:
		return false
	default:
		return x.Host == d.Host
	}
}
