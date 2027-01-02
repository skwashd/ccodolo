package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// GitHubMCPServer is the reserved `mcp` name for Copilot's built-in GitHub
// server. It needs no [mcp_servers] entry, and defining one is an error.
const GitHubMCPServer = "github-mcp-server"

// MCPServer is one entry under [mcp_servers]. A server is local (command) or
// remote (url). Credential fields hold variable names, never values.
type MCPServer struct {
	// Local server fields.
	Command string            `toml:"command,omitempty"`
	Args    []string          `toml:"args"`
	Env     map[string]string `toml:"env"`
	EnvVars []string          `toml:"env_vars"`

	// Remote server fields.
	URL            string            `toml:"url,omitempty"`
	Headers        map[string]string `toml:"headers"`
	EnvHeaders     map[string]string `toml:"env_headers"`
	BearerTokenEnv string            `toml:"bearer_token_env,omitempty"`
}

// MCPFieldOrigins records which config file each field of a merged server
// came from. An unset field has an empty origin, or no map entry. EnvVars
// is keyed by variable name.
type MCPFieldOrigins struct {
	Command        StepOrigin
	Args           StepOrigin
	URL            StepOrigin
	BearerTokenEnv StepOrigin
	Env            map[string]StepOrigin
	Headers        map[string]StepOrigin
	EnvHeaders     map[string]StepOrigin
	EnvVars        map[string]StepOrigin
}

// MCPOrigin returns the origin of MCP[i], defaulting to OriginProject when
// origins were never populated: see CustomStepOrigin.
func (cfg *Config) MCPOrigin(i int) StepOrigin {
	if i < 0 || i >= len(cfg.MCPOrigins) {
		return OriginProject
	}
	return cfg.MCPOrigins[i]
}

// PluginOrigin returns the origin of Plugins[i]: see MCPOrigin.
func (cfg *Config) PluginOrigin(i int) StepOrigin {
	if i < 0 || i >= len(cfg.PluginOrigins) {
		return OriginProject
	}
	return cfg.PluginOrigins[i]
}

// MCPServerFieldOrigins returns the field origins of MCPServers[name],
// defaulting to OriginProject for every set field when origins were never
// populated: see CustomStepOrigin.
func (cfg *Config) MCPServerFieldOrigins(name string) MCPFieldOrigins {
	if o, ok := cfg.MCPServerOrigins[name]; ok {
		return o
	}
	return serverOrigins(cfg.MCPServers[name], OriginProject)
}

// localFields and remoteFields list the fields the server sets that apply to
// that kind, in a fixed order. An empty args list is not a setting.
func (s MCPServer) localFields() []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{{"command", s.Command != ""}, {"args", len(s.Args) > 0}, {"env", len(s.Env) > 0}, {"env_vars", len(s.EnvVars) > 0}} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

func (s MCPServer) remoteFields() []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{{"url", s.URL != ""}, {"headers", len(s.Headers) > 0}, {"env_headers", len(s.EnvHeaders) > 0}, {"bearer_token_env", s.BearerTokenEnv != ""}} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

// cloneServer deep-copies s. Empty maps and env_vars become nil, since an
// empty one means the same as an absent one; an empty args list stays,
// because a project may set `args = []` to drop the global arguments.
func cloneServer(s MCPServer) MCPServer {
	s.Args = slices.Clone(s.Args)
	s.Env = cloneMap(s.Env)
	s.EnvVars = slices.Clone(s.EnvVars)
	if len(s.EnvVars) == 0 {
		s.EnvVars = nil
	}
	s.Headers = cloneMap(s.Headers)
	s.EnvHeaders = cloneMap(s.EnvHeaders)
	return s
}

func cloneMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

// serverOrigins returns origins for every field s sets, all marked o.
func serverOrigins(s MCPServer, o StepOrigin) MCPFieldOrigins {
	var out MCPFieldOrigins
	if s.Command != "" {
		out.Command = o
	}
	if s.Args != nil {
		out.Args = o
	}
	if s.URL != "" {
		out.URL = o
	}
	if s.BearerTokenEnv != "" {
		out.BearerTokenEnv = o
	}
	out.Env = markKeys(slices.Collect(maps.Keys(s.Env)), o)
	out.Headers = markKeys(slices.Collect(maps.Keys(s.Headers)), o)
	out.EnvHeaders = markKeys(slices.Collect(maps.Keys(s.EnvHeaders)), o)
	out.EnvVars = markKeys(s.EnvVars, o)
	return out
}

func markKeys(keys []string, o StepOrigin) map[string]StepOrigin {
	if len(keys) == 0 {
		return nil
	}
	m := make(map[string]StepOrigin, len(keys))
	for _, k := range keys {
		m[k] = o
	}
	return m
}

// mergeLists merges two `mcp` or `plugins` lists: global entries first, then
// the project entries the global list lacks. A present but empty project list
// clears everything, global entries included. Nil is "not set" and an empty
// list is "none": nil only comes back when neither input is set, and an empty
// global list with an absent project list stays empty. Repeats inside one
// file are kept, so Validate can report them; only an entry in both files is
// kept once, as the global one.
func mergeLists(global, project []string) ([]string, []StepOrigin) {
	if project != nil && len(project) == 0 {
		return []string{}, []StepOrigin{}
	}
	if global == nil && project == nil {
		return nil, nil
	}
	out := make([]string, 0, len(global)+len(project))
	origins := make([]StepOrigin, 0, len(global)+len(project))
	for _, name := range global {
		out = append(out, name)
		origins = append(origins, OriginGlobal)
	}
	for _, name := range project {
		if slices.Contains(global, name) {
			continue
		}
		out = append(out, name)
		origins = append(origins, OriginProject)
	}
	return out, origins
}

func mergeServers(global, project map[string]MCPServer) (map[string]MCPServer, map[string]MCPFieldOrigins) {
	if len(global)+len(project) == 0 {
		return nil, nil
	}
	servers := make(map[string]MCPServer, len(global)+len(project))
	origins := make(map[string]MCPFieldOrigins, len(global)+len(project))
	for name, g := range global {
		p, inProject := project[name]
		if !inProject {
			servers[name] = cloneServer(g)
			origins[name] = serverOrigins(g, OriginGlobal)
			continue
		}
		servers[name], origins[name] = mergeServer(g, p)
	}
	for name, p := range project {
		if _, inGlobal := global[name]; !inGlobal {
			servers[name] = cloneServer(p)
			origins[name] = serverOrigins(p, OriginProject)
		}
	}
	return servers, origins
}

// startsAfresh reports whether a project entry that changes the command or
// url of a global server drops everything the global entry set. A restated
// value that equals the global one is not a change, so it still inherits: the
// project is pointing at the same program or address, and a credential the
// global entry names goes nowhere new. Anything else, including a switch from
// a command to a url, is a different server.
func startsAfresh(global, project MCPServer) bool {
	return (project.Command != "" && project.Command != global.Command) ||
		(project.URL != "" && project.URL != global.URL)
}

// mergeServer merges two definitions of one server, field by field:
// command, args, url and bearer_token_env from the project when it sets them;
// env, headers and env_headers by key with the project winning; env_vars as a
// union. A header or variable the project sets in one field replaces the same
// name in any other global field: a project Authorization (headers,
// env_headers or bearer_token_env) replaces the global one in the other two,
// and a project env key replaces a global env_vars entry and the reverse.
// Header names compare case-insensitively, variable names exactly.
func mergeServer(global, project MCPServer) (MCPServer, MCPFieldOrigins) {
	if startsAfresh(global, project) {
		return cloneServer(project), serverOrigins(project, OriginProject)
	}
	out, org := cloneServer(global), serverOrigins(global, OriginGlobal)

	if project.Command != "" {
		out.Command, org.Command = project.Command, OriginProject
	}
	if project.URL != "" {
		out.URL, org.URL = project.URL, OriginProject
	}
	if project.Args != nil {
		out.Args, org.Args = slices.Clone(project.Args), OriginProject
	}

	// Headers. The credential fields share the Authorization name.
	names := make(map[string]bool)
	for k := range project.Headers {
		names[strings.ToLower(k)] = true
	}
	for k := range project.EnvHeaders {
		names[strings.ToLower(k)] = true
	}
	if project.BearerTokenEnv != "" {
		names["authorization"] = true
	}
	if names["authorization"] {
		out.BearerTokenEnv, org.BearerTokenEnv = "", ""
	}
	if project.BearerTokenEnv != "" {
		out.BearerTokenEnv, org.BearerTokenEnv = project.BearerTokenEnv, OriginProject
	}
	inNames := func(k string) bool { return names[strings.ToLower(k)] }
	out.Headers, org.Headers = overlay(out.Headers, org.Headers, inNames, project.Headers)
	out.EnvHeaders, org.EnvHeaders = overlay(out.EnvHeaders, org.EnvHeaders, inNames, project.EnvHeaders)

	// Variables. env and env_vars name the same container variables.
	vars := make(map[string]bool)
	for k := range project.Env {
		vars[k] = true
	}
	out.Env, org.Env = overlay(out.Env, org.Env, func(k string) bool {
		return vars[k] || slices.Contains(project.EnvVars, k)
	}, project.Env)
	kept := out.EnvVars[:0]
	for _, v := range out.EnvVars {
		if vars[v] {
			delete(org.EnvVars, v)
			continue
		}
		kept = append(kept, v)
	}
	out.EnvVars = kept
	for _, v := range project.EnvVars {
		if slices.Contains(out.EnvVars, v) {
			continue
		}
		out.EnvVars = append(out.EnvVars, v)
		if org.EnvVars == nil {
			org.EnvVars = make(map[string]StepOrigin)
		}
		org.EnvVars[v] = OriginProject
	}
	if len(out.EnvVars) == 0 {
		out.EnvVars, org.EnvVars = nil, nil
	}
	return out, org
}

// overlay drops the keys of m that drop reports, then adds add, recording
// the project origin of each added key. It returns nil for an empty result.
func overlay(m map[string]string, origins map[string]StepOrigin, drop func(string) bool, add map[string]string) (map[string]string, map[string]StepOrigin) {
	for k := range m {
		if drop(k) {
			delete(m, k)
			delete(origins, k)
		}
	}
	for k, v := range add {
		if m == nil {
			m = make(map[string]string)
		}
		if origins == nil {
			origins = make(map[string]StepOrigin)
		}
		m[k] = v
		origins[k] = OriginProject
	}
	if len(m) == 0 {
		return nil, nil
	}
	return m, origins
}

// mcpServerNameRegexp limits a server name to what every agent accepts as a
// config key and what a launch argument can carry: no dots, spaces or quotes.
var mcpServerNameRegexp = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// headerNameRegexp matches an HTTP header field name (an RFC 9110 token).
var headerNameRegexp = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// ValidateMerged checks a merged config. It runs Validate, then the checks
// that cannot run on one file: every `mcp` entry is defined (or is the
// reserved github-mcp-server), and every server has a command or a url. Call
// it on the result of Merge or Load, never on a single file.
func ValidateMerged(cfg *Config) error {
	if err := Validate(cfg); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.MCPServers)) {
		s := cfg.MCPServers[name]
		if s.Command == "" && s.URL == "" {
			return fmt.Errorf("mcp_servers.%s: needs a command (local server) or a url (remote server)", name)
		}
	}
	for _, name := range cfg.MCP {
		if name == GitHubMCPServer {
			continue
		}
		if _, ok := cfg.MCPServers[name]; !ok {
			defined := "none"
			if len(cfg.MCPServers) > 0 {
				defined = strings.Join(slices.Sorted(maps.Keys(cfg.MCPServers)), ", ")
			}
			return fmt.Errorf("mcp names %q, which is not defined under [mcp_servers] (defined: %s; %s needs no entry)", name, defined, GitHubMCPServer)
		}
	}
	if err := validateGitMerged(cfg.Git); err != nil {
		return err
	}
	return validateNetworkMerged(cfg)
}

// validateMCP is the part of Validate for the new keys. It holds only checks
// that are true of a single file, so it is safe on a project-only config.
// Error text names fields and variables, never values.
func validateMCP(cfg *Config) error {
	if err := validateNameList("mcp", cfg.MCP); err != nil {
		return err
	}
	if err := validateNameList("plugins", cfg.Plugins); err != nil {
		return err
	}
	if err := validateConnectors(cfg.AccountConnectors); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.MCPServers)) {
		if err := validateServer(name, cfg.MCPServers[name]); err != nil {
			return err
		}
	}
	return nil
}

func validateNameList(key string, names []string) error {
	seen := make(map[string]bool)
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			return fmt.Errorf("empty entry in %s", key)
		}
		if seen[n] {
			return fmt.Errorf("duplicate %s entry %q", key, n)
		}
		seen[n] = true
	}
	return nil
}

// hasEnvRef reports whether a literal looks like a reference to an
// environment variable, in the forms the agents expand: $NAME, ${NAME} and
// {env:NAME}.
func hasEnvRef(v string) bool {
	return strings.Contains(v, "$") || strings.Contains(v, "{env:")
}

func validateServer(name string, s MCPServer) error {
	where := fmt.Sprintf("mcp_servers.%s", name)
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("mcp_servers has an entry with an empty name")
	}
	if name == GitHubMCPServer {
		return fmt.Errorf("%s is reserved for Copilot's built-in server and cannot be defined under [mcp_servers]; list it in mcp without an entry", GitHubMCPServer)
	}
	if !mcpServerNameRegexp.MatchString(name) {
		return fmt.Errorf("invalid server name %q under [mcp_servers]: use letters, digits, - and _ only", name)
	}

	local, remote := s.localFields(), s.remoteFields()
	switch {
	case s.Command != "" && s.URL != "":
		return fmt.Errorf("%s: has both command and url; a server is local (command) or remote (url)", where)
	case s.Command != "" && len(remote) > 0:
		return fmt.Errorf("%s: %s applies to url servers only, and this server has a command", where, remote[0])
	case s.URL != "" && len(local) > 0:
		return fmt.Errorf("%s: %s applies to command servers only, and this server has a url", where, local[0])
	case len(local) > 0 && len(remote) > 0:
		return fmt.Errorf("%s: mixes local fields (%s) with remote fields (%s)", where, strings.Join(local, ", "), strings.Join(remote, ", "))
	}

	return validateServerNames(where, s)
}

// validateServerNames checks variable and header names, literal fields and
// repeats within one server.
func validateServerNames(where string, s MCPServer) error {
	vars := make(map[string]string) // variable name -> field that set it
	addVar := func(field, v string) error {
		if !ValidEnvVarName(v) {
			return fmt.Errorf("%s: %s holds an invalid variable name (not shown, in case it is a pasted value): must match [A-Za-z_][A-Za-z0-9_]*", where, field)
		}
		if prev, ok := vars[v]; ok {
			if prev == field {
				return fmt.Errorf("%s: %s lists variable %q twice", where, field, v)
			}
			return fmt.Errorf("%s: variable %q is set in both %s and %s", where, v, prev, field)
		}
		vars[v] = field
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		if err := addVar("env", k); err != nil {
			return err
		}
		if hasEnvRef(s.Env[k]) {
			return fmt.Errorf("%s: env %q holds a variable reference; a literal is copied as written. To pass a container variable on, list its name in env_vars", where, k)
		}
	}
	for _, v := range s.EnvVars {
		if err := addVar("env_vars", v); err != nil {
			return err
		}
	}

	// Header names compare case-insensitively; bearer_token_env is the
	// Authorization header.
	headers := make(map[string]string) // lower-cased name -> field that set it
	addHeader := func(field, h string) error {
		if !headerNameRegexp.MatchString(h) {
			return fmt.Errorf("%s: %s has an invalid header name (not shown): use an HTTP header token such as X-Api-Key", where, field)
		}
		key := strings.ToLower(h)
		if prev, ok := headers[key]; ok {
			if prev == field {
				return fmt.Errorf("%s: header %q is set twice in %s", where, h, field)
			}
			return fmt.Errorf("%s: header %q is set in both %s and %s", where, h, prev, field)
		}
		headers[key] = field
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
		if err := addHeader("headers", k); err != nil {
			return err
		}
		if strings.EqualFold(k, "Authorization") {
			return fmt.Errorf("%s: headers holds a literal Authorization header, which is almost always a pasted token. Use bearer_token_env, or env_headers with a variable name", where)
		}
		if hasEnvRef(s.Headers[k]) {
			return fmt.Errorf("%s: headers %q holds a variable reference; a literal is copied as written. Use env_headers = { %q = \"VARIABLE_NAME\" }", where, k, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.EnvHeaders)) {
		if err := addHeader("env_headers", k); err != nil {
			return err
		}
		if !ValidEnvVarName(s.EnvHeaders[k]) {
			return fmt.Errorf("%s: env_headers %q names an invalid variable: must match [A-Za-z_][A-Za-z0-9_]*", where, k)
		}
	}
	if s.BearerTokenEnv != "" {
		if !ValidEnvVarName(s.BearerTokenEnv) {
			return fmt.Errorf("%s: bearer_token_env holds an invalid variable name (not shown, in case it is a pasted token): must match [A-Za-z_][A-Za-z0-9_]*", where)
		}
		if err := addHeader("bearer_token_env", "Authorization"); err != nil {
			return err
		}
	}
	return nil
}
