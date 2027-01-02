package netpolicy

import (
	"crypto/sha256"
	"fmt"
	"math"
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
	// seen holds a hash of each value of a standard header that has been
	// charged, by header name: see the notes on Charge.
	seen map[[sha256.Size224]byte]struct{}
}

type budgetUse struct {
	bytes, requests, refused int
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
	return &Budget{limits: l, start: start, use: map[string]*budgetUse{}, seen: map[[sha256.Size224]byte]struct{}{}}
}

// Charge is what one request costs. Fixed is the number of bytes that are
// charged whatever they say, and Novel are the values of standard headers, which
// are charged only if the session has not sent that value under that name
// before.
type Charge struct {
	Fixed int
	Novel []NamedValue
}

// NamedValue is a header name, in lower case, and one value.
type NamedValue struct{ Name, Value string }

func (v NamedValue) hash() [sha256.Size224]byte {
	return sha256.Sum224([]byte(v.Name + "\x00" + v.Value))
}

// Take charges a request to the budget of key, in one step, and says whether it
// fit. When it did not, nothing is taken and the scope says which limit it
// broke. A request that costs nothing always fits.
func (b *Budget) Take(key string, ch Charge) (ok bool, scope string) {
	if b == nil {
		return true, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cost := max(ch.Fixed, 0)
	var fresh [][sha256.Size224]byte
	for _, v := range ch.Novel {
		if v.Value == "" {
			continue
		}
		h := v.hash()
		if _, ok := b.seen[h]; ok || slices.Contains(fresh, h) {
			continue
		}
		fresh = append(fresh, h)
		cost = satAdd(cost, len(v.Value))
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
		return false, scope
	}
	if cost == 0 {
		return true, ""
	}
	if u == nil {
		// An entry is made only for a request that was paid for, so a flood of
		// names that cost nothing cannot grow the table: each entry has taken at
		// least one byte of the total.
		u = &budgetUse{requests: 1}
		b.use[key] = u
	}
	u.bytes += cost
	b.total += cost
	for _, h := range fresh {
		b.seen[h] = struct{}{}
	}
	return true, ""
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
// A value of a header in this list is charged only when the session has not
// sent that value under that name before. A client sends the same User-Agent
// and Accept on every request, so those cost once. A value that the agent made
// up costs its whole length, which a cap per header would not do: a free 256
// bytes in each request is a channel without end.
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

// freeHeaders are never charged. Host is checked to be the host of the request
// by checkRequest. Content-Length is the length of the body, which is charged as
// the body.
var freeHeaders = map[string]bool{"host": true, "content-length": true}

var standardMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "CONNECT": true}

// budgetCharge works out what a request costs. It is the text that the agent
// wrote: the path and query as they were written, a method that is not a
// standard one, the labels of the host name, the body, and every header that is
// not a standard one, name and value. A request is charged by the bytes on the
// wire, so a gzipped body is charged at its packed length: no more information
// can be in it.
//
// A body that was cut, or that could not be read, is charged at the larger of
// the bytes that were seen and the length that the request declared. (A request
// to a host that is not in allow is refused for such a body before the budget
// sees it, so this is the second line of defence.)
//
// A CONNECT names a host and nothing else. When the request inside the tunnel
// will be decided (DeferConnect) the CONNECT is free, and the labels are
// charged there. Otherwise it is the only request there is, and is charged for
// the labels.
func budgetCharge(c *Call) (key string, ch Charge) {
	key, labels := budgetKey(c.Host)
	connect := c.Req.Method == "CONNECT"
	if connect && c.State.DeferConnect {
		return key, Charge{}
	}
	ch.Fixed += len(labels)
	if connect {
		return key, ch
	}
	if !standardMethods[strings.ToUpper(c.Req.Method)] {
		ch.Fixed += len(c.Req.Method)
	}
	ch.Fixed += len(requestTarget(c.Req.URL))
	body := len(c.Req.Body)
	for _, v := range c.Header["content-length"] {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > int64(body) {
			body = int(min(n, math.MaxInt32))
		}
	}
	ch.Fixed = satAdd(ch.Fixed, body)
	names := make([]string, 0, len(c.Header))
	for name := range c.Header {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch {
		case freeHeaders[name]:
		case standardHeaders[name]:
			for _, v := range c.Header[name] {
				ch.Novel = append(ch.Novel, NamedValue{Name: name, Value: v})
			}
		default:
			for _, v := range c.Header[name] {
				ch.Fixed = satAdd(ch.Fixed, len(name)+len(v))
			}
		}
	}
	return key, ch
}

// requestTarget returns the path and query of a request target as they were
// written. An absolute URL loses its scheme and host, which are not text that
// the agent chose freely: the host is charged by its labels.
func requestTarget(target string) string {
	if i := strings.Index(target, "://"); i >= 0 {
		rest := target[i+3:]
		if j := strings.IndexAny(rest, "/?#"); j >= 0 {
			return rest[j:]
		}
		return ""
	}
	return target
}

// checkBudget limits what the agent can write to a host that no rule names. It
// comes after unknown, and checkUnknown calls it for "allow" before it lets a
// host through. A host in allow or tcp never gets here, so a budget never
// limits one.
//
// The request is charged before it goes on, and the amount is not given back
// if the request fails later. A budget that is nil is not enforced: the
// decision service always has one.
func checkBudget(c *Call) *Decision {
	b := c.State.Budget
	if b == nil {
		return nil
	}
	key, ch := budgetCharge(c)
	if ok, scope := b.Take(key, ch); !ok {
		return &Decision{Code: CodeBudget, Rule: scope, Hint: true}
	}
	return nil
}
