package cmd

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

func TestSplitNames(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", []string{}},
		{"  ", []string{}},
		{"linear,github", []string{"linear", "github"}},
		{" HubSpot , Google Calendar ,,Gmail", []string{"HubSpot", "Google Calendar", "Gmail"}},
		{"a,a,b", []string{"a", "b"}},
	} {
		got := splitNames(tc.in)
		if got == nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitNames(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestProjectList(t *testing.T) {
	for _, tc := range []struct {
		name         string
		want, global []string
		out          []string
		unset        bool // out is nil: the key is left unset
		errHas       string
	}{
		{name: "no global", want: []string{"a", "b"}, out: []string{"a", "b"}},
		{name: "global entries are not written", want: []string{"g", "a"}, global: []string{"g"}, out: []string{"a"}},
		{name: "equal to global leaves the key unset", want: []string{"g1", "g2"}, global: []string{"g1", "g2"}, unset: true},
		{name: "fewer than global is an error", want: []string{"a"}, global: []string{"g1", "g2"}, errHas: `"g1", "g2"`},
		{name: "one of two global is an error", want: []string{"g1", "a"}, global: []string{"g1", "g2"}, errHas: `"g2"`},
		{name: "empty saves []", want: []string{}, out: []string{}},
		{name: "empty with global entries still saves []", want: nil, global: []string{"g"}, out: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectList("--x", tc.want, tc.global)
			if tc.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errHas) || !strings.Contains(err.Error(), "--x") {
					t.Fatalf("err = %v, want it to contain %q", err, tc.errHas)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.unset {
				if got != nil {
					t.Errorf("got %#v, want nil", got)
				}
				return
			}
			if got == nil || !reflect.DeepEqual(got, tc.out) {
				t.Errorf("got %#v, want %#v", got, tc.out)
			}
		})
	}
}

// Every result goes through Save and Load and merges with the global file as
// the rules say.
func TestSetKeysSaveLoadMerge(t *testing.T) {
	global := &config.Config{
		MCP:               []string{"g"},
		AccountConnectors: config.ConnectorsList("Gmail"),
		MCPServers:        map[string]config.MCPServer{"g": {URL: "https://g.example.com/mcp"}, "p": {Command: "p"}},
	}
	for _, tc := range []struct {
		name     string
		mcp      []string
		conns    []string
		wantMCP  []string
		wantConn []string
		fileMCP  string // the line expected in the project file ("" none)
		fileConn string
	}{
		{"adds to global", []string{"g", "p"}, []string{"Gmail", "HubSpot"}, []string{"g", "p"}, []string{"Gmail", "HubSpot"}, `mcp = ["p"]`, `account_connectors = ["HubSpot"]`},
		{"equal to global", []string{"g"}, []string{"Gmail"}, []string{"g"}, []string{"Gmail"}, "", ""},
		{"none", []string{}, []string{}, []string{}, []string{}, `mcp = []`, `account_connectors = []`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proj := &config.Config{Agent: "claude"}
			if err := setMCP(proj, global, tc.mcp, "mcp"); err != nil {
				t.Fatal(err)
			}
			if err := setConnectors(proj, global, tc.conns, "account_connectors"); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			path := config.ProjectConfigPath(dir)
			if err := config.Save(proj, path); err != nil {
				t.Fatal(err)
			}
			text := readFile(t, path)
			for _, line := range []struct{ want, key string }{{tc.fileMCP, "mcp = "}, {tc.fileConn, "account_connectors = "}} {
				if line.want == "" {
					if strings.Contains(text, line.key) {
						t.Errorf("%q must not be in the file:\n%s", line.key, text)
					}
				} else if !strings.Contains(text, line.want+"\n") {
					t.Errorf("want %q in the file:\n%s", line.want, text)
				}
			}
			loaded, err := config.LoadProjectOnly(dir)
			if err != nil {
				t.Fatal(err)
			}
			merged := config.Merge(global, loaded)
			if !slices.Equal(merged.MCP, tc.wantMCP) || merged.MCP == nil {
				t.Errorf("merged mcp = %#v, want %#v", merged.MCP, tc.wantMCP)
			}
			if got := merged.AccountConnectors.List(); !slices.Equal(got, tc.wantConn) || !merged.AccountConnectors.IsList() {
				t.Errorf("merged connectors = %#v, want %#v", got, tc.wantConn)
			}
		})
	}
}

func TestCheckMCPNames(t *testing.T) {
	servers := map[string]config.MCPServer{"linear": {URL: "https://x"}, "alpha": {Command: "a"}}
	if err := checkMCPNames([]string{"linear", config.GitHubMCPServer}, servers); err != nil {
		t.Fatal(err)
	}
	err := checkMCPNames([]string{"linear", "nope"}, servers)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) || !strings.Contains(err.Error(), "defined: alpha, linear") {
		t.Fatalf("err = %v", err)
	}
	if err := checkMCPNames([]string{"x"}, nil); err == nil || !strings.Contains(err.Error(), "defined: none") {
		t.Fatalf("err = %v", err)
	}
}

func TestClaudeNeedsMCP(t *testing.T) {
	names := config.ConnectorsList("A")
	for _, tc := range []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"claude names no mcp", config.Config{Agent: "claude", AccountConnectors: names}, true},
		{"default agent is claude", config.Config{AccountConnectors: names}, true},
		{"mcp set", config.Config{Agent: "claude", AccountConnectors: names, MCP: []string{}}, false},
		{"codex", config.Config{Agent: "codex", AccountConnectors: names}, false},
		{"all", config.Config{Agent: "claude", AccountConnectors: config.ConnectorsAll()}, false},
		{"empty list", config.Config{Agent: "claude", AccountConnectors: config.ConnectorsList()}, false},
	} {
		if got := claudeNeedsMCP(&tc.cfg); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestShellSplit(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
		err  bool
	}{
		{"npx -y @acme/mcp", []string{"npx", "-y", "@acme/mcp"}, false},
		{`  one   two  `, []string{"one", "two"}, false},
		{`run "a b" 'c d' e\ f`, []string{"run", "a b", "c d", "e f"}, false},
		{`x "say \"hi\"" 'it''s'`, []string{"x", `say "hi"`, "its"}, false},
		{`x ""`, []string{"x", ""}, false},
		// In double quotes a backslash only escapes a quote or a backslash.
		{`npx server --pattern "\d+"`, []string{"npx", "server", "--pattern", `\d+`}, false},
		{`x "a\\b" "c\$d"`, []string{"x", `a\b`, `c\$d`}, false},
		{`x $HOME *`, []string{"x", "$HOME", "*"}, false},
		{`x "open`, nil, true},
		{`x 'open`, nil, true},
		{`x\`, nil, true},
		{``, nil, false},
	} {
		got, err := shellSplit(tc.in)
		if (err != nil) != tc.err || !slices.Equal(got, tc.want) {
			t.Errorf("shellSplit(%q) = %q, %v; want %q (error %v)", tc.in, got, err, tc.want, tc.err)
		}
	}
}

func TestServerInputBuild(t *testing.T) {
	t.Run("url with bearer variable", func(t *testing.T) {
		name, s, err := serverInput{Name: " linear ", Target: " https://mcp.linear.app/mcp ", Vars: " LINEAR_TOKEN "}.build()
		if err != nil || name != "linear" || s.URL != "https://mcp.linear.app/mcp" || s.BearerTokenEnv != "LINEAR_TOKEN" || s.Command != "" {
			t.Fatalf("%q %+v %v", name, s, err)
		}
	})
	t.Run("url without variable", func(t *testing.T) {
		_, s, err := serverInput{Name: "a", Target: "http://localhost:8080/mcp"}.build()
		if err != nil || s.URL != "http://localhost:8080/mcp" || s.BearerTokenEnv != "" {
			t.Fatalf("%+v %v", s, err)
		}
	})
	t.Run("command with quoting and variables", func(t *testing.T) {
		_, s, err := serverInput{Name: "a", Target: `npx -y "@acme/my server" --flag`, Vars: "API_KEY, API_URL"}.build()
		if err != nil || s.Command != "npx" || !slices.Equal(s.Args, []string{"-y", "@acme/my server", "--flag"}) || !slices.Equal(s.EnvVars, []string{"API_KEY", "API_URL"}) {
			t.Fatalf("%+v %v", s, err)
		}
	})
	for _, tc := range []struct {
		name string
		in   serverInput
		want string
	}{
		{"empty target", serverInput{Name: "a"}, "give a URL"},
		{"two variables for a url", serverInput{Name: "a", Target: "https://x.example/m", Vars: "A, B"}, "one variable name"},
		{"user info", serverInput{Name: "a", Target: "https://u:p@x.example/m"}, "user information"},
		{"space in url", serverInput{Name: "a", Target: "https://x.example/a b"}, "spaces"},
		{"unclosed quote", serverInput{Name: "a", Target: `cmd "x`}, "unclosed quote"},
	} {
		if _, _, err := tc.in.build(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestAddServerTo(t *testing.T) {
	global := &config.Config{MCPServers: map[string]config.MCPServer{"shared": {Command: "s"}}}
	proj := &config.Config{Agent: "claude", MCPServers: map[string]config.MCPServer{"mine": {Command: "m"}}}

	if err := addServerTo(proj, global, "linear", config.MCPServer{URL: "https://mcp.linear.app/mcp", BearerTokenEnv: "LINEAR_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	if proj.MCPServers["linear"].BearerTokenEnv != "LINEAR_TOKEN" || len(proj.MCPServers) != 2 {
		t.Errorf("servers = %+v", proj.MCPServers)
	}

	for _, tc := range []struct {
		name, srvName string
		srv           config.MCPServer
		want          string
	}{
		{"taken in project", "mine", config.MCPServer{Command: "x"}, "already defined in this project"},
		{"taken in global", "shared", config.MCPServer{Command: "x"}, "already defined in the global config"},
		{"bad name", "has space", config.MCPServer{Command: "x"}, "invalid server name"},
		{"empty name", "", config.MCPServer{Command: "x"}, "empty name"},
		{"reserved name", config.GitHubMCPServer, config.MCPServer{Command: "x"}, "reserved"},
		{"bad variable", "ok", config.MCPServer{Command: "x", EnvVars: []string{"not valid"}}, "invalid variable name"},
		{"bad bearer variable", "ok2", config.MCPServer{URL: "https://x.example/m", BearerTokenEnv: "a b"}, "bearer_token_env"},
	} {
		before := len(proj.MCPServers)
		err := addServerTo(proj, global, tc.srvName, tc.srv)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
		if len(proj.MCPServers) != before {
			t.Errorf("%s: the project changed after a failed add", tc.name)
		}
	}
}

func TestOrderLike(t *testing.T) {
	if got := orderLike([]string{"b", "a", "x"}, []string{"a", "c", "b"}); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Errorf("got %v", got)
	}
}

func TestExtDiffLines(t *testing.T) {
	global := &config.Config{
		MCP:               []string{"gl"},
		AccountConnectors: config.ConnectorsList("Gmail"),
		MCPServers:        map[string]config.MCPServer{"gl": {Command: "g"}, "gdef": {Command: "gd"}},
	}
	for _, tc := range []struct {
		name    string
		old     *config.Config
		new     *config.Config
		want    []string
		changed bool
	}{
		{"nothing", &config.Config{}, &config.Config{}, nil, false},
		{"false to [] is no change", &config.Config{AccountConnectors: config.ConnectorsNone()}, &config.Config{AccountConnectors: config.ConnectorsList()}, nil, false},
		{"not set to names", &config.Config{}, &config.Config{MCP: []string{"gdef", "mine"}, MCPServers: map[string]config.MCPServer{"mine": {Command: "m"}}},
			[]string{
				"  MCP servers (mcp): not set -> gdef (defined in global config), mine",
				"  MCP servers added to [mcp_servers]: mine (local, command m)",
				"  Also applies: mcp: gl (from global config); account connector: Gmail (from global config)",
			}, true},
		{"names to none", &config.Config{MCP: []string{"a"}}, &config.Config{MCP: []string{}},
			[]string{"  MCP servers (mcp): a -> none", "  Also applies: account connector: Gmail (from global config)", "  Turned off by this project: mcp: gl (from global config)"}, true},
		{"connectors all to names to unset", &config.Config{AccountConnectors: config.ConnectorsAll()}, &config.Config{AccountConnectors: config.ConnectorsList("HubSpot")},
			[]string{"  Account connectors: all -> HubSpot", "  Also applies: mcp: gl (from global config); account connector: Gmail (from global config)"}, true},
		{"names to not set", &config.Config{AccountConnectors: config.ConnectorsList("X")}, &config.Config{},
			[]string{"  Account connectors: X -> not set", "  Also applies: mcp: gl (from global config); account connector: Gmail (from global config)"}, true},
		{"none to all", &config.Config{AccountConnectors: config.ConnectorsList()}, &config.Config{AccountConnectors: config.ConnectorsAll()},
			[]string{"  Account connectors: none -> all", "  Also applies: mcp: gl (from global config)"}, true},
		{"only a server added", &config.Config{}, &config.Config{MCPServers: map[string]config.MCPServer{"r": {URL: "https://u:p@host.example/path?token=SECRET#f", BearerTokenEnv: "TOK"}}},
			[]string{"  MCP servers added to [mcp_servers]: r (remote, https://host.example/path, bearer token from TOK)"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := extDiffLines(snapshotExt(tc.old), tc.new, global)
			if changed != tc.changed || !slices.Equal(got, tc.want) {
				t.Errorf("got %q (%v), want %q (%v)", got, changed, tc.want, tc.changed)
			}
			for _, l := range got {
				if strings.Contains(l, "SECRET") || strings.Contains(l, "u:p") {
					t.Errorf("a credential reached the summary: %q", l)
				}
			}
		})
	}

	// Without global entries there is no line about them.
	lines, _ := extDiffLines(snapshotExt(&config.Config{}), &config.Config{MCP: []string{"a"}}, &config.Config{})
	if len(lines) != 1 {
		t.Errorf("lines = %q", lines)
	}
}

func TestDryRunExtFlags(t *testing.T) {
	global := &config.Config{MCPServers: map[string]config.MCPServer{"linear": {URL: "https://x.example/m"}}}
	conns := extFlags{connsSet: true, conns: []string{"HubSpot"}}
	if err := dryRunExtFlags(global, "claude", conns); err == nil || !strings.Contains(err.Error(), "--mcps") {
		t.Errorf("err = %v", err)
	}
	if err := dryRunExtFlags(global, "codex", conns); err != nil {
		t.Errorf("err = %v", err)
	}
	if err := dryRunExtFlags(global, "claude", extFlags{mcpsSet: true, mcps: []string{"nope"}}); err == nil {
		t.Error("an undefined server must be an error")
	}
}
