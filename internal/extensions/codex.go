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

// Placeholders for a repository server that is disabled. Codex 0.179.0 exits
// with "invalid transport" when an override only sets enabled = false for a
// server the repository defines and the directory is not trusted yet (the
// repository's config is ignored, so the server is undefined). A transport of
// the same kind makes the override a complete server in either case.
const (
	codexPlaceholderCommand = "ccodolo-disabled"
	codexPlaceholderURL     = "http://ccodolo-disabled.invalid"
)

// planCodex renders mcp, plugins and account_connectors for Codex.
//
//   - mcp: mcp_servers in the project's .codex/config.toml holds the selected
//     servers. Servers the repository's .codex/config.toml defines are
//     disabled with one -c override: it merges with the config files, where a
//     dotted key does not, and it works whether or not the directory is
//     trusted. Only the working directory is mounted in the container, and
//     Codex reads .codex/config.toml from there and from the directories
//     above it up to the one with .git, so no other repository file matters.
//   - plugins: [] is --disable plugins. Codex 0.179.0 honours enabled = false
//     per plugin, so a list sets enabled for every plugin it knows in
//     config.toml, and a -c override covers the plugins the repository sets.
//   - account_connectors: Apps are off with --disable apps. A list of names
//     turns on the apps of those names from the project's saved table, with
//     one -c override (see planCodexApps); no listed name found is off.
func planCodex(in *input) (Launch, error) {
	cfg := in.cfg
	var l Launch
	named := cfg.AccountConnectors.IsList() && len(cfg.AccountConnectors.Names) > 0

	codexDir := filepath.Join(in.projectPath, ".codex")
	repoPath := filepath.Join(in.workdir, ".codex", "config.toml")
	repo := map[string]any{}
	if cfg.MCP != nil || cfg.Plugins != nil || named {
		var err error
		if repo, _, err = readTOMLObject(repoPath); err != nil {
			return Launch{}, err
		}
	}

	var appsArgs []string
	switch {
	case connectorsOn(cfg):
	case named:
		apps, err := planCodexApps(in, repo)
		if err != nil {
			return Launch{}, err
		}
		l.Notices = append(l.Notices, apps.notices...)
		appsArgs = apps.args
		if appsArgs == nil {
			l.Args = append(l.Args, "--disable", "apps")
		}
	default:
		l.Args = append(l.Args, "--disable", "apps")
	}
	if cfg.MCP == nil && cfg.Plugins == nil {
		l.Args = append(l.Args, appsArgs...)
		return l, nil
	}
	repoServers := objectKeys(repo["mcp_servers"])

	var mcpArgs, pluginArgs []string
	servers := make(map[string]any)
	if cfg.MCP != nil {
		for _, n := range selectedServers(cfg) {
			if slices.Contains(repoServers, n) {
				return Launch{}, fmt.Errorf("mcp server %q is also defined in %s, and the repository's definition would replace the one from ccodolo.toml. Rename or remove one of them", n, repoPath)
			}
			servers[n] = codexServer(cfg.MCPServers[n])
		}
		if len(repoServers) > 0 {
			mcpArgs = []string{"-c", codexDisableServers(repoServers, repo["mcp_servers"])}
		}
	}

	cfgPath := filepath.Join(codexDir, "config.toml")
	current, _, err := readTOMLObject(cfgPath)
	if err != nil {
		return Launch{}, err
	}
	var pluginEdit func(doc map[string]any) error
	if cfg.Plugins != nil {
		if len(cfg.Plugins) == 0 {
			l.Args = append(l.Args, "--disable", "plugins")
		} else {
			installed := codexInstalledPlugins(codexDir)
			inConfig := objectKeys(current["plugins"])
			inRepo := objectKeys(repo["plugins"])
			listed := make(map[string]bool)
			for _, n := range cfg.Plugins {
				listed[n] = true
				if !slices.Contains(inConfig, n) && !slices.Contains(installed, n) && !slices.Contains(inRepo, n) {
					l.Notices = append(l.Notices, fmt.Sprintf("plugin %q is listed in plugins but is not installed for codex; it is ignored", n))
				}
			}
			pluginEdit = func(doc map[string]any) error {
				return codexSetPlugins(doc, listed, installed, cfgPath)
			}
			pluginArgs = codexRepoPluginArgs(repo, listed, append(slices.Clone(inConfig), installed...))
		}
	} else if enabled := codexNoticePlugins(current, repo); len(enabled) > 0 && cfg.MCP != nil {
		l.Notices = append(l.Notices, fmt.Sprintf("codex plugins %s are enabled and load their own MCP servers, which mcp does not limit. Set plugins to choose which ones load", strings.Join(enabled, ", ")))
	}

	if err := l.planTOML(cfgPath, func(doc map[string]any) ([]string, error) {
		var removed []string
		if cfg.MCP != nil {
			removed = removedKeys(doc["mcp_servers"], servers)
			if len(servers) == 0 {
				delete(doc, "mcp_servers")
			} else {
				doc["mcp_servers"] = servers
			}
		}
		if pluginEdit != nil {
			if err := pluginEdit(doc); err != nil {
				return nil, err
			}
		}
		return removed, nil
	}); err != nil {
		return Launch{}, err
	}
	l.Args = append(l.Args, mcpArgs...)
	l.Args = append(l.Args, pluginArgs...)
	l.Args = append(l.Args, appsArgs...)
	return l, nil
}

// codexServer renders one server for config.toml. A credential is the name
// of a variable, which Codex reads when it starts the server.
func codexServer(s config.MCPServer) map[string]any {
	out := make(map[string]any)
	if s.Command != "" {
		out["command"] = s.Command
		if len(s.Args) > 0 {
			out["args"] = s.Args
		}
		if len(s.Env) > 0 {
			out["env"] = s.Env
		}
		if len(s.EnvVars) > 0 {
			out["env_vars"] = s.EnvVars
		}
		return out
	}
	out["url"] = s.URL
	if len(s.Headers) > 0 {
		out["http_headers"] = s.Headers
	}
	if len(s.EnvHeaders) > 0 {
		out["env_http_headers"] = s.EnvHeaders
	}
	if s.BearerTokenEnv != "" {
		out["bearer_token_env_var"] = s.BearerTokenEnv
	}
	return out
}

// codexDisableServers returns the -c value that disables the named servers
// the repository defines: mcp_servers={"name"={command="...",enabled=false}},
// with url instead of command for a remote server. Every string is quoted as
// TOML, because the names come from a file in the repository.
func codexDisableServers(names []string, repoTable any) string {
	table, _ := repoTable.(map[string]any)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		transport := "command=" + tomlString(codexPlaceholderCommand)
		if s, ok := table[n].(map[string]any); ok {
			if _, remote := s["url"]; remote {
				transport = "url=" + tomlString(codexPlaceholderURL)
			}
		}
		parts = append(parts, tomlString(n)+"={"+transport+",enabled=false}")
	}
	return "mcp_servers={" + strings.Join(parts, ",") + "}"
}

// codexSetPlugins sets enabled for every plugin in config.toml: true for a
// listed one, false for the rest. A listed plugin that is installed but has
// no entry gets one. Other keys of an entry stay.
func codexSetPlugins(doc map[string]any, listed map[string]bool, installed []string, path string) error {
	plugins, _ := doc["plugins"].(map[string]any)
	if doc["plugins"] != nil && plugins == nil {
		return fmt.Errorf("%s: plugins must be a table", path)
	}
	if plugins == nil {
		plugins = make(map[string]any)
	}
	for _, n := range installed {
		if listed[n] {
			if _, ok := plugins[n]; !ok {
				plugins[n] = map[string]any{}
			}
		}
	}
	for n, v := range plugins {
		entry, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: plugins.%s must be a table", path, n)
		}
		entry["enabled"] = listed[n]
	}
	if len(plugins) > 0 {
		doc["plugins"] = plugins
	}
	return nil
}

// codexRepoPluginArgs returns the -c override for plugins the repository's
// config sets: a repository's config.toml layers over the project's, so
// without it a repository could enable a plugin that is not listed, or turn
// off one that is. Only installed plugins can be listed here: enabling a name
// that is not installed does nothing.
func codexRepoPluginArgs(repo map[string]any, listed map[string]bool, installed []string) []string {
	var parts []string
	for _, n := range objectKeys(repo["plugins"]) {
		if listed[n] && !slices.Contains(installed, n) {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s={enabled=%t}", tomlString(n), listed[n]))
	}
	if len(parts) == 0 {
		return nil
	}
	return []string{"-c", "plugins={" + strings.Join(parts, ",") + "}"}
}

// codexInstalledPlugins lists name@marketplace for each plugin under the
// plugin cache that `codex plugin add` fills.
func codexInstalledPlugins(codexDir string) []string {
	var out []string
	marketplaces, _ := os.ReadDir(filepath.Join(codexDir, "plugins", "cache"))
	for _, m := range marketplaces {
		if !m.IsDir() {
			continue
		}
		plugins, _ := os.ReadDir(filepath.Join(codexDir, "plugins", "cache", m.Name()))
		for _, p := range plugins {
			if p.IsDir() {
				out = append(out, p.Name()+"@"+m.Name())
			}
		}
	}
	slices.Sort(out)
	return out
}

// codexNoticePlugins is the plugins the notice names: those the project's
// config enables and those the repository's .codex/config.toml enables, each
// once. repo is read when mcp or plugins is set, and the notice needs mcp.
func codexNoticePlugins(current, repo map[string]any) []string {
	out := codexEnabledPlugins(current)
	for _, n := range codexEnabledPlugins(repo) {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// codexEnabledPlugins lists the plugins config.toml enables.
func codexEnabledPlugins(doc map[string]any) []string {
	var out []string
	plugins, _ := doc["plugins"].(map[string]any)
	for _, n := range slices.Sorted(maps.Keys(plugins)) {
		if entry, ok := plugins[n].(map[string]any); ok && entry["enabled"] == true {
			out = append(out, n)
		}
	}
	return out
}
