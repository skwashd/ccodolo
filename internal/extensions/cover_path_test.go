package extensions

import (
	"path/filepath"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
)

// The covers mount over a file below the container path where internal/docker
// mounts the working directory. The two must be built from the same path, or
// a cover would land on nothing.
func TestCoverTargetIsBelowTheDockerWorkspace(t *testing.T) {
	for _, tc := range []struct {
		agent agent.Agent
		rel   string
	}{{agent.Kiro, ".kiro/settings/mcp.json"}, {agent.Antigravity, ".agents/mcp_config.json"}} {
		project := filepath.Join(t.TempDir(), "projects", "myproj")
		f := fixture{project: project, workdir: filepath.Join(t.TempDir(), "my-repo")}
		f.write(t, "repo", tc.rel, `{"mcpServers":{"repo":{"command":"x"}}}`)
		cfg := &config.Config{MCP: []string{"local"}, MCPServers: map[string]config.MCPServer{"local": {Command: "x"}}}
		l := f.plan(t, tc.agent, cfg)
		if len(l.Mounts) == 0 {
			t.Fatalf("%s: no cover mount", tc.agent)
		}
		want := docker.WorkspacePath("myproj", f.workdir) + "/" + tc.rel
		found := false
		for _, m := range l.Mounts {
			if m.Container == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: cover mounts %+v, want one at %s", tc.agent, l.Mounts, want)
		}
	}
}
