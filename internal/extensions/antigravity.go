package extensions

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// antigravityWorkspaceMCP is the repository file Antigravity reads next to
// the project's own, and which the launch covers.
const antigravityWorkspaceMCP = ".agents/mcp_config.json"

// planAntigravity renders mcp for Antigravity. Documented, not tested
// against the real agent: it is not pinned and needs a login. The file
// format was checked with `antigravity mcp list` (1.6.4), which needs none.
//
//   - mcp: mcpServers in the project's .gemini/config/mcp_config.json (the
//     user level file, in the mounted .gemini directory) holds the selected
//     servers. The repository's .agents/mcp_config.json is covered (see
//     planCover). A repository plugin that ships an mcp_config.json stops
//     the launch.
//   - A server that needs a variable stops the launch: the docs show no way
//     to read a variable from the environment.
//   - plugins: no documented switch to limit plugins, so plugins stops the
//     launch.
//   - account_connectors: a list of names is not enforced, and gets a notice.
func planAntigravity(in *input) (Launch, error) {
	cfg := in.cfg
	var l Launch
	if cfg.Plugins != nil {
		return Launch{}, fmt.Errorf("antigravity has no documented way to limit plugins, so plugins cannot be enforced. Remove plugins from ccodolo.toml, or use an agent that supports it")
	}
	if namedConnectors(cfg) {
		l.Notices = append(l.Notices, "account_connectors lists names, which antigravity cannot enforce, so the list is not applied")
	}
	if cfg.MCP == nil {
		return l, nil
	}
	for _, name := range selectedServers(cfg) {
		if vars := serverVars(cfg.MCPServers[name]); len(vars) > 0 {
			return Launch{}, fmt.Errorf("mcp server %q needs the variable %s, and Antigravity's docs show no way to read a variable from the environment, so ccodolo cannot pass it. Use a server with no variable, or an agent that supports it", name, strings.Join(vars, ", "))
		}
	}
	if err := antigravityRepoChecks(in.workdir); err != nil {
		return Launch{}, err
	}

	servers := make(map[string]any)
	for _, name := range selectedServers(cfg) {
		servers[name] = antigravityServer(cfg.MCPServers[name])
	}
	if err := l.planJSON(filepath.Join(in.projectPath, ".gemini", "config", "mcp_config.json"), func(doc map[string]any) ([]string, error) {
		if _, has := doc["mcpServers"]; !has && len(servers) == 0 {
			return nil, nil
		}
		removed := removedKeys(doc["mcpServers"], servers)
		return removed, setKey(doc, "mcpServers", servers)
	}); err != nil {
		return Launch{}, err
	}

	cp, err := planCover(in, cover{rel: antigravityWorkspaceMCP, agent: "antigravity"})
	if err != nil {
		return Launch{}, err
	}
	cp.apply(&l)
	return l, nil
}

// antigravityRepoChecks stops the launch when a plugin in the repository's
// .agents/plugins ships an mcp_config.json: the docs say a plugin in that
// directory is active for the project, and a plugin's file adds servers.
func antigravityRepoChecks(workdir string) error {
	dir := filepath.Join(workdir, ".agents", "plugins")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		f := filepath.Join(dir, e.Name(), "mcp_config.json")
		if _, err := os.Lstat(f); err == nil {
			return fmt.Errorf("%s is a plugin in the repository that defines MCP servers, which mcp does not limit. Remove it, or remove mcp from ccodolo.toml", f)
		}
	}
	return nil
}

// serverVars returns the variable names a server reads, in field order.
func serverVars(s config.MCPServer) []string {
	vars := append([]string(nil), s.EnvVars...)
	for _, h := range sortedKeys(s.EnvHeaders) {
		vars = append(vars, s.EnvHeaders[h])
	}
	if s.BearerTokenEnv != "" {
		vars = append(vars, s.BearerTokenEnv)
	}
	return vars
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// antigravityServer renders one server: command, args and env for a local
// one, serverUrl and headers for a remote one. There is no type field.
func antigravityServer(s config.MCPServer) map[string]any {
	out := make(map[string]any)
	if s.Command != "" {
		out["command"] = s.Command
		if len(s.Args) > 0 {
			out["args"] = s.Args
		}
		if len(s.Env) > 0 {
			out["env"] = maps.Clone(s.Env)
		}
		return out
	}
	out["serverUrl"] = s.URL
	if len(s.Headers) > 0 {
		out["headers"] = maps.Clone(s.Headers)
	}
	return out
}
