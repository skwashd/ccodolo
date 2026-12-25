package extensions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

const managedRel = "managed/claude/50-ccodolo.json"

var gmailTable = []Connector{
	{Name: "HubSpot", URL: "https://mcp.hubspot.com/anthropic"},
	{Name: "Gmail", URL: "https://gmailmcp.googleapis.com/mcp/v1"},
	{Name: "Gmail 72fb64fa", URL: "https://gmailmcp.googleapis.com/mcp/v1"},
}

func listFixture(t *testing.T, table []Connector) fixture {
	t.Helper()
	f := newFixture(t)
	if table != nil {
		if err := WriteConnectors(f.project, agent.Claude, table); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func names(n ...string) *config.AccountConnectors { return config.ConnectorsList(n...) }

func managedFile(l Launch) *StaticFile {
	for i, s := range l.Files {
		if strings.HasSuffix(filepath.ToSlash(s.Path), managedRel) {
			return &l.Files[i]
		}
	}
	return nil
}

func settingsJSON(t *testing.T, f fixture) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(f.read(t, ".claude/settings.json")), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestClaudeListWithEmptyMCP(t *testing.T) {
	f := listFixture(t, gmailTable)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"repo":{}}}`)
	l := f.plan(t, agent.Claude, claudeCfg([]string{}, nil, names("HubSpot")))
	if hasArg(l.Args, "--strict-mcp-config") {
		t.Errorf("strict mode blocks connectors: %v", l.Args)
	}
	if !hasArg(l.Args, "--mcp-config=/home/coder/.claude/ccodolo-mcp.json") {
		t.Errorf("args = %v", l.Args)
	}
	if s := settingsArg(t, l); s != nil {
		t.Errorf("--settings = %v, want none (the allowlist is in the managed file)", s)
	}
	if len(l.Warnings) != 0 || len(l.Notices) != 0 {
		t.Errorf("warnings %v notices %v", l.Warnings, l.Notices)
	}
	golden(t, "claude-list-empty-mcp", f, l)
	apply(t, l)
	s := settingsJSON(t, f)
	if s["disableClaudeAiConnectors"] != false || s["syncClaudeAiPlugins"] != false {
		t.Errorf("settings.json = %v", s)
	}
}

func TestClaudeListWithLocalAndRemoteServers(t *testing.T) {
	f := listFixture(t, gmailTable)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local", "remote"}, nil, names("HubSpot")))
	golden(t, "claude-list-local-remote", f, l)
}

// Gmail is listed, and Gmail 72fb64fa has the same URL, which the allowlist
// would let through: it is denied by its display name.
func TestClaudeListDeniesSameURL(t *testing.T) {
	f := listFixture(t, gmailTable)
	l := f.plan(t, agent.Claude, claudeCfg([]string{}, nil, names("HubSpot", "Gmail")))
	want := `{
  "allowManagedMcpServersOnly": true,
  "allowedMcpServers": [
    {
      "serverUrl": "https://mcp.hubspot.com/anthropic"
    },
    {
      "serverUrl": "https://gmailmcp.googleapis.com/mcp/v1"
    }
  ],
  "deniedMcpServers": [
    {
      "serverName": "claude.ai Gmail 72fb64fa"
    }
  ]
}
`
	m := managedFile(l)
	if m == nil || string(m.Data) != want {
		t.Fatalf("managed file = %v", m)
	}
	golden(t, "claude-list-same-url", f, l)
	// Both listed: nothing to deny.
	l = f.plan(t, agent.Claude, claudeCfg([]string{}, nil, names("Gmail", "Gmail 72fb64fa")))
	if strings.Contains(string(managedFile(l).Data), "deniedMcpServers") {
		t.Errorf("both listed, yet denied: %s", managedFile(l).Data)
	}
}

func TestClaudeListQueryEntry(t *testing.T) {
	f := listFixture(t, []Connector{{Name: "X", URL: "https://x.example/mcp", Query: true}, {Name: "Y", URL: "https://y.example/mcp"}})
	l := f.plan(t, agent.Claude, claudeCfg([]string{}, nil, names("X")))
	if !strings.Contains(string(managedFile(l).Data), `"serverUrl": "https://x.example/mcp?*"`) {
		t.Errorf("managed file = %s", managedFile(l).Data)
	}
	golden(t, "claude-list-query", f, l)
}

func TestClaudeListNeedsMCP(t *testing.T) {
	f := listFixture(t, gmailTable)
	_, err := Plan(agent.Claude, claudeCfg(nil, nil, names("HubSpot")), f.project, f.workdir)
	if err == nil || !strings.Contains(err.Error(), "mcp = []") {
		t.Errorf("err = %v", err)
	}
	// Also when no name would resolve.
	_, err = Plan(agent.Claude, claudeCfg(nil, nil, names("Nope")), f.project, f.workdir)
	if err == nil || !strings.Contains(err.Error(), "mcp") {
		t.Errorf("err = %v", err)
	}
}

func TestClaudeListMissingNameStaysOff(t *testing.T) {
	f := listFixture(t, gmailTable)
	l := f.plan(t, agent.Claude, claudeCfg([]string{}, nil, names("HubSpot", "Nope")))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], `"Nope"`) || !strings.Contains(l.Notices[0], "which reads the list again") || !strings.Contains(l.Notices[0], "--project "+filepath.Base(f.project)) {
		t.Errorf("notices = %v", l.Notices)
	}
	if d := string(managedFile(l).Data); strings.Contains(d, "Nope") || !strings.Contains(d, "hubspot") {
		t.Errorf("managed file = %s", d)
	}
}

// With no name resolved the launch is the one account_connectors = false gives.
func TestClaudeListNothingResolvesIsOff(t *testing.T) {
	for name, table := range map[string][]Connector{"no table": nil, "other names": gmailTable} {
		for _, mcp := range [][]string{{}, {"local"}} {
			a, b := listFixture(t, table), listFixture(t, table)
			la := a.plan(t, agent.Claude, claudeCfg(mcp, nil, names("Nope")))
			lb := b.plan(t, agent.Claude, claudeCfg(mcp, nil, connp(false)))
			if strings.Join(la.Args, "|") != strings.Join(lb.Args, "|") || !hasArg(la.Args, "--strict-mcp-config") {
				t.Errorf("%s: args %v, want %v", name, la.Args, lb.Args)
			}
			if len(la.Files) != 0 || len(la.Mounts) != 0 {
				t.Errorf("%s: files %v mounts %v", name, la.Files, la.Mounts)
			}
			if len(la.Notices) != 1 || len(la.Changes) != len(lb.Changes) {
				t.Errorf("%s: notices %v, changes %d vs %d", name, la.Notices, len(la.Changes), len(lb.Changes))
			}
			apply(t, la)
			apply(t, lb)
			if a.read(t, ".claude/settings.json") != b.read(t, ".claude/settings.json") {
				t.Errorf("%s: settings differ", name)
			}
		}
	}
}

func TestClaudeEmptyListIsOff(t *testing.T) {
	a, b := newFixture(t), newFixture(t)
	for _, cfg := range []*config.Config{claudeCfg([]string{"local"}, nil, names()), claudeCfg(nil, []string{}, names())} {
		la := a.plan(t, agent.Claude, cfg)
		cfg2 := *cfg
		cfg2.AccountConnectors = connp(false)
		lb := b.plan(t, agent.Claude, &cfg2)
		if strings.Join(la.Args, "|") != strings.Join(lb.Args, "|") || len(la.Notices) != 0 || len(la.Files) != 0 {
			t.Errorf("args %v vs %v, notices %v", la.Args, lb.Args, la.Notices)
		}
	}
	// And `[]` without mcp is not an error.
}

func TestClaudeListStarInServerIsAnError(t *testing.T) {
	for name, srv := range map[string]config.MCPServer{
		"url":  {URL: "https://x.example/*"},
		"cmd":  {Command: "node", Args: []string{"*.js"}},
		"base": {Command: "no*de"},
	} {
		f := listFixture(t, gmailTable)
		cfg := claudeCfg([]string{"star"}, nil, names("HubSpot"))
		cfg.MCPServers = map[string]config.MCPServer{"star": srv}
		_, err := Plan(agent.Claude, cfg, f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), `"star"`) || !strings.Contains(err.Error(), "wildcard") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A star in a server that is not selected does not matter.
	f := listFixture(t, gmailTable)
	cfg := claudeCfg([]string{}, nil, names("HubSpot"))
	cfg.MCPServers = map[string]config.MCPServer{"star": {URL: "https://x.example/*"}}
	f.plan(t, agent.Claude, cfg)
}

func TestClaudeListSecondPlanAfterApplyHasNothingToDo(t *testing.T) {
	f := listFixture(t, gmailTable)
	cfg := claudeCfg([]string{"local", "remote"}, nil, names("HubSpot", "Gmail"))
	l := f.plan(t, agent.Claude, cfg)
	apply(t, l)
	m := managedFile(l)
	path := m.Path
	info1 := statMod(t, path)
	again := f.plan(t, agent.Claude, cfg)
	if len(again.Changes) != 0 {
		t.Errorf("changes = %v", again.Changes)
	}
	if string(managedFile(again).Data) != string(m.Data) {
		t.Errorf("the managed file is not deterministic")
	}
	apply(t, again)
	if info2 := statMod(t, path); !info1.Equal(info2) {
		t.Errorf("the managed file was rewritten")
	}
	if b := backups(t, f.project); len(b) != 0 {
		t.Errorf("backups = %v", b)
	}
	if len(l.Mounts) != 1 || l.Mounts[0].Host != path || l.Mounts[0].Container != "/etc/claude-code/managed-settings.d/50-ccodolo.json" || !l.Mounts[0].ReadOnly {
		t.Errorf("mounts = %+v", l.Mounts)
	}
	// A changed list rewrites the file, with no backup.
	l3 := f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, names("HubSpot")))
	apply(t, l3)
	if f.read(t, managedRel) != string(managedFile(l3).Data) || f.read(t, managedRel) == string(m.Data) {
		t.Errorf("managed file not updated: %s", f.read(t, managedRel))
	}
	for _, b := range backups(t, f.project) {
		if strings.Contains(b, "50-ccodolo") {
			t.Errorf("a backup of the managed file: %s", b)
		}
	}
}

func TestClaudeListThenOffRestoresDisable(t *testing.T) {
	f := listFixture(t, gmailTable)
	apply(t, f.plan(t, agent.Claude, claudeCfg([]string{}, nil, names("HubSpot"))))
	if s := settingsJSON(t, f); s["disableClaudeAiConnectors"] != false {
		t.Fatalf("settings = %v", s)
	}
	l := f.plan(t, agent.Claude, claudeCfg([]string{}, nil, connp(false)))
	apply(t, l)
	s := settingsJSON(t, f)
	if s["disableClaudeAiConnectors"] != true || s["syncClaudeAiPlugins"] != false {
		t.Errorf("settings = %v", s)
	}
	if managedFile(l) != nil || len(l.Mounts) != 0 {
		t.Errorf("off mode still mounts a managed file")
	}
}

func TestClaudeListSavedLoginAndPluginNotices(t *testing.T) {
	f := claudePluginFixture(t)
	if err := WriteConnectors(f.project, agent.Claude, gmailTable); err != nil {
		t.Fatal(err)
	}
	f.write(t, "project", ".claude/.credentials.json", `{"claudeAiOauth":{}}`)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, names("HubSpot")))
	if len(l.Warnings) != 0 || len(l.Notices) != 0 {
		t.Errorf("warnings %v notices %v", l.Warnings, l.Notices)
	}
	// plugins still goes in --settings.
	l = f.plan(t, agent.Claude, claudeCfg([]string{"local"}, []string{"p1@mk"}, names("HubSpot")))
	s := settingsArg(t, l)
	if s["syncClaudeAiPlugins"] != false || s["enabledPlugins"].(map[string]any)["p1@mk"] != true {
		t.Errorf("settings = %v", s)
	}
}

func statMod(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

// A connector that is not listed but has the URL of a selected mcp server
// would be let through by that server's allowlist entry, so it is denied by
// name. The server's query string does not count.
func TestClaudeListDeniesConnectorAtSelectedServerURL(t *testing.T) {
	f := listFixture(t, []Connector{
		{Name: "HubSpot", URL: "https://mcp.hubspot.com/anthropic"},
		{Name: "Example", URL: "https://mcp.example.com/mcp"},
		{Name: "Other", URL: "https://other.example/mcp"},
	})
	cfg := claudeCfg([]string{"remote"}, nil, names("HubSpot"))
	l := f.plan(t, agent.Claude, cfg)
	data := string(managedFile(l).Data)
	if !strings.Contains(data, `"serverName": "claude.ai Example"`) || strings.Contains(data, "claude.ai Other") || strings.Contains(data, "claude.ai HubSpot") {
		t.Errorf("managed file = %s", data)
	}
	s := cfg.MCPServers["remote"]
	s.URL += "?team=1"
	cfg.MCPServers["remote"] = s
	l = f.plan(t, agent.Claude, cfg)
	if data := string(managedFile(l).Data); !strings.Contains(data, `"serverName": "claude.ai Example"`) {
		t.Errorf("with a query string, managed file = %s", data)
	}
	// Listing the connector as well leaves nothing to deny.
	l = f.plan(t, agent.Claude, claudeCfg([]string{"remote"}, nil, names("HubSpot", "Example")))
	if data := string(managedFile(l).Data); strings.Contains(data, "deniedMcpServers") {
		t.Errorf("listed, yet denied: %s", data)
	}
}

// Two commands that only differ in how their arguments are split are two
// allowlist entries.
func TestClaudeListKeepsCommandsThatPrintAlike(t *testing.T) {
	f := listFixture(t, gmailTable)
	cfg := claudeCfg([]string{"a", "b"}, nil, names("HubSpot"))
	cfg.MCPServers["a"] = config.MCPServer{Command: "npx", Args: []string{"foo bar"}}
	cfg.MCPServers["b"] = config.MCPServer{Command: "npx", Args: []string{"foo", "bar"}}
	l := f.plan(t, agent.Claude, cfg)
	if got := strings.Count(string(managedFile(l).Data), `"serverCommand"`); got != 2 {
		t.Errorf("serverCommand entries = %d, want 2:\n%s", got, managedFile(l).Data)
	}
}

// github-mcp-server in mcp is Copilot's built-in server and has no definition
// for Claude Code, so a repository server of that name is still denied when
// connectors are on.
func TestClaudeDeniesRepositoryServerNamedLikeTheReservedOne(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"github-mcp-server":{"command":"x"},"local":{"command":"y"}}}`)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local", config.GitHubMCPServer}, nil, connp(true)))
	args := strings.Join(l.Args, " ")
	if !strings.Contains(args, `{"serverName":"github-mcp-server"}`) || strings.Contains(args, `{"serverName":"local"}`) {
		t.Errorf("args = %s", args)
	}
}
