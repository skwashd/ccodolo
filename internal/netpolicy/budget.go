package netpolicy

import (
	"crypto/sha256"
	"fmt"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// The two limits of the budget, in bytes of text that the agent wrote. They
// are guesses. Nobody has recorded what a normal triage session sends to hosts
// that no rule names, so these are PROVISIONAL: set them from the per domain
// totals that the proxy writes to its log (kind "budget") and that
// scripts/budgetreport prints, and then take this comment out. The docs call
// them provisional too, in docs/network.md.
const (
	// DomainBudget is what one registered domain, or one tenant of a shared
	// hosting domain, can receive in a session.
	DomainBudget = 8 << 10
	// TotalBudget is what all the hosts that no rule names can receive together
	// in a session. It is also what stops an attacker who has a new domain, or a
	// new bucket on a shared domain, for each request.
	TotalBudget = 64 << 10
)

// BudgetLimits are the two limits of a Budget.
type BudgetLimits struct {
	Domain, Total int
}

// DefaultBudgetLimits are the limits a session starts with.
func DefaultBudgetLimits() BudgetLimits {
	return BudgetLimits{Domain: DomainBudget, Total: TotalBudget}
}

// The scopes of a refusal for the budget. They are the Rule of the Decision, and
// they are fixed words.
const (
	ScopeDomain = "budget: domain"
	ScopeTotal  = "budget: all unknown hosts"
)

// Budget counts what the agent has written to hosts that no rule names, in one
// session. Decide is pure and the budget is the one piece of state that it
// changes, so the counts are behind a lock of their own, and a request takes
// what it costs in one step: two requests at the same time cannot share the
// last of it. Nothing is given back, because the other side may have received
// what was sent. Make one with NewBudget. A nil *Budget is no budget, which only
// a test uses: the decision service always makes one.
//
// It holds counts and the hashes of header values, never text. Printing one
// shows the counts and nothing else.
type Budget struct {
	mu     sync.Mutex
	limits BudgetLimits
	start  time.Time

	total    int
	requests int
	refused  int
	use      map[string]*budgetUse
	// prev is what the last paid request to each key sent as a standard header
	// and as a method: see the notes on Charge.
	prev map[string]*budgetPrev
}

type budgetUse struct {
	bytes, requests, refused int
}

// budgetPrev is the shape of the last request that was let through to a key:
// its method, and a hash of the first line of each standard header.
type budgetPrev struct {
	method string
	std    map[string][sha256.Size224]byte
}

// NewBudget makes a Budget. start is when the session began, which a snapshot
// reports and nothing else reads, so a test can set it. A limit of zero or less
// is the default.
func NewBudget(l BudgetLimits, start time.Time) *Budget {
	d := DefaultBudgetLimits()
	if l.Domain <= 0 {
		l.Domain = d.Domain
	}
	if l.Total <= 0 {
		l.Total = d.Total
	}
	return &Budget{limits: l, start: start, use: map[string]*budgetUse{}, prev: map[string]*budgetPrev{}}
}

// Charge is what one request costs. Fixed is the number of bytes that are
// charged whatever they say. Method is the request's method when it is a
// standard one, and Std the lines of the standard headers, sorted by name.
//
// A standard header is free only in the shape a normal client sends it: one line
// for the name, with the same value as the last request that was let through to
// the same key (registered domain or tenant). Anything else is charged by Take:
//   - a line after the first of one name, in full, every time;
//   - a value that differs from the last one for that name and key, in full
//     (and at least one byte, so that an empty value is not free);
//   - a name that was in the last request and is not in this one, one byte,
//     because a header that is there or not there is a bit;
//   - a method that differs from the last one, one byte.
//
// So an agent that changes nothing sends nothing, and every change it makes is
// paid for. What cannot be seen or is not charged is listed in docs/network.md,
// under "What It Does Not Do".
type Charge struct {
	Fixed  int
	Method string
	Std    []NamedValue
}

// NamedValue is a header name, in lower case, and one value.
type NamedValue struct{ Name, Value string }

func hashValue(v string) [sha256.Size224]byte { return sha256.Sum224([]byte(v)) }

// Take charges a request to the budget of key, in one step, and says whether it
// fit. When it did not, nothing is taken, what the last request looked like is
// not changed, and the scope says which limit it broke. A request that costs
// nothing always fits.
func (b *Budget) Take(key string, ch Charge) (ok bool, scope string) {
	ok, scope, _ = b.take(key, ch)
	return ok, scope
}

// take is Take, and it also returns the lines of standard headers that this request paid
// for: a value that is new or changed for the key, and every line after the first of a name. The
// judge is shown exactly those (checkJudge), so the two cannot disagree about what a request
// sent. Nothing is returned for a request that did not fit.
func (b *Budget) take(key string, ch Charge) (ok bool, scope string, charged []NamedValue) {
	if b == nil {
		return true, "", ch.Std
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cost := max(ch.Fixed, 0)
	p := b.prev[key]
	next := &budgetPrev{method: ch.Method, std: map[string][sha256.Size224]byte{}}
	if p != nil && ch.Method == "" {
		next.method = p.method
	}
	if p != nil && p.method != "" && ch.Method != "" && ch.Method != p.method {
		cost = satAdd(cost, 1)
	}
	for _, v := range ch.Std {
		h := hashValue(v.Value)
		if _, again := next.std[v.Name]; again {
			cost = satAdd(cost, max(len(v.Value), 1))
			charged = append(charged, v)
			continue
		}
		next.std[v.Name] = h
		if p == nil || p.std[v.Name] != h || !hasName(p.std, v.Name) {
			cost = satAdd(cost, max(len(v.Value), 1))
			charged = append(charged, v)
		}
	}
	if p != nil {
		for name := range p.std {
			if _, still := next.std[name]; !still {
				cost = satAdd(cost, 1)
			}
		}
	}
	b.requests++
	u := b.use[key]
	used := 0
	if u != nil {
		used = u.bytes
		u.requests++
	}
	switch {
	case satAdd(used, cost) > b.limits.Domain:
		scope = ScopeDomain
	case satAdd(b.total, cost) > b.limits.Total:
		scope = ScopeTotal
	}
	if scope != "" {
		b.refused++
		if u != nil {
			u.refused++
		}
		return false, scope, nil
	}
	if cost > 0 || p != nil {
		// An entry is made only for a request that was paid for, so a flood of
		// names that cost nothing cannot grow the table: each entry has taken at
		// least one byte of the total.
		b.prev[key] = next
	}
	if cost == 0 {
		return true, "", charged
	}
	if u == nil {
		u = &budgetUse{requests: 1}
		b.use[key] = u
	}
	u.bytes += cost
	b.total += cost
	return true, "", charged
}

func hasName(m map[string][sha256.Size224]byte, name string) bool {
	_, ok := m[name]
	return ok
}

func satAdd(a, b int) int {
	if a > math.MaxInt32-b {
		return math.MaxInt32
	}
	return a + b
}

// Apply keeps what the budget knows about every domain that a reload did not
// touch, and forgets the domain of each host that it did. That is how
// `ccodolo net allow` lifts the budget of a host: the host is in allow from then
// on and never reaches the budget, and if it is later taken out again it starts
// with a whole budget of its own. What was sent stays counted in the total,
// because it was sent, and a change of unknown does not reset anything for the
// same reason.
func (b *Budget) Apply(ch Change) {
	if b == nil || len(ch.Hosts) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for key := range b.use {
		for _, pat := range ch.Hosts {
			if relatedHost(key, pat) {
				delete(b.use, key)
				delete(b.prev, key)
				break
			}
		}
	}
}

// relatedHost reports whether a budget key (a registered domain or a host) is
// the host that a pattern as Pattern.String writes it names, or lies below it.
func relatedHost(key, pattern string) bool {
	pat := strings.TrimPrefix(pattern, "*.")
	if strings.HasPrefix(pat, "[") {
		return false
	}
	if i := strings.LastIndexByte(pat, ':'); i >= 0 {
		pat = pat[:i]
	}
	// A pattern below the key (one host of the domain) does not forget the
	// domain: its other hosts still share what was counted.
	return key == pat || strings.HasSuffix(key, "."+pat)
}

// BudgetUse is what one registered domain, or tenant, has used.
type BudgetUse struct {
	Domain   string
	Bytes    int
	Requests int
	Refused  int
}

// BudgetSnapshot is what the budget has counted so far. It holds numbers and
// the domains that were charged.
type BudgetSnapshot struct {
	Start    time.Time
	Limits   BudgetLimits
	Total    int
	Requests int
	Refused  int
	Domains  []BudgetUse
}

// Snapshot returns the counts, sorted by domain.
func (b *Budget) Snapshot() BudgetSnapshot {
	if b == nil {
		return BudgetSnapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := BudgetSnapshot{Start: b.start, Limits: b.limits, Total: b.total, Requests: b.requests, Refused: b.refused}
	for k, u := range b.use {
		s.Domains = append(s.Domains, BudgetUse{Domain: k, Bytes: u.bytes, Requests: u.requests, Refused: u.refused})
	}
	slices.SortFunc(s.Domains, func(a, c BudgetUse) int { return strings.Compare(a.Domain, c.Domain) })
	return s
}

// String shows counts only.
func (b *Budget) String() string {
	if b == nil {
		return "Budget(none)"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return fmt.Sprintf("Budget(%d domains, %d of %d bytes)", len(b.use), b.total, b.limits.Total)
}

// GoString is String, so %#v shows no more.
func (b *Budget) GoString() string { return b.String() }

// budgetKey returns the key that a host is counted under, and the part of the
// host name that is written to the left of it.
//
// The key is the registered domain (the public suffix and one label), so that
// a1.evil.test and a2.evil.test share one budget. A host that is itself a
// public suffix has no registered domain and is its own key.
//
// Shared hosting (SharedHosting) is where one registered domain holds many
// tenants. Where the public suffix list already splits it, as it does for
// github.io and s3.amazonaws.com, the registered domain is the tenant and is the
// key, and a tenant's own subdomains share it. Where it does not, as with
// foo.amazonaws.com or foo.execute-api.amazonaws.com, no label can be told to be the
// tenant (a label may be a region or a service), so the key is the whole host:
// every such host has a budget of its own. That does give someone with many
// buckets or many hosts on a shared domain a new per host budget for each, and
// the budget of all unknown hosts together (TotalBudget) is what stops them.
//
// The labels to the left of the key are written by the agent and are charged on
// every request, because <data>.evil.test carries data in the name.
func budgetKey(host string) (key, labels string) {
	host = strings.TrimSuffix(host, ".")
	if _, err := netip.ParseAddr(host); err == nil {
		return host, ""
	}
	reg, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || reg == "" {
		// A public suffix itself, or a name the list cannot read.
		return host, ""
	}
	key = reg
	if slices.Contains(sharedHosting, reg) {
		key = host
	}
	labels = strings.TrimSuffix(strings.TrimSuffix(host, reg), ".")
	return key, labels
}

// standardHeaders are the request headers that a normal client sends. They are
// compared in lower case. The list is from the IANA registry of permanent HTTP
// field names (https://www.iana.org/assignments/http-fields/http-fields.xhtml),
// the request fields of RFC 9110 (HTTP semantics), RFC 9111 (caching), RFC 9112
// (HTTP/1.1), with the Fetch
// Metadata fields of W3C Fetch Metadata and the client hint fields of RFC 8942
// that a browser style client sends. Cookie, Authorization and
// Proxy-Authorization are in the registry and are NOT in this list: they hold
// whatever the agent wrote, and are charged in full.
//
// A standard header is free only in the shape of a normal client: one line for
// the name, with the same value as the last request that was let through to the
// same registered domain. See Charge. A value that the agent made up, a second
// line, or a header that comes and goes, is charged. A fixed cap for each header,
// or "free once it has been paid for", would leave a free channel: the agent pays
// for two values once and then sends any sequence of them, or any number of
// lines, for nothing.
//
// What is still free is what the service cannot see and what a request does not
// cost: see docs/network.md ("What It Does Not Do") for the list, which is when
// requests are sent and how many, the HTTP version and the connection they use,
// and the order of the headers. The order is not in what the service is given
// (a map), and iron-proxy writes the headers upstream from a map as well, so it
// is not the agent's to choose. If an upstream did see an order, the capacity of
// n headers is log2(n!) bits a request, at most 123 bits for the 33 below.
var standardHeaders = map[string]bool{
	"accept": true, "accept-charset": true, "accept-encoding": true, "accept-language": true,
	"cache-control": true, "connection": true, "content-encoding": true, "content-type": true,
	"date": true, "dnt": true, "expect": true, "if-match": true, "if-modified-since": true,
	"if-none-match": true, "if-range": true, "if-unmodified-since": true, "max-forwards": true,
	"origin": true, "pragma": true, "range": true, "referer": true, "te": true,
	"transfer-encoding": true, "upgrade": true, "upgrade-insecure-requests": true, "user-agent": true,
	"sec-fetch-dest": true, "sec-fetch-mode": true, "sec-fetch-site": true, "sec-fetch-user": true,
	"sec-ch-ua": true, "sec-ch-ua-mobile": true, "sec-ch-ua-platform": true,
}

// A method is standard only when it is spelled exactly as one of these. "get"
// and "GeT" are not: the case of each letter is a bit.
var standardMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "CONNECT": true}

// The most that a request to a host that no rule names may carry in headers. No
// normal client sends more, and a request over either is refused outright
// (CodeHeaders), because a count of lines is itself something to send.
const (
	MaxHeaderLines = 64
	MaxHeaderBytes = 16 << 10
)

// budgetCharge works out what a request costs. It is the text that the agent
// wrote, and every byte of it is charged unless it is one of the few things that
// a normal client sends in only one way:
//   - the path and query, byte for byte as the request line had them. Only a
//     target that STARTS with "http://" or "https://" (absolute form) loses its
//     scheme and authority, and the authority is charged when it is not spelled
//     exactly as the Host header;
//   - the body, at the larger of what was seen and what the request declared. A
//     body sent chunked with no length is charged at what was seen, and a body
//     that was cut is refused before this check for such a host. A compressed
//     body counts at its packed length, because no more can be in it;
//   - the labels of the host name left of its registered domain;
//   - a method that is not spelled exactly as a standard one;
//   - every header that is not standard, name and value;
//   - the Host header, the TLS server name and the tunnel target, in full,
//     unless each is spelled exactly as the host (its case and a trailing dot
//     are bits);
//   - a Content-Length that is not the plain decimal of the length, and any
//     line of it after the first (leading zeros are bits);
//   - the standard headers, as in Charge.
//
// A CONNECT names a host and nothing else. When the request inside the tunnel
// will be decided (DeferConnect) the CONNECT is free and the request inside pays.
func budgetCharge(c *Call) (key string, ch Charge) {
	key, labels := budgetKey(c.Host)
	ch.Fixed += len(labels)
	canon := c.Host
	def := 80
	if c.TLS {
		def = 443
	}
	if c.Port != def {
		canon = net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	}
	spelled := func(s string) {
		if s != "" && s != canon && s != c.Host {
			ch.Fixed = satAdd(ch.Fixed, len(s))
		}
	}
	spelled(c.Req.Host)
	spelled(c.Req.SNI)
	spelled(c.Req.Target)
	if c.Req.Method == "CONNECT" {
		return key, ch
	}
	if standardMethods[c.Req.Method] {
		ch.Method = c.Req.Method
	} else {
		ch.Fixed = satAdd(ch.Fixed, len(c.Req.Method))
	}
	ch.Fixed = satAdd(ch.Fixed, chargeTarget(c.Req.URL, c.Req.Host))
	body := len(c.Req.Body)
	declared := -1
	for _, v := range c.Header["content-length"] {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 && strconv.FormatInt(n, 10) == v && declared < 0 {
			declared = int(min(n, math.MaxInt32))
			continue
		}
		ch.Fixed = satAdd(ch.Fixed, len(v))
	}
	body = max(body, declared)
	ch.Fixed = satAdd(ch.Fixed, body)
	names := make([]string, 0, len(c.Header))
	for name := range c.Header {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch {
		case name == "content-length":
		case name == "host":
			for _, v := range c.Header[name] {
				spelled(v)
			}
		case standardHeaders[name]:
			for _, v := range c.Header[name] {
				ch.Std = append(ch.Std, NamedValue{Name: name, Value: v})
			}
		default:
			for _, v := range c.Header[name] {
				ch.Fixed = satAdd(ch.Fixed, len(name)+len(v))
			}
		}
	}
	return key, ch
}

// chargeTarget returns what the request target costs. An absolute form target,
// which starts with "http://" or "https://" in lower case, loses its scheme and
// its authority, and pays for the authority when it is not the Host header as
// written. Any other target is charged whole, and that includes one that has
// "://" somewhere inside it: the path and query of "/login?next=https://a/b" are
// all of it.
// A request always costs at least one byte, so an empty target does not make a free one.
func chargeTarget(target, hostHeader string) int {
	for _, scheme := range []string{"https://", "http://"} {
		if rest, ok := strings.CutPrefix(target, scheme); ok {
			auth, tail := rest, ""
			if i := strings.IndexAny(rest, "/?#"); i >= 0 {
				auth, tail = rest[:i], rest[i:]
			}
			n := len(tail)
			if auth != hostHeader {
				n += len(auth)
			}
			return max(n, 1)
		}
	}
	return max(len(target), 1)
}

// wantsStream reports whether a request turns into a stream that the budget
// cannot count: a protocol upgrade (a WebSocket), the HTTP/2 form of one, which
// iron-proxy's server gives as a ":protocol" header, and a CONNECT when the
// request inside the tunnel is not decided. Only the first request is seen, and
// what follows is not.
func (c *Call) wantsStream() bool {
	if c.Req.Method == "CONNECT" && !c.State.DeferConnect {
		return true
	}
	for name := range c.Header {
		if strings.HasPrefix(name, ":") {
			return true
		}
	}
	// Trailers come after the body, and the service is never shown them.
	if len(c.Header["upgrade"]) > 0 || len(c.Header["trailer"]) > 0 {
		return true
	}
	for _, v := range c.Header["connection"] {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

// tooManyHeaders reports whether a request has more header lines or more header
// bytes than MaxHeaderLines and MaxHeaderBytes.
func (c *Call) tooManyHeaders() bool {
	lines, size := 0, 0
	for name, vs := range c.Header {
		for _, v := range vs {
			lines++
			size += len(name) + len(v)
		}
	}
	return lines > MaxHeaderLines || size > MaxHeaderBytes
}

// checkBudget limits what the agent can write to a host that no rule names. It
// comes after unknown, and checkUnknown calls it for "allow" before it lets a
// host through. A host in allow or tcp never gets here, so a budget never
// limits one.
//
// Before it counts, it refuses what cannot be counted or what no normal client
// sends: a stream (a protocol upgrade or a tunnel that is not decoded), and a
// request with more than MaxHeaderLines header lines or MaxHeaderBytes of
// headers. Allowing the host makes either pass.
//
// The request is then charged before it goes on, and the amount is not given
// back if the request fails later. A budget that is nil is not enforced for
// counting: the decision service always has one.
func checkBudget(c *Call) *Decision {
	if c.wantsStream() {
		return &Decision{Code: CodeStream, Hint: true}
	}
	if c.Req.Method == "CONNECT" {
		// DeferConnect: the request inside is the one that is charged.
		return nil
	}
	if c.tooManyHeaders() {
		return &Decision{Code: CodeHeaders, Hint: true}
	}
	b := c.State.Budget
	if b == nil {
		return nil
	}
	key, ch := budgetCharge(c)
	ok, scope, charged := b.take(key, ch)
	if !ok {
		return &Decision{Code: CodeBudget, Rule: scope, Hint: true}
	}
	c.charged, c.chargedKnown = charged, true
	return nil
}
