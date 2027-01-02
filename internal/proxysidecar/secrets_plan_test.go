package proxysidecar

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// A secret with no host list of its own has a rule for each host of the user's own entries
// of allow and of the agent's own hosts, with the port of the entry: a name, or a wildcard written as iron-proxy's glob.
// The golden file of the credentials above has no port in any rule, and did not change.
func TestConfigGoldenHeldSecrets(t *testing.T) {
	p := ConfigParams{
		InsideIP: netip.MustParseAddr("10.77.0.2"), Ports: DefaultPorts(),
		CACert: "/run/ccodolo/ca.crt", CAKey: "/run/ccodolo/ca.key", DecisionSocket: "/run/ccodolo/decision.sock",
		Swaps: []Swap{
			{Var: SwapVar(0), Placeholder: "PLACEHOLDER-gh-AAAABBBBCCCC", Hosts: []string{"github.com"}},
			{Var: SwapVar(1), Placeholder: "PLACEHOLDER-npm-GGGGHHHHIIII", Patterns: []netpolicy.Pattern{
				{Host: "registry.npmjs.org", Port: 443},
				{Host: "example.com", Wildcard: true, Port: 443},
				{Host: "api.example.org", Port: 8443},
				{Host: "api.anthropic.com", Port: 443}, // the agent's own host, after the user's
			}},
		},
	}
	b, err := BuildConfig(p).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "iron-proxy-held.json", b)
	for _, want := range []string{`"host": "*.example.com"`, `"ports": [`, `8443`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the config lacks %s", want)
		}
	}
}

func TestPlanSwapsHoldsEverySecretAndSwapsAtTheUsersAndTheAgentsHosts(t *testing.T) {
	pol, err := netpolicy.Build(netpolicy.Input{
		Agent: "claude", Unknown: "deny", Allow: []string{"github.com", "*.example.com", "plain.test:80"},
		Hosts:       netpolicy.AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}},
		Credentials: map[string][]string{"GH_TOKEN": {"github.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	secrets := []proxywire.SecretValue{
		{Name: "GH_TOKEN", Credential: true, Value: []byte("real-gh-0123456789"), Placeholder: []byte("placeholder-gh-ABCDEFGH")},
		{Name: "A_TOKEN", Value: []byte("real-a-0123456789"), Placeholder: []byte("placeholder-a-QWERTYUI")},
		{Name: "B_TOKEN", Value: []byte("real-b-0123456789"), Placeholder: []byte("placeholder-b-ZXCVBNMA")},
	}
	plan, err := planSwaps(&pol, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.wipe()
	if len(plan.swaps) != 3 || len(plan.env) != 3 {
		t.Fatalf("%d swaps, %d variables", len(plan.swaps), len(plan.env))
	}
	// The credential first, with its own hosts, and then the others with the patterns.
	if plan.swaps[0].Var != SwapVar(0) || len(plan.swaps[0].Hosts) != 1 || len(plan.swaps[0].Patterns) != 0 {
		t.Errorf("credential swap = %+v", plan.swaps[0])
	}
	for _, s := range plan.swaps[1:] {
		// The user's two entries (plain.test:80 gives none), and the agent's own host.
		if len(s.Hosts) != 0 || len(s.Patterns) != 3 {
			t.Errorf("held swap = %+v", s)
		}
		agentHost := false
		for _, p := range s.Patterns {
			if p.Host == "api.anthropic.com" {
				agentHost = true
			}
			if p.Port != 443 {
				t.Errorf("pattern %+v: a port other than 443", p)
			}
		}
		if !agentHost {
			t.Errorf("held swap %+v has no pattern for the agent's own host", s)
		}
	}
	if !strings.HasPrefix(plan.env[1], SwapVar(1)+"=real-a-") || !strings.HasPrefix(plan.env[2], SwapVar(2)+"=real-b-") {
		t.Error("the variables of iron-proxy are not in the order of the secrets")
	}
	if plan.set.Len() != 3 {
		t.Errorf("the set searches for %d secrets", plan.set.Len())
	}

	// With nowhere to swap (no entry of allow, and an agent with no hosts of its own), a held
	// secret has no entry, and is still searched for.
	none, _ := netpolicy.Build(netpolicy.Input{Agent: "codex", Unknown: "deny"})
	plan2, err := planSwaps(&none, secrets[1:])
	if err != nil {
		t.Fatal(err)
	}
	defer plan2.wipe()
	if len(plan2.swaps) != 0 || len(plan2.env) != 0 || plan2.set.Len() != 2 {
		t.Errorf("swaps %d, variables %d, searched %d", len(plan2.swaps), len(plan2.env), plan2.set.Len())
	}
}
