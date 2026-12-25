package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// secretMarker stands in for a pasted token. No error may contain it.
const secretMarker = "ghp_SECRETMARKER123"

func TestMergeLists(t *testing.T) {
	tests := []struct {
		name            string
		global, project []string
		want            []string // nil means the result must be nil
		wantOrigins     []StepOrigin
	}{
		{"both absent", nil, nil, nil, nil},
		{"global only", []string{"a", "b"}, nil, []string{"a", "b"}, []StepOrigin{OriginGlobal, OriginGlobal}},
		{"project only", nil, []string{"a"}, []string{"a"}, []StepOrigin{OriginProject}},
		{
			"union, global first, shared kept once",
			[]string{"a", "b"}, []string{"b", "c"},
			[]string{"a", "b", "c"}, []StepOrigin{OriginGlobal, OriginGlobal, OriginProject},
		},
		{"empty project clears global", []string{"a", "b"}, []string{}, []string{}, []StepOrigin{}},
		{"empty project, absent global", nil, []string{}, []string{}, []StepOrigin{}},
		{"empty project, empty global", []string{}, []string{}, []string{}, []StepOrigin{}},
		{"empty global, absent project stays empty", []string{}, nil, []string{}, []StepOrigin{}},
		{"empty global, project names", []string{}, []string{"a"}, []string{"a"}, []StepOrigin{OriginProject}},
		{
			"repeat inside one file is kept for Validate",
			[]string{"a", "a"}, nil,
			[]string{"a", "a"}, []StepOrigin{OriginGlobal, OriginGlobal},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			global, project := &Config{MCP: tt.global, Plugins: tt.global}, &Config{MCP: tt.project, Plugins: tt.project}
			merged := Merge(global, project)
			for key, got := range map[string][]string{"mcp": merged.MCP, "plugins": merged.Plugins} {
				if (got == nil) != (tt.want == nil) || !reflect.DeepEqual(got, tt.want) {
					t.Errorf("%s = %#v, want %#v", key, got, tt.want)
				}
			}
			if tt.want != nil {
				if !reflect.DeepEqual(merged.MCPOrigins, tt.wantOrigins) || !reflect.DeepEqual(merged.PluginOrigins, tt.wantOrigins) {
					t.Errorf("origins = %v / %v, want %v", merged.MCPOrigins, merged.PluginOrigins, tt.wantOrigins)
				}
			}
		})
	}
}

func TestMergeListsDoNotAliasInputs(t *testing.T) {
	global := &Config{MCP: []string{"a"}, Plugins: []string{"p"}}
	project := &Config{}
	merged := Merge(global, project)
	merged.MCP[0], merged.Plugins[0] = "changed", "changed"
	if global.MCP[0] != "a" || global.Plugins[0] != "p" {
		t.Errorf("Merge result shares its backing array with the global config: %v %v", global.MCP, global.Plugins)
	}
}

func TestMergeAccountConnectors(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name            string
		global, project *bool
		want            *bool
	}{
		{"both unset", nil, nil, nil},
		{"global only", &yes, nil, &yes},
		{"project only", nil, &yes, &yes},
		{"project false beats global true", &yes, &no, &no},
		{"project true beats global false", &no, &yes, &yes},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged := Merge(&Config{AccountConnectors: tt.global}, &Config{AccountConnectors: tt.project})
			if !reflect.DeepEqual(merged.AccountConnectors, tt.want) {
				t.Errorf("got %v, want %v", merged.AccountConnectors, tt.want)
			}
			if merged.AccountConnectors != nil && (merged.AccountConnectors == tt.global || merged.AccountConnectors == tt.project) {
				t.Error("Merge returned a pointer into an input")
			}
		})
	}
}

func strMap(m ...string) map[string]string {
	out := make(map[string]string)
	for i := 0; i < len(m); i += 2 {
		out[m[i]] = m[i+1]
	}
	return out
}

func TestMergeServer(t *testing.T) {
	tests := []struct {
		name            string
		global, project MCPServer
		want            MCPServer
	}{
		{
			name:    "project overrides only the credential and keeps the url",
			global:  MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{BearerTokenEnv: "ACME_TOKEN"},
			want:    MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "ACME_TOKEN"},
		},
		{
			name:    "changed url inherits nothing",
			global:  MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "GITHUB_TOKEN", Headers: strMap("X-Org", "a"), EnvHeaders: strMap("X-Key", "KEY")},
			project: MCPServer{URL: "https://other.example.com", Headers: strMap("X-Team", "b")},
			want:    MCPServer{URL: "https://other.example.com", Headers: strMap("X-Team", "b")},
		},
		{
			name:    "restating the same url is not a change and still inherits",
			global:  MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{URL: "https://mcp.example.com", Headers: strMap("X-Team", "b")},
			want:    MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "GITHUB_TOKEN", Headers: strMap("X-Team", "b")},
		},
		{
			name:    "a url that differs only in case is a change",
			global:  MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{URL: "https://MCP.example.com"},
			want:    MCPServer{URL: "https://MCP.example.com"},
		},
		{
			name:    "changed command inherits nothing",
			global:  MCPServer{Command: "uvx", Args: []string{"a"}, Env: strMap("A", "1"), EnvVars: []string{"TOKEN"}},
			project: MCPServer{Command: "npx", Args: []string{"b"}},
			want:    MCPServer{Command: "npx", Args: []string{"b"}},
		},
		{
			name:    "restating the same command inherits",
			global:  MCPServer{Command: "uvx", Args: []string{"a"}, Env: strMap("A", "1"), EnvVars: []string{"TOKEN"}},
			project: MCPServer{Command: "uvx", Env: strMap("B", "2")},
			want:    MCPServer{Command: "uvx", Args: []string{"a"}, Env: strMap("A", "1", "B", "2"), EnvVars: []string{"TOKEN"}},
		},
		{
			name:    "switching from command to url inherits nothing",
			global:  MCPServer{Command: "uvx", Args: []string{"a"}, EnvVars: []string{"TOKEN"}},
			project: MCPServer{URL: "https://mcp.example.com"},
			want:    MCPServer{URL: "https://mcp.example.com"},
		},
		{
			name:    "switching from url to command inherits nothing",
			global:  MCPServer{URL: "https://mcp.example.com", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{Command: "uvx"},
			want:    MCPServer{Command: "uvx"},
		},
		{
			name:    "args: project list replaces, even when empty",
			global:  MCPServer{Command: "uvx", Args: []string{"a", "b"}},
			project: MCPServer{Args: []string{}},
			want:    MCPServer{Command: "uvx", Args: []string{}},
		},
		{
			name:    "args: absent in project keeps global",
			global:  MCPServer{Command: "uvx", Args: []string{"a"}},
			project: MCPServer{EnvVars: []string{"X"}},
			want:    MCPServer{Command: "uvx", Args: []string{"a"}, EnvVars: []string{"X"}},
		},
		{
			name:    "env merges by key, project wins",
			global:  MCPServer{Command: "uvx", Env: strMap("A", "g", "B", "g")},
			project: MCPServer{Env: strMap("B", "p", "C", "p")},
			want:    MCPServer{Command: "uvx", Env: strMap("A", "g", "B", "p", "C", "p")},
		},
		{
			name:    "env_vars union, global first",
			global:  MCPServer{Command: "uvx", EnvVars: []string{"A", "B"}},
			project: MCPServer{EnvVars: []string{"B", "C"}},
			want:    MCPServer{Command: "uvx", EnvVars: []string{"A", "B", "C"}},
		},
		{
			name:    "project env replaces a global env_vars entry",
			global:  MCPServer{Command: "uvx", EnvVars: []string{"A", "B"}},
			project: MCPServer{Env: strMap("A", "literal")},
			want:    MCPServer{Command: "uvx", Env: strMap("A", "literal"), EnvVars: []string{"B"}},
		},
		{
			name:    "project env_vars replaces a global env entry",
			global:  MCPServer{Command: "uvx", Env: strMap("A", "literal", "B", "x")},
			project: MCPServer{EnvVars: []string{"A"}},
			want:    MCPServer{Command: "uvx", Env: strMap("B", "x"), EnvVars: []string{"A"}},
		},
		{
			name:    "env_vars emptied by an override is nil",
			global:  MCPServer{Command: "uvx", EnvVars: []string{"A"}},
			project: MCPServer{Env: strMap("A", "x")},
			want:    MCPServer{Command: "uvx", Env: strMap("A", "x")},
		},
		{
			name:    "headers merge by key, names compare case-insensitively, project spelling wins",
			global:  MCPServer{URL: "https://m", Headers: strMap("X-Org", "g", "X-Keep", "g")},
			project: MCPServer{Headers: strMap("x-org", "p")},
			want:    MCPServer{URL: "https://m", Headers: strMap("x-org", "p", "X-Keep", "g")},
		},
		{
			name:    "env_headers merge case-insensitively",
			global:  MCPServer{URL: "https://m", EnvHeaders: strMap("X-Key", "GKEY", "X-Keep", "KEEP")},
			project: MCPServer{EnvHeaders: strMap("X-KEY", "PKEY")},
			want:    MCPServer{URL: "https://m", EnvHeaders: strMap("X-KEY", "PKEY", "X-Keep", "KEEP")},
		},
		{
			name:    "project env_headers replaces a global header of the same name",
			global:  MCPServer{URL: "https://m", Headers: strMap("X-Key", "literal")},
			project: MCPServer{EnvHeaders: strMap("x-key", "PKEY")},
			want:    MCPServer{URL: "https://m", EnvHeaders: strMap("x-key", "PKEY")},
		},
		{
			name:    "project header replaces a global env_headers entry of the same name",
			global:  MCPServer{URL: "https://m", EnvHeaders: strMap("X-Key", "GKEY")},
			project: MCPServer{Headers: strMap("X-KEY", "literal")},
			want:    MCPServer{URL: "https://m", Headers: strMap("X-KEY", "literal")},
		},
		{
			name:    "project env_headers Authorization replaces a global bearer_token_env",
			global:  MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{EnvHeaders: strMap("Authorization", "ACME_AUTH")},
			want:    MCPServer{URL: "https://m", EnvHeaders: strMap("Authorization", "ACME_AUTH")},
		},
		{
			name:    "project env_headers authorization in other case replaces a global bearer_token_env",
			global:  MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{EnvHeaders: strMap("AUTHORIZATION", "ACME_AUTH")},
			want:    MCPServer{URL: "https://m", EnvHeaders: strMap("AUTHORIZATION", "ACME_AUTH")},
		},
		{
			name:    "project bearer_token_env replaces a global env_headers Authorization",
			global:  MCPServer{URL: "https://m", EnvHeaders: strMap("authorization", "G_AUTH", "X-Keep", "KEEP")},
			project: MCPServer{BearerTokenEnv: "ACME_TOKEN"},
			want:    MCPServer{URL: "https://m", EnvHeaders: strMap("X-Keep", "KEEP"), BearerTokenEnv: "ACME_TOKEN"},
		},
		{
			name:    "project bearer_token_env replaces a global literal Authorization header",
			global:  MCPServer{URL: "https://m", Headers: strMap("Authorization", "x", "X-Keep", "k")},
			project: MCPServer{BearerTokenEnv: "ACME_TOKEN"},
			want:    MCPServer{URL: "https://m", Headers: strMap("X-Keep", "k"), BearerTokenEnv: "ACME_TOKEN"},
		},
		{
			name:    "project Authorization header replaces a global bearer_token_env",
			global:  MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{Headers: strMap("Authorization", "x")},
			want:    MCPServer{URL: "https://m", Headers: strMap("Authorization", "x")},
		},
		{
			name:    "an unrelated project header leaves the global bearer_token_env",
			global:  MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{EnvHeaders: strMap("X-Key", "KEY")},
			want:    MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN", EnvHeaders: strMap("X-Key", "KEY")},
		},
		{
			name:    "project sets nothing: the global entry stands",
			global:  MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN"},
			project: MCPServer{},
			want:    MCPServer{URL: "https://m", BearerTokenEnv: "GITHUB_TOKEN"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged := Merge(
				&Config{MCPServers: map[string]MCPServer{"srv": tt.global}},
				&Config{MCPServers: map[string]MCPServer{"srv": tt.project}},
			)
			if got := merged.MCPServers["srv"]; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

func TestMergeServersUnionByName(t *testing.T) {
	merged := Merge(
		&Config{MCPServers: map[string]MCPServer{"g": {Command: "a"}, "both": {Command: "a"}}},
		&Config{MCPServers: map[string]MCPServer{"p": {URL: "https://p"}, "both": {Args: []string{"x"}}}},
	)
	want := map[string]MCPServer{
		"g":    {Command: "a"},
		"p":    {URL: "https://p"},
		"both": {Command: "a", Args: []string{"x"}},
	}
	if !reflect.DeepEqual(merged.MCPServers, want) {
		t.Errorf("got %#v\nwant %#v", merged.MCPServers, want)
	}
	if got := Merge(&Config{}, &Config{}).MCPServers; got != nil {
		t.Errorf("no servers merged to %#v, want nil", got)
	}
}

func TestMergeServerOrigins(t *testing.T) {
	merged := Merge(
		&Config{MCPServers: map[string]MCPServer{
			"srv":  {Command: "uvx", Args: []string{"a"}, Env: strMap("A", "g", "B", "g"), EnvVars: []string{"X", "Y"}},
			"rem":  {URL: "https://m", BearerTokenEnv: "G", Headers: strMap("X-Org", "g")},
			"gone": {URL: "https://old", BearerTokenEnv: "OLD"},
		}},
		&Config{MCPServers: map[string]MCPServer{
			"srv":  {Env: strMap("B", "p"), EnvVars: []string{"Y", "Z"}},
			"rem":  {EnvHeaders: strMap("Authorization", "P_AUTH"), Headers: strMap("x-org", "p")},
			"gone": {URL: "https://new"},
			"mine": {Command: "c"},
		}},
	)
	want := map[string]MCPFieldOrigins{
		"srv": {
			Command: OriginGlobal, Args: OriginGlobal,
			Env:     map[string]StepOrigin{"A": OriginGlobal, "B": OriginProject},
			EnvVars: map[string]StepOrigin{"X": OriginGlobal, "Y": OriginGlobal, "Z": OriginProject},
		},
		"rem": {
			URL:        OriginGlobal,
			Headers:    map[string]StepOrigin{"x-org": OriginProject},
			EnvHeaders: map[string]StepOrigin{"Authorization": OriginProject},
		},
		"gone": {URL: OriginProject},
		"mine": {Command: OriginProject},
	}
	if !reflect.DeepEqual(merged.MCPServerOrigins, want) {
		t.Errorf("got  %#v\nwant %#v", merged.MCPServerOrigins, want)
	}
	if got := merged.MCPServerFieldOrigins("rem"); got.URL != OriginGlobal {
		t.Errorf("accessor URL origin = %q", got.URL)
	}

	// Without Merge, every set field defaults to the project.
	bare := &Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", EnvHeaders: strMap("K", "V")}}}
	got := bare.MCPServerFieldOrigins("x")
	if got.URL != OriginProject || got.EnvHeaders["K"] != OriginProject {
		t.Errorf("unpopulated origins = %#v, want project", got)
	}
}

// Merge must not hand out, or change, the maps and slices of its inputs.
func TestMergeServersDoNotAliasInputs(t *testing.T) {
	build := func() (*Config, *Config) {
		return &Config{MCPServers: map[string]MCPServer{
			"both": {Command: "uvx", Args: []string{"a"}, Env: strMap("A", "g"), EnvVars: []string{"X"}},
			"only": {URL: "https://m", Headers: strMap("H", "g"), EnvHeaders: strMap("E", "G")},
			"rem":  {URL: "https://r", Headers: strMap("H", "g"), EnvHeaders: strMap("E", "G"), BearerTokenEnv: "T"},
		}}, &Config{MCPServers: map[string]MCPServer{
			"both": {Args: []string{"b"}, Env: strMap("B", "p", "X", "lit"), EnvVars: []string{"Y"}},
			"new":  {Command: "c", Args: []string{"z"}, Env: strMap("K", "v"), EnvVars: []string{"W"}},
			"rem":  {URL: "https://changed", Headers: strMap("H2", "p")},
		}}
	}
	global, project := build()
	merged := Merge(global, project)

	// Scribble over everything the result holds.
	for name, srv := range merged.MCPServers {
		for i := range srv.Args {
			srv.Args[i] = "scribble"
		}
		for i := range srv.EnvVars {
			srv.EnvVars[i] = "scribble"
		}
		for _, m := range []map[string]string{srv.Env, srv.Headers, srv.EnvHeaders} {
			for k := range m {
				m[k] = "scribble"
				delete(m, k)
			}
		}
		merged.MCPServers[name] = srv
	}

	wantGlobal, wantProject := build()
	if !reflect.DeepEqual(global, wantGlobal) {
		t.Errorf("global changed: %#v", global.MCPServers)
	}
	if !reflect.DeepEqual(project, wantProject) {
		t.Errorf("project changed: %#v", project.MCPServers)
	}
}

func TestSaveAndLoadLists(t *testing.T) {
	tests := []struct {
		name string
		mcp  []string // nil = missing
	}{
		{"missing", nil},
		{"empty", []string{}},
		{"filled", []string{"github", "aws-docs"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ccodolo.toml")
			in := &Config{Agent: "claude", MCP: tt.mcp, Plugins: tt.mcp}
			if err := Save(in, path); err != nil {
				t.Fatal(err)
			}
			got, err := loadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for key, list := range map[string][]string{"mcp": got.MCP, "plugins": got.Plugins} {
				if (list == nil) != (tt.mcp == nil) {
					t.Errorf("%s: nil = %v after reload, want %v", key, list == nil, tt.mcp == nil)
				}
				if !reflect.DeepEqual(list, tt.mcp) {
					t.Errorf("%s = %#v, want %#v", key, list, tt.mcp)
				}
			}

			// A second save and reload changes nothing: --reconfigure does this.
			if err := Save(got, path); err != nil {
				t.Fatal(err)
			}
			again, err := loadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, again) || (again.MCP == nil) != (tt.mcp == nil) {
				t.Errorf("second round trip differs: %#v vs %#v", got, again)
			}
		})
	}
}

func TestSaveAndLoadServers(t *testing.T) {
	yes := true
	in := &Config{
		AccountConnectors: &yes,
		MCP:               []string{"github", "docs"},
		MCPServers: map[string]MCPServer{
			"github": {URL: "https://mcp.example.com/mcp", BearerTokenEnv: "GITHUB_TOKEN", Headers: strMap("X-Org", "acme"), EnvHeaders: strMap("X-Key", "KEY")},
			"docs":   {Command: "uvx", Args: []string{"example-aws-docs-server"}, Env: strMap("LANG", "C"), EnvVars: []string{"AWS_PROFILE"}},
			"bare":   {Command: "x", Args: []string{}},
		},
	}
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	if err := Save(in, path); err != nil {
		t.Fatal(err)
	}
	got, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.MCPServers, in.MCPServers) || !reflect.DeepEqual(got.MCP, in.MCP) || *got.AccountConnectors != true {
		t.Errorf("round trip differs:\n got %#v\nwant %#v", got, in)
	}
	data, _ := readTestFile(t, path)
	if strings.Contains(data, "Origins") {
		t.Errorf("saved file holds origins:\n%s", data)
	}
}

func TestSaveKeepsTopLevelKeysBeforeTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	cfg := &Config{
		Agent: "claude", MCP: []string{"a"}, Plugins: []string{},
		MCPServers: map[string]MCPServer{"a": {Command: "x"}},
	}
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	data, _ := readTestFile(t, path)
	table := strings.Index(data, "\n[")
	for _, key := range []string{"mcp = ", "plugins = ", "agent = "} {
		i := strings.Index(data, key)
		if i < 0 || i > table {
			t.Errorf("%q is missing or after the first table:\n%s", key, data)
		}
	}
}

func TestLoadRejectsUnknownServerKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	writeTestFile(t, path, "[mcp_servers.x]\ncommand = \"a\"\nbearer_token = \"oops\"\n")
	if _, err := loadFile(path); err == nil || !strings.Contains(err.Error(), "bearer_token") {
		t.Errorf("err = %v, want unknown key bearer_token", err)
	}
}

func TestValidateMCP(t *testing.T) {
	local := MCPServer{Command: "uvx"}
	remote := MCPServer{URL: "https://mcp.example.com"}
	with := func(base MCPServer, f func(*MCPServer)) MCPServer {
		f(&base)
		return base
	}
	tests := []struct {
		name    string
		cfg     Config
		wantErr string // empty: valid
	}{
		{"valid local and remote", Config{MCP: []string{"l", "r"}, MCPServers: map[string]MCPServer{
			"l": with(local, func(s *MCPServer) { s.Args = []string{"a"}; s.Env = strMap("LANG", "C"); s.EnvVars = []string{"TOKEN"} }),
			"r": with(remote, func(s *MCPServer) {
				s.BearerTokenEnv = "TOKEN"
				s.Headers = strMap("X-Org", "acme")
				s.EnvHeaders = strMap("X-Key", "KEY")
			}),
		}}, ""},
		{"reserved name in mcp needs no entry", Config{MCP: []string{GitHubMCPServer}}, ""},
		{"empty lists are valid", Config{MCP: []string{}, Plugins: []string{}}, ""},

		{"empty mcp entry", Config{MCP: []string{"a", " "}}, "empty entry in mcp"},
		{"duplicate mcp entry", Config{MCP: []string{"a", "a"}}, `duplicate mcp entry "a"`},
		{"empty plugins entry", Config{Plugins: []string{""}}, "empty entry in plugins"},
		{"duplicate plugins entry", Config{Plugins: []string{"x@m", "x@m"}}, `duplicate plugins entry "x@m"`},
		{"empty server name", Config{MCPServers: map[string]MCPServer{"": local}}, "empty name"},
		{"server name with a dot", Config{MCPServers: map[string]MCPServer{"a.b": local}}, "invalid server name"},
		{"server name with a space", Config{MCPServers: map[string]MCPServer{"a b": local}}, "invalid server name"},
		{"reserved server name defined", Config{MCPServers: map[string]MCPServer{GitHubMCPServer: remote}}, "reserved"},

		{"both command and url", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", URL: "https://x"}}}, "both command and url"},
		{"command with headers", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Headers: strMap("X", "y")}}}, "headers applies to url servers only"},
		{"command with env_headers", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", EnvHeaders: strMap("X", "Y")}}}, "env_headers applies to url servers only"},
		{"command with bearer_token_env", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", BearerTokenEnv: "T"}}}, "bearer_token_env applies to url servers only"},
		{"url with args", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Args: []string{"a"}}}}, "args applies to command servers only"},
		{"url with env", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Env: strMap("A", "b")}}}, "env applies to command servers only"},
		{"url with env_vars", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", EnvVars: []string{"A"}}}}, "env_vars applies to command servers only"},
		{"url with an empty args list is fine", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Args: []string{}}}}, ""},
		{"local and remote fields with neither command nor url", Config{MCPServers: map[string]MCPServer{"x": {Args: []string{"a"}, BearerTokenEnv: "T"}}}, "mixes local fields"},

		{"override-only entry is valid in a single file", Config{MCPServers: map[string]MCPServer{"x": {BearerTokenEnv: "ACME_TOKEN"}}}, ""},
		{"mcp may name a server the other file defines", Config{MCP: []string{"only-in-global"}}, ""},

		{"env_vars invalid name", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", EnvVars: []string{"1BAD"}}}}, "invalid variable name"},
		{"env_vars name that is a pasted value", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", EnvVars: []string{"Bearer " + secretMarker}}}}, "invalid variable name"},
		{"env key invalid", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("a-b", "1")}}}, "invalid variable name"},
		{"env_headers invalid variable", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", EnvHeaders: strMap("X-Key", "not valid")}}}, "invalid variable"},
		{"env_headers empty variable", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", EnvHeaders: strMap("X-Key", "")}}}, "invalid variable"},
		{"bearer_token_env invalid", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", BearerTokenEnv: "Bearer " + secretMarker}}}, "invalid variable name"},
		{"header name invalid", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("X Bad", "v")}}}, "invalid header name"},
		{"header name empty", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", EnvHeaders: strMap("", "V")}}}, "invalid header name"},

		{"$NAME in env", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("TOKEN", "$GITHUB_TOKEN")}}}, "list its name in env_vars"},
		{"${NAME} in env", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("TOKEN", "${GITHUB_TOKEN}")}}}, "env_vars"},
		{"{env:NAME} in env", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("TOKEN", "{env:GITHUB_TOKEN}")}}}, "env_vars"},
		{"$ inside a longer env value", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("P", "pre-$X")}}}, "env_vars"},
		{"$NAME in a header", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("X-Key", "$KEY")}}}, "env_headers"},
		{"{env:NAME} in a header", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("X-Key", "{env:KEY}")}}}, "env_headers"},
		{"literal Authorization header", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("Authorization", "Bearer "+secretMarker)}}}, "bearer_token_env"},
		{"literal authorization header in lower case", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("authorization", secretMarker)}}}, "Authorization"},
		{"literal Authorization with a reference is still the Authorization error", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("Authorization", "Bearer $T")}}}, "literal Authorization"},
		{"plain literals are copied as written", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("X-Org", "acme")}}}, ""},

		{"same header in headers and env_headers", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("X-Key", "a"), EnvHeaders: strMap("x-key", "K")}}}, "set in both"},
		{"Authorization in env_headers and bearer_token_env", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", EnvHeaders: strMap("authorization", "A"), BearerTokenEnv: "T"}}}, "set in both"},
		{"same header twice in different case", Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("X-Key", "a", "x-key", "b")}}}, "set twice in headers"},
		{"same variable in env and env_vars", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("A", "1"), EnvVars: []string{"A"}}}}, "set in both env and env_vars"},
		{"variable twice in env_vars", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", EnvVars: []string{"A", "A"}}}}, "lists variable"},
		{"variable names differ only in case are different", Config{MCPServers: map[string]MCPServer{"x": {Command: "a", Env: strMap("a", "1"), EnvVars: []string{"A"}}}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(&tt.cfg)
			checkErr(t, err, tt.wantErr)
		})
	}
}

func TestValidateMerged(t *testing.T) {
	tests := []struct {
		name            string
		global, project Config
		wantErr         string
	}{
		{
			name:   "mcp names a server the global file defines",
			global: Config{MCPServers: map[string]MCPServer{"github": {URL: "https://x"}}}, project: Config{MCP: []string{"github"}},
		},
		{
			name:   "mcp names an undefined server and lists the defined ones",
			global: Config{MCPServers: map[string]MCPServer{"zeta": {URL: "https://x"}, "alpha": {Command: "a"}}}, project: Config{MCP: []string{"nope"}},
			wantErr: `"nope", which is not defined under [mcp_servers] (defined: alpha, zeta;`,
		},
		{
			name:    "mcp names a server and none are defined",
			project: Config{MCP: []string{"nope"}}, wantErr: "(defined: none;",
		},
		{
			name:    "github-mcp-server needs no entry",
			project: Config{MCP: []string{GitHubMCPServer}},
		},
		{
			name:    "global bearer-only entry plus project url is complete",
			global:  Config{MCPServers: map[string]MCPServer{"x": {BearerTokenEnv: "T"}}},
			project: Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x"}}},
		},
		{
			name:    "server with neither command nor url",
			project: Config{MCPServers: map[string]MCPServer{"x": {BearerTokenEnv: "T"}}},
			wantErr: "mcp_servers.x: needs a command",
		},
		{
			name:    "global command plus project url changes kind and is fine",
			global:  Config{MCPServers: map[string]MCPServer{"x": {Command: "a"}}},
			project: Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x"}}},
		},
		{
			name:    "global command server plus project headers mixes kinds",
			global:  Config{MCPServers: map[string]MCPServer{"x": {Command: "a"}}},
			project: Config{MCPServers: map[string]MCPServer{"x": {Headers: strMap("X-Org", "a")}}},
			wantErr: "headers applies to url servers only",
		},
		{
			name:    "global url server plus project args mixes kinds",
			global:  Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x"}}},
			project: Config{MCPServers: map[string]MCPServer{"x": {Args: []string{"a"}}}},
			wantErr: "args applies to command servers only",
		},
		{
			name:    "per-file errors still surface",
			project: Config{MCPServers: map[string]MCPServer{"x": {URL: "https://x", Headers: strMap("Authorization", secretMarker)}}},
			wantErr: "literal Authorization",
		},
		{
			name:    "a global duplicate is kept by Merge and found",
			global:  Config{MCP: []string{"a", "a"}, MCPServers: map[string]MCPServer{"a": {Command: "x"}}},
			wantErr: "duplicate mcp entry",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged := Merge(&tt.global, &tt.project)
			checkErr(t, ValidateMerged(merged), tt.wantErr)
		})
	}
}

// The project-only config that --reconfigure validates holds names and
// overrides that only make sense next to the global file.
func TestValidateProjectOnlyConfigForReconfigure(t *testing.T) {
	project := &Config{
		Agent: "claude",
		MCP:   []string{"defined-only-in-global"},
		MCPServers: map[string]MCPServer{
			"github": {BearerTokenEnv: "ACME_GITHUB_TOKEN"},
			"docs":   {EnvVars: []string{"AWS_PROFILE"}},
		},
	}
	if err := Validate(project); err != nil {
		t.Errorf("Validate on a project-only config = %v, want nil", err)
	}
	if err := ValidateMerged(project); err == nil {
		t.Error("ValidateMerged must not accept a config whose mcp entry is undefined: callers must not use it on one file")
	}
}

func checkErr(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("no error, want one containing %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err, want)
	}
	if strings.Contains(err.Error(), secretMarker) {
		t.Errorf("error text leaks the secret-looking value: %v", err)
	}
}

func readTestFile(t *testing.T, path string) (string, error) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), nil
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
