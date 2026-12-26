package extensions

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// golden compares what a launch produces with testdata/<name>.golden: the
// arguments, then each changed file's path and content, with the temporary
// directories replaced by <project> and <workdir>. Run with -update to
// rewrite them; a changed golden file belongs in the commit message.
func golden(t *testing.T, name string, f fixture, l Launch) {
	t.Helper()
	var b strings.Builder
	b.WriteString("args:\n")
	for _, a := range l.Args {
		fmt.Fprintf(&b, "  %s\n", a)
	}
	for _, k := range slices.Sorted(maps.Keys(l.Env)) {
		fmt.Fprintf(&b, "env: %s=%s\n", k, l.Env[k])
	}
	for _, c := range l.Changes {
		fmt.Fprintf(&b, "file %s (exists=%v removed=%v):\n%s", filepath.ToSlash(strings.TrimPrefix(c.Path, f.project)), c.Exists, c.Removed, c.Data)
	}
	for _, m := range l.Mounts {
		fmt.Fprintf(&b, "mount: %s -> %s (readonly=%v)\n", filepath.ToSlash(m.Host), m.Container, m.ReadOnly)
	}
	for _, s := range l.Files {
		fmt.Fprintf(&b, "static %s:\n%s", filepath.ToSlash(s.Path), s.Data)
	}
	for _, n := range l.Notices {
		fmt.Fprintf(&b, "notice: %s\n", n)
	}
	// Host paths are printed with forward slashes, so on Windows the
	// directories are replaced in that form too.
	got := strings.NewReplacer(
		"/workspace/"+filepath.Base(f.project)+"/"+filepath.Base(f.workdir), "/workspace/<project>/<workdir>",
		filepath.ToSlash(f.project), "<project>", filepath.ToSlash(f.workdir), "<workdir>",
		f.project, "<project>", f.workdir, "<workdir>",
	).Replace(b.String())
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the golden file; run with -update to accept.\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

func claudeCfg(mcp, plugins []string, conn *config.AccountConnectors) *config.Config {
	return &config.Config{Agent: "claude", MCP: mcp, Plugins: plugins, AccountConnectors: conn, MCPServers: servers()}
}

func TestClaudeNothingSetTurnsConnectorsOff(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Claude, &config.Config{})
	if len(l.Args) != 0 {
		t.Errorf("args = %v, want none", l.Args)
	}
	golden(t, "claude-default", f, l)
}

func TestClaudeMCPStrict(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local", "remote"}, nil, nil))
	// One token, so a prompt after it is not read as a file name.
	if !hasArg(l.Args, "--mcp-config=/home/coder/.claude/ccodolo-mcp.json") || !hasArg(l.Args, "--strict-mcp-config") {
		t.Errorf("args = %v", l.Args)
	}
	golden(t, "claude-mcp-strict", f, l)
}

func TestClaudeMCPEmptyIsStrictWithNoServers(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg([]string{}, nil, nil))
	if !hasArg(l.Args, "--strict-mcp-config") {
		t.Errorf("args = %v", l.Args)
	}
	golden(t, "claude-mcp-empty", f, l)
}

// With account connectors on, strict mode would block them, so servers are
// denied by name instead, and a listed name is never denied.
func TestClaudeConnectorsModeDeniesByName(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".claude.json", `{"mcpServers":{"user":{},"local":{}},"projects":{"/workspace/x":{"mcpServers":{"scoped":{}}}}}`)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"repo":{}}}`)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, connp(true)))
	if hasArg(l.Args, "--strict-mcp-config") {
		t.Errorf("strict mode would block the connectors: %v", l.Args)
	}
	var settings string
	for _, a := range l.Args {
		if s, ok := strings.CutPrefix(a, "--settings="); ok {
			settings = s
		}
	}
	var parsed struct {
		Denied []struct{ ServerName string } `json:"deniedMcpServers"`
	}
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		t.Fatalf("--settings %q: %v", settings, err)
	}
	var names []string
	for _, d := range parsed.Denied {
		names = append(names, d.ServerName)
	}
	if got := strings.Join(names, ","); got != "repo,scoped,user" {
		t.Errorf("denied = %s, want repo,scoped,user (local is listed)", got)
	}
	golden(t, "claude-mcp-connectors", f, l)
	// .claude.json is a bind-mounted single file: never touched.
	for _, c := range l.Changes {
		if strings.HasSuffix(c.Path, ".claude.json") {
			t.Errorf("planned a change to %s", c.Path)
		}
	}
}

func TestClaudeConnectorsOnLeavesFreshSettingsAlone(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Claude, &config.Config{AccountConnectors: connp(true)})
	if len(l.Changes) != 0 {
		t.Errorf("changes = %v, want none", l.Changes)
	}
}

// Turning the key back on undoes the earlier switch-off.
func TestClaudeConnectorsOnUndoesEarlierDefault(t *testing.T) {
	f := newFixture(t)
	apply(t, f.plan(t, agent.Claude, &config.Config{}))
	if s := f.read(t, ".claude/settings.json"); !strings.Contains(s, `"disableClaudeAiConnectors": true`) || !strings.Contains(s, `"syncClaudeAiPlugins": false`) {
		t.Fatalf("settings.json = %s", s)
	}
	apply(t, f.plan(t, agent.Claude, &config.Config{AccountConnectors: connp(true)}))
	s := f.read(t, ".claude/settings.json")
	if !strings.Contains(s, `"disableClaudeAiConnectors": false`) || !strings.Contains(s, `"syncClaudeAiPlugins": true`) {
		t.Errorf("settings.json = %s", s)
	}
}

func claudePluginFixture(t *testing.T) fixture {
	f := newFixture(t)
	f.write(t, "project", ".claude/plugins/installed_plugins.json", `{"version":2,"plugins":{"p1@mk":[{"scope":"user"}],"p2@mk":[{"scope":"user"}]}}`)
	f.write(t, "project", ".claude/settings.json", `{"enabledPlugins":{"p3@mk":true}}`)
	f.write(t, "repo", ".claude/settings.json", `{"enabledPlugins":{"repo1@mk":true}}`)
	f.write(t, "repo", ".claude/settings.local.json", `{"enabledPlugins":{"repo2@mk":false}}`)
	return f
}

func settingsArg(t *testing.T, l Launch) map[string]any {
	t.Helper()
	for _, a := range l.Args {
		if s, ok := strings.CutPrefix(a, "--settings="); ok {
			var m map[string]any
			if err := json.Unmarshal([]byte(s), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
	return nil
}

func TestClaudePluginsListedAndKnown(t *testing.T) {
	f := claudePluginFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg(nil, []string{"p1@mk", "repo1@mk", "typo@mk"}, nil))
	enabled, _ := settingsArg(t, l)["enabledPlugins"].(map[string]any)
	want := map[string]any{"p1@mk": true, "p2@mk": false, "p3@mk": false, "repo1@mk": true, "repo2@mk": false}
	if fmt.Sprint(enabled) != fmt.Sprint(want) {
		t.Errorf("enabledPlugins = %v, want %v", enabled, want)
	}
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], `"typo@mk"`) {
		t.Errorf("notices = %v", l.Notices)
	}
	if !hasArg(l.OwnFlags, "--settings") {
		t.Errorf("OwnFlags = %v", l.OwnFlags)
	}
	golden(t, "claude-plugins", f, l)
}

func TestClaudePluginsEmptyDisablesAllAndSync(t *testing.T) {
	f := claudePluginFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg(nil, []string{}, connp(true)))
	s := settingsArg(t, l)
	if s["syncClaudeAiPlugins"] != false {
		t.Errorf("settings = %v", s)
	}
	for n, v := range s["enabledPlugins"].(map[string]any) {
		if v != false {
			t.Errorf("%s = %v, want false", n, v)
		}
	}
}

func TestClaudeSyncedPlugin(t *testing.T) {
	f := claudePluginFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg(nil, []string{"notes@synced"}, nil))
	s := settingsArg(t, l)
	if s["enabledPlugins"].(map[string]any)["notes@synced"] != true {
		t.Errorf("settings = %v", s)
	}
	// With account_connectors off the project's settings.json says
	// syncClaudeAiPlugins = false, and nothing else turns it back on.
	if s["syncClaudeAiPlugins"] != true {
		t.Errorf("sync must be on for a listed synced plugin: %v", s)
	}
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "untested") {
		t.Errorf("notices = %v", l.Notices)
	}
}

// With account_connectors = true and mcp set, strict mode is not used, so
// the servers of the plugins that load keep loading, and the user is told.
func TestClaudeConnectorsModeNoticeForPluginServers(t *testing.T) {
	f := claudePluginFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, connp(true)))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "p1@mk") || !strings.Contains(l.Notices[0], "mcp does not limit") {
		t.Errorf("notices = %v", l.Notices)
	}
	// No notice when plugins is set (the user chose), when strict mode
	// blocks plugin servers, or when mcp is unset.
	for name, cfg := range map[string]*config.Config{
		"plugins set": claudeCfg([]string{"local"}, []string{"p1@mk"}, connp(true)),
		"strict mode": claudeCfg([]string{"local"}, nil, nil),
		"mcp unset":   claudeCfg(nil, nil, connp(true)),
	} {
		for _, n := range f.plan(t, agent.Claude, cfg).Notices {
			if strings.Contains(n, "load their own MCP servers") {
				t.Errorf("%s: notices = %v", name, n)
			}
		}
	}
}

func TestClaudePluginsAlongsideMCP(t *testing.T) {
	f := claudePluginFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local"}, []string{"p1@mk"}, nil))
	golden(t, "claude-mcp-and-plugins", f, l)
}

func TestClaudeSavedLoginWarning(t *testing.T) {
	f := newFixture(t)
	if l := f.plan(t, agent.Claude, &config.Config{}); len(l.Warnings) != 0 {
		t.Errorf("warnings = %v", l.Warnings)
	}
	f.write(t, "project", ".claude/.credentials.json", `{"claudeAiOauth":{}}`)
	l := f.plan(t, agent.Claude, &config.Config{})
	if len(l.Warnings) != 1 || !strings.Contains(l.Warnings[0], "setup-token") {
		t.Errorf("warnings = %v", l.Warnings)
	}
	if l := f.plan(t, agent.Claude, &config.Config{AccountConnectors: connp(true)}); len(l.Warnings) != 0 {
		t.Errorf("connectors on: warnings = %v", l.Warnings)
	}
}

func TestClaudeUnparsableFileNamesIt(t *testing.T) {
	for _, tc := range []struct {
		base, rel string
		cfg       *config.Config
	}{
		{"project", ".claude/settings.json", &config.Config{}},
		{"project", ".claude/ccodolo-mcp.json", claudeCfg([]string{}, nil, nil)},
		{"project", ".claude.json", claudeCfg([]string{}, nil, connp(true))},
		{"repo", ".mcp.json", claudeCfg([]string{}, nil, connp(true))},
		{"repo", ".claude/settings.local.json", claudeCfg(nil, []string{}, nil)},
	} {
		f := newFixture(t)
		f.write(t, tc.base, tc.rel, `{"token": "`+markerValue+`" nope`)
		_, err := Plan(agent.Claude, tc.cfg, f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), filepath.FromSlash(tc.rel)) {
			t.Errorf("%s: err = %v", tc.rel, err)
		}
		if err != nil && strings.Contains(err.Error(), markerValue) {
			t.Errorf("%s: the error quotes the file content: %v", tc.rel, err)
		}
	}
}

func TestClaudeServerRendering(t *testing.T) {
	got := claudeServer(servers()["remote"])
	b, _ := json.Marshal(got)
	want := `{"headers":{"Authorization":"Bearer ${GITHUB_TOKEN}","X-Api-Key":"${API_KEY}","X-Team":"core"},"type":"http","url":"https://mcp.example.com/mcp"}`
	if string(b) != want {
		t.Errorf("remote = %s\nwant %s", b, want)
	}
	b, _ = json.Marshal(claudeServer(servers()["local"]))
	want = `{"args":["example-server"],"command":"uvx","env":{"AWS_PROFILE":"${AWS_PROFILE}","MODE":"ro"},"type":"stdio"}`
	if string(b) != want {
		t.Errorf("local = %s\nwant %s", b, want)
	}
}

// A settings.json that starts with a byte order mark is read, as Claude Code
// reads it, and its other keys stay.
func TestClaudeSettingsWithAByteOrderMark(t *testing.T) {
	f := newFixture(t)
	path := f.write(t, "project", ".claude/settings.json", "\xef\xbb\xbf{\"model\": \"opus\"}\n")
	l := f.plan(t, agent.Claude, &config.Config{Agent: "claude"})
	if err := l.Apply(time.Now()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"model": "opus"`, `"disableClaudeAiConnectors": true`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("settings.json lacks %s:\n%s", want, data)
		}
	}
}
