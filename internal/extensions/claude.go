package extensions

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// Container path of the file Claude Code reads its servers from. It sits in
// the project's .claude directory, which is mounted at /home/coder/.claude.
const claudeMCPContainerPath = "/home/coder/.claude/ccodolo-mcp.json"

// syncedSuffix marks a plugin synced from the claude.ai account.
const syncedSuffix = "@synced"

// planClaude renders mcp, plugins and account_connectors for Claude Code.
//
//   - mcp: the selected servers go in .claude/ccodolo-mcp.json, passed with
//     --mcp-config. Strict mode blocks every other server, including the
//     claude.ai connectors. With account_connectors = true strict mode would
//     block those too, so deniedMcpServers in --settings names the servers
//     from .claude.json and the repository's .mcp.json instead.
//   - plugins: enabledPlugins in --settings, true for the listed plugins and
//     false for every other known one.
//   - account_connectors: disableClaudeAiConnectors and syncClaudeAiPlugins
//     in the project's .claude/settings.json, so a second claude started
//     inside the container follows them too.
func planClaude(in *input) (Launch, error) {
	cfg := in.cfg
	var l Launch
	claudeDir := filepath.Join(in.projectPath, ".claude")
	on := connectorsOn(cfg)

	// A list of connector names: see claudeConnectorList.
	var list *connectorList
	if cfg.AccountConnectors.IsList() && len(cfg.AccountConnectors.Names) > 0 {
		var err error
		if list, err = claudeConnectorList(in); err != nil {
			return Launch{}, err
		}
		l.Notices = append(l.Notices, list.notices...)
	}
	mode := connectorsOff
	switch {
	case on:
		mode = connectorsAll
	case list != nil && len(list.resolved) > 0:
		mode = connectorsNamed
	}

	// Account connectors.
	if err := l.planJSON(filepath.Join(claudeDir, "settings.json"), func(doc map[string]any) ([]string, error) {
		return nil, claudeConnectorKeys(doc, mode)
	}); err != nil {
		return Launch{}, err
	}
	if mode == connectorsNamed {
		if err := claudeManaged(in, list, &l); err != nil {
			return Launch{}, err
		}
	}
	if mode == connectorsOff {
		if creds := filepath.Join(claudeDir, ".credentials.json"); fileExists(creds) {
			l.Warnings = append(l.Warnings, fmt.Sprintf("a saved Claude Code login was found at %s. A signed-in account can reach claude.ai connectors, and settings alone cannot make that certain. Sign in with a setup token instead: run `claude setup-token` and pass CLAUDE_CODE_OAUTH_TOKEN (see README, Authentication)", creds))
		}
	}

	// --settings holds everything that is not a server definition.
	flagSettings := make(map[string]any)

	if cfg.MCP != nil {
		mcpFile := filepath.Join(claudeDir, "ccodolo-mcp.json")
		servers := make(map[string]any)
		for _, name := range selectedServers(cfg) {
			servers[name] = claudeServer(cfg.MCPServers[name])
		}
		if err := l.planJSON(mcpFile, func(doc map[string]any) ([]string, error) {
			removed := removedKeys(doc["mcpServers"], servers)
			return removed, setKey(doc, "mcpServers", servers)
		}); err != nil {
			return Launch{}, err
		}
		// One token: the space form is variadic and swallows a prompt.
		l.Args = append(l.Args, "--mcp-config="+claudeMCPContainerPath)
		switch mode {
		case connectorsOff:
			l.Args = append(l.Args, "--strict-mcp-config")
		case connectorsAll:
			denied, err := claudeDeniedServers(in)
			if err != nil {
				return Launch{}, err
			}
			if len(denied) > 0 {
				list := make([]map[string]string, len(denied))
				for i, n := range denied {
					list[i] = map[string]string{"serverName": n}
				}
				flagSettings["deniedMcpServers"] = list
			}
		}
		// connectorsNamed: strict mode would block the connectors, so the
		// managed allowlist does the limiting.
	}

	if cfg.Plugins == nil && cfg.MCP != nil && on {
		// Strict mode, which also skips plugin servers, is not used here, and
		// the deny list names no plugin server.
		known, err := claudeKnownPlugins(in)
		if err != nil {
			return Launch{}, err
		}
		if len(known) > 0 {
			l.Notices = append(l.Notices, fmt.Sprintf("claude plugins %s are installed or enabled and load their own MCP servers, which mcp does not limit while account_connectors is true. Set plugins to choose which ones load", strings.Join(known, ", ")))
		}
	}
	if cfg.Plugins != nil {
		enabled, notices, err := claudePlugins(in)
		if err != nil {
			return Launch{}, err
		}
		l.Notices = append(l.Notices, notices...)
		if len(enabled) > 0 {
			flagSettings["enabledPlugins"] = enabled
		}
		// Plugins synced from the account are unknown by name, so sync is
		// off unless one is listed. When one is, sync must be on: with
		// account_connectors off the project's settings.json says false,
		// and the plugin would never load.
		if slices.ContainsFunc(cfg.Plugins, func(p string) bool { return strings.HasSuffix(p, syncedSuffix) }) {
			flagSettings["syncClaudeAiPlugins"] = true
			l.Notices = append(l.Notices, "a plugin listed as <name>@synced turns plugin sync on for this launch. Other plugins synced from your claude.ai account, which ccodolo does not know by name, may load too (untested)")
		} else {
			flagSettings["syncClaudeAiPlugins"] = false
		}
	}

	if len(flagSettings) > 0 {
		data, err := json.Marshal(flagSettings)
		if err != nil {
			return Launch{}, err
		}
		l.Args = append(l.Args, "--settings="+string(data))
		l.OwnFlags = append(l.OwnFlags, "--settings")
	}
	return l, nil
}

// claudeConnectorKeys sets the two settings that switch account connectors
// off. With connectors on it only undoes an earlier switch-off: a file that
// never had the keys needs no change, because absent means on.
//
// With a list of names both keys are set to false explicitly: connectors must
// not be disabled (a true from any settings file cannot be undone by
// --settings), and plugin sync stays off.
func claudeConnectorKeys(doc map[string]any, mode connectorMode) error {
	for _, k := range []struct {
		key     string
		whenOff bool
		whenOn  bool
	}{
		{key: "disableClaudeAiConnectors", whenOff: true, whenOn: false},
		{key: "syncClaudeAiPlugins", whenOff: false, whenOn: true},
	} {
		want := k.whenOff
		switch mode {
		case connectorsNamed:
			want = false
		case connectorsAll:
			want = k.whenOn
			if _, present := doc[k.key]; !present {
				continue
			}
		}
		if err := setKey(doc, k.key, want); err != nil {
			return err
		}
	}
	return nil
}

// claudeServer renders one server for Claude Code. A credential is the
// reference ${NAME}, which Claude Code expands when it starts the server; the
// value is never written.
func claudeServer(s config.MCPServer) map[string]any {
	out := make(map[string]any)
	if s.Command != "" {
		out["type"] = "stdio"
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

// claudeDeniedServers returns the names to deny when account connectors stay
// on and strict mode cannot be used: every server in .claude.json (top level
// and per project) and the repository's .mcp.json, except the listed ones. A
// listed name must never be denied, because the denial would win over
// --mcp-config.
func claudeDeniedServers(in *input) ([]string, error) {
	names := make(map[string]string) // name -> first file that defines it

	claudeJSON := filepath.Join(in.projectPath, ".claude.json")
	doc, err := readOptionalObject(claudeJSON)
	if err != nil {
		return nil, err
	}
	add := func(n, file string) {
		if _, seen := names[n]; !seen {
			names[n] = file
		}
	}
	for _, n := range objectKeys(doc["mcpServers"]) {
		add(n, claudeJSON)
	}
	projects, _ := doc["projects"].(map[string]any)
	for _, p := range projects {
		if pm, ok := p.(map[string]any); ok {
			for _, n := range objectKeys(pm["mcpServers"]) {
				add(n, claudeJSON)
			}
		}
	}

	repoFile := filepath.Join(in.workdir, ".mcp.json")
	repo, err := readOptionalObject(repoFile)
	if err != nil {
		return nil, err
	}
	for _, n := range objectKeys(repo["mcpServers"]) {
		add(n, repoFile)
	}

	// Only a server ccodolo defines is spared. Another file may define the
	// same name: Claude Code then starts the --mcp-config definition, not
	// the repository's or the one in .claude.json (tested, and checked on
	// each version by scripts/verify.sh agents, connectors-same-name). The
	// reserved github-mcp-server has no definition for Claude Code, so a
	// repository server of that name stays denied.
	for _, n := range selectedServers(in.cfg) {
		delete(names, n)
	}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		// Claude Code 2.1.356 loads a server whose name is empty or has
		// leading or trailing whitespace even when deniedMcpServers names
		// it exactly (tested: it drops an empty entry, and no entry
		// matched the others).
		if n == "" || n != strings.TrimFunc(n, isJSSpace) {
			return nil, fmt.Errorf("%s defines an MCP server whose name is empty or starts or ends with whitespace. Claude Code cannot deny such a name, so account_connectors = true could not keep it from loading. Rename it, or set account_connectors = false", names[n])
		}
	}
	return slices.Sorted(maps.Keys(names)), nil
}

// isJSSpace reports whether r is white space or a line terminator for
// JavaScript's String.prototype.trim: this is not the set Go's unicode.IsSpace
// uses (U+FEFF is in it, U+0085 is not).
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', '\u00a0', '\u1680', '\u2028', '\u2029', '\u202f', '\u205f', '\u3000', '\ufeff':
		return true
	}
	return r >= '\u2000' && r <= '\u200a'
}

// claudePlugins returns enabledPlugins for --settings: each listed plugin
// that is known true, each other known plugin false. A listed plugin that is
// not known gets a notice. Names ending in @synced come from the claude.ai
// account and cannot be discovered, so they are enabled without a check.
func claudePlugins(in *input) (map[string]bool, []string, error) {
	known, err := claudeKnownPlugins(in)
	if err != nil {
		return nil, nil, err
	}
	enabled := make(map[string]bool)
	for _, n := range known {
		enabled[n] = false
	}
	var notices []string
	for _, n := range in.cfg.Plugins {
		switch {
		case strings.HasSuffix(n, syncedSuffix):
			enabled[n] = true
		case slices.Contains(known, n):
			enabled[n] = true
		default:
			notices = append(notices, fmt.Sprintf("plugin %q is listed in plugins but is not installed for claude; it is ignored", n))
		}
	}
	return enabled, notices, nil
}

// claudeKnownPlugins lists the plugins Claude Code could load from this
// launch: those enabled in the project's settings or installed in its plugin
// directory, and those the repository's settings files enable.
func claudeKnownPlugins(in *input) ([]string, error) {
	set := make(map[string]bool)
	claudeDir := filepath.Join(in.projectPath, ".claude")
	for _, f := range []string{
		filepath.Join(claudeDir, "settings.json"),
		filepath.Join(in.workdir, ".claude", "settings.json"),
		filepath.Join(in.workdir, ".claude", "settings.local.json"),
	} {
		doc, err := readOptionalObject(f)
		if err != nil {
			return nil, err
		}
		for _, n := range objectKeys(doc["enabledPlugins"]) {
			set[n] = true
		}
	}
	installed, err := readOptionalObject(filepath.Join(claudeDir, "plugins", "installed_plugins.json"))
	if err != nil {
		return nil, err
	}
	if plugins, ok := installed["plugins"].(map[string]any); ok {
		for n := range plugins {
			set[n] = true
		}
	} else {
		// An older file lists the plugins at the top level.
		for n := range installed {
			if strings.Contains(n, "@") {
				set[n] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
