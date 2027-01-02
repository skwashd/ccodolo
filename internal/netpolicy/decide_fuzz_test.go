package netpolicy

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fuzzPolicies are the policies that the fuzz test decides against, and the
// oracle's own plain description of each. The oracle shares no code with
// Decide: it is a short, simple rule that says when a request COULD be
// allowed, and it is allowed to say yes too often. It must never say no to a
// request that Decide allows.
type fuzzPolicy struct {
	unknown   string
	allow     []string // exact names
	wildcards []string // names that allow every name below them
	portRule  string   // "name:port"
	denied    []string
}

var fuzzPolicies = []fuzzPolicy{
	{unknown: "deny"},
	{unknown: "deny", allow: []string{"example.com"}, wildcards: []string{"cdn.example.org"}, portRule: "api.example.com:8443", denied: []string{"blocked.example.com"}},
	{unknown: "allow", allow: []string{"example.com"}, denied: []string{"blocked.example.com", "other.test"}},
	{unknown: "judge", allow: []string{"example.com"}},
}

func (f fuzzPolicy) input() Input {
	in := Input{Agent: "claude", Unknown: f.unknown, Deny: f.denied}
	in.Allow = append(in.Allow, f.allow...)
	for _, w := range f.wildcards {
		in.Allow = append(in.Allow, "*."+w)
	}
	if f.portRule != "" {
		in.Allow = append(in.Allow, f.portRule)
	}
	return in
}

var simpleName = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*$`)

// couldBeAllowed is the oracle.
func (f fuzzPolicy) couldBeAllowed(req Request, limit int) bool {
	host, port, ok := simpleSplit(req.Host, req.SNI != "")
	if !ok {
		return false
	}
	if !simpleName.MatchString(host) {
		return false
	}
	// A name that ends in a number is an address.
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.Trim(last, "0123456789") == "" {
		return false
	}
	if port == 22 {
		return false
	}
	if req.SNI != "" && strings.TrimSuffix(strings.ToLower(req.SNI), ".") != host {
		return false
	}
	if req.Target != "" {
		th, _, found := strings.Cut(strings.ToLower(req.Target), ":")
		if !found || strings.TrimSuffix(th, ".") != host {
			return false
		}
	}
	for _, d := range f.denied {
		if host == d {
			return false
		}
	}
	listed := false
	for _, a := range f.allow {
		if host == a && (port == 443 || port == 80) {
			listed = true
		}
	}
	for _, w := range f.wildcards {
		if strings.HasSuffix(host, "."+w) && (port == 443 || port == 80) {
			listed = true
		}
	}
	if f.portRule != "" {
		name, p, _ := strings.Cut(f.portRule, ":")
		if host == name && strconv.Itoa(port) == p {
			listed = true
		}
	}
	if !listed && (f.unknown != "allow" && f.unknown != "judge" || (port != 443 && port != 80)) {
		return false
	}
	if !listed && len(req.Body) >= limit {
		return false
	}
	if port == 80 && req.Method != "CONNECT" && (len(req.Body) > 0 || (req.Method != "GET" && req.Method != "HEAD")) {
		return false
	}
	for _, v := range req.Headers["Content-Type"] {
		if strings.Contains(strings.ToLower(v), "dns-message") {
			return false
		}
	}
	return true
}

// simpleSplit reads "name" or "name:port" the plain way.
func simpleSplit(s string, tls bool) (host string, port int, ok bool) {
	host = s
	port = 80
	if tls {
		port = 443
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		n, err := strconv.Atoi(s[i+1:])
		if err != nil || n < 1 || n > 65535 {
			return "", 0, false
		}
		host, port = s[:i], n
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host, port, host != ""
}

// FuzzDecide: Decide never panics, and it allows only a request that the oracle
// says could be allowed. A recovered panic is a failure here, though it is a
// refusal in service.
func FuzzDecide(f *testing.F) {
	f.Add(uint8(1), "GET", "/", "example.com", "example.com", "", "", "", "")
	f.Add(uint8(1), "GET", "https://example.com/x?y=1", "EXAMPLE.com.:443", "example.com", "", "", "", "")
	f.Add(uint8(2), "POST", "/", "other.test:8443", "other.test", "", "", "", "body")
	f.Add(uint8(1), "GET", "/", "api.example.com:8443", "api.example.com", "api.example.com:8443", "", "", "")
	f.Add(uint8(1), "GET", "//evil.test/", "example.com", "example.com", "", "", "", "")
	f.Add(uint8(2), "GET", "/", "[::1]", "", "", "", "", "")
	f.Add(uint8(2), "GET", "/", "2130706433", "2130706433", "", "", "", "")
	f.Add(uint8(1), "POST", "/dns-query", "example.com", "example.com", "", "application/dns-message", "", "x")
	f.Add(uint8(3), "CONNECT", "//example.com:443", "example.com:443", "example.com", "", "", "", "")
	f.Add(uint8(1), "GET", "/", "example.com", "", "", "", "Bearer x", "")
	f.Add(uint8(1), "GET", "/", "b\u00fccher.example", "xn--bcher-kva.example", "", "", "", "")
	const limit = 64
	f.Fuzz(func(t *testing.T, which uint8, method, url, host, sni, target, ctype, auth, body string) {
		fp := fuzzPolicies[int(which)%len(fuzzPolicies)]
		p, err := Build(fp.input())
		if err != nil {
			t.Fatal(err)
		}
		req := Request{Method: method, URL: url, Host: host, SNI: sni, Target: target, Body: []byte(body), Headers: map[string][]string{}}
		if ctype != "" {
			req.Headers["Content-Type"] = []string{ctype}
		}
		if auth != "" {
			req.Headers["Authorization"] = []string{auth}
		}
		d := Decide(req, &State{Policy: &p, BodyLimit: limit, Project: "p", Budget: NewBudget(BudgetLimits{Domain: 50, Total: 100}, time.Time{})})
		if d.Code == CodeInternal {
			t.Fatalf("Decide panicked for %+v", req)
		}
		// The worst judge, which says yes to anything it is asked about. It must not
		// widen what the oracle says: only a request that no rule names reaches it.
		d = Resolve(context.Background(), d, &fakeAsker{v: Verdict{Asked: true, Score: 1}})
		msg := d.Message("p")
		if d.Allow {
			if msg != "" || d.Host == "" {
				t.Fatalf("an allowed request with message %q and host %q", msg, d.Host)
			}
			if !fp.couldBeAllowed(req, limit) {
				t.Fatalf("allowed (%s), but the policy could not allow it: %+v", d.Code, req)
			}
			return
		}
		if !strings.HasPrefix(msg, "ccodolo: ") || !strings.Contains(msg, "Do not try another route.") {
			t.Fatalf("a refusal with message %q", msg)
		}
	})
}
