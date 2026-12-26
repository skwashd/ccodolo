package extensions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// template.example/settings.json is meant for a project's .claude directory.
// The keys ccodolo manages go beside its own, whether connectors are off (the
// default) or on, and a second launch changes nothing.
func TestTemplateExampleSettingsSurvive(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "template.example", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(example, &want); err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]*config.Config{
		"default":         {},
		"mcp and plugins": {MCP: []string{}, Plugins: []string{}},
		"connectors on":   {AccountConnectors: connp(true)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.write(t, "project", ".claude/settings.json", string(example))
			l := f.plan(t, agent.Claude, cfg)
			apply(t, l)
			var got map[string]any
			if err := json.Unmarshal([]byte(f.read(t, ".claude/settings.json")), &got); err != nil {
				t.Fatal(err)
			}
			for k, v := range want {
				if !reflect.DeepEqual(got[k], v) {
					t.Errorf("%s = %v after the launch, want %v", k, got[k], v)
				}
			}
			if name == "default" && (got["disableClaudeAiConnectors"] != true || got["syncClaudeAiPlugins"] != false) {
				t.Errorf("connector settings missing: %v", got)
			}
			if again := f.plan(t, agent.Claude, cfg); len(again.Changes) != 0 {
				t.Errorf("a second launch still changes %v", again.Changes)
			}
		})
	}
}

// One plugins list holds names in the form of several agents. Each agent
// gets the ones it has installed, and the notice names the others.
func TestOnePluginsListServesEveryAgent(t *testing.T) {
	list := []string{"p1@mk", "pkg-a"}
	for _, a := range []agent.Agent{agent.Claude, agent.Codex, agent.Copilot, agent.OpenCode} {
		t.Run(string(a), func(t *testing.T) {
			f := comboFixture(t)
			if err := os.Remove(filepath.Join(f.workdir, "opencode.jsonc")); err != nil {
				t.Fatal(err)
			}
			l := f.plan(t, a, &config.Config{Plugins: list})
			var all string
			for _, c := range l.Changes {
				all += string(c.Data)
			}
			all += strings.Join(l.Args, " ")
			notices := strings.Join(l.Notices, "\n")
			switch a {
			case agent.OpenCode:
				if slices.Contains(l.Args, "--pure") {
					t.Errorf("pkg-a is the only configured plugin and is listed: args = %v", l.Args)
				}
				if !strings.Contains(notices, "p1@mk") || strings.Contains(notices, "pkg-a") {
					t.Errorf("notices = %q", notices)
				}
			default:
				if !strings.Contains(notices, "pkg-a") || strings.Contains(notices, "p1@mk") {
					t.Errorf("notices = %q", notices)
				}
				if strings.Contains(all, "pkg-a") {
					t.Errorf("another agent's name reached the launch: %s", all)
				}
			}
			switch a {
			case agent.Claude:
				enabled, _ := settingsArg(t, l)["enabledPlugins"].(map[string]any)
				if !reflect.DeepEqual(enabled, map[string]any{"p1@mk": true, "p2@mk": false}) {
					t.Errorf("enabledPlugins = %v", enabled)
				}
			case agent.Codex:
				if !strings.Contains(all, `"p1@mk"`) || !strings.Contains(all, "enabled = false") {
					t.Errorf("codex launch = %s", all)
				}
			case agent.Copilot:
				if !slices.Contains(l.Args, "--plugin-dir=/home/coder/.copilot/installed-plugins/mk/p1") || strings.Contains(all, "mk/p2") {
					t.Errorf("args = %v", l.Args)
				}
			}
		})
	}
}

// An agent with no planner fails when mcp or plugins is set, and launches
// when neither is. Every agent has a planner now, so one is taken away.
func TestAgentWithNoPlannerFailsOnlyWhenAKeyIsSet(t *testing.T) {
	saved := planners[agent.Kiro]
	delete(planners, agent.Kiro)
	t.Cleanup(func() { planners[agent.Kiro] = saved })

	for name, cfg := range map[string]*config.Config{
		"mcp":          {MCP: []string{}},
		"mcp filled":   {MCP: []string{"local"}, MCPServers: servers()},
		"plugins":      {Plugins: []string{}},
		"plugins list": {Plugins: []string{"p@m"}},
	} {
		f := newFixture(t)
		if _, err := Plan(agent.Kiro, cfg, f.project, f.workdir); err == nil || !strings.Contains(err.Error(), "kiro cannot enforce") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	f := newFixture(t)
	l, err := Plan(agent.Kiro, &config.Config{}, f.project, f.workdir)
	if err != nil || len(l.Args)+len(l.Changes)+len(l.Env)+len(l.Mounts) != 0 {
		t.Errorf("neither key set: %+v, %v", l, err)
	}
}
