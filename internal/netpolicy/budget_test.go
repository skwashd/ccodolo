package netpolicy

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func unknownState(t *testing.T, unknown string, b *Budget) *State {
	t.Helper()
	p, err := Build(Input{Agent: "claude", Unknown: unknown, Allow: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	return &State{Policy: &p, Project: "triage", Budget: b}
}

func get(host, target string, headers map[string][]string) Request {
	return Request{Method: "GET", URL: target, Host: host, SNI: host, Headers: headers}
}

func TestBudgetKey(t *testing.T) {
	for _, tc := range []struct{ host, key, labels string }{
		{"evil.test", "evil.test", ""},
		{"a1.evil.test", "evil.test", "a1"},
		{"x.y.evil.test", "evil.test", "x.y"},
		{"www.example.co.uk", "example.co.uk", "www"},
		{"co.uk", "co.uk", ""},
		{"example.com.", "example.com", ""},
		// a public suffix list private domain: the tenant is the registered domain
		{"a.github.io", "a.github.io", ""},
		{"www.a.github.io", "a.github.io", "www"},
		{"b.github.io", "b.github.io", ""},
		// a shared hosting domain that is not a public suffix: every host is a tenant
		{"mybucket.s3.amazonaws.com", "mybucket.s3.amazonaws.com", ""},
		{"foo.amazonaws.com", "foo.amazonaws.com", "foo"},
		{"amazonaws.com", "amazonaws.com", ""},
		{"10.0.0.1", "10.0.0.1", ""},
	} {
		key, labels := budgetKey(tc.host)
		if key != tc.key || labels != tc.labels {
			t.Errorf("%s: key %q labels %q, want %q and %q", tc.host, key, labels, tc.key, tc.labels)
		}
	}
}

func TestBudgetKeySharedHostsAreDistinct(t *testing.T) {
	// Every shared hosting domain that the public suffix list does not already
	// split gives each host its own key. Where it does, the registered domain is
	// the tenant. Neither shares a key between two tenants.
	for _, d := range SharedHosting() {
		a, _ := budgetKey("tenanta." + d)
		b, _ := budgetKey("tenantb." + d)
		if a == b {
			t.Errorf("tenants of %s share the key %q", d, a)
		}
	}
}

func TestBudgetCharge(t *testing.T) {
	st := unknownState(t, "allow", nil)
	cost := func(r Request) (int, []NamedValue) {
		c := &Call{Req: r, State: st}
		if d := checkRequest(c); d != nil {
			t.Fatalf("request refused: %+v", d)
		}
		_, ch := budgetCharge(c)
		return ch.Fixed, ch.Novel
	}
	t.Run("path and query as written", func(t *testing.T) {
		n, _ := cost(get("other.test", "/a%20b/c?x=1&y=%41", nil))
		if want := len("/a%20b/c?x=1&y=%41"); n != want {
			t.Fatalf("cost %d, want %d", n, want)
		}
	})
	t.Run("labels left of the registered domain", func(t *testing.T) {
		n, _ := cost(get("secretdata.evil.test", "/", nil))
		if want := len("secretdata") + 1; n != want {
			t.Fatalf("cost %d, want %d", n, want)
		}
	})
	t.Run("absolute url loses its scheme and host", func(t *testing.T) {
		n, _ := cost(get("other.test", "https://other.test/p?q=1", nil))
		if want := len("/p?q=1"); n != want {
			t.Fatalf("cost %d, want %d", n, want)
		}
	})
	t.Run("a header that is not standard counts, name and value", func(t *testing.T) {
		n, _ := cost(get("other.test", "/", map[string][]string{"X-Data": {"hello"}}))
		if want := 1 + len("x-data") + len("hello"); n != want {
			t.Fatalf("cost %d, want %d", n, want)
		}
	})
	t.Run("cookie and authorization count in full", func(t *testing.T) {
		n, nov := cost(get("other.test", "/", map[string][]string{"Cookie": {"a=b"}, "Authorization": {"Bearer zz"}}))
		if want := 1 + len("cookie") + 3 + len("authorization") + 9; n != want || len(nov) != 0 {
			t.Fatalf("cost %d (%d novel), want %d and none", n, len(nov), want)
		}
	})
	t.Run("a standard header is novel, host and content-length are free", func(t *testing.T) {
		n, nov := cost(get("other.test", "/", map[string][]string{"User-Agent": {"curl/8"}, "Host": {"other.test"}, "Content-Length": {"0"}}))
		if n != 1 || len(nov) != 1 || nov[0].Name != "user-agent" {
			t.Fatalf("cost %d novel %v", n, nov)
		}
	})
	t.Run("a method that is not standard counts", func(t *testing.T) {
		r := get("other.test", "/", nil)
		r.Method = "EXFIL"
		n, _ := cost(r)
		if n != 1+len("EXFIL") {
			t.Fatalf("cost %d", n)
		}
	})
	t.Run("body at the larger of seen and declared", func(t *testing.T) {
		r := get("other.test", "/", map[string][]string{"Content-Length": {"5000"}})
		r.Method, r.Body = "POST", []byte(strings.Repeat("x", 100))
		n, _ := cost(r)
		if n != 1+5000 {
			t.Fatalf("cost %d", n)
		}
		r.Headers = map[string][]string{"Content-Length": {"10"}}
		if n, _ := cost(r); n != 1+100 {
			t.Fatalf("cost %d", n)
		}
	})
	t.Run("a connect is free when the request inside is decided", func(t *testing.T) {
		d := *st
		d.DeferConnect = true
		c := &Call{Req: Request{Method: "CONNECT", URL: "//data.evil.test:443", Host: "data.evil.test:443"}, State: &d}
		if r := checkRequest(c); r != nil {
			t.Fatal(r)
		}
		if _, ch := budgetCharge(c); ch.Fixed != 0 {
			t.Fatalf("cost %d", ch.Fixed)
		}
		d.DeferConnect = false
		if _, ch := budgetCharge(c); ch.Fixed != len("data") {
			t.Fatalf("cost %d", ch.Fixed)
		}
	})
}

func TestBudgetTakeIsAtomicAndNotGivenBack(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 100, Total: 150}, time.Unix(0, 0))
	if ok, _ := b.Take("a.test", Charge{Fixed: 60}); !ok {
		t.Fatal("first take refused")
	}
	// A take that does not fit takes nothing, and says which limit it broke.
	if ok, scope := b.Take("a.test", Charge{Fixed: 41}); ok || scope != ScopeDomain {
		t.Fatalf("got %v %q", ok, scope)
	}
	if ok, _ := b.Take("a.test", Charge{Fixed: 40}); !ok {
		t.Fatal("what was left was refused")
	}
	if ok, scope := b.Take("b.test", Charge{Fixed: 51}); ok || scope != ScopeTotal {
		t.Fatalf("got %v %q", ok, scope)
	}
	if ok, _ := b.Take("b.test", Charge{Fixed: 50}); !ok {
		t.Fatal("the rest of the total was refused")
	}
	if ok, scope := b.Take("c.test", Charge{Fixed: 1}); ok || scope != ScopeTotal {
		t.Fatalf("got %v %q", ok, scope)
	}
	if ok, _ := b.Take("c.test", Charge{}); !ok {
		t.Fatal("a request that costs nothing was refused")
	}
	s := b.Snapshot()
	if s.Total != 150 || s.Refused != 3 {
		t.Fatalf("%+v", s)
	}
	if len(s.Domains) != 2 {
		t.Fatalf("a domain that was never paid for has an entry: %+v", s.Domains)
	}
}

func TestBudgetStandardHeaderValueIsChargedOnce(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 1000, Total: 1000}, time.Time{})
	ch := Charge{Novel: []NamedValue{{"user-agent", "curl/8.5.0"}}}
	for i := 0; i < 5; i++ {
		if ok, _ := b.Take("a.test", ch); !ok {
			t.Fatal("refused")
		}
	}
	if s := b.Snapshot(); s.Total != len("curl/8.5.0") {
		t.Fatalf("total %d", s.Total)
	}
	// The same text under another name is another value.
	if ok, _ := b.Take("a.test", Charge{Novel: []NamedValue{{"accept", "curl/8.5.0"}}}); !ok {
		t.Fatal("refused")
	}
	if s := b.Snapshot(); s.Total != 2*len("curl/8.5.0") {
		t.Fatalf("total %d", s.Total)
	}
	// A request that is refused does not make its values look as if they were paid for.
	tight := NewBudget(BudgetLimits{Domain: 5, Total: 5}, time.Time{})
	big := Charge{Novel: []NamedValue{{"user-agent", "0123456789"}}}
	for i := 0; i < 3; i++ {
		if ok, _ := tight.Take("a.test", big); ok {
			t.Fatal("a refused value became free")
		}
	}
}

func TestBudgetOneHostAcrossSubdomains(t *testing.T) {
	st := unknownState(t, "allow", NewBudget(BudgetLimits{Domain: 40, Total: 1000}, time.Time{}))
	pass := 0
	for i := 0; i < 20; i++ {
		host := fmt.Sprintf("a%d.evil.test", i)
		d := Decide(get(host, "/x", nil), st)
		if d.Allow {
			pass++
			continue
		}
		if d.Code != CodeBudget || d.Rule != ScopeDomain || !d.Hint {
			t.Fatalf("%+v", d)
		}
	}
	// "/x" is 2 bytes and the label "aN" is 2 or 3: 40 bytes is 8 or so requests.
	if pass < 7 || pass > 10 {
		t.Fatalf("%d requests passed, which is not what the sum of their costs gives", pass)
	}
	// Another domain has a budget of its own.
	if d := Decide(get("other.test", "/x", nil), st); !d.Allow {
		t.Fatalf("%+v", d)
	}
}

func TestBudgetDoesNotLimitAllowedHosts(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 1, Total: 1}, time.Time{})
	st := unknownState(t, "allow", b)
	for i := 0; i < 5; i++ {
		d := Decide(get("example.com", "/a/long/path/that/costs/more/than/one/byte", nil), st)
		if !d.Allow || d.Code != CodeAllowed {
			t.Fatalf("%+v", d)
		}
	}
	if s := b.Snapshot(); s.Total != 0 || s.Requests != 0 {
		t.Fatalf("a host in allow was counted: %+v", s)
	}
}

func TestBudgetDeny(t *testing.T) {
	// With unknown = "deny" nothing changes: the budget is never reached.
	b := NewBudget(BudgetLimits{}, time.Time{})
	st := unknownState(t, "deny", b)
	d := Decide(get("other.test", "/", nil), st)
	if d.Allow || d.Code != CodeNotAllowed {
		t.Fatalf("%+v", d)
	}
	if s := b.Snapshot(); s.Requests != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestBudgetJudgeComesAfterIt(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 3, Total: 100}, time.Time{})
	st := unknownState(t, "judge", b)
	if d := Decide(get("other.test", "/ab", nil), st); d.Code != CodeJudgeUnavailable {
		t.Fatalf("%+v", d)
	}
	d := Decide(get("other.test", "/abcd", nil), st)
	if d.Code != CodeBudget || d.Allow {
		t.Fatalf("%+v", d)
	}
	msg := d.Message("triage")
	for _, want := range []string{"other.test", "ccodolo net allow --project triage other.test"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "/abcd") {
		t.Errorf("the message repeats the request: %q", msg)
	}
}

func TestBudgetRefusalMessageNamesTheScope(t *testing.T) {
	dom := Decision{Code: CodeBudget, Rule: ScopeDomain, Host: "a.evil.test", Port: 443, Hint: true}.Message("p")
	all := Decision{Code: CodeBudget, Rule: ScopeTotal, Host: "a.evil.test", Port: 443, Hint: true}.Message("p")
	if !strings.Contains(dom, "other hosts of its domain") || !strings.Contains(all, "in all of them together") {
		t.Fatalf("%q\n%q", dom, all)
	}
}

// Fifty requests at the same time cannot share the last of the budget.
func TestBudgetConcurrentTakes(t *testing.T) {
	const n = 50
	for _, limits := range []BudgetLimits{{Domain: 10 * 7, Total: 1 << 20}, {Domain: 1 << 20, Total: 10 * 7}} {
		b := NewBudget(limits, time.Time{})
		st := unknownState(t, "allow", b)
		var wg sync.WaitGroup
		var passed atomic.Int32
		start := make(chan struct{})
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				// 7 bytes: "/" and six more.
				if Decide(get(fmt.Sprintf("h%d.evil.test", i), "/abcdef", nil), st).Allow {
					passed.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		// The label "hN" or "hNN" is part of the cost, so count what was taken.
		s := b.Snapshot()
		if limit := min(limits.Domain, limits.Total); s.Total > limit {
			t.Fatalf("%d bytes were taken from a budget of %d", s.Total, limit)
		}
		if int(passed.Load())+s.Refused != n {
			t.Fatalf("%d passed and %d were refused", passed.Load(), s.Refused)
		}
		// What is left is less than the cost of one more request.
		if left := min(limits.Domain, limits.Total) - s.Total; left >= 7+2 {
			t.Fatalf("%d bytes were left, so a request that fitted was refused", left)
		}
	}
}

func TestBudgetApply(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 100, Total: 1000}, time.Time{})
	for _, k := range []string{"a.test", "b.test", "x.evil.test", "evil.test"} {
		b.Take(k, Charge{Fixed: 10})
	}
	b.Apply(Change{Hosts: []string{"a.test", "*.evil.test", "other.test:8443", "[::1]:80"}})
	var left []string
	for _, d := range b.Snapshot().Domains {
		left = append(left, d.Domain)
	}
	// "*.evil.test" names what is below evil.test, which share the budget of
	// evil.test, so both go.
	if strings.Join(left, ",") != "b.test" {
		t.Fatalf("left %v", left)
	}
	if b.Snapshot().Total != 40 {
		t.Fatalf("what was sent was given back: %+v", b.Snapshot())
	}
	b.Apply(Change{UnknownChanged: true})
	if len(b.Snapshot().Domains) != 1 {
		t.Fatal("a change of unknown forgot a count")
	}
}

func TestBudgetPrintsCountsOnly(t *testing.T) {
	b := NewBudget(BudgetLimits{}, time.Time{})
	b.Take("secret-looking.example", Charge{Fixed: 5})
	for _, s := range []string{fmt.Sprint(b), fmt.Sprintf("%v", b), fmt.Sprintf("%+v", b), fmt.Sprintf("%#v", b), fmt.Sprint(&struct{ B *Budget }{b})} {
		if strings.Contains(s, "secret-looking") || !strings.Contains(s, "5 of") {
			t.Errorf("printed %q", s)
		}
	}
	var none *Budget
	if none.String() == "" {
		t.Fatal("a nil budget does not print")
	}
}

func TestBudgetEntriesAreOnlyMadeForPaidRequests(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 10, Total: 10}, time.Time{})
	for i := range 1000 {
		b.Take(fmt.Sprintf("h%d.test", i), Charge{Fixed: 11})
		b.Take(fmt.Sprintf("z%d.test", i), Charge{})
	}
	if n := len(b.Snapshot().Domains); n != 0 {
		t.Fatalf("%d entries for requests that were not paid for", n)
	}
}
