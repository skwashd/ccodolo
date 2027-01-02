package netpolicy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func base() Input {
	return Input{
		Agent: "claude", Unknown: "deny",
		Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com", "platform.claude.com"}, Connectors: []string{"mcp-proxy.anthropic.com"}},
	}
}

func hosts(rules []Rule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.pattern())
	}
	return out
}

func mustBuild(t *testing.T, in Input) Policy {
	t.Helper()
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// An empty allow with unknown = "deny" allows only the hosts of the agent.
func TestBuildEmptyAllowIsTheAgentOnly(t *testing.T) {
	p := mustBuild(t, base())
	if got := hosts(p.Allow); !slices.Equal(got, []string{"api.anthropic.com", "platform.claude.com"}) {
		t.Errorf("allow = %v", got)
	}
	if len(p.TCP) != 0 || len(p.Deny) != 1 || p.Deny[0].Host != "mcp-proxy.anthropic.com" || p.Judge != nil || p.Credentials != nil {
		t.Errorf("policy = %+v", p)
	}
	for _, r := range p.Allow {
		if !slices.Equal(r.Reasons, []string{"agent"}) {
			t.Errorf("reasons = %v", r.Reasons)
		}
	}
}

func TestBuildConnectorsAddTheirHost(t *testing.T) {
	in := base()
	in.Connectors = true
	if got := hosts(mustBuild(t, in).Allow); !slices.Contains(got, "mcp-proxy.anthropic.com") {
		t.Errorf("allow = %v", got)
	}
	in.Connectors = false
	if got := hosts(mustBuild(t, in).Allow); slices.Contains(got, "mcp-proxy.anthropic.com") {
		t.Errorf("allow = %v", got)
	}
}

func TestBuildReasons(t *testing.T) {
	in := base()
	in.Allow = []string{"@github", "@npm", "api.github.com", "docs.example.com", "api.anthropic.com"}
	in.MCPServers = []MCPServer{{Name: "remote", URL: "https://mcp.example.com/mcp"}, {Name: "local"}, {Name: "docs", URL: "https://docs.example.com/mcp"}}
	p := mustBuild(t, in)
	want := map[string][]string{
		"api.github.com":      {"@github", "allow"},
		"github.com":          {"@github"},
		"registry.npmjs.org":  {"@npm"},
		"docs.example.com":    {"allow", "mcp"},
		"mcp.example.com":     {"mcp"},
		"api.anthropic.com":   {"agent", "allow"},
		"platform.claude.com": {"agent"},
		"codeload.github.com": {"@github"},
	}
	got := map[string][]string{}
	for _, r := range p.Allow {
		got[r.Host] = r.Reasons
	}
	for h, w := range want {
		if !slices.Equal(got[h], w) {
			t.Errorf("%s reasons = %v, want %v", h, got[h], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("allow = %v", hosts(p.Allow))
	}
}

func TestBuildMCPRemoteHostAndPort(t *testing.T) {
	in := base()
	in.MCPServers = []MCPServer{
		{Name: "a", URL: "https://a.example.com:8443/x?token=abc"},
		{Name: "b", URL: "http://b.example.com:80/x"},
		{Name: "c", URL: "https://C.Example.com:443"},
		{Name: "ip", URL: "http://10.0.0.5:8080/mcp"},
		{Name: "num", URL: "http://2130706433/mcp"},
	}
	p := mustBuild(t, in)
	if got := hosts(p.Allow); !slices.Equal(got, []string{"a.example.com:8443", "api.anthropic.com", "b.example.com", "c.example.com", "platform.claude.com"}) {
		t.Errorf("allow = %v", got)
	}
	if len(p.Warnings) != 2 || !strings.Contains(p.Warnings[0], "mcp server ip") || !strings.Contains(p.Warnings[1], "mcp server num") {
		t.Errorf("warnings = %v", p.Warnings)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "token=abc") || strings.Contains(w, "10.0.0.5") {
			t.Errorf("warning shows a URL: %q", w)
		}
	}
	in.MCPServers = []MCPServer{{Name: "bad", URL: "ftp://x.example.com?token=s3cr3t"}}
	p = mustBuild(t, in)
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "mcp server bad") || strings.Contains(p.Warnings[0], "s3cr3t") {
		t.Errorf("a bad URL is a warning: %v", p.Warnings)
	}
}

// deny wins over allow, tcp, a preset member, and the agent and mcp hosts.
func TestBuildDenyWins(t *testing.T) {
	in := base()
	in.Allow = []string{"@github", "docs.example.com", "*.example.org", "x.example.net:8443", "keep.example.com"}
	in.TCP = []string{"db.example.com:5432", "10.20.0.15:5432", "10.20.0.16:5432", "other.example.com:6000"}
	in.Deny = []string{"github.com", "docs.example.com", "*.example.org", "db.example.com", "10.20.0.15", "other.example.com:6000", "x.example.net:443"}
	in.MCPServers = []MCPServer{{Name: "docs", URL: "https://docs.example.com/mcp"}}
	p := mustBuild(t, in)
	if got := hosts(p.Allow); !slices.Equal(got, []string{"api.anthropic.com", "api.github.com", "codeload.github.com", "keep.example.com", "platform.claude.com", "x.example.net:8443"}) {
		t.Errorf("allow = %v", got)
	}
	if len(p.TCP) != 1 || p.TCP[0].Host != "10.20.0.16" {
		t.Errorf("tcp = %v", p.TCP)
	}
	for _, c := range []struct {
		host string
		port int
		deny bool
	}{{"github.com", 443, true}, {"github.com", 22, true}, {"api.github.com", 443, false}, {"a.example.org", 443, true}, {"example.org", 443, false}, {"db.example.com", 5432, true}, {"x.example.net", 443, true}, {"x.example.net", 8443, false}} {
		if got := p.Denied(c.host, c.port); got != c.deny {
			t.Errorf("Denied(%s, %d) = %v", c.host, c.port, got)
		}
	}
	if _, ok := p.Allowed("github.com", 443); ok {
		t.Error("github.com is denied")
	}
	if p.AllowedTCP("10.20.0.15", 5432) || !p.AllowedTCP("10.20.0.16", 5432) {
		t.Error("tcp after deny")
	}
	// The one MCP host that deny removed gets a warning.
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "an MCP server in mcp uses") || !strings.Contains(p.Warnings[0], "docs.example.com") {
		t.Errorf("warnings = %v", p.Warnings)
	}
}

// A user's deny of the agent's own host wins, with a warning.
func TestBuildDenyOfAgentHostWarns(t *testing.T) {
	in := base()
	in.Deny = []string{"api.anthropic.com"}
	p := mustBuild(t, in)
	if got := hosts(p.Allow); !slices.Equal(got, []string{"platform.claude.com"}) {
		t.Errorf("allow = %v", got)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "you denied api.anthropic.com, which the agent claude needs") {
		t.Errorf("warnings = %v", p.Warnings)
	}
	// A wildcard deny that covers the host is the same.
	in.Deny = []string{"*.anthropic.com"}
	if p := mustBuild(t, in); len(p.Warnings) != 1 {
		t.Errorf("warnings = %v", p.Warnings)
	}
}

// A deny on one port leaves the host in allow, and Denied still refuses it.
func TestBuildDenyOnePortStaysInAllow(t *testing.T) {
	in := base()
	in.Allow = []string{"example.com"}
	in.Deny = []string{"example.com:443"}
	p := mustBuild(t, in)
	if !slices.Contains(hosts(p.Allow), "example.com") {
		t.Errorf("allow = %v", hosts(p.Allow))
	}
	if _, ok := p.Allowed("example.com", 443); ok {
		t.Error("port 443 is denied")
	}
	if _, ok := p.Allowed("example.com", 80); !ok {
		t.Error("port 80 is not denied")
	}
}

func TestBuildDenyPreset(t *testing.T) {
	in := base()
	in.Allow = []string{"@github", "@npm"}
	in.Deny = []string{"@github"}
	p := mustBuild(t, in)
	if got := hosts(p.Allow); !slices.Equal(got, []string{"api.anthropic.com", "platform.claude.com", "registry.npmjs.org"}) {
		t.Errorf("allow = %v", got)
	}
	if len(p.Deny) != 4 || !slices.Equal(p.Deny[0].Reasons, []string{"@github"}) {
		t.Errorf("deny = %+v", p.Deny)
	}
}

func TestBuildUnobservedAgentWarns(t *testing.T) {
	in := base()
	in.Agent, in.Hosts = "codex", AgentHosts{}
	p := mustBuild(t, in)
	if len(p.Allow) != 0 || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "codex") || !strings.Contains(p.Warnings[0], "not been observed") {
		t.Errorf("policy = %+v", p)
	}
}

func TestBuildCredentialsAndJudge(t *testing.T) {
	in := base()
	in.Unknown, in.Purpose = "judge", "Triage."
	in.Credentials = map[string][]string{"NPM_TOKEN": {"registry.npmjs.org"}, "GH_TOKEN": {"github.com", "API.github.com", "github.com"}}
	in.JudgeURL = "http://host.docker.internal:8000"
	p := mustBuild(t, in)
	if len(p.Credentials) != 2 || p.Credentials[0].Name != "GH_TOKEN" || !slices.Equal(p.Credentials[0].Hosts, []string{"api.github.com", "github.com"}) {
		t.Errorf("credentials = %+v", p.Credentials)
	}
	if p.Judge == nil || p.Judge.Threshold != DefaultJudgeThreshold || p.Judge.URL != in.JudgeURL {
		t.Errorf("judge = %+v", p.Judge)
	}
	in.JudgeThreshold = 0.5
	if mustBuild(t, in).Judge.Threshold != 0.5 {
		t.Error("threshold not used")
	}
	if p := mustBuild(t, base()); p.Judge != nil {
		t.Error("deny has no judge")
	}
}

func TestBuildRefusesBadInput(t *testing.T) {
	for name, mod := range map[string]func(*Input){
		"no unknown":     func(in *Input) { in.Unknown = "" },
		"bad unknown":    func(in *Input) { in.Unknown = "Deny" },
		"bad allow":      func(in *Input) { in.Allow = []string{"*.com"} },
		"bad tcp":        func(in *Input) { in.TCP = []string{"db.example.com"} },
		"bad deny":       func(in *Input) { in.Deny = []string{"https://x.example.com"} },
		"bad credential": func(in *Input) { in.Credentials = map[string][]string{"T": {"*.example.com"}} },
	} {
		in := base()
		mod(&in)
		if _, err := Build(in); err == nil {
			t.Errorf("%s: Build accepted it", name)
		}
	}
}

// The same input gives the same bytes, however the input is ordered, and the
// bytes read back to the same policy.
func TestBuildIsDeterministicAndReadsBack(t *testing.T) {
	a, b := base(), base()
	a.Allow = []string{"b.example.com", "@npm", "a.example.com", "*.z.example.org"}
	b.Allow = []string{"*.z.example.org", "a.example.com", "@npm", "b.example.com", "A.example.com."}
	a.TCP = []string{"db2.example.com:5432", "db1.example.com:5432", "10.0.0.5:99"}
	b.TCP = []string{"10.0.0.5:99", "db1.example.com:5432", "db2.example.com:5432"}
	a.Credentials = map[string][]string{"B": {"b.example.com"}, "A": {"a.example.com"}}
	b.Credentials = a.Credentials
	ja, err := mustBuild(t, a).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	jb, _ := mustBuild(t, b).Marshal()
	if string(ja) != string(jb) {
		t.Errorf("not deterministic:\n%s\n%s", ja, jb)
	}
	back, err := ParsePolicy(ja)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := back.Marshal()
	if string(again) != string(ja) {
		t.Errorf("round trip differs:\n%s\n%s", ja, again)
	}
	if !strings.Contains(string(ja), `"version": 1`) {
		t.Errorf("no version:\n%s", ja)
	}
}

func TestParsePolicyRefusesOtherVersionsAndFields(t *testing.T) {
	for _, in := range []string{`{"version": 2}`, `{}`, `{"version": 1, "surprise": true}`, `not json`} {
		if _, err := ParsePolicy([]byte(in)); err == nil {
			t.Errorf("ParsePolicy(%q) was accepted", in)
		}
	}
	var raw map[string]any
	data, _ := mustBuild(t, base()).Marshal()
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["warnings"]; ok {
		t.Error("warnings are not part of the wire format")
	}
}

func TestAllowsHost(t *testing.T) {
	in := base()
	in.Allow = []string{"example.com:8443", "*.example.org"}
	in.Deny = []string{"bad.example.org"}
	p := mustBuild(t, in)
	for h, want := range map[string]bool{"api.anthropic.com": true, "example.com": true, "a.example.org": true, "bad.example.org": false, "example.org": false, "other.com": false} {
		if got := p.AllowsHost(h); got != want {
			t.Errorf("AllowsHost(%s) = %v", h, got)
		}
	}
}

func hostsWith(in Input) Input {
	in.Hosts.Never = []string{"telemetry.example.net"}
	in.Hosts.Undecided = []string{"registry.npmjs.org", "downloads.claude.ai"}
	return in
}

// A host that the agent must never reach is refused whatever unknown is, and
// so is an undecided one, and the connector host when no connector is on.
func TestBuildRefusesNeverUndecidedAndConnectorHosts(t *testing.T) {
	for _, unknown := range []string{"deny", "allow", "judge"} {
		in := hostsWith(base())
		in.Unknown = unknown
		p := mustBuild(t, in)
		for _, h := range []string{"telemetry.example.net", "registry.npmjs.org", "downloads.claude.ai", "mcp-proxy.anthropic.com"} {
			if !p.Denied(h, 443) {
				t.Errorf("unknown = %s: %s is not denied", unknown, h)
			}
		}
		if len(p.Warnings) != 0 {
			t.Errorf("warnings = %v", p.Warnings)
		}
		in.Connectors = true
		if p := mustBuild(t, in); p.Denied("mcp-proxy.anthropic.com", 443) {
			t.Errorf("unknown = %s: the connector host is denied with a connector on", unknown)
		}
	}
}

// The user's own allow, an entry or a preset, lets an undecided host through.
// It does not let a never host through, and says so.
func TestBuildUserAllowAndRefusedAgentHosts(t *testing.T) {
	in := hostsWith(base())
	in.Allow = []string{"@npm", "downloads.claude.ai"}
	p := mustBuild(t, in)
	for _, h := range []string{"registry.npmjs.org", "downloads.claude.ai"} {
		if p.Denied(h, 443) || !p.AllowsHost(h) {
			t.Errorf("%s: the user allowed it, so it stands", h)
		}
	}
	in.Allow = []string{"telemetry.example.net", "x.anthropic.com"}
	in.Hosts.Never = append(in.Hosts.Never, "x.anthropic.com")
	p = mustBuild(t, in)
	if p.AllowsHost("telemetry.example.net") || !p.Denied("telemetry.example.net", 443) || p.AllowsHost("x.anthropic.com") {
		t.Error("a never host stays denied")
	}
	if len(p.Warnings) < 2 || !strings.Contains(p.Warnings[0], "you allowed") || !strings.Contains(p.Warnings[0], "never needs it") {
		t.Errorf("warnings = %v", p.Warnings)
	}
	// The connector host, with no connector, is the same as never.
	in = hostsWith(base())
	in.Allow = []string{"mcp-proxy.anthropic.com"}
	p = mustBuild(t, in)
	if p.AllowsHost("mcp-proxy.anthropic.com") || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "account connectors") {
		t.Errorf("connector host: %v", p.Warnings)
	}
	// A server in mcp is the user naming the host, too.
	in = hostsWith(base())
	in.MCPServers = []MCPServer{{Name: "m", URL: "https://downloads.claude.ai/mcp"}}
	if p := mustBuild(t, in); p.Denied("downloads.claude.ai", 443) {
		t.Error("an mcp server host stands")
	}
}

// A url that gives no host is a warning that names the server and not the
// URL, and the other servers still count.
func TestBuildMCPURLWithoutHostIsAWarning(t *testing.T) {
	in := base()
	in.MCPServers = []MCPServer{{Name: "a", URL: "$MCP_URL"}, {Name: "b", URL: "ftp://x.example.com/?k=s3cr3t"}, {Name: "c", URL: "https://c.example.com/x"}, {Name: "d", URL: "http://:80"}}
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 3 || !strings.Contains(p.Warnings[0], "mcp server a") || !strings.Contains(p.Warnings[1], "mcp server b") || !strings.Contains(p.Warnings[2], "mcp server d") {
		t.Errorf("warnings = %v", p.Warnings)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "MCP_URL") || strings.Contains(w, "s3cr3t") || !strings.Contains(w, "no allow rule") {
			t.Errorf("warning = %q", w)
		}
	}
	if !p.AllowsHost("c.example.com") {
		t.Error("the good server is allowed")
	}
}
