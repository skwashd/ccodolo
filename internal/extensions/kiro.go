package extensions

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// kiroWorkspaceMCP is the repository file Kiro reads next to the project's
// own, and which the launch covers.
const kiroWorkspaceMCP = ".kiro/settings/mcp.json"

// planKiro renders mcp for Kiro. Documented, not tested: Kiro is not pinned
// and needs a login, so none of this has run against the real agent.
//
//   - mcp: mcpServers in the project's .kiro/settings/mcp.json (Kiro's user
//     level file, in the mounted .kiro directory) holds the selected
//     servers. Kiro keeps its default agent, which includes that file and
//     the repository's. The repository's file is covered (see planCover).
//     Other ways a repository can add servers stop the launch: see
//     kiroRepoChecks.
//   - plugins (powers): Kiro's documented switch for powers, includePowers,
//     exists only in a custom agent, which would replace the default one. So
//     plugins stops the launch.
//   - account_connectors: a list of names is not enforced, and gets a notice.
func planKiro(in *input) (Launch, error) {
	cfg := in.cfg
	var l Launch
	if cfg.Plugins != nil {
		return Launch{}, fmt.Errorf("kiro cannot limit powers, so plugins cannot be enforced: Kiro's switch for them (includePowers) exists only in a custom agent, which would replace its default agent. Remove plugins from ccodolo.toml, or use an agent that supports it")
	}
	if namedConnectors(cfg) {
		l.Notices = append(l.Notices, "account_connectors lists names, which kiro cannot enforce, so the list is not applied")
	}
	if cfg.MCP == nil {
		return l, nil
	}
	if err := kiroRepoChecks(in.workdir); err != nil {
		return Launch{}, err
	}
	if err := kiroProjectChecks(in.projectPath); err != nil {
		return Launch{}, err
	}

	servers := make(map[string]any)
	for _, name := range selectedServers(cfg) {
		servers[name] = kiroServer(cfg.MCPServers[name])
	}
	if err := l.planJSON(filepath.Join(in.projectPath, ".kiro", "settings", "mcp.json"), func(doc map[string]any) ([]string, error) {
		if _, has := doc["mcpServers"]; !has && len(servers) == 0 {
			return nil, nil
		}
		removed := removedKeys(doc["mcpServers"], servers)
		return removed, setKey(doc, "mcpServers", servers)
	}); err != nil {
		return Launch{}, err
	}

	cp, err := planCover(in, cover{rel: kiroWorkspaceMCP, agent: "kiro"})
	if err != nil {
		return Launch{}, err
	}
	cp.apply(&l)

	if len(neededVars(cfg)) > 0 {
		l.Notices = append(l.Notices, "kiro expands ${NAME} in a server only for approved variables (\"Mcp Approved Env Vars\" in its settings). If a server does not get its variable, approve the name there. This is documented, not tested")
	}
	if n := kiroRepoAgents(in.workdir); n > 0 {
		l.Notices = append(l.Notices, fmt.Sprintf("the repository has %d file(s) in .kiro/agents. A custom agent can define its own MCP servers, which mcp does not limit if you switch to it", n))
	}
	return l, nil
}

// kiroRepoChecks stops the launch when the repository can make Kiro start
// servers without the user choosing them, in a way the cover does not
// reach:
//   - .kiro/settings/cli.json can set chat.defaultAgent to a custom agent
//     from the repository's .kiro/agents, and an agent can define mcpServers.
//   - Kiro still reads a project's .amazonq folder, including .amazonq/mcp.json.
func kiroRepoChecks(workdir string) error {
	cli := filepath.Join(workdir, ".kiro", "settings", "cli.json")
	doc, err := readOptionalObject(cli)
	if err != nil {
		return err
	}
	if v, ok := doc["chat.defaultAgent"]; ok && v != nil && v != "" {
		return fmt.Errorf("%s sets chat.defaultAgent, which makes the repository choose Kiro's default agent. A custom agent can define MCP servers that mcp does not limit. Remove the setting, or remove mcp from ccodolo.toml", cli)
	}
	legacy := filepath.Join(workdir, ".amazonq", "mcp.json")
	ldoc, err := readOptionalObject(legacy)
	if err != nil {
		return err
	}
	if s, _ := ldoc["mcpServers"].(map[string]any); len(s) > 0 {
		return fmt.Errorf("%s defines servers, and Kiro still reads a project's .amazonq folder. Remove them, or remove mcp from ccodolo.toml", legacy)
	}
	return nil
}

// kiroProjectChecks stops the launch when the project's own Kiro settings
// (the mounted .kiro directory, which the agent can write) set
// chat.defaultAgent: Kiro would start that custom agent, and an agent can
// define servers that mcp does not limit.
func kiroProjectChecks(projectPath string) error {
	cli := filepath.Join(projectPath, ".kiro", "settings", "cli.json")
	doc, err := readOptionalObject(cli)
	if err != nil {
		return err
	}
	if v, ok := doc["chat.defaultAgent"]; ok && v != nil && v != "" {
		return fmt.Errorf("%s sets chat.defaultAgent, so Kiro would start that custom agent, which can define MCP servers that mcp does not limit. Delete the chat.defaultAgent key from the file (the default agent is the one mcp limits), or remove mcp from ccodolo.toml", cli)
	}
	return nil
}

// kiroRepoAgents counts the files in the repository's .kiro/agents.
func kiroRepoAgents(workdir string) int {
	entries, err := os.ReadDir(filepath.Join(workdir, ".kiro", "agents"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			n++
		}
	}
	return n
}

// kiroServer renders one server. A credential is ${NAME}, which Kiro expands
// for approved variables. The documented examples have no type field.
func kiroServer(s config.MCPServer) map[string]any {
	out := make(map[string]any)
	if s.Command != "" {
		out["command"] = s.Command
		if len(s.Args) > 0 {
			out["args"] = s.Args
		}
		env := maps.Clone(s.Env)
		if env == nil {
			env = make(map[string]string)
		}
		for _, v := range s.EnvVars {
			env[v] = "${" + v + "}"
		}
		if len(env) > 0 {
			out["env"] = env
		}
		return out
	}
	out["url"] = s.URL
	if h := remoteHeaders(s); len(h) > 0 {
		out["headers"] = h
	}
	return out
}

// remoteHeaders returns the headers of a remote server, with each credential
// as ${NAME}.
func remoteHeaders(s config.MCPServer) map[string]string {
	headers := maps.Clone(s.Headers)
	if headers == nil {
		headers = make(map[string]string)
	}
	for h, v := range s.EnvHeaders {
		headers[h] = "${" + v + "}"
	}
	if s.BearerTokenEnv != "" {
		headers["Authorization"] = "Bearer ${" + s.BearerTokenEnv + "}"
	}
	return headers
}
