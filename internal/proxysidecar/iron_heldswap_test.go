package proxysidecar

// A secret that [secrets] fetched and that is not in [network.credentials] has no host list
// of its own. The proxy swaps its placeholder at the hosts that the user's own entries of
// allow name, over TLS, in a header. These tests run that against the real iron-proxy
// (CCODOLO_TEST_IRON_PROXY, which scripts/verify.sh proxy sets):
//
//	a rule with a host and a port: swapped there, not at another host or port,
//	  not over plain HTTP                                          TestIron_HeldSwapIsForItsHostAndPortOverTLSOnly
//	a wildcard rule: every depth, and the domain itself            TestIron_HeldSwapGlobReachesTheApexToo
//	the decision service in front sees the placeholder only        TestIron_HeldSwapServiceSeesThePlaceholder
//	the whole sidecar, with an entry of allow that is a wildcard   TestSidecar_HeldSecretAtAWildcardEntry
//	the agent's own host, as the policy gives it                  TestIron_HeldSwapAtTheAgentsOwnHost

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

var heldNames = []string{"up.test", "other.test", "z.wild.test", "wild.test", "a.b.wild.test", "localhost"}

// heldIron starts iron-proxy with one swap that has patterns, for the upstream that it
// starts first, since a pattern has the port that the upstream listens on.
func heldIron(t *testing.T, mk func(port int) []netpolicy.Pattern) (*iron, *fakeService, *upstream) {
	t.Helper()
	dir := shortDir(t)
	cert := makeUpstreamCert(t, dir, heldNames...)
	up := startUpstream(t, cert, nil)
	svc := &fakeService{decide: allowAll}
	swaps := []Swap{{Var: SwapVar(0), Placeholder: testHeldPH, Patterns: mk(up.port)}}
	e := startIron(t, svc, ironOpts{carved: loopback, swaps: swaps, env: []string{SwapVar(0) + "=" + testPassed}, sharedUp: &cert})
	return e, svc, up
}

func TestIron_HeldSwapIsForItsHostAndPortOverTLSOnly(t *testing.T) {
	var secondPort int
	e, _, up := heldIron(t, func(port int) []netpolicy.Pattern {
		return []netpolicy.Pattern{{Host: "up.test", Port: port}}
	})
	second := startUpstream(t, e.up, nil)
	secondPort = second.port
	auth := map[string]string{"Authorization": "Bearer " + testHeldPH}
	doWith(t, e.client(false), "GET", "https://up.test:"+strconv.Itoa(up.port)+"/", "listed", auth, "")
	doWith(t, e.client(false), "GET", "https://other.test:"+strconv.Itoa(up.port)+"/", "other-host", auth, "")
	doWith(t, e.client(false), "GET", "https://up.test:"+strconv.Itoa(secondPort)+"/", "other-port", auth, "")
	for id, want := range map[string]string{"listed": "Bearer " + testPassed, "other-host": "Bearer " + testHeldPH} {
		h, ok := up.byID(id)
		if !ok {
			t.Fatalf("%s: the server saw nothing", id)
		}
		if got := h.header.Get("Authorization"); got != want {
			t.Errorf("%s: the server got %q, want %q", id, got, want)
		}
	}
	h, ok := second.byID("other-port")
	if !ok {
		t.Fatal("other-port: the server saw nothing")
	}
	if got := h.header.Get("Authorization"); got != "Bearer "+testHeldPH {
		t.Errorf("a port that no rule has: the server got %q", got)
	}
	// Plain HTTP is never swapped, even for the host and port of a rule.
	plain := startPlainUpstream(t)
	e2, _, _ := heldIron(t, func(int) []netpolicy.Pattern { return []netpolicy.Pattern{{Host: "up.test", Port: plain.port}} })
	resp, _ := doWith(t, e2.plainClient(), "GET", "http://up.test:"+strconv.Itoa(plain.port)+"/", "plain", auth, "")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if h, _ := plain.byID("plain"); h.header.Get("Authorization") != "Bearer "+testHeldPH {
		t.Errorf("plain HTTP: the server got %q", h.header.Get("Authorization"))
	}
	// Only headers: the body, the path and the query keep the placeholder.
	doWith(t, e.client(false), "POST", "https://up.test:"+strconv.Itoa(up.port)+"/p/"+testHeldPH+"?k="+testHeldPH, "elsewhere", nil, "b="+testHeldPH)
	h, _ = up.byID("elsewhere")
	if strings.Contains(h.path+h.query, testPassed) || !strings.Contains(h.path, testHeldPH) || !strings.Contains(h.query, testHeldPH) {
		t.Errorf("a placeholder outside a header was swapped: %q %q", h.path, h.query)
	}
}

// iron-proxy reads "*.wild.test" as any subdomain at any depth and the domain itself. An entry of
// allow names only the subdomains, so the rule is wider by the domain, and the decision service,
// which runs first, refuses a placeholder at a host that no entry names. This test pins what
// iron-proxy does, which the docs say.
func TestIron_HeldSwapGlobReachesTheApexToo(t *testing.T) {
	e, _, up := heldIron(t, func(port int) []netpolicy.Pattern {
		return []netpolicy.Pattern{{Host: "wild.test", Wildcard: true, Port: port}}
	})
	auth := map[string]string{"Authorization": "Bearer " + testHeldPH}
	for _, host := range []string{"z.wild.test", "a.b.wild.test", "wild.test", "up.test"} {
		doWith(t, e.client(false), "GET", "https://"+host+":"+strconv.Itoa(up.port)+"/", host, auth, "")
	}
	want := map[string]string{
		"z.wild.test": "Bearer " + testPassed, "a.b.wild.test": "Bearer " + testPassed,
		"wild.test": "Bearer " + testPassed, "up.test": "Bearer " + testHeldPH,
	}
	for host, w := range want {
		h, ok := up.byID(host)
		if !ok {
			t.Fatalf("%s: the server saw nothing", host)
		}
		if got := h.header.Get("Authorization"); got != w {
			t.Errorf("%s: the server got %q, want %q", host, got, w)
		}
	}
}

func TestIron_HeldSwapServiceSeesThePlaceholder(t *testing.T) {
	e, svc, up := heldIron(t, func(port int) []netpolicy.Pattern { return []netpolicy.Pattern{{Host: "up.test", Port: port}} })
	doWith(t, e.client(false), "GET", "https://up.test:"+strconv.Itoa(up.port)+"/", "svc", map[string]string{"Authorization": "Bearer " + testHeldPH}, "")
	call, ok := svc.byID("svc")
	if !ok {
		t.Fatal("the service saw nothing")
	}
	if got := headerOf(call.headers, "Authorization"); got != "Bearer "+testHeldPH {
		t.Errorf("the service saw %q", got)
	}
	h, _ := up.byID("svc")
	if call.seq >= h.seq || h.header.Get("Authorization") != "Bearer "+testPassed {
		t.Errorf("the server got %q", h.header.Get("Authorization"))
	}
	for _, c := range svc.all() {
		for k, v := range c.headers {
			if strings.Contains(strings.Join(v, ","), testPassed) {
				t.Errorf("the service was given the real value in %s", k)
			}
		}
	}
}

// The whole sidecar, with the policy that a launch makes: an entry of allow that is a wildcard.
// The decision service lets the placeholder through at a subdomain at any depth. At the domain
// itself it refuses it as a likely leak, before iron-proxy's wider rule can act on it.
func TestSidecar_HeldSecretAtAWildcardEntry(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		return sidecarOpts{
			allow:   []string{"*.wild.test:" + p, "up.test:" + p},
			secrets: []proxywire.SecretValue{{Name: "NPM_TOKEN", Value: []byte(testPassed), Placeholder: []byte(testHeldPH)}},
		}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	auth := map[string]string{"Authorization": "Bearer " + testHeldPH}
	for _, tc := range []struct {
		host string
		code string
		seen string
	}{
		// The test's names lead to loopback, which a wildcard entry cannot reach, so a request
		// that the secrets check lets through is refused after it as a private address. That is
		// the proof here: it was not refused as a leak, and iron-proxy's own swap at a
		// wildcard is TestIron_HeldSwapGlobReachesTheApexToo.
		{"z.wild.test", "private_address", "-"},
		{"a.b.wild.test", "private_address", "-"},
		{"up.test", "", "Bearer " + testPassed},
		{"wild.test", "secret_leak", "-"},
		{"other.test", "secret_leak", "-"},
	} {
		resp, _ := doWith(t, c, "GET", "https://"+tc.host+":"+p+"/", tc.host, auth, "")
		if resp.Header.Get("X-Ccodolo-Denied") != tc.code {
			t.Errorf("%s: code %q, want %q", tc.host, resp.Header.Get("X-Ccodolo-Denied"), tc.code)
			continue
		}
		h, saw := up.byID(tc.host)
		switch {
		case tc.seen == "-" && saw:
			t.Errorf("%s: the server saw a refused request", tc.host)
		case tc.seen != "-" && (!saw || h.header.Get("Authorization") != tc.seen):
			t.Errorf("%s: the server got %q, want %q", tc.host, h.header.Get("Authorization"), tc.seen)
		}
	}
	if strings.Contains(s.log.String(), testPassed) {
		t.Error("the log holds the real value")
	}
}

// A reload cannot change iron-proxy's rules, so after one the decision service refuses a token at any
// host that the policy in force no longer covers, and the real value never reaches the server again.
// First a host that leaves allow (a held secret), then a net deny of the credential's own host.
func TestSidecar_AReloadNeverLeavesASecretWiderThanTheRules(t *testing.T) {
	var up *upstream
	var port string
	creds := map[string][]string{"GH_TOKEN": {"up.test"}}
	s := startSidecarWithUpstream(t, &up, func(p int) sidecarOpts {
		port = strconv.Itoa(p)
		return sidecarOpts{allow: []string{"up.test:" + port, "other.test:" + port}, credentials: creds, secrets: realSecrets()}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	c := s.client("https:"+port, false)
	held := map[string]string{"Authorization": "Bearer " + testHeldPH}
	cred := map[string]string{"Authorization": "Bearer " + testPH}

	doWith(t, c, "GET", "https://other.test:"+port+"/", "before", held, "")
	if h, ok := up.byID("before"); !ok || h.header.Get("Authorization") != "Bearer "+testPassed {
		t.Fatalf("as loaded the server got %q", h.header.Get("Authorization"))
	}

	// The host leaves allow.
	if _, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"up.test:" + port}, credentials: creds})); err != nil {
		t.Fatal(err)
	}
	resp, _ := doWith(t, c, "GET", "https://other.test:"+port+"/", "after", held, "")
	if resp.StatusCode != 403 {
		t.Errorf("after a reload that dropped the host: status %d", resp.StatusCode)
	}
	if _, saw := up.byID("after"); saw {
		t.Error("the server saw a request to a host that left allow")
	}

	// The credential's own host is denied.
	if _, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"up.test:" + port}, deny: []string{"up.test"}, credentials: creds})); err != nil {
		t.Fatal(err)
	}
	resp, _ = doWith(t, c, "GET", "https://up.test:"+port+"/", "denied", cred, "")
	if resp.StatusCode != 403 {
		t.Errorf("after a net deny of the credential's host: status %d", resp.StatusCode)
	}
	if _, saw := up.byID("denied"); saw {
		t.Error("the server saw a request to a denied host")
	}
	for _, h := range up.all() {
		if h.id != "before" && (strings.Contains(h.header.Get("Authorization"), testPassed) || strings.Contains(h.header.Get("Authorization"), testReal)) {
			t.Errorf("%s: the real value reached the server after the reload", h.id)
		}
	}
}

// The agent's own hosts join the swap of a held secret. The patterns come from the policy, as
// the launch makes them, and iron-proxy then swaps at the agent's host and at the user's, and at
// no other, not at an agent host that a credential owns, and not at the connector host. The patterns are for port 443, and the test upstream has another port, so the port
// is the upstream's. The decision service's side of this is the leak set (secrets_rules.json).
func TestIron_HeldSwapAtTheAgentsOwnHost(t *testing.T) {
	pol, err := netpolicy.Build(netpolicy.Input{
		Agent: "claude", Unknown: "deny", Allow: []string{"other.test"},
		// localhost is an agent host that a credential owns, and the connector host is not swapped at.
		Hosts:       netpolicy.AgentHosts{Observed: true, Always: []string{"up.test", "localhost"}, Connectors: []string{"wild.test"}},
		Connectors:  true,
		Credentials: map[string][]string{"OWNER_KEY": {"localhost"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	user, agent, _ := netpolicy.SwapPatternsBySource(&pol)
	if len(user) != 1 || user[0].Host != "other.test" || len(agent) != 1 || agent[0].Host != "up.test" || agent[0].Port != 443 {
		t.Fatalf("user %v, agent %v", user, agent)
	}
	all, _ := netpolicy.SwapPatterns(&pol)
	e, _, up := heldIron(t, func(port int) []netpolicy.Pattern {
		out := slices.Clone(all)
		for i := range out {
			out[i].Port = port
		}
		return out
	})
	auth := map[string]string{"Authorization": "Bearer " + testHeldPH}
	for _, host := range []string{"up.test", "other.test", "z.wild.test", "localhost", "wild.test"} {
		doWith(t, e.client(false), "GET", "https://"+host+":"+strconv.Itoa(up.port)+"/", host, auth, "")
	}
	// Only a header: the body, the path and the query at the agent's host keep the placeholder.
	doWith(t, e.client(false), "POST", "https://up.test:"+strconv.Itoa(up.port)+"/p/"+testHeldPH+"?k="+testHeldPH, "elsewhere", nil, "b="+testHeldPH)
	for host, want := range map[string]string{"up.test": "Bearer " + testPassed, "other.test": "Bearer " + testPassed, "z.wild.test": "Bearer " + testHeldPH, "localhost": "Bearer " + testHeldPH, "wild.test": "Bearer " + testHeldPH} {
		h, ok := up.byID(host)
		if !ok {
			t.Fatalf("%s: the server saw nothing", host)
		}
		if got := h.header.Get("Authorization"); got != want {
			t.Errorf("%s: the server got %q, want %q", host, got, want)
		}
	}
	h, _ := up.byID("elsewhere")
	if strings.Contains(h.path+h.query, testPassed) || !strings.Contains(h.path, testHeldPH) {
		t.Errorf("a placeholder outside a header was swapped at the agent's host: %q %q", h.path, h.query)
	}
}
