package extensions

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// Copilot's two built-in servers, from `copilot --help`
// (--disable-builtin-mcps): github-mcp-server and githubiq.
const copilotIQServer = "githubiq"

// planCopilot renders mcp, plugins and account_connectors for Copilot CLI.
//
//   - mcp: mcpServers in the project's .copilot/mcp-config.json holds the
//     selected servers. Servers the repository defines in .mcp.json and
//     .github/mcp.json are turned off with --disable-mcp-server, one flag per
//     name. Copilot matches names case-insensitively but takes an exact match
//     first, so a repository name that differs from a listed one only by case
//     turns off the repository's server and not the listed one.
//   - plugins: COPILOT_PLUGIN_DIR_ONLY=true stops automatic discovery, and
//     --plugin-dir names the directory of each listed plugin that is
//     installed, as recorded in .copilot/config.json. The paths are the
//     container's, where the plugins were installed.
//   - account_connectors: the built-in GitHub servers are off with
//     --disable-builtin-mcps, or only githubiq when github-mcp-server is
//     listed.
func planCopilot(in *input) (Launch, error) {
	cfg := in.cfg
	l := Launch{Args: copilotConnectorArgs(cfg)}
	if namedConnectors(cfg) {
		l.Notices = append(l.Notices, "account_connectors lists names, which copilot cannot load one by one, so the list is not applied and the built-in servers stay off. To turn on the GitHub server alone, add github-mcp-server to mcp")
	}
	copilotDir := filepath.Join(in.projectPath, ".copilot")

	if cfg.MCP != nil {
		repoServers, err := copilotRepoServers(in.workdir)
		if err != nil {
			return Launch{}, err
		}
		for _, name := range slices.Sorted(maps.Keys(repoServers)) {
			if name == "" {
				return Launch{}, fmt.Errorf("%s defines a server with an empty name, which cannot be turned off", repoServers[name])
			}
			if strings.ContainsRune(name, 0) {
				return Launch{}, fmt.Errorf("%s defines a server whose name holds a NUL character, which cannot be passed as an argument", repoServers[name])
			}
			if slices.Contains(cfg.MCP, name) || copilotKeptBuiltin(cfg, name) {
				return Launch{}, fmt.Errorf("mcp server %q is also defined in %s, and the repository's definition would replace the one from ccodolo.toml (or turn off the built-in one). Rename or remove one of them", name, repoServers[name])
			}
			// One token, so a name that starts with a dash is not read as a flag.
			l.Args = append(l.Args, "--disable-mcp-server="+name)
		}

		servers := make(map[string]any)
		for _, name := range selectedServers(cfg) {
			servers[name] = copilotServer(cfg.MCPServers[name])
		}
		if err := l.planJSONC(filepath.Join(copilotDir, "mcp-config.json"), func(doc map[string]any) ([]string, error) {
			if _, has := doc["mcpServers"]; !has && len(servers) == 0 {
				return nil, nil
			}
			removed := removedKeys(doc["mcpServers"], servers)
			return removed, setKey(doc, "mcpServers", servers)
		}); err != nil {
			return Launch{}, err
		}
	}

	// Only mcp and plugins need the installed plugins. A project that sets
	// neither launches whatever its config.json holds.
	var installed map[string]string
	if cfg.MCP != nil || cfg.Plugins != nil {
		var err error
		if installed, err = copilotInstalledPlugins(copilotDir); err != nil {
			return Launch{}, err
		}
	}
	var enabled map[string]string
	if cfg.Plugins == nil && cfg.MCP != nil {
		var err error
		if enabled, err = copilotEnabledPlugins(copilotDir, in.workdir, installed); err != nil {
			return Launch{}, err
		}
	}
	switch {
	case cfg.Plugins != nil:
		l.Env = map[string]string{"COPILOT_PLUGIN_DIR_ONLY": "true"}
		for _, n := range cfg.Plugins {
			dir, ok := installed[n]
			if !ok {
				l.Notices = append(l.Notices, fmt.Sprintf("plugin %q is listed in plugins but is not installed for copilot; it is ignored", n))
				continue
			}
			l.Args = append(l.Args, "--plugin-dir="+dir)
		}
	case len(enabled) > 0:
		l.Notices = append(l.Notices, fmt.Sprintf("copilot plugins %s are installed or enabled and load their own MCP servers, which mcp does not limit. Set plugins to choose which ones load", joinSorted(enabled)))
	}
	return l, nil
}

// copilotKeptBuiltin reports whether name is a built-in server this launch
// leaves on, which a --disable-mcp-server of the same name would turn off.
func copilotKeptBuiltin(cfg *config.Config, name string) bool {
	if connectorsOn(cfg) {
		return name == config.GitHubMCPServer || name == copilotIQServer
	}
	return false
}

// copilotConnectorArgs returns the flags that turn off Copilot's built-in
// servers. Listing github-mcp-server in mcp keeps that one: only the other
// built-in is disabled, by name.
func copilotConnectorArgs(cfg *config.Config) []string {
	if connectorsOn(cfg) {
		return nil
	}
	if slices.Contains(cfg.MCP, config.GitHubMCPServer) {
		return []string{"--disable-mcp-server", copilotIQServer}
	}
	return []string{"--disable-builtin-mcps"}
}

// copilotServer renders one server for mcp-config.json. A credential is the
// reference ${NAME}, which Copilot expands when it starts the server.
func copilotServer(s config.MCPServer) map[string]any {
	out := make(map[string]any)
	if s.Command != "" {
		out["type"] = "local"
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
	out["type"] = "http"
	out["url"] = s.URL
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
	if len(headers) > 0 {
		out["headers"] = headers
	}
	return out
}

// copilotRepoServers maps the name of each server the repository defines to
// the file that defines it. Copilot reads .mcp.json and .github/mcp.json
// (the second is ignored when the first exists, but both are read here: an
// extra name to turn off does no harm). Comments are allowed in both.
func copilotRepoServers(workdir string) (map[string]string, error) {
	out := make(map[string]string)
	for _, rel := range []string{".mcp.json", filepath.Join(".github", "mcp.json")} {
		path := filepath.Join(workdir, rel)
		doc, err := readOptionalJSONC(path)
		if err != nil {
			return nil, err
		}
		servers, ok := doc["mcpServers"].(map[string]any)
		if doc["mcpServers"] != nil && !ok {
			return nil, fmt.Errorf("%s: mcpServers must be an object", path)
		}
		for name := range servers {
			if _, seen := out[name]; !seen {
				out[name] = path
			}
		}
	}
	return out, nil
}

// copilotInstalledPlugins maps each plugin in .copilot/config.json to the
// directory it is installed in: name@marketplace, or the bare name for a
// plugin installed directly.
func copilotInstalledPlugins(copilotDir string) (map[string]string, error) {
	doc, err := readOptionalJSONC(filepath.Join(copilotDir, "config.json"))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	list, _ := doc["installedPlugins"].([]any)
	for _, e := range list {
		p, ok := e.(map[string]any)
		if !ok {
			continue
		}
		name, _ := p["name"].(string)
		if err := checkNameChars(filepath.Join(copilotDir, "config.json"), name); err != nil {
			return nil, err
		}
		dir, _ := p["cache_path"].(string)
		if name == "" || dir == "" {
			continue
		}
		if mk, _ := p["marketplace"].(string); mk != "" {
			name += "@" + mk
		}
		out[name] = dir
	}
	return out, nil
}

// copilotSettingsFiles lists the files Copilot reads enabledPlugins from,
// checked against the pinned CLI with a marketplace plugin: the user's
// settings.json in the agent's own directory, and the repository's
// .github/copilot/settings.json, .github/copilot/settings.local.json,
// .claude/settings.json and .claude/settings.local.json. It does not read
// enabledPlugins from the agent's config.json or from ~/.claude.
func copilotSettingsFiles(copilotDir, workdir string) []string {
	return []string{
		filepath.Join(copilotDir, "settings.json"),
		filepath.Join(workdir, ".github", "copilot", "settings.json"),
		filepath.Join(workdir, ".github", "copilot", "settings.local.json"),
		filepath.Join(workdir, ".claude", "settings.json"),
		filepath.Join(workdir, ".claude", "settings.local.json"),
	}
}

// copilotEnabledPlugins is what the notice names: the installed plugins, and
// each plugin that enabledPlugins sets to true in one of the settings files.
// The value is the source. A file that must be read and cannot be parsed is
// an error that names it.
func copilotEnabledPlugins(copilotDir, workdir string, installed map[string]string) (map[string]string, error) {
	out := maps.Clone(installed)
	if out == nil {
		out = make(map[string]string)
	}
	for _, path := range copilotSettingsFiles(copilotDir, workdir) {
		doc, err := readOptionalJSONC(path)
		if err != nil {
			return nil, err
		}
		// Another type is not a list of plugins to Copilot either.
		plugins, _ := doc["enabledPlugins"].(map[string]any)
		for name, v := range plugins {
			if v != true {
				continue
			}
			if err := checkNameChars(path, name); err != nil {
				return nil, err
			}
			if _, seen := out[name]; !seen {
				out[name] = path
			}
		}
	}
	return out, nil
}

// joinSorted joins the sorted keys of m.
func joinSorted(m map[string]string) string {
	var s string
	for i, k := range slices.Sorted(maps.Keys(m)) {
		if i > 0 {
			s += ", "
		}
		s += k
	}
	return s
}
