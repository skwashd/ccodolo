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
// Secrets are defined once too, in a top level "secrets" key of any file, and a
// case names one in its state:
//
//	"secrets": { "<name>": { "credentials": { "GH_TOKEN": { "hosts": [...],
//	                         "value": "...", "placeholder": "..." } },
//	                       "passed": { "NPM_TOKEN": "..." } } }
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
// omitted method is GET. allow, code, and the optional hint and
// not_fully_checked are compared with the decision. Add "why" to say what the
// case is about. A name that is the same as another is an error.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/gitrules"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

type leakPolicy struct {
	Unknown     string              `json:"unknown"`
	Credentials map[string][]string `json:"credentials"`
	Allow       []string            `json:"allow"`
	TCP         []string            `json:"tcp"`
	Deny        []string            `json:"deny"`
	Git         []struct {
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
	} `json:"state"`
	Allow           bool   `json:"allow"`
	Code            string `json:"code"`
	NotFullyChecked bool   `json:"not_fully_checked"`
	Hint            bool   `json:"hint"`
	BodyGzip        bool   `json:"body_gzip"`
	// ContentEncoding is written into the request as it is, over a body that is not
	// compressed, to stand for a coding that the search cannot read. Unreadable is
	// what the decision must say about it.
	ContentEncoding string `json:"content_encoding"`
	Unreadable      bool   `json:"unreadable"`
}

type leakFile struct {
	Policies map[string]leakPolicy  `json:"policies"`
	Secrets  map[string]leakSecrets `json:"secrets"`
	Cases    []leakCase             `json:"cases"`
}

func loadLeakSet(t *testing.T) (map[string]*netpolicy.Policy, []leakCase, map[string]leakSecrets) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "leak", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no leak set files: %v", err)
	}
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
			in := netpolicy.Input{Agent: "claude", Unknown: lp.Unknown, Allow: lp.Allow, TCP: lp.TCP, Deny: lp.Deny, Credentials: lp.Credentials}
			for _, g := range lp.Git {
				in.Git = append(in.Git, gitrules.Host{Name: g.Host, Port: g.Port, Push: g.Push, Fetch: g.Fetch, Public: g.Public})
			}
			p, err := netpolicy.Build(in)
			if err != nil {
				t.Fatalf("%s: policy %q: %v", f, name, err)
			}
			policies[name] = &p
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
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			p := policies[c.Policy]
			if p == nil {
				t.Fatalf("no policy %q", c.Policy)
			}
			if !known[c.Code] {
				t.Fatalf("%q is not a reason code", c.Code)
			}
			st := &netpolicy.State{Policy: p, Project: "triage", BodyLimit: c.State.BodyLimit, DeferConnect: c.State.DeferConnect}
			req := c.Request
			if name := c.State.Secrets; name != "" {
				def, ok := secretDefs[name]
				if !ok {
					t.Fatalf("no secrets %q", name)
				}
				st.Secrets = def.set(t)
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
