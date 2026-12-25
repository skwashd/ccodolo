package extensions

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
)

const mcpListSample = `Checking MCP server health…

claude.ai HubSpot: https://mcp.hubspot.com/anthropic - ✔ Connected
claude.ai Gmail: https://gmailmcp.googleapis.com/mcp/v1 - ✔ Connected
claude.ai Gmail 72fb64fa: https://gmailmcp.googleapis.com/mcp/v1 - ✔ Connected
claude.ai Google Calendar: https://calendarmcp.googleapis.com/mcp/v1 - ! Needs authentication
some-local: /usr/bin/node x.js - ✔ Connected
`

func TestParseClaudeMCPList(t *testing.T) {
	got, err := ParseClaudeMCPList(mcpListSample)
	if err != nil {
		t.Fatal(err)
	}
	want := []Connector{
		{Name: "HubSpot", URL: "https://mcp.hubspot.com/anthropic"},
		{Name: "Gmail", URL: "https://gmailmcp.googleapis.com/mcp/v1"},
		{Name: "Gmail 72fb64fa", URL: "https://gmailmcp.googleapis.com/mcp/v1"},
		{Name: "Google Calendar", URL: "https://calendarmcp.googleapis.com/mcp/v1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseClaudeMCPListCRLF(t *testing.T) {
	got, err := ParseClaudeMCPList(strings.ReplaceAll(mcpListSample, "\n", "\r\n"))
	if err != nil || len(got) != 4 || got[3].URL != "https://calendarmcp.googleapis.com/mcp/v1" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestParseClaudeMCPListQueryFragmentUserinfo(t *testing.T) {
	got, err := ParseClaudeMCPList(strings.Join([]string{
		"claude.ai Q: https://q.example/mcp?key=abc&x=1 - ✔ Connected",
		"claude.ai F: https://f.example/mcp#frag - ✔ Connected",
		"claude.ai FQ: https://fq.example/mcp#frag?x - ✔ Connected",
		"claude.ai U: https://user:pass@u.example/mcp - ✔ Connected",
		"claude.ai U2: https://token@u.example/mcp - ✔ Connected",
		"claude.ai S: ftp://s.example/mcp - ✔ Connected",
		"claude.ai Plain: http://p.example/mcp",
		"claude.ai Colon: name: https://c.example/mcp - ✘ Failed to connect: timeout",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Connector{
		{Name: "Q", URL: "https://q.example/mcp", Query: true},
		{Name: "F", URL: "https://f.example/mcp"},
		{Name: "FQ", URL: "https://fq.example/mcp"},
		{Name: "Plain", URL: "http://p.example/mcp"},
		{Name: "Colon: name", URL: "https://c.example/mcp"},
	}
	// "Colon: name" is cut at the first ": http", so the name keeps its colon.
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	for _, c := range got {
		if strings.ContainsAny(c.URL, "?#") || strings.Contains(c.URL, "abc") {
			t.Errorf("saved URL keeps a query or fragment: %+v", c)
		}
	}
}

func TestParseClaudeMCPListNoConnectorsIsAnError(t *testing.T) {
	for _, out := range []string{"", "Checking MCP server health…\n\nsome-local: /usr/bin/node x.js - ✔ Connected\n", "Not logged in\n", "claude.ai X: https://u:p@x.example/ - ok\n"} {
		if got, err := ParseClaudeMCPList(out); err == nil {
			t.Errorf("%q: got %v, want an error", out, got)
		}
	}
}

func TestConnectorTable(t *testing.T) {
	dir := t.TempDir()
	if got, err := ReadConnectors(dir, agent.Claude); err != nil || got != nil {
		t.Fatalf("missing file: %v, %v", got, err)
	}
	claude := []Connector{{Name: "HubSpot", URL: "https://mcp.hubspot.com/anthropic"}, {Name: "X", URL: "https://x.example/mcp", Query: true}}
	codex := []Connector{{Name: "Gmail", ID: "connector_gmail"}}
	if err := WriteConnectors(dir, agent.Claude, claude); err != nil {
		t.Fatal(err)
	}
	if err := WriteConnectors(dir, agent.Codex, codex); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadConnectors(dir, agent.Claude); err != nil || !reflect.DeepEqual(got, claude) {
		t.Errorf("claude = %+v, %v", got, err)
	}
	if got, err := ReadConnectors(dir, agent.Codex); err != nil || !reflect.DeepEqual(got, codex) {
		t.Errorf("codex = %+v, %v", got, err)
	}
	// Rewriting one agent keeps the other's entries.
	if err := WriteConnectors(dir, agent.Claude, claude[:1]); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadConnectors(dir, agent.Codex); !reflect.DeepEqual(got, codex) {
		t.Errorf("codex entries lost: %+v", got)
	}
	if got, _ := ReadConnectors(dir, agent.Claude); len(got) != 1 {
		t.Errorf("claude = %+v", got)
	}
	if got, err := ReadConnectors(dir, agent.Copilot); err != nil || got != nil {
		t.Errorf("copilot = %+v, %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("files left behind: %v", entries)
	}
}

func TestConnectorTableUnparsable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "connectors.json")
	if err := os.WriteFile(path, []byte(`{"claude": nope`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConnectors(dir, agent.Claude); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("read: err = %v", err)
	}
	if err := WriteConnectors(dir, agent.Claude, nil); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("write: err = %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != `{"claude": nope` {
		t.Errorf("the unparsable file was overwritten: %s", data)
	}
}
