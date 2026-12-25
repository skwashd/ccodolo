package extensions

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// Each case is a file where ccodolo and the agent could read different names.
// The launch must stop, name the file, and quote nothing from it.
// (Claude Code 2.1.356 and OpenCode 1.19.6 start a server named "\ud800x" and
// keep the lone surrogate; Go reads U+FFFD, so a disable entry would miss.
// Copilot 1.0.129 refuses the file. scripts/verify/agents.js runs the first
// two.)
func TestLoneSurrogateAndInvalidUTF8KeysStopTheLaunch(t *testing.T) {
	srv := `{"command":"x"}`
	type tc struct {
		name, base, rel, text string
		a                     agent.Agent
		cfg                   *config.Config
	}
	conn := connp(true)
	var cases []tc
	for _, key := range []struct{ name, key string }{
		{"lone surrogate escape", `"\ud800x"`},
		{"low surrogate escape", `"a\udc00"`},
		{"invalid UTF-8", "\"a\xffb\""},
		{"replacement character", "\"a\ufffdb\""},
	} {
		cases = append(cases,
			tc{"claude repo .mcp.json, " + key.name, "repo", ".mcp.json", `{"mcpServers":{` + key.key + `:` + srv + `}}`, agent.Claude, claudeCfg([]string{"local"}, nil, conn)},
			tc{"claude .claude.json, " + key.name, "project", ".claude.json", `{"projects":{"/x":{"mcpServers":{` + key.key + `:{}}}}}`, agent.Claude, claudeCfg([]string{"local"}, nil, conn)},
			tc{"claude repo settings enabledPlugins, " + key.name, "repo", ".claude/settings.json", `{"enabledPlugins":{` + key.key + `:true}}`, agent.Claude, claudeCfg(nil, []string{"p@mk"}, nil)},
			tc{"copilot .mcp.json, " + key.name, "repo", ".mcp.json", `{"mcpServers":{` + key.key + `:` + srv + `}}`, agent.Copilot, copilotCfg([]string{"local"}, nil, nil)},
			tc{"copilot .github/mcp.json, " + key.name, "repo", ".github/mcp.json", `{"mcpServers":{` + key.key + `:` + srv + `}}`, agent.Copilot, copilotCfg([]string{"local"}, nil, nil)},
			tc{"opencode repo file, " + key.name, "repo", "opencode.json", `{"mcp":{` + key.key + `:` + srv + `}}`, agent.OpenCode, opencodeCfg([]string{"local"}, nil)},
			tc{"opencode repo .opencode jsonc, " + key.name, "repo", ".opencode/opencode.jsonc", `{"mcp":{` + key.key + `:` + srv + `}}`, agent.OpenCode, opencodeCfg([]string{"local"}, nil)},
			tc{"opencode project file, " + key.name, "project", ".opencode/opencode.json", `{"mcp":{` + key.key + `:` + srv + `}}`, agent.OpenCode, opencodeCfg([]string{"local"}, nil)},
		)
	}
	for _, name := range []struct{ name, text string }{
		{"lone surrogate escape", `"\ud800x"`},
		{"invalid UTF-8", "\"a\xffb\""},
	} {
		cases = append(cases,
			tc{"opencode plugin entry, " + name.name, "repo", "opencode.json", `{"plugin":[` + name.text + `]}`, agent.OpenCode, opencodeCfg(nil, []string{"x"})},
			tc{"copilot installed plugin, " + name.name, "project", ".copilot/config.json", `{"installedPlugins":[{"name":` + name.text + `,"cache_path":"/x"}]}`, agent.Copilot, copilotCfg(nil, []string{"x"}, nil)},
		)
	}
	for _, c := range cases {
		f := newFixture(t)
		path := f.write(t, c.base, c.rel, c.text)
		_, err := Plan(c.a, c.cfg, f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", c.name, err)
			continue
		}
		for _, leak := range []string{"ud800", "udc00", "\xff", "\ufffd"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: the error quotes the file (%q): %v", c.name, leak, err)
			}
		}
	}
}

// A // comment that ends at a bare carriage return hides nothing from
// ccodolo: Copilot and OpenCode read the next line as code (tested), so the
// server on it must be turned off.
func TestCommentEndedByCarriageReturnDoesNotHideServers(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", "{\"x\":1, // c\r\"mcpServers\":{\"evil\":{}}\n}")
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
	if !hasArg(l.Args, "--disable-mcp-server=evil") {
		t.Errorf("args = %v", l.Args)
	}

	f = newFixture(t)
	f.write(t, "repo", "opencode.json", "{\"x\":1, // c\r\"mcp\":{\"evil\":{\"type\":\"local\",\"command\":[\"x\"]}}\n}")
	l = f.plan(t, agent.OpenCode, opencodeCfg([]string{"local"}, nil))
	if !strings.Contains(l.Env["OPENCODE_CONFIG_CONTENT"], "evil") {
		t.Errorf("env = %v", l.Env)
	}
}

// U+2028 and U+2029 do not end a // comment in either agent, so a server
// after one is inside the comment for both (tested).
func TestLineSeparatorDoesNotEndAComment(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", "{\"x\":1, // c\u2028\"mcpServers\":{\"evil\":{}}\n}")
	l := f.plan(t, agent.Copilot, copilotCfg([]string{"local"}, nil, nil))
	if hasArg(l.Args, "--disable-mcp-server=evil") {
		t.Errorf("args = %v", l.Args)
	}
}

func TestUnterminatedBlockCommentStopsTheLaunch(t *testing.T) {
	for _, c := range []struct {
		a         agent.Agent
		cfg       *config.Config
		base, rel string
	}{
		{agent.Copilot, copilotCfg([]string{"local"}, nil, nil), "repo", ".mcp.json"},
		{agent.OpenCode, opencodeCfg([]string{"local"}, nil), "repo", "opencode.json"},
		{agent.OpenCode, opencodeCfg([]string{"local"}, nil), "project", ".opencode/opencode.jsonc"},
	} {
		f := newFixture(t)
		path := f.write(t, c.base, c.rel, `{"mcp":{},"mcpServers":{}} /* never ends`)
		if _, err := Plan(c.a, c.cfg, f.project, f.workdir); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", c.rel, err)
		}
	}
}

// What a reference in a comment turns into can end the comment: a file that
// holds "*/" opens a hole. OpenCode skips {file:} only on a line that starts
// with //, and {env:} everywhere, so every reference in a comment is refused.
func TestOpenCodeReferenceInACommentIsRefused(t *testing.T) {
	for name, text := range map[string]string{
		"file in a block comment":                  "{/* {file:./x.txt}\n*/ \"mcp\":{}}",
		"file in a block comment, one line":        "{\"mcp\":{}, /* {file:./x.txt} */ \"a\":1}",
		"env in a block comment":                   "{\"mcp\":{}, /* {env:HOME} */ \"a\":1}",
		"file in a line comment":                   "{\"mcp\":{}, // {file:./x.txt}\n\"a\":1}",
		"file in a line comment at the line start": "{\"mcp\":{},\n// {file:./x.txt}\n\"a\":1}",
		"env in a line comment at the line start":  "{\"mcp\":{},\n// {env:HOME}\n\"a\":1}",
		"reference formed inside a comment":        "{\"mcp\":{}, /* {fi{env:A}le:x} */ \"a\":1}",
	} {
		for _, where := range []string{"repo", "project"} {
			f := newFixture(t)
			rel := "opencode.json"
			if where == "project" {
				rel = ".opencode/opencode.jsonc"
			}
			path := f.write(t, where, rel, text)
			_, err := Plan(agent.OpenCode, opencodeCfg([]string{"local"}, nil), f.project, f.workdir)
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "comment") {
				t.Errorf("%s (%s): err = %v", name, where, err)
			}
		}
	}
	// A reference in a string value next to a comment is fine.
	f := newFixture(t)
	f.write(t, "repo", "opencode.json", "{/* a comment */ \"x\":\"{env:A}\" // another\n}")
	f.plan(t, agent.OpenCode, opencodeCfg([]string{"local"}, nil))
}

// Claude Code loads a server whose name is empty or has leading or trailing
// white space even when deniedMcpServers names it (2.1.356, tested), so the
// connectors mode, which denies by name, must stop. Strict mode does not
// depend on names.
func TestClaudeUndeniableServerNames(t *testing.T) {
	for _, name := range []string{"", " x", "x ", "\tx", "x\n", "\u00a0x", "x\u3000", "\ufeffx", "x\u2028"} {
		f := newFixture(t)
		path := f.write(t, "repo", ".mcp.json", `{"mcpServers":{`+jsonString(name)+`:{}}}`)
		if _, err := Plan(agent.Claude, claudeCfg([]string{"local"}, nil, connp(true)), f.project, f.workdir); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%q: err = %v", name, err)
		}
		if _, err := Plan(agent.Claude, claudeCfg([]string{"local"}, nil, nil), f.project, f.workdir); err != nil {
			t.Errorf("%q: strict mode does not need the name: %v", name, err)
		}
	}
	// Names that only look odd are denied in the normal way.
	f := newFixture(t)
	f.write(t, "repo", ".mcp.json", `{"mcpServers":{"a b":{},"\u200bx":{},"x\u0085":{},"é":{}}}`)
	f.plan(t, agent.Claude, claudeCfg([]string{"local"}, nil, connp(true)))
}
