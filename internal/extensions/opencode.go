package extensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// opencodeConfigContent is the variable that holds an inline config, the last
// layer OpenCode merges. ccodolo uses it to turn off the servers the
// repository defines, so nothing else may set it when mcp is set.
const opencodeConfigContent = "OPENCODE_CONFIG_CONTENT"

// planOpenCode renders mcp and plugins for OpenCode. It has no account
// connectors.
//
//   - mcp: `mcp` in the project's .opencode/opencode.json (or .jsonc, read as
//     JSONC) holds the selected servers. Servers the repository defines in
//     opencode.json or opencode.jsonc, in its root and in .opencode/, get
//     "enabled": false in OPENCODE_CONFIG_CONTENT, which OpenCode merges after the config files
//     in the repository and the project (a signed-in organisation account's
//     config and a managed config directory come later still). The variable holds server names only, never a value.
//   - plugins: OpenCode adds up the plugins every config file and plugin
//     directory names, so a list cannot remove one. --pure turns every
//     external plugin off. [] is --pure, always. A list is --pure when none of
//     the configured plugins is listed (or none is configured), nothing when
//     all are, and an error when only some are.
func planOpenCode(in *input) (Launch, error) {
	cfg := in.cfg
	var l Launch
	if err := opencodeWellKnown(in, &l); err != nil {
		return Launch{}, err
	}
	if cfg.MCP == nil && cfg.Plugins == nil {
		return l, nil
	}
	projectDir := filepath.Join(in.projectPath, ".opencode")
	projectFile, err := opencodeProjectFile(projectDir)
	if err != nil {
		return Launch{}, err
	}
	projectDoc, _, err := readOpenCodeFile(projectFile)
	if err != nil {
		return Launch{}, err
	}
	repoFiles, err := opencodeRepoFiles(in.workdir)
	if err != nil {
		return Launch{}, err
	}

	if cfg.MCP != nil {
		l.Reserved = append(l.Reserved, opencodeConfigContent)
		repoServers := make(map[string]string) // name -> first file that defines it
		for _, f := range repoFiles {
			servers, ok := f.doc["mcp"].(map[string]any)
			if f.doc["mcp"] != nil && !ok {
				return Launch{}, fmt.Errorf("%s: mcp must be an object", f.path)
			}
			for name := range servers {
				if _, seen := repoServers[name]; !seen {
					repoServers[name] = f.path
				}
			}
		}
		for _, name := range selectedServers(cfg) {
			if path, ok := repoServers[name]; ok {
				return Launch{}, fmt.Errorf("mcp server %q is also defined in %s, and the repository's definition would replace the one from ccodolo.toml. Rename or remove one of them", name, path)
			}
		}

		servers := make(map[string]any)
		for _, name := range selectedServers(cfg) {
			servers[name] = opencodeServer(cfg.MCPServers[name])
		}
		if err := l.planJSONC(projectFile, func(doc map[string]any) ([]string, error) {
			if _, has := doc["mcp"]; !has && len(servers) == 0 {
				return nil, nil
			}
			removed := removedKeys(doc["mcp"], servers)
			return removed, setKey(doc, "mcp", servers)
		}); err != nil {
			return Launch{}, err
		}

		if len(repoServers) > 0 {
			disable := make(map[string]any, len(repoServers))
			for name := range repoServers {
				disable[name] = map[string]any{"enabled": false}
			}
			content, err := marshalCompact(map[string]any{"mcp": disable})
			if err != nil {
				return Launch{}, err
			}
			l.Env = map[string]string{opencodeConfigContent: content}
		}
	}

	if cfg.Plugins != nil {
		configured, err := opencodeConfiguredPlugins(in, opencodeFile{projectFile, projectDoc}, repoFiles)
		if err != nil {
			return Launch{}, err
		}
		listed := cfg.Plugins
		for _, n := range listed {
			if !slices.Contains(configured, n) {
				l.Notices = append(l.Notices, fmt.Sprintf("plugin %q is listed in plugins but is not configured for opencode; it is ignored", n))
			}
		}
		var unlisted []string
		for _, n := range configured {
			if !slices.Contains(listed, n) {
				unlisted = append(unlisted, n)
			}
		}
		switch {
		case len(unlisted) == len(configured):
			// [], or none of the configured plugins is listed (also when
			// nothing is configured that ccodolo can see): a plugin may
			// come from a place ccodolo does not read, and --pure turns
			// every external plugin off.
			l.Args = append(l.Args, "--pure")
		case len(unlisted) == 0:
			// Everything configured is listed: the plugins that load are the
			// ones listed.
		default:
			return Launch{}, fmt.Errorf("opencode cannot load only some of its plugins: its config files and plugin directories add up, and --pure turns all of them off. plugins lists %s but opencode also configures %s. List all of them, or none, or remove the others from their config files", strings.Join(slices.DeleteFunc(slices.Clone(listed), func(n string) bool { return !slices.Contains(configured, n) }), ", "), strings.Join(unlisted, ", "))
		}
	}
	return l, nil
}

// opencodeAuthFile is where a project keeps OpenCode logins (agent.go,
// ExtraDirs for OpenCode).
func opencodeAuthFile(projectPath string) string {
	return filepath.Join(projectPath, ".local", "share", "opencode", "auth.json")
}

// opencodeWellKnown checks auth.json for a login with "type": "wellknown".
// Its MCP servers load whatever mcp says. account_connectors = true accepts
// them. Otherwise it is an error when mcp is set or account_connectors lists
// names, and a warning when not. The file holds credentials: only the type of
// each entry is read, and no value or parser message reaches a message.
func opencodeWellKnown(in *input, l *Launch) error {
	cfg := in.cfg
	if cfg.AccountConnectors.IsAll() {
		return nil
	}
	restricted := cfg.MCP != nil || namedConnectors(cfg)
	path := opencodeAuthFile(in.projectPath)
	found, err := opencodeHasWellKnown(path)
	if err != nil {
		if restricted {
			return fmt.Errorf("%s cannot be read as OpenCode logins, so ccodolo cannot tell whether a .well-known login is saved, and its MCP servers load whatever mcp says. Fix or remove the file, or remove mcp and the list in account_connectors", path)
		}
		return nil
	}
	if !found {
		return nil
	}
	if restricted {
		return fmt.Errorf("a .well-known login is saved in %s, and its MCP servers load whatever mcp says and cannot be limited. Log out of it (`opencode auth logout`), or set account_connectors = true to accept its servers", path)
	}
	l.Warnings = append(l.Warnings, fmt.Sprintf("a .well-known login is saved in %s, and its MCP servers load and cannot be limited. Log out of it (`opencode auth logout`), or set account_connectors = true to accept its servers", path))
	return nil
}

// opencodeHasWellKnown reports whether the file holds an entry whose type is
// wellknown. A missing file holds none. The error carries no file content.
func opencodeHasWellKnown(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("unreadable")
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return false, errors.New("not a JSON object")
	}
	found := false
	for _, raw := range doc {
		var e struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Type == "wellknown" {
			found = true
		}
	}
	return found, nil
}

// opencodeServer renders one server for opencode.json. A credential is the
// reference {env:NAME}, which OpenCode expands when it reads the config; the
// value is never written.
func opencodeServer(s config.MCPServer) map[string]any {
	out := make(map[string]any)
	if s.Command != "" {
		out["type"] = "local"
		out["command"] = append([]string{s.Command}, s.Args...)
		env := maps.Clone(s.Env)
		if env == nil {
			env = make(map[string]string)
		}
		for _, v := range s.EnvVars {
			env[v] = "{env:" + v + "}"
		}
		if len(env) > 0 {
			out["environment"] = env
		}
		return out
	}
	out["type"] = "remote"
	out["url"] = s.URL
	headers := maps.Clone(s.Headers)
	if headers == nil {
		headers = make(map[string]string)
	}
	for h, v := range s.EnvHeaders {
		headers[h] = "{env:" + v + "}"
	}
	if s.BearerTokenEnv != "" {
		headers["Authorization"] = "Bearer {env:" + s.BearerTokenEnv + "}"
	}
	if len(headers) > 0 {
		out["headers"] = headers
	}
	return out
}

// opencodeFile is a config file read from the repository.
type opencodeFile struct {
	path string
	doc  map[string]any
}

// opencodeProjectFile returns the project's opencode.json or opencode.jsonc,
// whichever exists; opencode.json when neither does. Both is an error:
// OpenCode would read both, and ccodolo cannot tell which one to manage.
func opencodeProjectFile(dir string) (string, error) {
	j, jc := filepath.Join(dir, "opencode.json"), filepath.Join(dir, "opencode.jsonc")
	switch {
	case fileExists(j) && fileExists(jc):
		return "", fmt.Errorf("%s and %s both exist: remove one of them, so ccodolo knows which to manage", j, jc)
	case fileExists(jc):
		return jc, nil
	}
	return j, nil
}

// opencodeRepoFiles reads opencode.json and opencode.jsonc from the
// repository's root and its .opencode directory.
func opencodeRepoFiles(workdir string) ([]opencodeFile, error) {
	var out []opencodeFile
	for _, dir := range []string{workdir, filepath.Join(workdir, ".opencode")} {
		for _, name := range []string{"opencode.json", "opencode.jsonc"} {
			path := filepath.Join(dir, name)
			doc, exists, err := readOpenCodeFile(path)
			if err != nil {
				return nil, err
			}
			if exists {
				out = append(out, opencodeFile{path, doc})
			}
		}
	}
	return out, nil
}

// opencodeConfiguredPlugins lists, sorted and without repeats, the plugins
// OpenCode would load: the `plugin` arrays of the project's and the
// repository's config files, and the files in the plugin and plugins
// directories of .opencode in both. An npm entry is named without its version
// (pkg@1.2.3 is pkg); a file entry keeps its text; a plugin file is named by
// its file name without the extension.
func opencodeConfiguredPlugins(in *input, project opencodeFile, repoFiles []opencodeFile) ([]string, error) {
	set := make(map[string]bool)
	add := func(doc map[string]any) {
		list, _ := doc["plugin"].([]any)
		for _, e := range list {
			if t, ok := e.([]any); ok && len(t) > 0 {
				e = t[0]
			}
			if s, ok := e.(string); ok && s != "" {
				set[opencodePluginName(s)] = true
			}
		}
	}
	for _, f := range append([]opencodeFile{project}, repoFiles...) {
		if err := checkOpenCodePlugins(f.path, f.doc); err != nil {
			return nil, err
		}
		add(f.doc)
	}
	for _, base := range []string{filepath.Join(in.projectPath, ".opencode"), filepath.Join(in.workdir, ".opencode")} {
		for _, d := range []string{"plugin", "plugins"} {
			entries, err := os.ReadDir(filepath.Join(base, d))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			for _, e := range entries {
				if opencodeLoadsPluginFile(filepath.Join(base, d), e) {
					set[strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}

// opencodeLoadsPluginFile reports whether OpenCode loads this entry of the
// plugin or plugins directory dir. OpenCode 1.19.6 globs
// "{plugin,plugins}/*.{ts,js}" with dot files and symbolic links included
// (tested): so a file, hidden or not, whose name ends in .ts or .js, or a
// link to one, and nothing else. Not loaded: a subdirectory or an index file
// in one, .mjs, .cjs, .tsx, .JS and other files, a link to a directory, a
// dangling link.
func opencodeLoadsPluginFile(dir string, e fs.DirEntry) bool {
	if ext := filepath.Ext(e.Name()); ext != ".ts" && ext != ".js" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, e.Name()))
	return err == nil && !info.IsDir()
}

// opencodePluginName strips the version from an npm plugin entry. File
// entries (a path or a file: URL) are left alone.
func opencodePluginName(spec string) string {
	if strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") || strings.Contains(spec, "://") {
		return spec
	}
	if i := strings.LastIndex(spec, "@"); i > 0 {
		return spec[:i]
	}
	return spec
}

// marshalCompact is json.Marshal without HTML escaping.
func marshalCompact(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
