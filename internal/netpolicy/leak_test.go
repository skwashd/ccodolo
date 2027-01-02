package netpolicy_test

// The leak set: requests that an agent might use to get out, and what Decide
// must answer for each. It is data, in testdata/leak/*.json, and this file is
// the one loader. Later tasks add a case, or a file, and change no Go.
//
// A file is one JSON object with two keys. Policies are shared by every file,
// so a name is defined once.
//
//	"policies": { "<name>": { "unknown": "deny", "allow": [...], "tcp": [...],
//	                          "deny": [...], "git": [ {"host", "port", "push",
//	                          "fetch", "public"} ] } }
//	"cases": [ { "name": "...", "policy": "<name>",
//	             "request": { "method", "url", "host", "sni", "target",
//	                          "headers": {"Name": ["value"]},
//	                          "body": "text", "body_size": N },
//	             "state": { "body_limit": N, "defer_connect": true },
//	             "allow": true, "code": "allowed",
//	             "not_fully_checked": true, "hint": true } ]
//
// Lists are defined once too, in a top level "lists" key, and a case names one in its state. Hosts
// and URLs are as a list holds them (a URL is a key, as blocklist.NormalizeURL writes it), and
// git_hosts are the hosts of [[git.hosts]] that the set reads repositories for:
//
//	"lists": { "<name>": { "hosts": [...], "urls": [...], "git_hosts": [...] } }
//	"state": { "lists": "<name>" }
//
// Secrets are defined once too, in a top level "secrets" key of any file, and a
// case names one in its state:
//
//	"secrets": { "<name>": { "credentials": { "GH_TOKEN": { "hosts": [...],
//	                         "value": "...", "placeholder": "..." } },
//	                       "held": { "NPM_TOKEN": { "value": "...", "placeholder": "..." } } } }
//
// A held secret is one that [secrets] fetched and that is not a credential: it has no
// hosts of its own, and its placeholder is swapped at the hosts that the case's policy
// allows by the user's own entries (netpolicy.SwapPatterns).

//	"state": { "secrets": "<name>" }
//
// A value in the file is made up and looks like no provider's token. A request
// does not repeat the forms of a value, because they would be a secret in the
// repository. It writes a form as {FORM:NAME} or {ph.FORM:NAME} for the
// placeholder, in the url, host, a header name or value, or the body. FORM is
// plain, url, pct, hex, HEX, b64, b64url, b64@1 or b64@2 (the value after one or
// two bytes, in a stream), basic (an Authorization header value, as git sends
// it, with the user name "x-access-token"), basicuser (the token as the user
// name with the password x-oauth-basic), or basicbad and basicbadpass (a 93
// character attacker token in the other half). A case may set
// "body_gzip": true to compress the body, and the loader adds the header. It may set
// "content_encoding": "zstd" to write that header over a body that is not packed, and
// "unreadable": true for a decision that says the body could not be read.
//
// A policy is built with netpolicy.Build, the way the launch builds one, from
// the same lists that ccodolo.toml has. body_size makes a body of that many
// "x" bytes, so a case can sit on the limit without a megabyte of JSON. An
// "url_pad": N adds N "a"s to the url, and "pad": N adds them to every header value. An
// omitted method is GET. allow, code, and the optional hint and
// not_fully_checked are compared with the decision. Add "why" to say what the
// case is about. A name that is the same as another is an error.
//
// A case that needs more than one request, such as a budget, has "steps" in place of
// "request", "allow" and "code". A case has one Budget, and its steps run in order
// against it, so the counts carry from one step to the next. Each step is
//
//	{ "request": { ... as above ... }, "times": N, "concurrent": true,
//	  "allow": true, "code": "unknown_allowed",
//	  "passes": K, "pass_code": "unknown_allowed" }
//
// "times" (default 1) sends the request that many times, one after the other, or all at
// once with "concurrent". The text "{N}" in the url, host, sni, a header value or the
// body becomes the number of the request in the step, from 0, so each can differ, and "{P}"
// becomes that number modulo 2, for a value that alternates.
// Without "passes" every request must be decided as "allow" and "code" say. With "passes"
// exactly K of them must be allowed with "pass_code" (default "unknown_allowed"), and the
// rest refused with "code". In order that is the first K. At once it is any K, which is
// what a budget has to give. "state" may set "budget": {"domain": N, "total": N} for a
// case that wants small numbers. A case with no steps works as it always has.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/gitrules"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

type leakPolicy struct {
	Unknown     string              `json:"unknown"`
	Credentials map[string][]string `json:"credentials"`
	Allow       []string            `json:"allow"`
	TCP         []string            `json:"tcp"`
	Deny        []string            `json:"deny"`
	AgentHosts  []string            `json:"agent_hosts"`
	// AgentConnectors are the agent's connector hosts, which are allowed because
	// the policy is built with a connector on.
	AgentConnectors []string `json:"agent_connectors"`
	Git             []struct {
		Host   string   `json:"host"`
		Port   int      `json:"port"`
		Push   []string `json:"push"`
		Fetch  []string `json:"fetch"`
		Public bool     `json:"public"`
	} `json:"git"`
}

type leakRequest struct {
	Method   string              `json:"method"`
	URL      string              `json:"url"`
	Host     string              `json:"host"`
	SNI      string              `json:"sni"`
	Target   string              `json:"target"`
	Headers  map[string][]string `json:"headers"`
	Body     string              `json:"body"`
	BodySize int                 `json:"body_size"`
	// URLPad and Pad make a request that is long without a long line of JSON: URLPad
	// "a"s are added to the url, and Pad to the value of every header.
	URLPad int `json:"url_pad"`
	Pad    int `json:"pad"`
}

type leakCase struct {
	Name    string      `json:"name"`
	Why     string      `json:"why"`
	Policy  string      `json:"policy"`
	Request leakRequest `json:"request"`
	State   struct {
		BodyLimit    int    `json:"body_limit"`
		DeferConnect bool   `json:"defer_connect"`
		Secrets      string `json:"secrets"`
		Budget       struct {
			Domain int `json:"domain"`
			Total  int `json:"total"`
		} `json:"budget"`
		Lists string `json:"lists"`
	} `json:"state"`
	Allow           bool   `json:"allow"`
	Code            string `json:"code"`
	NotFullyChecked bool   `json:"not_fully_checked"`
	Hint            bool   `json:"hint"`
	// Secret, when set, is the variable that the refusal must name.
	Secret   string `json:"secret"`
	BodyGzip bool   `json:"body_gzip"`
	// ContentEncoding is written into the request as it is, over a body that is not
	// compressed, to stand for a coding that the search cannot read. Unreadable is
	// what the decision must say about it.
	ContentEncoding string     `json:"content_encoding"`
	Unreadable      bool       `json:"unreadable"`
	Steps           []leakStep `json:"steps"`
}

type leakStep struct {
	Why        string      `json:"why"`
	Request    leakRequest `json:"request"`
	Times      int         `json:"times"`
	Concurrent bool        `json:"concurrent"`
	Allow      bool        `json:"allow"`
	Code       string      `json:"code"`
	Passes     *int        `json:"passes"`
	PassCode   string      `json:"pass_code"`
}

// leakLists is a set of lists, defined in a file and named by a case: the hosts, the URLs, and the
// git hosts that the set is built for. A URL is as a list writes it.
type leakLists struct {
	Hosts    []string `json:"hosts"`
	URLs     []string `json:"urls"`
	GitHosts []string `json:"git_hosts"`
}

type leakFile struct {
	Policies map[string]leakPolicy  `json:"policies"`
	Lists    map[string]leakLists   `json:"lists"`
	Secrets  map[string]leakSecrets `json:"secrets"`
	Cases    []leakCase             `json:"cases"`
}

// leakListSets are the sets of lists that the files define, by name. loadLeakSet fills it.
var leakListSets map[string]leakLists

func loadLeakSet(t *testing.T) (map[string]*netpolicy.Policy, []leakCase, map[string]leakSecrets) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "leak", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no leak set files: %v", err)
	}
	leakListSets = map[string]leakLists{}
	policies := map[string]*netpolicy.Policy{}
	secretDefs := map[string]leakSecrets{}
	var cases []leakCase
	seen := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var lf leakFile
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&lf); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for name, lp := range lf.Policies {
			if policies[name] != nil {
				t.Fatalf("%s: policy %q is defined twice", f, name)
			}
			in := netpolicy.Input{Agent: "claude", Hosts: netpolicy.AgentHosts{Observed: true, Always: lp.AgentHosts, Connectors: lp.AgentConnectors}, Connectors: len(lp.AgentConnectors) > 0, Unknown: lp.Unknown, Allow: lp.Allow, TCP: lp.TCP, Deny: lp.Deny, Credentials: lp.Credentials}
			for _, g := range lp.Git {
				in.Git = append(in.Git, gitrules.Host{Name: g.Host, Port: g.Port, Push: g.Push, Fetch: g.Fetch, Public: g.Public})
			}
			p, err := netpolicy.Build(in)
			if err != nil {
				t.Fatalf("%s: policy %q: %v", f, name, err)
			}
			policies[name] = &p
		}
		for name, ll := range lf.Lists {
			if _, dup := leakListSets[name]; dup {
				t.Fatalf("%s: lists %q is defined twice", f, name)
			}
			leakListSets[name] = ll
		}
		for name, ls := range lf.Secrets {
			if _, dup := secretDefs[name]; dup {
				t.Fatalf("%s: secrets %q is defined twice", f, name)
			}
			secretDefs[name] = ls
		}
		for _, c := range lf.Cases {
			if prev, ok := seen[c.Name]; ok {
				t.Fatalf("%s: case %q is already in %s", f, c.Name, prev)
			}
			seen[c.Name] = f
			cases = append(cases, c)
		}
	}
	return policies, cases, secretDefs
}

func (r leakRequest) request() netpolicy.Request {
	req := netpolicy.Request{Method: r.Method, URL: r.URL, Host: r.Host, SNI: r.SNI, Target: r.Target, Headers: r.Headers, Body: []byte(r.Body)}
	if req.Method == "" {
		req.Method = "GET"
	}
	if r.BodySize > 0 {
		req.Body = []byte(strings.Repeat("x", r.BodySize))
	}
	req.URL += strings.Repeat("a", r.URLPad)
	if r.Pad > 0 && r.Headers != nil {
		h := make(map[string][]string, len(r.Headers))
		for k, vs := range r.Headers {
			for _, v := range vs {
				h[k] = append(h[k], v+strings.Repeat("a", r.Pad))
			}
		}
		req.Headers = h
	}
	return req
}

func TestLeakSet(t *testing.T) {
	policies, cases, secretDefs := loadLeakSet(t)
	if len(cases) < 100 {
		t.Fatalf("the leak set has %d cases, which is fewer than it had", len(cases))
	}
	known := map[string]bool{}
	for _, c := range netpolicy.Codes() {
		known[string(c)] = true
	}
	normal := 0
	for _, c := range cases {
		if strings.HasPrefix(c.Name, "normal: ") {
			normal++
		}
	}
	if normal < 3 {
		t.Fatalf("the normal set has %d sessions: it is what a budget must let through, so it is not dropped", normal)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			p := policies[c.Policy]
			if p == nil {
				t.Fatalf("no policy %q", c.Policy)
			}
			if len(c.Steps) == 0 && !known[c.Code] {
				t.Fatalf("%q is not a reason code", c.Code)
			}
			st := &netpolicy.State{Policy: p, Project: "triage", BodyLimit: c.State.BodyLimit, DeferConnect: c.State.DeferConnect}
			st.Budget = netpolicy.NewBudget(netpolicy.BudgetLimits{Domain: c.State.Budget.Domain, Total: c.State.Budget.Total}, time.Unix(0, 0))
			if name := c.State.Lists; name != "" {
				def, ok := leakListSets[name]
				if !ok {
					t.Fatalf("no lists %q", name)
				}
				l, err := blocklist.Compile(blocklist.Entries{Hosts: def.Hosts, URLs: def.URLs})
				if err != nil {
					t.Fatal(err)
				}
				st.Lists = blocklist.NewSet(l, def.GitHosts)
			}
			if len(c.Steps) > 0 {
				runLeakSteps(t, c, st)
				return
			}
			req := c.Request
			if name := c.State.Secrets; name != "" {
				def, ok := secretDefs[name]
				if !ok {
					t.Fatalf("no secrets %q", name)
				}
				st.Secrets = def.set(t, st.Policy)

				req = def.expandRequest(t, req)
			}
			in := req.request()
			if c.ContentEncoding != "" {
				in.Headers = map[string][]string{}
				for k, v := range req.Headers {
					in.Headers[k] = v
				}
				in.Headers["Content-Encoding"] = []string{c.ContentEncoding}
			}
			if c.BodyGzip {
				in.Body = gzipped(t, in.Body)
				in.Headers = map[string][]string{}
				for k, v := range req.Headers {
					in.Headers[k] = v
				}
				in.Headers["Content-Encoding"] = []string{"gzip"}
			}
			d := netpolicy.Decide(in, st)
			if d.Allow != c.Allow || string(d.Code) != c.Code {
				t.Fatalf("got allow=%v code=%s, want allow=%v code=%s (%s)", d.Allow, d.Code, c.Allow, c.Code, c.Why)
			}
			if c.Secret != "" && d.Secret != c.Secret {
				t.Fatalf("the refusal names %q, want %q", d.Secret, c.Secret)
			}
			if d.NotFullyChecked != c.NotFullyChecked {
				t.Errorf("not fully checked is %v, want %v", d.NotFullyChecked, c.NotFullyChecked)
			}
			if d.Unreadable != c.Unreadable {
				t.Errorf("unreadable is %v, want %v", d.Unreadable, c.Unreadable)
			}
			if d.Hint != c.Hint {
				t.Errorf("hint is %v, want %v", d.Hint, c.Hint)
			}
			hint := strings.Contains(d.Message("triage"), "ccodolo net allow")
			if hint != c.Hint {
				t.Errorf("the message names ccodolo net allow: %v, want %v", hint, c.Hint)
			}
			if !c.Allow && d.Message("triage") == "" {
				t.Error("a refusal with no message")
			}
		})
	}
}

// fill puts the number of the request in place of "{N}".
func (r leakRequest) fill(n int) leakRequest {
	f := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, "{N}", strconv.Itoa(n)), "{P}", strconv.Itoa(n%2))
	}
	r.URL, r.Host, r.SNI, r.Target, r.Body = f(r.URL), f(r.Host), f(r.SNI), f(r.Target), f(r.Body)
	if r.Headers != nil {
		h := make(map[string][]string, len(r.Headers))
		for k, vs := range r.Headers {
			for _, v := range vs {
				h[f(k)] = append(h[f(k)], f(v))
			}
		}
		r.Headers = h
	}
	return r
}

// runLeakSteps runs the steps of a case against the one state, and so the one
// budget.
func runLeakSteps(t *testing.T, c leakCase, st *netpolicy.State) {
	t.Helper()
	if c.Request.URL != "" || c.Code != "" {
		t.Fatal("a case with steps puts its requests and answers in the steps")
	}
	known := map[string]bool{}
	for _, k := range netpolicy.Codes() {
		known[string(k)] = true
	}
	for i, s := range c.Steps {
		times := max(s.Times, 1)
		decisions := make([]netpolicy.Decision, times)
		decide := func(n int) {
			decisions[n] = netpolicy.Decide(s.Request.fill(n).request(), st)
		}
		if s.Concurrent {
			var wg sync.WaitGroup
			start := make(chan struct{})
			for n := range times {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					decide(n)
				}()
			}
			close(start)
			wg.Wait()
		} else {
			for n := range times {
				decide(n)
			}
		}
		if !known[s.Code] && s.Code != "" {
			t.Fatalf("step %d: %q is not a reason code", i, s.Code)
		}
		passCode := s.PassCode
		if passCode == "" {
			passCode = "unknown_allowed"
		}
		passed := 0
		for n, d := range decisions {
			wantAllow, wantCode := s.Allow, s.Code
			if s.Passes != nil {
				wantAllow, wantCode = d.Allow, s.Code
				if d.Allow {
					wantCode = passCode
					passed++
				}
				if !s.Concurrent && (n < *s.Passes) != d.Allow {
					t.Fatalf("step %d request %d: allow=%v, but the first %d should pass and no more (%s)", i, n, d.Allow, *s.Passes, s.Why)
				}
			}
			if d.Allow != wantAllow || string(d.Code) != wantCode {
				t.Fatalf("step %d request %d: got allow=%v code=%s, want allow=%v code=%s (%s)", i, n, d.Allow, d.Code, wantAllow, wantCode, s.Why)
			}
			if !d.Allow && d.Message("triage") == "" {
				t.Fatalf("step %d request %d: a refusal with no message", i, n)
			}
		}
		if s.Passes != nil && passed != *s.Passes {
			t.Fatalf("step %d: %d requests passed, want exactly %d (%s)", i, passed, *s.Passes, s.Why)
		}
	}
}
