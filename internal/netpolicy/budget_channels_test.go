package netpolicy

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// spend decides one request with a big budget and returns what it cost, or -1
// when it was refused.
func spend(t *testing.T, st *State, r Request) int {
	t.Helper()
	before := st.Budget.Snapshot().Total
	d := Decide(r, st)
	if !d.Allow {
		if d.Code == CodeBudget {
			t.Fatalf("the test budget is too small: %+v", d)
		}
		return -1
	}
	return st.Budget.Snapshot().Total - before
}

func bigState(t *testing.T) *State {
	t.Helper()
	return unknownState(t, "allow", NewBudget(BudgetLimits{Domain: 1 << 20, Total: 1 << 20}, time.Time{}))
}

// A target is charged byte for byte unless it is in absolute form.
func TestBudgetTargetIsChargedFromTheRequestLine(t *testing.T) {
	st := bigState(t)
	long := strings.Repeat("a", 60<<10)
	for _, tc := range []struct {
		name, target string
		want         int
	}{
		{"a relative target with :// at its end", "/" + long + "://", 1 + len(long) + 3},
		{"a relative target with :// at its start", "/x://" + long, 4 + len(long) + 1},
		{"a relative target with :// in its query", "/login?next=https://site/a", len("/login?next=https://site/a")},
		{"a scheme in the path", "/https://other.test/x", len("/https://other.test/x")},
		{"absolute form loses scheme and host", "https://other.test/p?q=1", len("/p?q=1")},
		{"absolute form with a fragment", "https://other.test/p#frag", len("/p#frag")},
		{"absolute form with only a query", "https://other.test?q=1", len("?q=1")},
		{"absolute form with the host spelled otherwise", "https://OTHER.test/p", len("/p") + len("OTHER.test")},
		{"a scheme spelled in capitals is not absolute form", "HTTPS://other.test/p", len("HTTPS://other.test/p")},
		{"escapes count as written", "/%41%42", len("/%41%42")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := get("other.test", tc.target, nil)
			// Each case is a fresh domain so that nothing carries over.
			if got := spend(t, st, r); got != tc.want {
				t.Fatalf("cost %d, want %d", got, tc.want)
			}
		})
	}
}

// Whatever the target, the charge is never less than the path and query that the
// request carried.
func TestBudgetTargetChargeIsNeverLessThanPathAndQuery(t *testing.T) {
	st := unknownState(t, "allow", nil)
	rng := rand.New(rand.NewSource(17))
	alphabet := []string{"a", "b", "/", "?", "#", ":", "//", "://", "http", "https", "other.test", "%41", "=", "&", "."}
	seen := 0
	for range 20000 {
		var b strings.Builder
		for range rng.Intn(10) {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		target := b.String()
		if rng.Intn(3) == 0 {
			target = "/" + target
		}
		c := &Call{Req: get("other.test", target, nil), State: st}
		if checkRequest(c) != nil {
			continue
		}
		seen++
		_, ch := budgetCharge(c)
		if min := len(c.Path) + len(c.Query); ch.Fixed < min {
			t.Fatalf("target %q costs %d, and its path and query are %d bytes", target, ch.Fixed, min)
		}
	}
	if seen < 500 {
		t.Fatalf("only %d targets were readable, so the test proved little", seen)
	}
}

// Everything else that the agent spells in more than one way.
func TestBudgetSpellingsAreCharged(t *testing.T) {
	st := bigState(t)
	base := spend(t, st, get("sp.test", "/", nil))
	if base != 1 {
		t.Fatalf("base %d", base)
	}
	for _, tc := range []struct {
		name string
		r    Request
		want int
	}{
		{"host in capitals", func() Request { r := get("sp.test", "/", nil); r.Host = "SP.test"; return r }(), 1 + len("SP.test")},
		{"a trailing dot in the sni", func() Request { r := get("sp.test", "/", nil); r.SNI = "sp.test."; return r }(), 1 + len("sp.test.")},
		{"a host header that is spelled otherwise", get("sp.test", "/", map[string][]string{"Host": {"Sp.test"}}), 1 + len("Sp.test")},
		{"a method in lower case", func() Request { r := get("sp.test", "/", nil); r.Method = "get"; return r }(), 1 + len("get")},
		{"content length with leading zeros", get("sp.test", "/", map[string][]string{"Content-Length": {"0000"}}), 1 + len("0000")},
		{"two lines of content length", get("sp.test", "/", map[string][]string{"Content-Length": {"0", "0"}}), 1 + 1},
		{"a plain content length of zero is free", get("sp.test", "/", map[string][]string{"Content-Length": {"0"}}), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := spend(t, st, tc.r); got != tc.want {
				t.Fatalf("cost %d, want %d", got, tc.want)
			}
		})
	}
}

func accept(vals ...string) Request {
	return get("hdr.test", "/", map[string][]string{"Accept": vals})
}

// A standard header is free only as a normal client sends it: one line, with the
// value that the last request to the domain had.
func TestBudgetStandardHeaderShape(t *testing.T) {
	st := bigState(t)
	if got := spend(t, st, accept("text/html")); got != 1+len("text/html") {
		t.Fatalf("the first request costs %d", got)
	}
	for i := range 500 {
		if got := spend(t, st, accept("text/html")); got != 1 {
			t.Fatalf("repeat %d costs %d: the same value is free", i, got)
		}
	}
	// A change is paid for, in full, each time it is made, and so is the change back.
	for i, v := range []string{"0", "1", "0", "1", "text/html"} {
		if got := spend(t, st, accept(v)); got != 1+len(v) {
			t.Fatalf("change %d to %q costs %d", i, v, got)
		}
	}
	// Many lines of one name: each after the first is charged in full, every time.
	lines := []string{"text/html", "1", "0", "1"}
	for range 3 {
		if got := spend(t, st, accept(lines...)); got != 1+3*1 {
			t.Fatalf("four lines cost %d", got)
		}
	}
	// A header that goes away costs a byte, and coming back costs its value.
	if got := spend(t, st, get("hdr.test", "/", nil)); got != 1+1 {
		t.Fatalf("a header that went away costs %d", got)
	}
	if got := spend(t, st, accept("text/html")); got != 1+len("text/html") {
		t.Fatalf("a header that came back costs %d", got)
	}
	// An empty value is not free to start with.
	if got := spend(t, st, get("hdr2.test", "/", map[string][]string{"Accept": {""}})); got != 1+1 {
		t.Fatalf("an empty value costs %d", got)
	}
}

func TestBudgetStandardHeaderValueIsPerDomain(t *testing.T) {
	st := bigState(t)
	a := get("one.test", "/", map[string][]string{"User-Agent": {"curl/8.5.0"}})
	b := get("two.test", "/", map[string][]string{"User-Agent": {"curl/8.5.0"}})
	if got := spend(t, st, a); got != 1+10 {
		t.Fatalf("%d", got)
	}
	if got := spend(t, st, b); got != 1+10 {
		t.Fatalf("the same value to another domain costs %d, not the full %d", got, 11)
	}
	if got := spend(t, st, a); got != 1 {
		t.Fatalf("%d", got)
	}
	// 256 values paid for in 33 headers do not make any combination free.
	for i := range 20 {
		hs := map[string][]string{}
		for _, n := range []string{"Accept", "Accept-Language", "Cache-Control", "Pragma"} {
			hs[n] = []string{fmt.Sprint(i)}
		}
		if got := spend(t, st, get("three.test", "/", hs)); got < 1+4 {
			t.Fatalf("round %d: four changed headers cost %d", i, got)
		}
	}
}

func TestBudgetMethodChangeIsCharged(t *testing.T) {
	st := bigState(t)
	spend(t, st, get("m.test", "/", nil))
	h := get("m.test", "/", nil)
	h.Method = "HEAD"
	if got := spend(t, st, h); got != 2 {
		t.Fatalf("a changed method costs %d", got)
	}
	if got := spend(t, st, h); got != 1 {
		t.Fatalf("the same method costs %d", got)
	}
}

// A request that is refused does not change what "the same as last time" means.
func TestBudgetRefusalKeepsThePreviousShape(t *testing.T) {
	b := NewBudget(BudgetLimits{Domain: 30, Total: 1000}, time.Time{})
	st := unknownState(t, "allow", b)
	if !Decide(accept("aaaa"), st).Allow {
		t.Fatal("first")
	}
	if Decide(accept(strings.Repeat("b", 40)), st).Allow {
		t.Fatal("a value that does not fit was allowed")
	}
	spent := b.Snapshot().Total
	if !Decide(accept("aaaa"), st).Allow || b.Snapshot().Total != spent+1 {
		t.Fatalf("the refused request changed what is free: %d then %d", spent, b.Snapshot().Total)
	}
}

func TestBudgetStreamsAreRefusedForUnknownHostsOnly(t *testing.T) {
	st := unknownState(t, "allow", NewBudget(BudgetLimits{}, time.Time{}))
	ws := map[string][]string{"Upgrade": {"websocket"}, "Connection": {"Upgrade"}}
	for name, h := range map[string]map[string][]string{
		"a WebSocket":                  ws,
		"upgrade alone":                {"Upgrade": {"h2c"}},
		"announced trailers":           {"Trailer": {"X-Sum"}},
		"connection upgrade alone":     {"Connection": {"keep-alive, Upgrade"}},
		"an HTTP/2 extended CONNECT":   {":protocol": {"websocket"}},
		"upgrade in other letters":     {"connection": {"UPGRADE"}},
		"a pseudo header of any other": {":path": {"/"}},
	} {
		d := Decide(get("ws.test", "/", h), st)
		if d.Allow || d.Code != CodeStream || !d.Hint {
			t.Errorf("%s: %+v", name, d)
		}
		if m := d.Message("p"); !strings.Contains(m, "cannot be counted") || !strings.Contains(m, "ccodolo net allow --project p ws.test") {
			t.Errorf("%s: message %q", name, m)
		}
	}
	// A host in allow still gets its WebSocket.
	if d := Decide(get("example.com", "/", ws), st); !d.Allow || d.Code != CodeAllowed {
		t.Fatalf("%+v", d)
	}
	// With judge it is refused before the judge is asked.
	js := unknownState(t, "judge", NewBudget(BudgetLimits{}, time.Time{}))
	if d := Decide(get("ws.test", "/", ws), js); d.Code != CodeStream {
		t.Fatalf("%+v", d)
	}
	// A refusal for a stream takes nothing from the budget.
	if s := st.Budget.Snapshot(); s.Total != 0 || s.Requests != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestBudgetCapsHeaders(t *testing.T) {
	st := unknownState(t, "allow", NewBudget(BudgetLimits{Domain: 1 << 20, Total: 1 << 20}, time.Time{}))
	many := map[string][]string{}
	for i := range MaxHeaderLines + 1 {
		many[fmt.Sprintf("X-H%d", i)] = []string{"1"}
	}
	if d := Decide(get("cap.test", "/", many), st); d.Code != CodeHeaders || !d.Hint {
		t.Fatalf("too many lines: %+v", d)
	}
	lines := make([]string, MaxHeaderLines+1)
	for i := range lines {
		lines[i] = "0"
	}
	if d := Decide(accept(lines...), st); d.Code != CodeHeaders {
		t.Fatalf("too many lines of one name: %+v", d)
	}
	big := get("cap.test", "/", map[string][]string{"Cookie": {strings.Repeat("a", MaxHeaderBytes)}})
	if d := Decide(big, st); d.Code != CodeHeaders {
		t.Fatalf("too many bytes: %+v", d)
	}
	few := map[string][]string{}
	for i := range MaxHeaderLines {
		few[fmt.Sprintf("X-H%d", i)] = []string{"1"}
	}
	if d := Decide(get("cap.test", "/", few), st); !d.Allow {
		t.Fatalf("a request at the cap: %+v", d)
	}
	if s := st.Budget.Snapshot(); s.Refused != 0 {
		t.Fatalf("a refusal for the shape of the headers was counted as a budget refusal: %+v", s)
	}
}

// Every request costs at least a byte, so there is no request that is free to send
// as often as the agent likes.
func TestBudgetEveryRequestCostsAByte(t *testing.T) {
	st := bigState(t)
	for _, target := range []string{"", "https://other.test", "http://other.test"} {
		r := get("other.test", target, nil)
		if target == "http://other.test" {
			r.SNI = ""
		}
		if got := spend(t, st, r); got < 1 {
			t.Errorf("target %q costs %d", target, got)
		}
	}
}
