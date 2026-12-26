package extensions

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

func copilotCfg(mcp, plugins []string, conn *config.AccountConnectors) *config.Config {
	return &config.Config{Agent: "copilot", MCP: mcp, Plugins: plugins, AccountConnectors: conn, MCPServers: servers()}
}

const copilotPluginsJSON = `// This file is managed automatically.
{"installedPlugins":[
  {"name":"p1","marketplace":"mk","cache_path":"/home/coder/.copilot/installed-plugins/mk/p1"},
  {"name":"p2","marketplace":"mk","cache_path":"/home/coder/.copilot/installed-plugins/mk/p2"},
  {"name":"direct","marketplace":"","cache_path":"/home/coder/.copilot/installed-plugins/_direct/direct-1a2b"},
]}`

func TestCopilotNothingSetTurnsBuiltinsOff(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Copilot, &config.Config{})
	golden(t, "copilot-default", f, l)
	if len(l.Changes) != 0 || len(l.Env) != 0 {
		t.Errorf("launch = %+v", l)
	}
}

func TestCopilotMCP(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", "{\n  // a comment\n  \"mcpServers\": {\"repo-a\": {\"command\": \"x\"},},\n}")
	f.write(t, "repo", ".github/mcp.json", `{"mcpServers":{"repo-b":{"type":"http","url":"https://x"},"repo-a":{}}}`)
	// The agent's own file may hold comments, other keys and a server mcp does not list.
	f.write(t, "project", ".copilot/mcp-config.json", "{\n  // mine\n  \"mcpServers\": {\"hand-added\": {\"command\": \"y\"}},\n  \"other\": 1\n}")
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local", "remote"}, nil, nil))
	golden(t, "copilot-mcp", f, l)
	if len(l.Changes) != 1 || len(l.Changes[0].Removed) != 1 || l.Changes[0].Removed[0] != "hand-added" {
		t.Errorf("changes = %+v", l.Changes)
	}
}

func TestCopilotMCPEmpty(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"repo-a":{}}}`)
	golden(t, "copilot-mcp-empty", f, f.plan(t, agent.Copilot, copilotCfg([]string{}, nil, nil)))
}

func TestCopilotGitHubServerListedKeepsItOn(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Copilot, copilotCfg([]string{config.GitHubMCPServer, "local"}, nil, nil))
	golden(t, "copilot-mcp-github", f, l)
	if hasArg(l.Args, "--disable-builtin-mcps") {
		t.Errorf("args = %v", l.Args)
	}
}

func TestCopilotPlugins(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".copilot/config.json", copilotPluginsJSON)
	l := f.plan(t, agent.Copilot, copilotCfg(nil, []string{"p2@mk", "direct", "gone@mk"}, nil))
	golden(t, "copilot-plugins", f, l)
	if l.Env["COPILOT_PLUGIN_DIR_ONLY"] != "true" {
		t.Errorf("env = %v", l.Env)
	}
}

func TestCopilotPluginsEmpty(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".copilot/config.json", copilotPluginsJSON)
	l := f.plan(t, agent.Copilot, copilotCfg(nil, []string{}, nil))
	golden(t, "copilot-plugins-empty", f, l)
	if hasArg(l.Args, "--plugin-dir=/home/coder/.copilot/installed-plugins/mk/p1") {
		t.Errorf("args = %v", l.Args)
	}
}

func TestCopilotNoticeWhenMCPLimitedButPluginsAreNot(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".copilot/config.json", copilotPluginsJSON)
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "p1@mk") {
		t.Errorf("notices = %v", l.Notices)
	}
	if l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, []string{}, nil)); len(l.Notices) != 0 {
		t.Errorf("notices = %v", l.Notices)
	}
}

func TestCopilotSameNameAsRepoServerStopsTheLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
		mcp                 []string
		conn                *config.AccountConnectors
	}{
		{"mcp.json", ".mcp.json", `{"mcpServers":{"local":{}}}`, []string{"local"}, nil},
		{"github/mcp.json", ".github/mcp.json", `{"mcpServers":{"remote":{}}}`, []string{"local", "remote"}, nil},
		{"listed built-in", ".mcp.json", `{"mcpServers":{"github-mcp-server":{}}}`, []string{config.GitHubMCPServer}, nil},
		{"built-in kept by connectors", ".mcp.json", `{"mcpServers":{"githubiq":{}}}`, []string{"local"}, connp(true)},
	} {
		f := newFixture(t)
		path := f.write(t, "repo", tc.file, tc.content)
		_, err := Plan(agent.Copilot, copilotCfg(tc.mcp, nil, tc.conn), f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}

// Copilot matches --disable-mcp-server names case-insensitively but takes an
// exact match first, so a repository server whose name differs from a listed
// one only by case is turned off by its own name, and the launch continues.
// (Tested on 1.0.129: see scripts/verify/agents.js.)
func TestCopilotNameDifferingOnlyByCase(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"LOCAL":{}}}`)
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
	if !hasArg(l.Args, "--disable-mcp-server=LOCAL") || hasArg(l.Args, "--disable-mcp-server=local") {
		t.Errorf("args = %v", l.Args)
	}
}

// A name from a repository file is one argument, in the = form, so a name
// that starts with a dash is not read as a flag.
func TestCopilotHostileRepoNames(t *testing.T) {
	f := newFixture(t)
	names := []string{"--allow-all-urls", "-x", "a b", "a\nb", `a"b`, "é", "--plugin-dir=/etc"}
	var b strings.Builder
	for i, n := range names {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(jsonString(n) + `:{}`)
	}
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{`+b.String()+`}}`)
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
	for _, n := range names {
		if !hasArg(l.Args, "--disable-mcp-server="+n) {
			t.Errorf("no argument for %q in %q", n, l.Args)
		}
	}
	for _, a := range l.Args {
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--disable-mcp-server=") && a != "--disable-builtin-mcps" {
			t.Errorf("unexpected flag %q", a)
		}
	}
}

func TestCopilotNulInRepoNameStopsTheLaunch(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"a\u0000b":{}}}`)
	if _, err := Plan(agent.Copilot, copilotCfg([]string{"local"}, nil, nil), f.project, f.workdir); err == nil {
		t.Error("want an error")
	}
}

func TestCopilotEmptyRepoNameStopsTheLaunch(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"":{}}}`)
	if _, err := Plan(agent.Copilot, copilotCfg([]string{"local"}, nil, nil), f.project, f.workdir); err == nil {
		t.Error("want an error")
	}
}

func TestCopilotUnparsableFilesNameTheFileWithoutEchoing(t *testing.T) {
	const secret = "ghp_secretvalue123"
	for _, tc := range []struct {
		base, rel string
		cfg       *config.Config
	}{
		{"repo", ".mcp.json", copilotCfg([]string{"local"}, nil, nil)},
		{"repo", ".github/mcp.json", copilotCfg([]string{"local"}, nil, nil)},
		{"project", ".copilot/mcp-config.json", copilotCfg([]string{"local"}, nil, nil)},
		{"project", ".copilot/config.json", copilotCfg(nil, []string{}, nil)},
	} {
		f := newFixture(t)
		path := f.write(t, tc.base, tc.rel, `{"token": "`+secret+`" "broken"`)
		_, err := Plan(agent.Copilot, tc.cfg, f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", tc.rel, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error echoes the file: %v", tc.rel, err)
		}
	}
}

func TestCopilotServerRendering(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local", "remote"}, nil, nil))
	got := string(l.Changes[0].Data)
	for _, want := range []string{`"Authorization": "Bearer ${GITHUB_TOKEN}"`, `"X-Api-Key": "${API_KEY}"`, `"AWS_PROFILE": "${AWS_PROFILE}"`, `"MODE": "ro"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
}

// A list of names cannot be applied by Copilot: the built-in servers stay off
// as for false, with one notice. No notice for the other values.
func TestCopilotNamesGiveOneNotice(t *testing.T) {
	f := newFixture(t)
	off := f.plan(t, agent.Copilot, copilotCfg(nil, nil, connp(false)))
	l := f.plan(t, agent.Copilot, copilotCfg(nil, nil, config.ConnectorsList("HubSpot")))
	if got, want := strings.Join(l.Args, " "), strings.Join(off.Args, " "); got != want || want != "--disable-builtin-mcps" {
		t.Errorf("args = %q, off = %q", got, want)
	}
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "github-mcp-server to mcp") || len(l.Warnings) != 0 {
		t.Errorf("notices = %q, warnings = %q", l.Notices, l.Warnings)
	}
	for _, conn := range []*config.AccountConnectors{nil, connp(false), connp(true), config.ConnectorsList()} {
		if l := f.plan(t, agent.Copilot, copilotCfg(nil, nil, conn)); len(l.Notices) != 0 {
			t.Errorf("connectors %+v: notices = %q", conn, l.Notices)
		}
	}
}

// Copilot also loads the plugins that enabledPlugins turns on in its settings
// files (the form a marketplace install uses), so the notice names them. Each
// source is checked against the pinned CLI by hand: see copilotSettingsFiles.
func TestCopilotNoticeNamesEnabledPluginsFromEachSettingsFile(t *testing.T) {
	for _, tc := range []struct{ base, rel string }{
		{"project", ".copilot/settings.json"},
		{"repo", ".github/copilot/settings.json"},
		{"repo", ".github/copilot/settings.local.json"},
		{"repo", ".claude/settings.json"},
		{"repo", ".claude/settings.local.json"},
	} {
		f := newFixture(t)
		f.write(t, tc.base, tc.rel, "{\n  // comment\n  \"enabledPlugins\": {\"p5@mk\": true, \"off@mk\": false, \"str@mk\": \"true\"},\n}")
		l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
		if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "copilot plugins p5@mk are installed or enabled") || strings.Contains(l.Notices[0], "off@mk") || strings.Contains(l.Notices[0], "str@mk") {
			t.Errorf("%s: notices = %v", tc.rel, l.Notices)
		}
		// plugins set: no notice. mcp unset: no notice.
		if l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, []string{}, nil)); len(l.Notices) != 0 {
			t.Errorf("%s: plugins set: notices = %v", tc.rel, l.Notices)
		}
		if l := f.plan(t, agent.Copilot, copilotCfg(nil, nil, nil)); len(l.Notices) != 0 {
			t.Errorf("%s: mcp unset: notices = %v", tc.rel, l.Notices)
		}
	}
}

func TestCopilotNoticeJoinsInstalledAndEnabledPlugins(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".copilot/config.json", copilotPluginsJSON)
	f.write(t, "project", ".copilot/settings.json", `{"enabledPlugins":{"p1@mk":true,"p7@mk":true}}`)
	f.write(t, "repo", ".claude/settings.json", `{"enabledPlugins":{"p8@mk":true}}`)
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "copilot plugins direct, p1@mk, p2@mk, p7@mk, p8@mk are installed or enabled") {
		t.Errorf("notices = %v", l.Notices)
	}
}

// The agent's config.json and a wrong-typed value name nothing.
func TestCopilotNoticeIgnoresWhatCopilotDoesNotRead(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".copilot/config.json", `{"enabledPlugins":{"p5@mk":true}}`)
	f.write(t, "repo", ".claude/settings.json", `{"enabledPlugins":["p6@mk"]}`)
	if l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil)); len(l.Notices) != 0 {
		t.Errorf("notices = %v", l.Notices)
	}
}

func TestCopilotUnparsableSettingsFileNamesItWithoutEchoing(t *testing.T) {
	const secret = "ghp_secretvalue123"
	for _, tc := range []struct{ base, rel string }{
		{"project", ".copilot/settings.json"},
		{"repo", ".github/copilot/settings.json"},
		{"repo", ".claude/settings.local.json"},
	} {
		f := newFixture(t)
		path := f.write(t, tc.base, tc.rel, `{"token": "`+secret+`" "broken"`)
		_, err := Plan(agent.Copilot, copilotCfg([]string{"local"}, nil, nil), f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: err = %v", tc.rel, err)
		}
	}
}

// A project that sets neither mcp nor plugins launches whatever its
// config.json holds: the file is not read.
func TestCopilotNothingSetDoesNotReadConfigJSON(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".copilot/config.json", `{"installedPlugins": [`)
	if _, err := Plan(agent.Copilot, &config.Config{Agent: "copilot"}, f.project, f.workdir); err != nil {
		t.Errorf("nothing set: %v", err)
	}
	if _, err := Plan(agent.Copilot, &config.Config{Agent: "copilot", MCP: []string{}}, f.project, f.workdir); err == nil {
		t.Error("with mcp set the file must be read, and it does not parse")
	}
}
