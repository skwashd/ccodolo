package cmd

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/skwashd/ccodolo/internal/config"
)

// The functions in this file are the logic behind the --mcps and
// --connectors flags and the MCP server and account connector screens. They
// are pure (they read and change configs, and touch no terminal), so the
// screens in extscreens.go are thin wrappers around them.

// extFlags is what --mcps and --connectors asked for. A flag that was not
// given leaves its key alone; one given empty asks for none.
type extFlags struct {
	mcpsSet, connsSet bool
	mcps, conns       []string
}

func (f extFlags) any() bool { return f.mcpsSet || f.connsSet }

// given names the flags that were given, for error text.
func (f extFlags) given() string {
	switch {
	case f.mcpsSet && f.connsSet:
		return "--mcps and --connectors"
	case f.mcpsSet:
		return "--mcps"
	default:
		return "--connectors"
	}
}

// readExtFlags reads the two flags. Changed tells "given empty" from "not
// given".
func readExtFlags(cmd *cobra.Command) extFlags {
	var f extFlags
	if cmd.Flags().Changed("mcps") {
		f.mcpsSet, f.mcps = true, splitNames(flagMCPs)
	}
	if cmd.Flags().Changed("connectors") {
		f.connsSet, f.conns = true, splitNames(flagConnectors)
	}
	return f
}

// splitNames splits a comma-separated list. Spaces around an entry go; spaces
// inside one stay (Google Calendar). Empty entries and repeats are dropped.
// The result is never nil: an empty flag means none.
func splitNames(v string) []string {
	out := []string{}
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// errClaudeNeedsMCP is the error for connector names without mcp on Claude
// Code, in the words of the flags.
var errClaudeNeedsMCP = errors.New("account_connectors lists names, which limits every MCP server for claude, so mcp must be set too: add --mcps (for example --mcps= for no servers)")

// claudeNeedsMCP reports whether a merged config lists connector names for
// Claude Code without setting mcp (any value, also an empty list).
func claudeNeedsMCP(merged *config.Config) bool {
	a := merged.Agent
	if a == "" {
		a = "claude"
	}
	return a == "claude" && merged.AccountConnectors.IsList() && len(merged.AccountConnectors.Names) > 0 && merged.MCP == nil
}

// projectList returns the value to save in the project file for a list key,
// given the wanted final selection and the global config's list. A project
// list only adds to the global one, so:
//   - a selection with entries saves those the global list lacks, and nil
//     (key left unset) when the global list already gives all of them;
//   - a selection that leaves out a global entry cannot be saved (an error);
//   - an empty selection saves an empty list, which also turns off the
//     global entries.
//
// label names the setting in the error.
func projectList(label string, want, global []string) ([]string, error) {
	if len(want) == 0 {
		return []string{}, nil
	}
	var missing []string
	for _, g := range global {
		if !slices.Contains(want, g) {
			missing = append(missing, g)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s leaves out %s, which the global config lists. A project list only adds to the global list; remove them from the global config to drop them", label, quoteNames(missing))
	}
	var out []string
	for _, n := range want {
		if !slices.Contains(global, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func quoteNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

// setMCP stores the wanted selection of mcp in the project config.
func setMCP(projectCfg, global *config.Config, want []string, label string) error {
	list, err := projectList(label, want, global.MCP)
	if err != nil {
		return err
	}
	projectCfg.MCP = list
	return nil
}

// setConnectors stores the wanted selection of account_connectors in the
// project config. An empty selection is [], and a selection the global list
// already gives leaves the key unset.
func setConnectors(projectCfg, global *config.Config, want []string, label string) error {
	list, err := projectList(label, want, global.AccountConnectors.List())
	if err != nil {
		return err
	}
	if list == nil {
		projectCfg.AccountConnectors = nil
		return nil
	}
	projectCfg.AccountConnectors = config.ConnectorsList(list...)
	return nil
}

// checkMCPNames accepts only servers defined in the merged config, and the
// reserved github-mcp-server.
func checkMCPNames(names []string, servers map[string]config.MCPServer) error {
	for _, n := range names {
		if n == config.GitHubMCPServer {
			continue
		}
		if _, ok := servers[n]; !ok {
			defined := "none"
			if len(servers) > 0 {
				defined = strings.Join(slices.Sorted(maps.Keys(servers)), ", ")
			}
			return fmt.Errorf("--mcps: server %q is not defined under [mcp_servers] (defined: %s; %s needs no entry)", n, defined, config.GitHubMCPServer)
		}
	}
	return nil
}

// applyExtFlags sets the keys the flags name in the project config, and
// leaves the other keys alone.
func applyExtFlags(projectCfg, global *config.Config, f extFlags) error {
	if f.mcpsSet {
		merged := config.Merge(global, projectCfg)
		if err := checkMCPNames(f.mcps, merged.MCPServers); err != nil {
			return err
		}
		if err := setMCP(projectCfg, global, withGlobal(global.MCP, f.mcps), "--mcps"); err != nil {
			return err
		}
	}
	if f.connsSet {
		if err := setConnectors(projectCfg, global, withGlobal(global.AccountConnectors.List(), f.conns), "--connectors"); err != nil {
			return err
		}
	}
	return nil
}

// checkExt validates the project config on its own and merged with the global
// one. With needMCP it also applies the Claude Code rule that connector names
// need mcp.
func checkExt(projectCfg, global *config.Config, needMCP bool) error {
	if err := config.Validate(projectCfg); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	merged := config.Merge(global, projectCfg)
	if err := config.ValidateMerged(merged); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if needMCP && claudeNeedsMCP(merged) {
		return errClaudeNeedsMCP
	}
	return nil
}

// withGlobal returns the selection a flag asks for: its own names, added to
// the global list, because a project list only adds to the global one. An
// empty flag value stays empty: it means none, global entries included.
func withGlobal(global, names []string) []string {
	if len(names) == 0 {
		return names
	}
	out := slices.Clone(global)
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// dryRunExtFlags checks the flags for a new project before anything is
// created or asked: the same steps as the real run, on a scratch project
// config. The screen never runs when a flag is given, so the Claude Code rule
// that connector names need mcp always applies.
func dryRunExtFlags(global *config.Config, agentName string, f extFlags) error {
	scratch := &config.Config{Agent: agentName}
	if err := applyExtFlags(scratch, global, f); err != nil {
		return err
	}
	return checkExt(scratch, global, true)
}

// extState is the project's own value of the three keys the screen changes.
type extState struct {
	MCP     []string
	Conn    *config.AccountConnectors
	Servers map[string]config.MCPServer
}

func snapshotExt(c *config.Config) extState {
	s := extState{MCP: slices.Clone(c.MCP), Conn: cloneConn(c.AccountConnectors)}
	if c.MCP != nil && s.MCP == nil {
		s.MCP = []string{}
	}
	if len(c.MCPServers) > 0 {
		s.Servers = maps.Clone(c.MCPServers)
	}
	return s
}

func cloneConn(c *config.AccountConnectors) *config.AccountConnectors {
	switch {
	case c == nil:
		return nil
	case c.IsAll():
		return config.ConnectorsAll()
	case c.IsList():
		return config.ConnectorsList(c.Names...)
	}
	return config.ConnectorsNone()
}

const fromGlobal = "(from global config)"

// definedInGlobal marks a server the project lists and the global config
// defines.
const definedInGlobal = "(defined in global config)"

// describeMCP writes a project value of mcp: not set, none, or the names.
// A server defined only in the global config is marked.
func describeMCP(l []string, global, project *config.Config) string {
	switch {
	case l == nil:
		return "not set"
	case len(l) == 0:
		return "none"
	}
	out := make([]string, len(l))
	for i, n := range l {
		out[i] = n
		if _, inG := global.MCPServers[n]; inG {
			if _, inP := project.MCPServers[n]; !inP {
				out[i] += " " + definedInGlobal
			}
		}
	}
	return strings.Join(out, ", ")
}

// describeConn writes a project value of account_connectors: not set, none,
// all, or the names.
func describeConn(c *config.AccountConnectors) string {
	switch {
	case c == nil:
		return "not set"
	case c.IsAll():
		return "all"
	case len(c.Names) == 0:
		return "none"
	}
	return strings.Join(c.Names, ", ")
}

// extDiffLines returns the summary lines for the mcp, account_connectors and
// mcp_servers changes between old and the project config, and whether there
// are any.
func extDiffLines(old extState, projectCfg, global *config.Config) ([]string, bool) {
	var lines []string
	oldMCP, newMCP := describeMCP(old.MCP, global, &config.Config{MCPServers: old.Servers}), describeMCP(projectCfg.MCP, global, projectCfg)
	mcpChanged := oldMCP != newMCP
	if mcpChanged {
		lines = append(lines, fmt.Sprintf("  MCP servers (mcp): %s -> %s", oldMCP, newMCP))
	}
	oldConn, newConn := describeConn(old.Conn), describeConn(projectCfg.AccountConnectors)
	connChanged := oldConn != newConn
	if connChanged {
		lines = append(lines, fmt.Sprintf("  Account connectors: %s -> %s", oldConn, newConn))
	}
	var added []string
	for _, name := range slices.Sorted(maps.Keys(projectCfg.MCPServers)) {
		if s, ok := old.Servers[name]; !ok || !serverEqual(s, projectCfg.MCPServers[name]) {
			added = append(added, name+" ("+describeServer(projectCfg.MCPServers[name])+")")
		}
	}
	if len(added) > 0 {
		lines = append(lines, "  MCP servers added to [mcp_servers]: "+strings.Join(added, ", "))
	}
	if mcpChanged || connChanged {
		// What the global lists add to the project's, or what the project
		// turns off: an empty project list clears the global entries, and
		// true or false replaces a global list of connectors.
		var also, off []string
		for _, n := range global.MCP {
			if projectCfg.MCP != nil && len(projectCfg.MCP) == 0 {
				off = append(off, "mcp: "+n+" "+fromGlobal)
			} else {
				also = append(also, "mcp: "+n+" "+fromGlobal)
			}
		}
		pc := projectCfg.AccountConnectors
		for _, n := range global.AccountConnectors.List() {
			switch {
			case pc == nil || len(pc.Names) > 0:
				also = append(also, "account connector: "+n+" "+fromGlobal)
			case !pc.IsAll():
				off = append(off, "account connector: "+n+" "+fromGlobal)
			}
		}
		if len(also) > 0 {
			lines = append(lines, "  Also applies: "+strings.Join(also, "; "))
		}
		if len(off) > 0 {
			lines = append(lines, "  Turned off by this project: "+strings.Join(off, "; "))
		}
	}
	return lines, mcpChanged || connChanged || len(added) > 0
}

func serverEqual(a, b config.MCPServer) bool {
	return a.Command == b.Command && slices.Equal(a.Args, b.Args) && a.URL == b.URL &&
		a.BearerTokenEnv == b.BearerTokenEnv && slices.Equal(a.EnvVars, b.EnvVars)
}

// describeServer names the kind and target of a server for the summary. A
// URL is shown without user information, query or fragment: it may carry a
// token. Variables are shown by name.
func describeServer(s config.MCPServer) string {
	if s.URL != "" {
		out := "remote, " + safeURL(s.URL)
		if s.BearerTokenEnv != "" {
			out += ", bearer token from " + s.BearerTokenEnv
		}
		return out
	}
	out := "local, command " + s.Command
	if len(s.EnvVars) > 0 {
		out += ", passes on " + strings.Join(s.EnvVars, ", ")
	}
	return out
}

// safeURL drops user information, query and fragment from a URL.
func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			return raw[:i]
		}
		return raw
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// ----- adding a server -----

// serverInput is what the add-a-server screen collects. It holds names of
// variables, never a secret value.
type serverInput struct {
	Name   string
	Target string // a URL, or a command with arguments
	Vars   string // URL: one variable with a bearer token; command: names to pass on
}

// isURLTarget reports whether a target is a URL (http or https).
func isURLTarget(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}

// build turns the input into a server definition.
func (in serverInput) build() (string, config.MCPServer, error) {
	name := strings.TrimSpace(in.Name)
	target := strings.TrimSpace(in.Target)
	vars := strings.TrimSpace(in.Vars)
	if target == "" {
		return "", config.MCPServer{}, errors.New("give a URL (http:// or https://) or a command")
	}
	if isURLTarget(target) {
		if strings.ContainsAny(target, " \t\r\n") {
			return "", config.MCPServer{}, errors.New("a URL cannot contain spaces")
		}
		if u, err := url.Parse(target); err != nil || u.Host == "" {
			return "", config.MCPServer{}, errors.New("the URL has no host")
		} else if u.User != nil {
			return "", config.MCPServer{}, errors.New("the URL holds user information, which is almost always a pasted credential; give the name of a variable that holds a bearer token instead")
		}
		if strings.ContainsAny(vars, ", \t") {
			return "", config.MCPServer{}, errors.New("a URL server takes one variable name, for a bearer token")
		}
		return name, config.MCPServer{URL: target, BearerTokenEnv: vars}, nil
	}
	parts, err := shellSplit(target)
	if err != nil {
		return "", config.MCPServer{}, err
	}
	if len(parts) == 0 {
		return "", config.MCPServer{}, errors.New("give a URL (http:// or https://) or a command")
	}
	s := config.MCPServer{Command: parts[0]}
	if len(parts) > 1 {
		s.Args = parts[1:]
	}
	if names := splitNames(vars); len(names) > 0 {
		s.EnvVars = names
	}
	return name, s, nil
}

// shellSplit splits a command line into words with simple shell quoting:
// single quotes keep everything, double quotes keep everything but allow a
// backslash before a quote or backslash, and a backslash outside quotes
// escapes the next character. Nothing is expanded.
func shellSplit(s string) ([]string, error) {
	var (
		words   []string
		cur     strings.Builder
		inWord  bool
		quote   rune
		escaped bool
	)
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			// Inside double quotes a backslash only escapes a quote or a
			// backslash, as in a shell: "\d+" keeps its backslash.
			if quote == '"' && r != '"' && r != '\\' {
				cur.WriteRune('\\')
			}
			cur.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n':
			flush()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("the command has an unclosed quote")
	}
	if escaped {
		return nil, errors.New("the command ends with a backslash")
	}
	flush()
	return words, nil
}

// addServerTo adds a server to the project's [mcp_servers], through the same
// checks as a config file: Validate on the project and ValidateMerged on the
// merge with the global config. Nothing changes when a check fails.
func addServerTo(projectCfg, global *config.Config, name string, s config.MCPServer) error {
	if name != "" {
		if _, ok := projectCfg.MCPServers[name]; ok {
			return fmt.Errorf("a server named %q is already defined in this project", name)
		}
		if _, ok := global.MCPServers[name]; ok {
			return fmt.Errorf("a server named %q is already defined in the global config", name)
		}
	}
	cand := *projectCfg
	cand.MCPServers = maps.Clone(projectCfg.MCPServers)
	if cand.MCPServers == nil {
		cand.MCPServers = map[string]config.MCPServer{}
	}
	cand.MCPServers[name] = s
	if err := config.Validate(&cand); err != nil {
		return err
	}
	if err := config.ValidateMerged(config.Merge(global, &cand)); err != nil {
		return err
	}
	projectCfg.MCPServers = cand.MCPServers
	return nil
}

// orderLike returns names in the order of current first, then the rest as
// given, so saving a list does not reorder what is already there.
func orderLike(current, names []string) []string {
	var out []string
	for _, n := range current {
		if slices.Contains(names, n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
