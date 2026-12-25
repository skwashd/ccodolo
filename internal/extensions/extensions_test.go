package extensions

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// planError returns what the error for this agent and combination must
// contain, or "" when the launch is allowed. Kiro and Antigravity cannot limit
// plugins, and Antigravity refuses a server that needs a variable (both
// servers in the catalogue do).
func planError(a agent.Agent, c combo) string {
	switch {
	case a == agent.Claude && namedList(c.conn) && c.mcp == nil:
		return "mcp must be set"
	case (a == agent.Kiro || a == agent.Antigravity) && c.plugins != nil:
		return "plugins"
	case a == agent.Antigravity && len(c.mcp) > 0:
		return "needs the variable"
	}
	return ""
}

// An agent that cannot enforce a key stops the launch with an error that
// says which key and what to do, and launches when the key is not set.
func TestAgentsThatCannotEnforce(t *testing.T) {
	for _, a := range []agent.Agent{agent.Kiro, agent.Antigravity} {
		for _, plugins := range [][]string{{}, {"p1"}} {
			f := newFixture(t)
			_, err := Plan(a, &config.Config{Plugins: plugins}, f.project, f.workdir)
			if err == nil || !strings.Contains(err.Error(), string(a)) || !strings.Contains(err.Error(), "plugins") || !strings.Contains(err.Error(), "Remove plugins") {
				t.Errorf("%s with plugins %v: err = %v", a, plugins, err)
			}
		}
		f := newFixture(t)
		if _, err := Plan(a, &config.Config{}, f.project, f.workdir); err != nil {
			t.Errorf("%s with neither set: %v", a, err)
		}
	}
}

func TestPlanRejectsUndefinedServer(t *testing.T) {
	f := newFixture(t)
	_, err := Plan(agent.Claude, &config.Config{MCP: []string{"nope"}}, f.project, f.workdir)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("err = %v", err)
	}
}

// namedList reports whether account_connectors is a non-empty list.
func namedList(c *config.AccountConnectors) bool {
	return c.IsList() && len(c.Names) > 0
}

// combos is the table of mcp, plugins and account_connectors values.
type combo struct {
	name    string
	mcp     []string
	plugins []string
	conn    *config.AccountConnectors
}

func combos() []combo {
	var out []combo
	lists := []struct {
		name string
		mcp  []string
		plug []string
	}{{"missing", nil, nil}, {"empty", []string{}, []string{}}, {"filled", []string{"local", "remote"}, []string{"p1@mk"}}}
	conns := []struct {
		name string
		v    *config.AccountConnectors
	}{{"unset", nil}, {"off", connp(false)}, {"on", connp(true)}, {"names", config.ConnectorsList("HubSpot")}}
	for _, m := range lists {
		for _, p := range lists {
			for _, c := range conns {
				out = append(out, combo{fmt.Sprintf("mcp-%s/plugins-%s/connectors-%s", m.name, p.name, c.name), m.mcp, p.plug, c.v})
			}
		}
	}
	return out
}

func comboFixture(t *testing.T) fixture {
	f := newFixture(t)
	f.write(t, "project", ".claude/plugins/installed_plugins.json", `{"plugins":{"p1@mk":[{}],"p2@mk":[{}]}}`)
	f.write(t, "project", ".claude.json", `{"mcpServers":{"agent-server":{}}}`)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"repo-server":{}}}`)
	f.write(t, "project", ".codex/config.toml", "[mcp_servers.agent-server]\ncommand = \"x\"\n\n[plugins.\"p1@mk\"]\nenabled = true\n\n[plugins.\"p2@mk\"]\nenabled = true\n")
	f.write(t, "repo", ".codex/config.toml", "[mcp_servers.repo-server]\ncommand = \"x\"\n\n[plugins.\"p2@mk\"]\nenabled = true\n\n[plugins.\"p9@mk\"]\nenabled = true\n\n[apps._default]\nenabled = true\n\n[apps.connector_repo]\nenabled = true\n")
	f.write(t, "project", ".copilot/mcp-config.json", `{"mcpServers":{"agent-server":{"type":"local","command":"x"}}}`)
	f.write(t, "project", ".copilot/config.json", `{"installedPlugins":[{"name":"p1","marketplace":"mk","cache_path":"/home/coder/.copilot/installed-plugins/mk/p1"},{"name":"p2","marketplace":"mk","cache_path":"/home/coder/.copilot/installed-plugins/mk/p2"}]}`)
	f.write(t, "project", ".opencode/opencode.json", `{"mcp":{"agent-server":{"type":"local","command":["x"]}},"plugin":["pkg-a@1.0.0"]}`)
	// The saved connectors of each agent that reads names: claude and codex.
	if err := WriteConnectors(f.project, agent.Codex, []Connector{{Name: "HubSpot", ID: "connector_hubspot"}, {Name: "Other", ID: "connector_other"}}); err != nil {
		t.Fatal(err)
	}
	if err := WriteConnectors(f.project, agent.Claude, []Connector{{Name: "HubSpot", URL: "https://mcp.hubspot.com/anthropic"}, {Name: "Other", URL: "https://other.example/mcp"}}); err != nil {
		t.Fatal(err)
	}
	f.write(t, "repo", "opencode.jsonc", `{// repo
  "mcp":{"repo-server":{"type":"local","command":["x"]}},"plugin":["pkg-b"],}`)
	return f
}

// Every agent, with mcp and plugins missing, empty and filled, and
// connectors unset, off and on, gives the specified launch or the specified
// error.
func TestCombinations(t *testing.T) {
	for _, a := range agent.All() {
		for _, c := range combos() {
			t.Run(string(a)+"/"+c.name, func(t *testing.T) {
				f := comboFixture(t)
				cfg := &config.Config{Agent: string(a), MCP: c.mcp, Plugins: c.plugins, AccountConnectors: c.conn, MCPServers: servers()}
				l, err := Plan(a, cfg, f.project, f.workdir)
				on := c.conn.IsAll()

				if want := planError(a, c); want != "" {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("err = %v, want one containing %q", err, want)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}

				// Only claude and codex act on a list of names; for every other
				// agent it gives what false gives, plus one notice (none for opencode).
				if a != agent.Claude && a != agent.Codex && namedList(c.conn) {
					off, err := Plan(a, cfg2(cfg, connp(false)), f.project, f.workdir)
					if err != nil {
						t.Fatal(err)
					}
					withoutNote := l
					withoutNote.Notices = slices.DeleteFunc(slices.Clone(l.Notices), func(n string) bool { return strings.HasPrefix(n, "account_connectors lists names") })
					wantNote := a != agent.OpenCode
					if got := len(withoutNote.Notices) != len(l.Notices); got != wantNote {
						t.Errorf("list notice present = %v, want %v: %q", got, wantNote, l.Notices)
					}
					if len(l.Notices)-len(withoutNote.Notices) > 1 {
						t.Errorf("more than one list notice: %q", l.Notices)
					}
					if got, want := launchText(withoutNote), launchText(off); got != want {
						t.Errorf("names differ from off:\n%s\n--- off\n%s", got, want)
					}
				}

				switch a {
				case agent.Claude:
					checkClaude(t, l, c, on)
				case agent.Codex:
					checkCodex(t, l, c, on)
				case agent.Copilot:
					checkCopilot(t, l, c, on)
				case agent.OpenCode:
					checkOpenCode(t, l, c)
				case agent.Kiro, agent.Antigravity:
					checkMCPFile(t, a, l, c)
				}

				// Run it twice: writing the changes leaves nothing to change, and a
				// second write makes no backup (the first may: the fixture made some files).
				apply(t, l)
				first := len(backups(t, f.project))
				again := f.plan(t, a, cfg)
				if len(again.Changes) != 0 {
					t.Errorf("second Plan still has changes: %v", again.Changes)
				}
				apply(t, again)
				if b := backups(t, f.project); len(b) != first {
					t.Errorf("backups %v after a no-op, had %d", b, first)
				}
			})
		}
	}
}

func cfg2(cfg *config.Config, conn *config.AccountConnectors) *config.Config {
	c := *cfg
	c.AccountConnectors = conn
	return &c
}

// launchText is everything a Launch holds that a test can compare.
func launchText(l Launch) string {
	var b strings.Builder
	fmt.Fprintf(&b, "args %q\nenv %v\nmounts %v\nown %q\nneed %q\nreserved %q %q\nnotices %q\nwarnings %q\n", l.Args, l.Env, l.Mounts, l.OwnFlags, l.NeedVars, l.Reserved, l.ReservedPrefixes, l.Notices, l.Warnings)
	for _, c := range l.Changes {
		fmt.Fprintf(&b, "change %s %v %v\n%s\n", c.Path, c.Exists, c.Removed, c.Data)
	}
	for _, f := range l.Files {
		fmt.Fprintf(&b, "file %s\n%s\n", f.Path, f.Data)
	}
	return b.String()
}

func checkClaude(t *testing.T, l Launch, c combo, on bool) {
	t.Helper()
	named := namedList(c.conn)
	if named {
		// The allowlist is in the managed file, and strict mode and the
		// deny list are not used.
		if hasArg(l.Args, "--strict-mcp-config") {
			t.Errorf("names with strict mode: %v", l.Args)
		}
		if _, ok := settingsArg(t, l)["deniedMcpServers"]; ok {
			t.Errorf("names with a deny list in --settings")
		}
		m := managedFile(l)
		if m == nil || len(l.Mounts) != 1 || l.Mounts[0].Container != claudeManagedContainerPath || !l.Mounts[0].ReadOnly {
			t.Errorf("managed file %v, mounts %v", m, l.Mounts)
		}
		if m != nil && (!strings.Contains(string(m.Data), "\"serverUrl\": \"https://mcp.hubspot.com/anthropic\"") || strings.Contains(string(m.Data), "other.example")) {
			t.Errorf("managed file = %s", m.Data)
		}
		var settings *FileChange
		for i, ch := range l.Changes {
			if strings.HasSuffix(ch.Path, filepath.Join(".claude", "settings.json")) {
				settings = &l.Changes[i]
			}
		}
		if settings == nil || !strings.Contains(string(settings.Data), "\"disableClaudeAiConnectors\": false") {
			t.Errorf("settings.json change = %v", settings)
		}
		return
	}
	strict := hasArg(l.Args, "--strict-mcp-config")
	hasMCPConfig := hasArg(l.Args, "--mcp-config=/home/coder/.claude/ccodolo-mcp.json")
	if hasMCPConfig != (c.mcp != nil) {
		t.Errorf("--mcp-config present = %v with mcp = %v", hasMCPConfig, c.mcp)
	}
	if strict != (c.mcp != nil && !on) {
		t.Errorf("--strict-mcp-config present = %v, mcp = %v, connectors on = %v", strict, c.mcp, on)
	}
	s := settingsArg(t, l)
	_, denied := s["deniedMcpServers"]
	if denied != (c.mcp != nil && on) {
		t.Errorf("deniedMcpServers present = %v, mcp = %v, connectors on = %v", denied, c.mcp, on)
	}
	enabled, hasEnabled := s["enabledPlugins"].(map[string]any)
	if hasEnabled != (c.plugins != nil) {
		t.Errorf("enabledPlugins present = %v with plugins = %v", hasEnabled, c.plugins)
	}
	if c.plugins != nil && len(c.plugins) == 0 {
		for n, v := range enabled {
			if v != false {
				t.Errorf("plugins = []: %s = %v", n, v)
			}
		}
	}
	if len(c.plugins) > 0 && (enabled["p1@mk"] != true || enabled["p2@mk"] != false) {
		t.Errorf("enabledPlugins = %v", enabled)
	}
	// The default settings change is present when connectors are off.
	var settings *FileChange
	for i, ch := range l.Changes {
		if strings.HasSuffix(ch.Path, filepath.Join(".claude", "settings.json")) {
			settings = &l.Changes[i]
		}
	}
	if (settings != nil) != !on {
		t.Errorf("settings.json change present = %v, connectors on = %v", settings != nil, on)
	}
}

// A project that sets nothing differs from today only in the account
// connector settings.
func TestNothingSetOnlyTurnsConnectorsOff(t *testing.T) {
	for _, a := range agent.All() {
		f := newFixture(t)
		l := f.plan(t, a, &config.Config{})
		if len(l.Mounts) != 0 || len(l.Env) != 0 || len(l.Notices) != 0 || len(l.NeedVars) != 0 {
			t.Errorf("%s: %+v", a, l)
		}
		for _, c := range l.Changes {
			if a != agent.Claude || !strings.HasSuffix(c.Path, "settings.json") {
				t.Errorf("%s: unexpected change %s", a, c.Path)
			}
		}
		wantArgs := map[agent.Agent][]string{agent.Codex: {"--disable", "apps"}, agent.Copilot: {"--disable-builtin-mcps"}}[a]
		if !slices.Equal(l.Args, wantArgs) {
			t.Errorf("%s: args = %v, want %v", a, l.Args, wantArgs)
		}
	}
}

func TestCopilotConnectorArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"default", &config.Config{}, "--disable-builtin-mcps"},
		{"mcp empty", &config.Config{MCP: []string{}}, "--disable-builtin-mcps"},
		{"github alone", &config.Config{MCP: []string{config.GitHubMCPServer}}, "--disable-mcp-server githubiq"},
		{"on", &config.Config{AccountConnectors: connp(true)}, ""},
		{"on with github", &config.Config{AccountConnectors: connp(true), MCP: []string{config.GitHubMCPServer}}, ""},
	} {
		if got := strings.Join(copilotConnectorArgs(tc.cfg), " "); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A value in the environment, in passthrough_vars and in a secrets source
// reaches no file, backup, argument or message: Plan and Apply are given
// names only.
func TestMarkerSecretNeverWritten(t *testing.T) {
	for _, a := range agent.All() {
		for _, conn := range []*config.AccountConnectors{connp(false), config.ConnectorsList("HubSpot")} {
			if conn.IsList() && a != agent.Claude && a != agent.Codex {
				continue // only claude and codex act on names
			}
			name := string(a)
			if conn.IsList() {
				name += "-names"
			}
			testMarkerNeverWritten(t, a, name, conn)
		}
	}
}

func testMarkerNeverWritten(t *testing.T, a agent.Agent, name string, conn *config.AccountConnectors) {
	t.Run(name, func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", markerValue)
		t.Setenv("API_KEY", markerValue)
		t.Setenv("AWS_PROFILE", markerValue)
		t.Setenv("VAULT_TOKEN", markerValue) // supplied by a fake secrets source: ccodolo is given the name only
		f := comboFixture(t)
		cfg := &config.Config{
			Agent: string(a), AccountConnectors: conn,
			PassthroughVars: []string{"GITHUB_TOKEN", "API_KEY", "AWS_PROFILE"},
			MCPServers:      servers(),
		}
		cfg.MCPServers["vaulted"] = config.MCPServer{URL: "https://vault.example.com/mcp", BearerTokenEnv: "VAULT_TOKEN"}
		cfg.MCP, cfg.Plugins = []string{"local", "remote", "vaulted"}, []string{"p1@mk"}
		switch a {
		case agent.Kiro:
			cfg.Plugins = nil
		case agent.Antigravity:
			// It refuses a server that needs a variable, and plugins.
			cfg.MCP, cfg.Plugins = []string{}, nil
		}
		l := f.plan(t, a, cfg)
		switch {
		case conn.IsList() && a == agent.Claude && managedFile(l) == nil:
			t.Fatal("list mode wrote no managed file")
		case conn.IsList() && a == agent.Codex && !strings.Contains(strings.Join(l.Args, " "), "connector_hubspot"):
			t.Fatalf("list mode passed no apps override: %v", l.Args)
		}
		var out bytes.Buffer
		l.Out = &out
		if err := l.Apply(testNow); err != nil {
			t.Fatal(err)
		}
		// A second round with changed content makes a backup too.
		f.write(t, "project", ".claude/settings.json", `{"other": 1}`)
		l2 := f.plan(t, a, cfg)
		l2.Out = &out
		if err := l2.Apply(testNow); err != nil {
			t.Fatal(err)
		}

		vars, err := l.CheckVars(cfg, []string{"VAULT_TOKEN"}, func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(l.Args, "\n") + strings.Join(l2.Args, "\n") + out.String() + strings.Join(vars, "\n") + strings.Join(l.Notices, "\n") + strings.Join(l.Warnings, "\n") + fmt.Sprint(l.Env, l2.Env, l.Mounts)
		for _, dir := range []string{f.project, f.workdir} {
			err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(p)
				if bytes.Contains(data, []byte(markerValue)) {
					t.Errorf("%s holds the marker value", p)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(text, markerValue) {
			t.Errorf("an argument or message holds the marker value:\n%s", text)
		}
	})
}

func TestChangeMakesOneIdenticalBackupAndKeepsOtherKeys(t *testing.T) {
	f := newFixture(t)
	orig := `{"model":"opus","big":12345678901234567890,"ratio":1.10,"nested":{"a":[1,2,{"b":null}]},"mcpServers":{"hand-added":{"command":"x"}}}`
	path := f.write(t, "project", ".claude/ccodolo-mcp.json", orig)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, connp(true)))
	var out bytes.Buffer
	l.Out = &out
	if err := l.Apply(testNow); err != nil {
		t.Fatal(err)
	}

	bs := backups(t, filepath.Join(f.project, ".claude"))
	if len(bs) != 1 || filepath.Base(bs[0]) != "ccodolo-mcp.json.bak.20261224050900" {
		t.Fatalf("backups = %v", bs)
	}
	if got, _ := os.ReadFile(bs[0]); string(got) != orig {
		t.Errorf("backup = %s, want an exact copy of the original", got)
	}
	now := f.read(t, ".claude/ccodolo-mcp.json")
	for _, want := range []string{`"model": "opus"`, `12345678901234567890`, `1.10`, `"b": null`, `"local"`} {
		if !strings.Contains(now, want) {
			t.Errorf("rewritten file lacks %s:\n%s", want, now)
		}
	}
	if strings.Contains(now, "hand-added") {
		t.Errorf("a hand-added server survived:\n%s", now)
	}
	if !strings.Contains(out.String(), path) || !strings.Contains(out.String(), "removed servers: hand-added") || !strings.Contains(out.String(), bs[0]) {
		t.Errorf("Apply printed %q", out.String())
	}
}

func TestNewFileHasNoBackup(t *testing.T) {
	f := newFixture(t)
	apply(t, f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, nil)))
	if b := backups(t, f.project); len(b) != 0 {
		t.Errorf("backups = %v", b)
	}
}

// A file the agent reformatted or reordered holds the same values, so it is
// left alone.
func TestReformattedFileIsNotAChange(t *testing.T) {
	f := newFixture(t)
	cfg := claudeCfg([]string{"remote"}, nil, nil)
	apply(t, f.plan(t, agent.Claude, cfg))
	for _, rel := range []string{".claude/ccodolo-mcp.json", ".claude/settings.json"} {
		var doc map[string]any
		data := f.read(t, rel)
		doc, _, err := readJSONObject(f.write(t, "project", rel, data))
		if err != nil {
			t.Fatal(err)
		}
		compact, _ := normalize(doc)
		b, _ := encodeJSON(compact)
		f.write(t, "project", rel, "\n\n"+strings.ReplaceAll(string(b), "  ", "\t"))
	}
	if l := f.plan(t, agent.Claude, cfg); len(l.Changes) != 0 {
		t.Errorf("changes = %v", l.Changes)
	}
}

// Repository servers go in arguments, never in a file, so launching the
// same project from two repositories rewrites nothing.
func TestAlternatingWorkdirsMakesNoBackup(t *testing.T) {
	f := newFixture(t)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, ".mcp.json"), []byte(`{"mcpServers":{"other-repo":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := claudeCfg([]string{"local"}, []string{"p1@mk"}, connp(true))
	for _, wd := range []string{f.workdir, other, f.workdir, other} {
		l, err := Plan(agent.Claude, cfg, f.project, wd)
		if err != nil {
			t.Fatal(err)
		}
		apply(t, l)
	}
	if b := backups(t, f.project); len(b) != 0 {
		t.Errorf("backups = %v", b)
	}
}

func TestApplyFailureLeavesOriginal(t *testing.T) {
	f := newFixture(t)
	path := f.write(t, "project", ".claude/settings.json", `{"a":1}`)
	l := f.plan(t, agent.Claude, &config.Config{})
	// A directory where the backup must go makes the backup impossible.
	if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o755) })
	l.Out = &bytes.Buffer{}
	if err := l.Apply(testNow); err == nil {
		if os.Geteuid() == 0 {
			t.Skip("root can write anywhere")
		}
		t.Skip("directory permissions are not enforced here")
	}
	if got := f.read(t, ".claude/settings.json"); got != `{"a":1}` {
		t.Errorf("settings.json = %s", got)
	}
}

func TestCheckUserArgs(t *testing.T) {
	f := claudePluginFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg(nil, []string{"p1@mk"}, nil))
	for _, a := range []string{"--settings", "--settings=x"} {
		if err := l.CheckUserArgs([]string{"-p", a}); err == nil || !strings.Contains(err.Error(), "--settings") {
			t.Errorf("%s: err = %v", a, err)
		}
	}
	// Without a flag of ccodolo's own, a user --settings is fine.
	plain := f.plan(t, agent.Claude, &config.Config{})
	if err := plain.CheckUserArgs([]string{"--settings", "x"}); err != nil {
		t.Errorf("err = %v", err)
	}
	// --mcp-config after -- adds to the list for this run.
	if err := l.CheckUserArgs([]string{"--mcp-config", "x.json", "--plugin-dir", "d"}); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestCheckVars(t *testing.T) {
	l := Launch{
		Env:              map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"},
		Reserved:         []string{"OTHER"},
		ReservedPrefixes: []string{"GIT_CONFIG_"},
		NeedVars:         []string{"A_TOKEN", "B_TOKEN", "C_TOKEN", "D_TOKEN"},
	}
	cfg := &config.Config{
		Environment:     map[string]string{"A_TOKEN": "literal"},
		PassthroughVars: []string{"B_TOKEN", "C_TOKEN"},
	}
	warnings, err := l.CheckVars(cfg, []string{"D_TOKEN"}, func(n string) bool { return n == "B_TOKEN" })
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "C_TOKEN") {
		t.Errorf("warnings = %v, want one for C_TOKEN (passthrough, unset on the host)", warnings)
	}

	for _, tc := range []struct {
		name    string
		cfg     *config.Config
		secrets []string
		want    string
	}{
		{"secret clashes with Env", cfg, []string{"OPENCODE_CONFIG_CONTENT"}, "OPENCODE_CONFIG_CONTENT"},
		{"secret clashes with Reserved", cfg, []string{"OTHER"}, "OTHER"},
		{"secret clashes with prefix", cfg, []string{"GIT_CONFIG_COUNT"}, "GIT_CONFIG_COUNT"},
		{"passthrough clashes", &config.Config{PassthroughVars: []string{"OPENCODE_CONFIG_CONTENT"}}, nil, "passthrough_vars"},
		{"environment clashes", &config.Config{Environment: map[string]string{"OPENCODE_CONFIG_CONTENT": "x"}}, nil, "[environment]"},
	} {
		_, err := l.CheckVars(tc.cfg, tc.secrets, func(string) bool { return true })
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}

func TestConfigureCopiesInsteadOfChangingCfg(t *testing.T) {
	cfg := &config.Config{Environment: map[string]string{"A": "1"}, Volumes: []config.Volume{{Host: "/h", Container: "/c"}}}
	l := Launch{Env: map[string]string{"B": "2"}, Mounts: []config.Volume{{Host: "/x", Container: "/y", ReadOnly: true}}}
	got := l.Configure(cfg)
	if got.Environment["B"] != "2" || len(got.Volumes) != 2 {
		t.Errorf("got %+v", got)
	}
	if _, ok := cfg.Environment["B"]; ok || len(cfg.Volumes) != 1 {
		t.Errorf("cfg changed: %+v", cfg)
	}
}

func TestNeedVars(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Claude, claudeCfg([]string{"local", "remote"}, nil, nil))
	if got := strings.Join(l.NeedVars, ","); got != "API_KEY,AWS_PROFILE,GITHUB_TOKEN" {
		t.Errorf("NeedVars = %s", got)
	}
	if l := f.plan(t, agent.Claude, claudeCfg(nil, nil, nil)); len(l.NeedVars) != 0 {
		t.Errorf("mcp unset: NeedVars = %v", l.NeedVars)
	}
}

// checkCodex checks one cell of the combination table for Codex.
func checkCodex(t *testing.T, l Launch, c combo, on bool) {
	t.Helper()
	joined := strings.Join(l.Args, " ")
	named := namedList(c.conn)
	if got := strings.Contains(joined, "--disable apps"); got == (on || named) {
		t.Errorf("--disable apps present = %v, connectors on = %v, names = %v", got, on, named)
	}
	// The table holds HubSpot and Other, the repository sets _default and
	// connector_repo: a list turns on HubSpot and turns the other two off.
	const apps = `apps={_default={enabled=false},"connector_hubspot"={enabled=true},"connector_repo"={enabled=false}}`
	if got := strings.Contains(joined, apps); got != named {
		t.Errorf("apps override present = %v, names = %v: %v", got, named, l.Args)
	}
	if got := strings.Contains(joined, "apps={"); got != named {
		t.Errorf("an apps override is present = %v, names = %v: %v", got, named, l.Args)
	}
	if got := strings.Contains(joined, "--disable plugins"); got != (c.plugins != nil && len(c.plugins) == 0) {
		t.Errorf("--disable plugins present = %v, plugins = %v", got, c.plugins)
	}
	// The repository defines repo-server, so mcp blocks it by name.
	if got := strings.Contains(joined, `mcp_servers={"repo-server"={command="ccodolo-disabled",enabled=false}}`); got != (c.mcp != nil) {
		t.Errorf("repo server blocked = %v, mcp = %v: %v", got, c.mcp, l.Args)
	}
	// The repository sets p2@mk and p9@mk: an unlisted one is turned off with
	// -c. p2@mk is installed, p9@mk is not.
	if len(c.plugins) > 0 {
		if !strings.Contains(joined, `plugins={"p2@mk"={enabled=false},"p9@mk"={enabled=false}}`) {
			t.Errorf("repository plugins not overridden: %v", l.Args)
		}
	} else if strings.Contains(joined, "plugins={") {
		t.Errorf("plugins override with plugins = %v: %v", c.plugins, l.Args)
	}
}

// checkCopilot checks one cell of the combination table for Copilot.
func checkCopilot(t *testing.T, l Launch, c combo, on bool) {
	t.Helper()
	if got := hasArg(l.Args, "--disable-builtin-mcps"); got == on {
		t.Errorf("--disable-builtin-mcps present = %v, connectors on = %v", got, on)
	}
	// The repository defines repo-server in .mcp.json.
	if got := hasArg(l.Args, "--disable-mcp-server=repo-server"); got != (c.mcp != nil) {
		t.Errorf("repo server turned off = %v, mcp = %v: %v", got, c.mcp, l.Args)
	}
	if got := l.Env["COPILOT_PLUGIN_DIR_ONLY"] == "true"; got != (c.plugins != nil) {
		t.Errorf("COPILOT_PLUGIN_DIR_ONLY set = %v, plugins = %v", got, c.plugins)
	}
	if got := hasArg(l.Args, "--plugin-dir=/home/coder/.copilot/installed-plugins/mk/p1"); got != (len(c.plugins) > 0) {
		t.Errorf("--plugin-dir for p1 present = %v, plugins = %v", got, c.plugins)
	}
	if hasArg(l.Args, "--plugin-dir=/home/coder/.copilot/installed-plugins/mk/p2") {
		t.Errorf("p2 is not listed but is loaded: %v", l.Args)
	}
}

// checkOpenCode checks one cell of the combination table for OpenCode, which
// has no account connectors. The fixture configures plugins pkg-a (project)
// and pkg-b (repository), and the repository defines repo-server.
func checkOpenCode(t *testing.T, l Launch, c combo) {
	t.Helper()
	if got := hasArg(l.Args, "--pure"); got != (c.plugins != nil) {
		t.Errorf("--pure present = %v, plugins = %v", got, c.plugins)
	}
	content, set := l.Env["OPENCODE_CONFIG_CONTENT"]
	if set != (c.mcp != nil) {
		t.Errorf("OPENCODE_CONFIG_CONTENT set = %v, mcp = %v", set, c.mcp)
	}
	if set && content != `{"mcp":{"repo-server":{"enabled":false}}}` {
		t.Errorf("OPENCODE_CONFIG_CONTENT = %s", content)
	}
	if got := slices.Contains(l.Reserved, "OPENCODE_CONFIG_CONTENT"); got != (c.mcp != nil) {
		t.Errorf("OPENCODE_CONFIG_CONTENT reserved = %v, mcp = %v", got, c.mcp)
	}
}

// An image build takes minutes, and a running session may write the agent's
// files in that time. Apply starts from the file as it is then: what the
// session added stays, and what Plan found fine is checked again.
func TestApplyStartsFromTheFileAsItIsThen(t *testing.T) {
	cfg := claudeCfg([]string{"local"}, nil, nil)

	t.Run("a change Plan computed does not revert a key added since", func(t *testing.T) {
		f := newFixture(t)
		f.write(t, "project", ".claude/settings.json", `{"theme":"light"}`)
		l := f.plan(t, agent.Claude, cfg)
		if len(l.Changes) == 0 {
			t.Fatal("Plan found nothing to change")
		}
		f.write(t, "project", ".claude/settings.json", `{"theme":"light","model":"opus"}`)
		apply(t, l)
		got := f.read(t, ".claude/settings.json")
		if !strings.Contains(got, `"model": "opus"`) || !strings.Contains(got, "disableClaudeAiConnectors") {
			t.Errorf("settings.json = %s", got)
		}
	})

	t.Run("a file Plan found fine is fixed when it changed since", func(t *testing.T) {
		f := newFixture(t)
		apply(t, f.plan(t, agent.Claude, cfg))
		l := f.plan(t, agent.Claude, cfg)
		if len(l.Changes) != 0 {
			t.Fatalf("changes = %v", l.Changes)
		}
		// A session turns the connectors back on and adds a server by hand.
		f.write(t, "project", ".claude/settings.json", `{"disableClaudeAiConnectors":false,"syncClaudeAiPlugins":true}`)
		f.write(t, "project", ".claude/ccodolo-mcp.json", `{"mcpServers":{"hand-added":{"command":"x"}}}`)
		var out bytes.Buffer
		l.Out = &out
		if err := l.Apply(testNow); err != nil {
			t.Fatal(err)
		}
		if got := f.read(t, ".claude/settings.json"); !strings.Contains(got, `"disableClaudeAiConnectors": true`) {
			t.Errorf("settings.json = %s", got)
		}
		got := f.read(t, ".claude/ccodolo-mcp.json")
		if strings.Contains(got, "hand-added") || !strings.Contains(got, `"local"`) {
			t.Errorf("ccodolo-mcp.json = %s", got)
		}
		if !strings.Contains(out.String(), "removed servers: hand-added") {
			t.Errorf("Apply printed %q", out.String())
		}
		if len(backups(t, f.project)) != 2 {
			t.Errorf("backups = %v", backups(t, f.project))
		}
	})

	t.Run("a second launch changes nothing and makes no backup", func(t *testing.T) {
		f := newFixture(t)
		apply(t, f.plan(t, agent.Claude, cfg))
		apply(t, f.plan(t, agent.Claude, cfg))
		if b := backups(t, f.project); len(b) != 0 {
			t.Errorf("backups = %v", b)
		}
	})

	t.Run("a file that no longer parses stops Apply and nothing is written", func(t *testing.T) {
		f := newFixture(t)
		f.write(t, "project", ".claude/settings.json", `{"theme":"light"}`)
		l := f.plan(t, agent.Claude, cfg)
		broken := f.write(t, "project", ".claude/ccodolo-mcp.json", `{"mcpServers": {`)
		l.Out = &bytes.Buffer{}
		err := l.Apply(testNow)
		if err == nil || !strings.Contains(err.Error(), broken) {
			t.Fatalf("err = %v", err)
		}
		if got := f.read(t, ".claude/settings.json"); got != `{"theme":"light"}` {
			t.Errorf("settings.json was written: %s", got)
		}
		if b := backups(t, f.project); len(b) != 0 {
			t.Errorf("backups = %v", b)
		}
	})

	t.Run("Codex TOML too", func(t *testing.T) {
		f := newFixture(t)
		f.write(t, "project", ".codex/config.toml", "model = \"a\"\n")
		l := f.plan(t, agent.Codex, &config.Config{Agent: "codex", MCP: []string{"local"}, MCPServers: servers()})
		f.write(t, "project", ".codex/config.toml", "model = \"b\"\n")
		apply(t, l)
		got := f.read(t, ".codex/config.toml")
		if !strings.Contains(got, `model = "b"`) || !strings.Contains(got, "local") {
			t.Errorf("config.toml = %s", got)
		}
	})
}

// Plan still reports an unreadable file, so the error comes before the build.
func TestPlanStillReportsAnUnreadableFile(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".claude/settings.json", `{nope`)
	if _, err := Plan(agent.Claude, claudeCfg([]string{"local"}, nil, nil), f.project, f.workdir); err == nil {
		t.Error("want an error")
	}
}
