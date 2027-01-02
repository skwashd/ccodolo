package netpolicy_test

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

// goldenConfig is one config for every agent: presets, a wildcard, a port,
// tcp by name and by address, a deny that carves one host out of a preset, a
// credential, a judge, and a remote and a local MCP server.
func goldenConfig(a agent.Agent, connectors bool) *config.Config {
	cfg := &config.Config{
		Agent: string(a),
		MCP:   []string{"remote", "local", config.GitHubMCPServer},
		MCPServers: map[string]config.MCPServer{
			"remote": {URL: "https://mcp.example.com/mcp", BearerTokenEnv: "REMOTE_TOKEN"},
			"local":  {Command: "uvx", Args: []string{"docs-server"}},
		},
		Network: &config.NetworkConfig{
			Unknown:     "judge",
			Allow:       []string{"@github", "@npm", "docs.example.com", "api.example.com:8443", "*.example.org"},
			TCP:         []string{"primary.db.example.com:5432", "10.20.0.15:5432"},
			Deny:        []string{"codeload.github.com", "private.example.org"},
			Purpose:     "Triage and refine tickets.",
			Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}},
			Judge:       &config.NetworkJudge{URL: "http://host.docker.internal:8000"},
		},
	}
	if connectors {
		cfg.AccountConnectors = config.ConnectorsAll()
	}
	return cfg
}

// The policy for each agent, with and without account connectors, is a golden
// file. The wire format is read by the proxy sidecar and the decision service,
// so a change to it has to be seen.
func TestPolicyGolden(t *testing.T) {
	for _, a := range agent.All() {
		for _, connectors := range []bool{false, true} {
			name := "policy-" + string(a)
			if connectors {
				name += "-connectors"
			}
			t.Run(name, func(t *testing.T) {
				cfg := goldenConfig(a, connectors)
				if err := config.ValidateMerged(cfg); err != nil {
					t.Fatal(err)
				}
				in, err := cfg.NetworkInput()
				if err != nil {
					t.Fatal(err)
				}
				p, err := netpolicy.Build(in)
				if err != nil {
					t.Fatal(err)
				}
				got, err := p.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join("testdata", name+".golden")
				if *update {
					if err := os.WriteFile(path, got, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("%v (run with -update to create it)", err)
				}
				if string(got) != string(want) {
					t.Errorf("%s differs from the golden file; run with -update to accept.\n--- want\n%s\n--- got\n%s", path, want, got)
				}

				meta, _ := agent.Get(a)
				hasHost := func(h string) bool { return p.AllowsHost(h) }
				denied := func(h string) bool { return p.Denied(h, 443) }
				if !meta.Network.Observed {
					if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "not been observed") {
						t.Errorf("an agent that was not observed needs a warning: %v", p.Warnings)
					}
				} else if len(p.Warnings) != 0 {
					t.Errorf("warnings = %v", p.Warnings)
				}
				for _, h := range meta.Network.Always {
					if !hasHost(h) {
						t.Errorf("the policy lacks the agent host %s", h)
					}
				}
				for _, h := range meta.Network.Connectors {
					if hasHost(h) != connectors {
						t.Errorf("connector host %s present = %v with connectors = %v", h, hasHost(h), connectors)
					}
					if denied(h) == connectors {
						t.Errorf("connector host %s denied = %v with connectors = %v", h, denied(h), connectors)
					}
				}
				for _, h := range append(meta.Network.Undecided, meta.Network.Never...) {
					if !denied(h) && !hasHost(h) {
						continue
					}
					// The config allows @npm, so one undecided host is the user's.
					if h == "registry.npmjs.org" {
						if !hasHost(h) || denied(h) {
							t.Errorf("%s is in a preset the user allowed, so it stands", h)
						}
					} else if hasHost(h) || !denied(h) {
						t.Errorf("%s is refused for the agent", h)
					}
				}
				// A host that the user allows is theirs. The agent adds none of these.
				for _, h := range append(meta.Network.Undecided, meta.Network.Never...) {
					for _, r := range p.Allow {
						if r.Host == h && slices.Contains(r.Reasons, netpolicy.ReasonAgent) {
							t.Errorf("the host %s is undecided or never, and the agent must not add it", h)
						}
					}
				}
			})
		}
	}
}
