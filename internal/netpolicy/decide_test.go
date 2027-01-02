package netpolicy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/gitrules"
)

func testPolicy(t *testing.T, in Input) *Policy {
	t.Helper()
	if in.Agent == "" {
		in.Agent = "claude"
	}
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

// The order is the design: port and protocol, addresses, DNS over HTTPS,
// secrets, deny, lists, Git, the body limit, allow, unknown, the budget and the
// judge. Tasks 13, 16, 17 and 18 insert a check by name, so a change to the
// order has to change this test and the design page with it.
func TestCheckOrder(t *testing.T) {
	want := []string{
		"request", "port", "ip_address", "dns_over_https",
		"secrets", "deny", "lists",
		"git", "body_limit", "allow", "unknown",
		"budget", "judge",
	}
	if got := CheckNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks are\n%v\nwant\n%v", got, want)
	}
}

// A check that has not been written is a no op, never an answer.
func TestPlaceholdersDoNothing(t *testing.T) {
	c := &Call{State: &State{Policy: &Policy{}}}
	for _, f := range []func(*Call) *Decision{checkSecrets, checkLists, checkBudget} {
		if d := f(c); d != nil {
			t.Fatalf("a placeholder answered %+v", d)
		}
	}
}

func TestEmptyAndNilRefuse(t *testing.T) {
	req := Request{Method: "GET", URL: "/", Host: "example.com", SNI: "example.com"}
	for name, st := range map[string]*State{
		"nil state":    nil,
		"nil policy":   {},
		"empty policy": {Policy: &Policy{}},
	} {
		if d := Decide(req, st); d.Allow {
			t.Errorf("%s: allowed %+v", name, d)
		}
	}
	// Whatever unknown says that is not "allow" or "judge" is a no.
	for _, u := range []string{"", "ALLOW", "yes", "allow "} {
		d := Decide(req, &State{Policy: &Policy{Unknown: u}})
		if d.Allow {
			t.Errorf("unknown %q allowed", u)
		}
	}
}

// A check that panics, or an input that makes one, is a refusal.
func TestDecideRecovers(t *testing.T) {
	boom := []Check{{"boom", func(*Call) *Decision { panic("boom") }}}
	d := decide(Request{}, &State{Policy: &Policy{}}, boom)
	if d.Allow || d.Code != CodeInternal {
		t.Fatalf("got %+v", d)
	}
}

// With no check that decides, the answer is no.
func TestNoCheckDecidesIsNo(t *testing.T) {
	d := decide(Request{}, &State{Policy: &Policy{}}, nil)
	if d.Allow || d.Code != CodeNoDecision {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideDoesNotChangeItsInput(t *testing.T) {
	p := testPolicy(t, Input{Unknown: "deny", Allow: []string{"example.com"}, Git: gitrules.Rules{{Name: "github.com", Fetch: []string{"a/b"}}}})
	before, _ := json.Marshal(p)
	req := Request{Method: "GET", URL: "/a/b.git/info/refs?service=git-upload-pack", Host: "GitHub.com", SNI: "github.com", Headers: map[string][]string{"Authorization": {"x"}, "HOST": {"github.com"}}}
	hdr := map[string][]string{"Authorization": {"x"}, "HOST": {"github.com"}}
	st := &State{Policy: p}
	Decide(req, st)
	after, _ := json.Marshal(p)
	if string(before) != string(after) || !reflect.DeepEqual(req.Headers, hdr) {
		t.Fatal("Decide changed its input")
	}
}

// The refusal repeats no text of the request except the host that was checked,
// in its normal form.
func TestMessageHoldsNoRequestText(t *testing.T) {
	p := testPolicy(t, Input{Unknown: "deny"})
	hostile := []string{
		"EXAMPLE.com", "exa\nmple.com", "ex<script>.com", "a@b.test", "x.test/../../etc",
		"ünï.test", "[::1]", "0x7f.1", "example.com:99999", "%41.test",
	}
	for _, h := range hostile {
		for _, url := range []string{"/", "/<b>secret-token</b>", "https://" + h + "/"} {
			req := Request{Method: "POST", URL: url, Host: h, SNI: h, Body: []byte("BODYTEXT"),
				Headers: map[string][]string{"Authorization": {"SECRETVALUE"}, "X-Evil": {"HEADERTEXT"}}}
			d := Decide(req, &State{Policy: p, Project: "triage"})
			msg := d.Message("triage")
			for _, bad := range []string{"SECRETVALUE", "HEADERTEXT", "BODYTEXT", "secret-token", "<", "script", "etc"} {
				if strings.Contains(msg, bad) {
					t.Errorf("host %q: the message has %q: %s", h, bad, msg)
				}
			}
			if d.Host != "" {
				if n, err := NormalizeHost(d.Host); err != nil && !AddressLike(d.Host) && !strings.Contains(d.Host, ":") {
					t.Errorf("host %q: the decision names %q, which is not a checked host (%v)", h, d.Host, err)
				} else if n != "" && n != d.Host && !strings.Contains(d.Host, ":") {
					t.Errorf("host %q: the decision names %q, which is not normal", h, d.Host)
				}
			}
			if strings.Count(msg, "\n") > 2 {
				t.Errorf("host %q: too many lines: %q", h, msg)
			}
		}
	}
}

func TestMessageText(t *testing.T) {
	cases := []struct {
		d       Decision
		project string
		want    string // the whole message
	}{
		{Decision{Code: CodeNotAllowed, Host: "example.com", Port: 443, Hint: true}, "triage",
			"ccodolo: example.com is not allowed for this project. Do not try another route.\nAsk the user to run: ccodolo net allow --project triage example.com\n"},
		{Decision{Code: CodeNotAllowed, Host: "example.com", Port: 8443, Hint: true}, "",
			"ccodolo: example.com is not allowed for this project. Do not try another route.\nAsk the user to run: ccodolo net allow example.com:8443\n"},
		{Decision{Code: CodeNotAllowed, Host: "example.com", Port: 443, Hint: true}, "a b; rm -rf",
			"ccodolo: example.com is not allowed for this project. Do not try another route.\nAsk the user to run: ccodolo net allow example.com\n"},
		{Decision{Code: CodeDenied, Host: "example.com", Port: 443}, "triage",
			"ccodolo: example.com is denied for this project. Do not try another route.\n"},
	}
	for _, c := range cases {
		if got := c.d.Message(c.project); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

// ccodolo net allow is named only when adding the host to allow would let the
// request pass. Every refusal that cannot be fixed that way has no Hint.
func TestHintOnlyWhenAllowWouldHelp(t *testing.T) {
	p := testPolicy(t, Input{
		Unknown: "deny", Allow: []string{"example.com"}, Deny: []string{"blocked.example.com"},
		Git: gitrules.Rules{{Name: "github.com", Fetch: []string{"o/r"}}},
	})
	https := func(host, path string) Request {
		return Request{Method: "GET", URL: path, Host: host, SNI: strings.Split(host, ":")[0]}
	}
	for name, tc := range map[string]struct {
		req  Request
		hint bool
	}{
		"unknown host":    {https("other.test", "/"), true},
		"unknown port":    {https("example.com:8443", "/"), true},
		"denied":          {https("blocked.example.com", "/"), false},
		"ip":              {https("127.0.0.1", "/"), false},
		"doh":             {https("dns.google", "/"), false},
		"port 22":         {https("example.com:22", "/"), false},
		"git repository":  {https("github.com", "/o/x.git/info/refs?service=git-upload-pack"), false},
		"git unreadable":  {https("github.com", "/o/r.git/info/refs/x"), false},
		"bad host":        {https("a%b", "/"), false},
		"mismatch":        {Request{Method: "GET", URL: "/", Host: "example.com", SNI: "other.test"}, false},
		"plain http post": {Request{Method: "POST", URL: "/", Host: "example.com"}, false},
		"cut body":        {Request{Method: "POST", URL: "/", Host: "other.test", SNI: "other.test", Body: make([]byte, 10)}, false},
	} {
		d := Decide(tc.req, &State{Policy: p, BodyLimit: 10})
		if d.Allow {
			t.Errorf("%s: allowed", name)
			continue
		}
		if d.Hint != tc.hint || strings.Contains(d.Message("p"), "ccodolo net allow") != tc.hint {
			t.Errorf("%s: hint %v (%s), want %v: %q", name, d.Hint, d.Code, tc.hint, d.Message("p"))
		}
	}
}

// Every hint is true: the command it names would let the request pass.
func TestHintIsTrue(t *testing.T) {
	for _, unknown := range []string{"deny", "judge", "allow"} {
		for _, host := range []string{"other.test", "other.test:8443", "other.test:80"} {
			sni := "other.test"
			req := Request{Method: "GET", URL: "/", Host: host, SNI: sni}
			if strings.HasSuffix(host, ":80") {
				req.SNI = ""
			}
			p := testPolicy(t, Input{Unknown: unknown})
			d := Decide(req, &State{Policy: p})
			if d.Allow || !d.Hint {
				continue
			}
			entry := d.hintTarget()
			p2 := testPolicy(t, Input{Unknown: unknown, Allow: []string{entry}})
			if d2 := Decide(req, &State{Policy: p2}); !d2.Allow {
				t.Errorf("unknown %s, host %s: allow %s does not let it pass: %+v", unknown, host, entry, d2)
			}
		}
	}
}

func TestCodesAreWordsOfALowerCaseSet(t *testing.T) {
	seen := map[Code]bool{}
	for _, c := range Codes() {
		if seen[c] || c == "" || strings.ToLower(string(c)) != string(c) || strings.ContainsAny(string(c), " \n:") {
			t.Errorf("code %q", c)
		}
		seen[c] = true
	}
}

// The git rules travel in the policy. A policy with none is the same JSON that
// version 1 always had, and one with them is read back whole.
func TestPolicyGitWire(t *testing.T) {
	plain := testPolicy(t, Input{Unknown: "deny"})
	b, _ := plain.Marshal()
	if strings.Contains(string(b), `"git"`) {
		t.Fatal("a policy with no git rules mentions git")
	}
	if _, err := ParsePolicy(b); err != nil {
		t.Fatal(err)
	}

	rules := gitrules.Rules{{Name: "github.com", Push: []string{"a/b"}, Fetch: []string{"c/d"}, Public: true}, {Name: "git.example.com", Port: 2222}}
	withGit := testPolicy(t, Input{Unknown: "deny", Git: rules})
	b, err := withGit.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParsePolicy(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := back.GitRules(); !reflect.DeepEqual(got, rules) {
		t.Fatalf("git rules came back as %+v", got)
	}
	if back.Version != WireVersion || WireVersion != 1 {
		t.Fatalf("the wire version is %d", back.Version)
	}
}
