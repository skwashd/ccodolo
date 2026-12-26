package extensions

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// Where Claude Code reads managed settings fragments, and the name of the
// one ccodolo adds. Claude Code reads managed settings from nowhere else.
const claudeManagedContainerPath = "/etc/claude-code/managed-settings.d/50-ccodolo.json"

type connectorMode int

const (
	// connectorsOff: account_connectors = false, [], or a list no name of
	// which is in the saved table.
	connectorsOff connectorMode = iota
	// connectorsAll: account_connectors = true.
	connectorsAll
	// connectorsNamed: a list with at least one name found in the table.
	connectorsNamed
)

// connectorList is what a list of connector names comes to for Claude Code.
type connectorList struct {
	resolved []Connector // listed names found in the table, in list order
	table    []Connector // every connector in the table
	notices  []string
}

// claudeConnectorList looks the listed names up in the project's saved table.
// A list limits connectors by an allowlist that also covers every other MCP
// server, so it needs mcp to be set.
func claudeConnectorList(in *input) (*connectorList, error) {
	cfg := in.cfg
	if cfg.MCP == nil {
		return nil, fmt.Errorf("account_connectors lists names, which limits every MCP server for claude, so mcp must be set too. Set mcp = [] to allow no other server, or list the servers you want")
	}
	table, err := ReadConnectors(in.projectPath, agent.Claude)
	if err != nil {
		return nil, err
	}
	cl := &connectorList{table: table}
	for _, n := range cfg.AccountConnectors.Names {
		i := slices.IndexFunc(table, func(c Connector) bool { return c.Name == n })
		if i < 0 {
			cl.notices = append(cl.notices, fmt.Sprintf("account connector %q is not in the saved list for claude and stays off. Log in to the agent, then run `ccodolo --project %s --reconfigure`, which reads the list again", n, filepath.Base(in.projectPath)))
			continue
		}
		if !slices.ContainsFunc(cl.resolved, func(c Connector) bool { return c.Name == n }) {
			cl.resolved = append(cl.resolved, table[i])
		}
	}
	return cl, nil
}

// claudeManaged plans the managed settings file that holds the allowlist, and
// its mount. The allowlist is in a managed file because a repository's
// .claude/settings.json can widen one passed in --settings, and
// allowManagedMcpServersOnly stops that. Only the URL of a connector can
// allow it: its name never matches.
func claudeManaged(in *input, cl *connectorList, l *Launch) error {
	cfg := in.cfg
	var allowed []map[string]any
	// Entries are compared as values: ["npx", "a b"] and ["npx", "a", "b"]
	// print alike and are not the same command.
	add := func(e map[string]any) {
		if !slices.ContainsFunc(allowed, func(o map[string]any) bool { return reflect.DeepEqual(o, e) }) {
			allowed = append(allowed, e)
		}
	}
	// allowedURL holds every URL the allowlist lets through, without its
	// query string or fragment, as the table saves a connector's URL.
	allowedURL := make(map[string]bool)
	for _, n := range selectedServers(cfg) {
		s := cfg.MCPServers[n]
		if s.Command != "" {
			cmd := append([]string{s.Command}, s.Args...)
			if slices.ContainsFunc(cmd, func(a string) bool { return strings.Contains(a, "*") }) {
				return starError(n, "command or arguments")
			}
			add(map[string]any{"serverCommand": cmd})
			continue
		}
		if strings.Contains(s.URL, "*") {
			return starError(n, "url")
		}
		add(map[string]any{"serverUrl": s.URL})
		u := s.URL
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			u = u[:i]
		}
		allowedURL[u] = true
	}
	for _, c := range cl.resolved {
		if strings.Contains(c.URL, "*") {
			return starError(c.Name, "url")
		}
		allowedURL[c.URL] = true
		u := c.URL
		if c.Query {
			u += "?*"
		}
		add(map[string]any{"serverUrl": u})
	}

	// A connector that is not listed but has the URL of one that is, or of a
	// selected server, would be allowed by that URL, so it is denied by its
	// display name.
	var denied []map[string]string
	for _, c := range cl.table {
		if allowedURL[c.URL] && !slices.Contains(cfg.AccountConnectors.Names, c.Name) {
			denied = append(denied, map[string]string{"serverName": "claude.ai " + c.Name})
		}
	}
	slices.SortFunc(denied, func(a, b map[string]string) int { return strings.Compare(a["serverName"], b["serverName"]) })

	doc := struct {
		OnlyManaged bool                `json:"allowManagedMcpServersOnly"`
		Allowed     []map[string]any    `json:"allowedMcpServers"`
		Denied      []map[string]string `json:"deniedMcpServers,omitempty"`
	}{true, allowed, denied}
	if doc.Allowed == nil {
		doc.Allowed = []map[string]any{}
	}
	data, err := marshalNoEscape(doc)
	if err != nil {
		return err
	}
	host := filepath.Join(in.projectPath, "managed", "claude", "50-ccodolo.json")
	l.Files = append(l.Files, StaticFile{Path: host, Data: data})
	l.Mounts = append(l.Mounts, config.Volume{Host: host, Container: claudeManagedContainerPath, ReadOnly: true})
	return nil
}

func starError(name, what string) error {
	return fmt.Errorf("%q has a * in its %s. An entry in the Claude Code allowlist treats * as a wildcard, so it would allow more than this server. Change the server, or do not list account connectors", name, what)
}
