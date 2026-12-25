package extensions

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

func antigravityCfg(mcp []string, srv map[string]config.MCPServer) *config.Config {
	return &config.Config{Agent: "antigravity", MCP: mcp, MCPServers: srv}
}

func plainServers() map[string]config.MCPServer {
	return map[string]config.MCPServer{
		"local":  {Command: "uvx", Args: []string{"example-server"}, Env: map[string]string{"MODE": "ro"}},
		"remote": {URL: "https://mcp.example.com/mcp", Headers: map[string]string{"X-Team": "core"}},
	}
}

func TestAntigravityMCP(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".gemini/config/mcp_config.json", `{"mcpServers":{"hand-added":{"command":"y"}},"other":1}`)
	f.write(t, "repo", ".agents/mcp_config.json", `{"mcpServers":{"repo-a":{"command":"x"}}}`)
	l := f.plan(t, agent.Antigravity, antigravityCfg([]string{"local", "remote"}, plainServers()))
	golden(t, "antigravity-mcp", f, l)
	if len(l.Changes) != 1 || len(l.Changes[0].Removed) != 1 {
		t.Errorf("changes = %+v", l.Changes)
	}
}

func TestAntigravityMCPInGitRepository(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".agents/mcp_config.json", `{"mcpServers":{"repo-a":{"command":"x"}}}`)
	golden(t, "antigravity-mcp-git", f, f.plan(t, agent.Antigravity, antigravityCfg([]string{}, plainServers())))
}

// A selected server that needs any variable stops the launch, naming the
// server and the variable's name.
func TestAntigravityRefusesVariables(t *testing.T) {
	for name, srv := range map[string]config.MCPServer{
		"env_vars":         {Command: "x", EnvVars: []string{"MY_VAR"}},
		"env_headers":      {URL: "https://x", EnvHeaders: map[string]string{"X-Key": "MY_VAR"}},
		"bearer_token_env": {URL: "https://x", BearerTokenEnv: "MY_VAR"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, err := Plan(agent.Antigravity, antigravityCfg([]string{"srv"}, map[string]config.MCPServer{"srv": srv}), f.project, f.workdir)
			if err == nil || !strings.Contains(err.Error(), `"srv"`) || !strings.Contains(err.Error(), "MY_VAR") {
				t.Errorf("err = %v", err)
			}
		})
	}
	// A server nobody selected is not checked.
	f := newFixture(t)
	cfg := antigravityCfg([]string{"local"}, map[string]config.MCPServer{"local": plainServers()["local"], "other": {URL: "https://x", BearerTokenEnv: "MY_VAR"}})
	if _, err := Plan(agent.Antigravity, cfg, f.project, f.workdir); err != nil {
		t.Error(err)
	}
}

func TestAntigravityRepositoryPluginServersStopTheLaunch(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".agents/plugins/theirs/mcp_config.json", `{}`)
	_, err := Plan(agent.Antigravity, antigravityCfg([]string{}, nil), f.project, f.workdir)
	if err == nil || !strings.Contains(err.Error(), "plugin") {
		t.Errorf("err = %v", err)
	}
	// A plugin with no servers, or no mcp, is fine.
	f = newFixture(t)
	f.write(t, "repo", ".agents/plugins/theirs/plugin.json", `{}`)
	if _, err := Plan(agent.Antigravity, antigravityCfg([]string{}, nil), f.project, f.workdir); err != nil {
		t.Error(err)
	}
}

func TestAntigravityServerFields(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Antigravity, antigravityCfg([]string{"local", "remote"}, plainServers()))
	data := string(l.Changes[0].Data)
	for _, want := range []string{`"serverUrl": "https://mcp.example.com/mcp"`, `"X-Team": "core"`, `"MODE": "ro"`} {
		if !strings.Contains(data, want) {
			t.Errorf("missing %s:\n%s", want, data)
		}
	}
	for _, bad := range []string{`"type"`, `"httpUrl"`, `"url"`} {
		if strings.Contains(data, bad) {
			t.Errorf("unexpected %s:\n%s", bad, data)
		}
	}
}
