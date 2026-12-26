package extensions

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

func codexCfg(mcp, plugins []string, conn *config.AccountConnectors) *config.Config {
	return &config.Config{Agent: "codex", MCP: mcp, Plugins: plugins, AccountConnectors: conn, MCPServers: servers()}
}

func TestCodexNothingSetTurnsAppsOff(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Codex, &config.Config{})
	golden(t, "codex-default", f, l)
	if len(l.Changes) != 0 {
		t.Errorf("changes = %v", l.Changes)
	}
}

func TestCodexMCP(t *testing.T) {
	f := newFixture(t)
	// A repository server of each kind, and one with a name that needs quoting.
	f.write(t, "repo", ".codex/config.toml", "[mcp_servers.repo-local]\ncommand = \"x\"\n\n[mcp_servers.repo-remote]\nurl = \"https://r.example.com\"\n\n[mcp_servers.\"a.b\"]\ncommand = \"x\"\n")
	// What the agent config holds that mcp does not list is replaced, and
	// other keys stay.
	f.write(t, "project", ".codex/config.toml", "# my notes\nmodel = \"gpt-5\"\n\n[mcp_servers.hand-added]\ncommand = \"y\"\n\n[tui]\nnotifications = true\n")
	l := f.plan(t, agent.Codex, codexCfg([]string{"local", "remote"}, nil, nil))
	golden(t, "codex-mcp", f, l)
	if len(l.Changes) != 1 || len(l.Changes[0].Removed) != 1 || l.Changes[0].Removed[0] != "hand-added" {
		t.Errorf("changes = %+v", l.Changes)
	}
}

func TestCodexMCPEmpty(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".codex/config.toml", "[mcp_servers.hand-added]\ncommand = \"y\"\n")
	l := f.plan(t, agent.Codex, codexCfg([]string{}, nil, nil))
	golden(t, "codex-mcp-empty", f, l)
}

// With mcp = [] on a project without a config file, nothing is created.
func TestCodexMCPEmptyNoFile(t *testing.T) {
	f := newFixture(t)
	if l := f.plan(t, agent.Codex, codexCfg([]string{}, nil, nil)); len(l.Changes) != 0 {
		t.Errorf("changes = %v", l.Changes)
	}
}

func TestCodexConnectorsOnKeepsApps(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Codex, codexCfg([]string{"local"}, nil, connp(true)))
	golden(t, "codex-mcp-connectors", f, l)
}

func TestCodexPluginsEmptyDisablesThem(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Codex, codexCfg(nil, []string{}, nil))
	golden(t, "codex-plugins-empty", f, l)
}

func TestCodexPlugins(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".codex/config.toml", "[plugins.\"p1@mk\"]\nenabled = true\n\n[plugins.\"p2@mk\"]\nenabled = true\nextra = \"kept\"\n\n[plugins.\"p3@mk\"]\nenabled = false\n")
	// p4 is installed but has no entry yet.
	f.write(t, "project", ".codex/plugins/cache/mk/p4/1.0.0/.mcp.json", "{}")
	f.write(t, "repo", ".codex/config.toml", "[plugins.\"p2@mk\"]\nenabled = true\n\n[plugins.\"p3@mk\"]\nenabled = false\n\n[plugins.\"p9@other\"]\nenabled = true\n")
	l := f.plan(t, agent.Codex, codexCfg(nil, []string{"p3@mk", "p4@mk", "nope@mk", "linear@openai-curated"}, nil))
	golden(t, "codex-plugins", f, l)
}

func TestCodexPluginsNoticeWhenMCPLimitedButPluginsAreNot(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".codex/config.toml", "[plugins.\"p1@mk\"]\nenabled = true\n")
	l := f.plan(t, agent.Codex, codexCfg([]string{"local"}, nil, nil))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "p1@mk") {
		t.Errorf("notices = %v", l.Notices)
	}
	if l := f.plan(t, agent.Codex, codexCfg([]string{"local"}, []string{"p1@mk"}, nil)); len(l.Notices) != 0 {
		t.Errorf("notices = %v", l.Notices)
	}
}

// A server the repository defines with the name of a listed one would
// replace it, so the launch stops and names the server and the file.
func TestCodexSameNameAsRepoServerStopsTheLaunch(t *testing.T) {
	f := newFixture(t)
	path := f.write(t, "repo", ".codex/config.toml", "[mcp_servers.local]\ncommand = \"x\"\n")
	_, err := Plan(agent.Codex, codexCfg([]string{"local"}, nil, nil), f.project, f.workdir)
	if err == nil || !strings.Contains(err.Error(), `"local"`) || !strings.Contains(err.Error(), path) {
		t.Errorf("err = %v", err)
	}
}

// A file that must be read and cannot be parsed is an error that names it
// and quotes nothing from it.
func TestCodexUnparsableFilesNameTheFileWithoutEchoing(t *testing.T) {
	const secret = "sk-secret-value-123"
	for _, base := range []string{"project", "repo"} {
		f := newFixture(t)
		path := f.write(t, base, ".codex/config.toml", "token = \""+secret+"\"\n[broken\n")
		_, err := Plan(agent.Codex, codexCfg([]string{"local"}, nil, nil), f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", base, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error echoes the file: %v", base, err)
		}
	}
	// Neither key set: nothing is read, nothing can fail.
	f := newFixture(t)
	f.write(t, "repo", ".codex/config.toml", "[broken\n")
	if _, err := Plan(agent.Codex, &config.Config{}, f.project, f.workdir); err != nil {
		t.Errorf("err = %v", err)
	}
}

// The names in the override come from a file in the repository. Whatever
// they hold, the value must stay one string in one key of one table.
func TestCodexDisableOverrideQuotesHostileNames(t *testing.T) {
	names := []string{
		`a"b`, `a.b`, `a b`, `a\b`, `a'b`, `a]b`, `a=b`, "é", `a#b`, `a,b}c`,
		"a\nb", "a\tb", "a\x00b", "a\x7fb", `"}` + "," + `"x"={command="evil",enabled=true}`, `\"`, `x"={}}, y={`,
	}
	repo := make(map[string]any)
	for _, n := range names {
		repo[n] = map[string]any{"command": "x"}
	}
	repo["remote"] = map[string]any{"url": "https://x"}
	got := codexDisableServers(append(names, "remote"), repo)

	var parsed map[string]map[string]map[string]any
	if _, err := toml.Decode(got, &parsed); err != nil {
		t.Fatalf("not valid TOML: %v\n%s", err, got)
	}
	servers := parsed["mcp_servers"]
	if len(servers) != len(names)+1 {
		t.Errorf("%d servers, want %d:\n%s", len(servers), len(names)+1, got)
	}
	for _, n := range names {
		s, ok := servers[n]
		if !ok || s["enabled"] != false || s["command"] != codexPlaceholderCommand || len(s) != 2 {
			t.Errorf("%q: %v", n, s)
		}
	}
	if s := servers["remote"]; s["url"] != codexPlaceholderURL || s["enabled"] != false || len(s) != 2 {
		t.Errorf("remote: %v", s)
	}
}

func TestCodexPluginOverrideQuotesHostileNames(t *testing.T) {
	hostile := `x"={enabled=true},"y@z`
	repo := map[string]any{"plugins": map[string]any{hostile: map[string]any{"enabled": true}}}
	args := codexRepoPluginArgs(repo, map[string]bool{}, nil)
	if len(args) != 2 {
		t.Fatalf("args = %v", args)
	}
	var parsed map[string]map[string]map[string]any
	if _, err := toml.Decode(args[1], &parsed); err != nil {
		t.Fatalf("%v\n%s", err, args[1])
	}
	if len(parsed["plugins"]) != 1 || parsed["plugins"][hostile]["enabled"] != false {
		t.Errorf("parsed = %v", parsed)
	}
}

// Servers go into config.toml with a credential as a variable name, never a
// value.
func TestCodexServerRendering(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Codex, codexCfg([]string{"local", "remote"}, nil, nil))
	var doc struct {
		MCPServers map[string]map[string]any `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(l.Changes[0].Data), &doc); err != nil {
		t.Fatal(err)
	}
	remote := doc.MCPServers["remote"]
	if remote["bearer_token_env_var"] != "GITHUB_TOKEN" || remote["url"] != "https://mcp.example.com/mcp" {
		t.Errorf("remote = %v", remote)
	}
	if h, _ := remote["env_http_headers"].(map[string]any); h["X-Api-Key"] != "API_KEY" {
		t.Errorf("env_http_headers = %v", remote["env_http_headers"])
	}
	if vars, _ := doc.MCPServers["local"]["env_vars"].([]any); len(vars) != 1 || vars[0] != "AWS_PROFILE" {
		t.Errorf("env_vars = %v", doc.MCPServers["local"]["env_vars"])
	}
}

// Only the working directory is mounted, and Codex reads nested configs only
// in the directories above its working directory, so a config in a
// subdirectory of the repository is not read.
func TestCodexIgnoresNestedRepoConfig(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", "sub/.codex/config.toml", "[mcp_servers.nested]\ncommand = \"x\"\n")
	l := f.plan(t, agent.Codex, codexCfg([]string{"local"}, nil, nil))
	if strings.Contains(strings.Join(l.Args, " "), "nested") {
		t.Errorf("args = %v", l.Args)
	}
}

// A plugin the repository's .codex/config.toml enables loads its servers
// too, so the notice names it, once, next to the project's own.
func TestCodexPluginsNoticeNamesRepositoryPlugins(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".codex/config.toml", "[plugins.\"p1@mk\"]\nenabled = true\n")
	f.write(t, "repo", ".codex/config.toml", "[plugins.\"p1@mk\"]\nenabled = true\n\n[plugins.\"p9@other\"]\nenabled = true\n\n[plugins.\"off@mk\"]\nenabled = false\n")
	l := f.plan(t, agent.Codex, codexCfg([]string{"local"}, nil, nil))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "codex plugins p1@mk, p9@other are enabled") || strings.Contains(l.Notices[0], "off@mk") {
		t.Errorf("notices = %v", l.Notices)
	}
	// Only the repository enables one.
	g := newFixture(t)
	g.write(t, "repo", ".codex/config.toml", "[plugins.\"p9@other\"]\nenabled = true\n")
	l = g.plan(t, agent.Codex, codexCfg([]string{"local"}, nil, nil))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "codex plugins p9@other are enabled") {
		t.Errorf("notices = %v", l.Notices)
	}
	// plugins set: no notice.
	if l := g.plan(t, agent.Codex, codexCfg([]string{"local"}, []string{"p9@other"}, nil)); len(l.Notices) != 0 {
		t.Errorf("notices = %v", l.Notices)
	}
}
