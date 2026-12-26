package extensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/fsutil"
)

// connectorsFileName is the per-project table of the connectors each agent's
// account has. It holds names and URLs, never a credential.
const connectorsFileName = "connectors.json"

// Connector is one account connector as saved in the table.
type Connector struct {
	Name string `json:"name"`
	// URL is the connector's server URL with no query string or fragment
	// (Claude Code).
	URL string `json:"url,omitempty"`
	// Query is true when the URL had a query string, which is not saved: an
	// allowlist entry then ends in "?*".
	Query bool `json:"query,omitempty"`
	// ID is the connector's identifier for agents that use one (Codex).
	ID string `json:"id,omitempty"`
}

type agentConnectors struct {
	Connectors []Connector `json:"connectors"`
}

// ConnectorsPath returns the table file of a project.
func ConnectorsPath(projectPath string) string {
	return filepath.Join(projectPath, connectorsFileName)
}

func readConnectorsFile(path string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil || doc == nil {
		if err == nil {
			err = errors.New("not a JSON object")
		}
		return nil, fmt.Errorf("%s cannot be read: %v. Fix or delete it, then refresh the connector list again", path, err)
	}
	return doc, nil
}

// ReadConnectors returns the saved connectors of one agent. A missing file,
// or no entry for the agent, is an empty table. A file that does not parse is
// an error that names it.
func ReadConnectors(projectPath string, a agent.Agent) ([]Connector, error) {
	path := ConnectorsPath(projectPath)
	doc, err := readConnectorsFile(path)
	if err != nil {
		return nil, err
	}
	raw, ok := doc[string(a)]
	if !ok {
		return nil, nil
	}
	var ac agentConnectors
	if err := json.Unmarshal(raw, &ac); err != nil {
		return nil, fmt.Errorf("%s cannot be read: the %s entry: %v. Fix or delete it, then refresh the connector list again", path, a, err)
	}
	return ac.Connectors, nil
}

// WriteConnectors replaces the saved connectors of one agent and keeps the
// other agents' entries. The file is written atomically, with no backup.
func WriteConnectors(projectPath string, a agent.Agent, list []Connector) error {
	path := ConnectorsPath(projectPath)
	doc, err := readConnectorsFile(path)
	if err != nil {
		return err
	}
	if list == nil {
		list = []Connector{}
	}
	raw, err := json.Marshal(agentConnectors{Connectors: list})
	if err != nil {
		return err
	}
	doc[string(a)] = raw
	data, err := marshalNoEscape(doc)
	if err != nil {
		return err
	}
	return fsutil.WriteFile(path, data, 0o644)
}

// marshalNoEscape renders v as indented JSON with a final newline, leaving
// <, > and & as they are. Map keys come out sorted.
func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// mcpListLine matches a connector line of `claude mcp list`: the name, then
// the first ": http(s)://" and the URL up to the next space.
var mcpListLine = regexp.MustCompile(`^claude\.ai (.+?): (https?://\S*)(?: - .*)?$`)

// ParseClaudeMCPList reads the text `claude mcp list` prints and returns the
// claude.ai connectors in it, in any state. Only lines that start with
// "claude.ai " count, and the name is saved without that prefix. A query
// string or fragment is cut from the URL, and Query is set when there was a
// query string. An entry whose URL has user information or is not http or
// https is skipped. Finding no connector is an error: unreadable output or no
// login must never read as an empty account.
func ParseClaudeMCPList(output string) ([]Connector, error) {
	var out []Connector
	seen := make(map[string]bool)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		m := mcpListLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name, raw := strings.TrimSpace(m[1]), m[2]
		if name == "" || seen[name] {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		c := Connector{Name: name, URL: raw}
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			c.URL = raw[:i]
			c.Query = raw[i] == '?'
		}
		seen[name] = true
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("no claude.ai connector found in the output of `claude mcp list`: log in to Claude Code first (the saved list is left as it was)")
	}
	return out, nil
}
