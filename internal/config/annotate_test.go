package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// annotateFixture returns a global and a project config that between them
// set every serialised Config field, with clashes in each merged field.
func annotateFixture(t *testing.T) (global, project *Config) {
	t.Helper()
	tmuxOn, tmuxOff := true, false
	cpus, moreCPUs := 2, 4
	globalThreshold, projectThreshold := 0.9, 1.0
	global = &Config{
		Agent:           "claude",
		Runtime:         "docker",
		Memory:          "4g",
		CPUs:            &cpus,
		Tmux:            &tmuxOn,
		ProtectGit:      &tmuxOn,
		Ports:           []string{"3000", "8080"},
		Tools:           map[string]string{"python": "", "nodejs": "22-slim"},
		Build:           BuildConfig{RootSteps: []string{"RUN echo global-root"}, CustomSteps: []string{"RUN echo global"}},
		Volumes:         []Volume{{Host: "~/.aws", Container: "/home/coder/.aws", ReadOnly: true}, {Host: "~/global-data", Container: "/data"}},
		Environment:     map[string]string{"AWS_PROFILE": "dev", "REGION": "global"},
		PassthroughVars: []string{"GITHUB_TOKEN"},
		Secrets:         map[string]SecretRefs{"1password": {"global-ref", "shared-ref"}},
		Git: &GitConfig{
			Key: "op://Private/GitHub/private key", Name: "Global Name", Email: "global@example.com",
			Sign: &tmuxOn, GatewayImage: "mirror.example.com/gateway",
			Hosts: []GitHost{
				{Host: "github.com", Push: []string{"me/app", "me/lib"}, Fetch: []string{"org/shared"}, Public: &tmuxOn},
				{Host: "git.example.com", Port: 2222, HostKey: testHostKey},
			},
		},
		Network: &NetworkConfig{
			Unknown: "deny", Allow: []string{"@github", "docs.example.com"}, TCP: []string{"10.20.0.15:5432"},
			Deny: []string{"gist.github.com"}, Purpose: "Global purpose.", ProxyImage: "mirror.example.com/proxy", ProxyMemory: "3g", MaxConnections: 16,
			AllowRuntimeSocket: &tmuxOff,
			Credentials:        map[string][]string{"GH_TOKEN": {"github.com"}, "NPM_TOKEN": {"registry.npmjs.org"}},
			Judge:              &NetworkJudge{URL: "http://host.docker.internal:8000", Threshold: &globalThreshold},
		},

		MCP:               []string{"github", "shared"},
		Plugins:           []string{"global-plugin"},
		AccountConnectors: ConnectorsAll(),
		MCPServers: map[string]MCPServer{
			"github": {URL: "https://mcp.example.com/mcp", BearerTokenEnv: "GITHUB_TOKEN", Headers: map[string]string{"X-Org": "global"}},
			"docs":   {Command: "uvx", Args: []string{"docs-server"}, Env: map[string]string{"LANG": "C"}, EnvVars: []string{"AWS_PROFILE"}},
			"moved":  {URL: "https://old.example.com", BearerTokenEnv: "OLD_TOKEN"},
		},
	}
	project = &Config{
		Agent:           "codex",
		Memory:          "8g",
		CPUs:            &moreCPUs,
		Tmux:            &tmuxOff,
		ProtectGit:      &tmuxOff,
		Ports:           []string{"3001:3000"},
		Tools:           map[string]string{"nodejs": "24-slim", "uv": ""},
		Build:           BuildConfig{CustomSteps: []string{"RUN echo \"quoted\" \\\n  && tab\there"}},
		Volumes:         []Volume{{Host: "~/old", Container: "/project"}, {Host: "~/project-data", Container: "/data"}, {Host: "~/new", Container: "/project"}},
		Environment:     map[string]string{"REGION": "project", "has.dot": "x"},
		PassthroughVars: []string{"GITHUB_TOKEN", "NPM_TOKEN"},
		Secrets:         map[string]SecretRefs{"1password": {"shared-ref", "project-ref"}},
		Git: &GitConfig{
			Enabled: &tmuxOn, Name: "Project Name", SigningKey: "~/.ssh/sign", Sign: &tmuxOff,
			Hosts: []GitHost{
				{Host: "github.com", Push: []string{}, Public: &tmuxOff},
				{Host: "gitlab.com", Fetch: []string{"grp/sub/repo"}},
			},
		},
		Network: &NetworkConfig{
			Enabled: &tmuxOn, Unknown: "judge", Allow: []string{"@npm", "docs.example.com"}, TCP: []string{"db.example.com:5432"},
			Deny: []string{"*.evil.example.com"}, Purpose: "Project purpose.", AllowRuntimeSocket: &tmuxOn, MaxConnections: 32,
			Credentials: map[string][]string{"GH_TOKEN": {"api.github.com"}},
			Judge:       &NetworkJudge{Threshold: &projectThreshold},
		},

		MCP:               []string{"shared", "docs"},
		Plugins:           []string{},
		AccountConnectors: ConnectorsNone(),
		MCPServers: map[string]MCPServer{
			"github": {BearerTokenEnv: "ACME_TOKEN", Headers: map[string]string{"x-org": "project"}},
			"docs":   {Args: []string{}, Env: map[string]string{"HOME_DIR": "/tmp"}, EnvVars: []string{"AWS_PROFILE", "NPM_TOKEN"}},
			"moved":  {URL: "https://new.example.com"},
		},
	}
	return global, project
}

// TestAnnotateFixtureSetsEveryField fails when Config gains a serialised
// field the fixture leaves unset, so the round trip below covers it too.
func TestAnnotateFixtureSetsEveryField(t *testing.T) {
	global, project := annotateFixture(t)
	merged := Merge(global, project)

	var check func(v reflect.Value, prefix string)
	check = func(v reflect.Value, prefix string) {
		typ := v.Type()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if f.Tag.Get("toml") == "-" {
				continue
			}
			fv := v.Field(i)
			if f.Type.Kind() == reflect.Struct {
				check(fv, prefix+f.Name+".")
				continue
			}
			if fv.IsZero() {
				t.Errorf("annotateFixture leaves %s%s unset; set it so WriteAnnotated is tested on it", prefix, f.Name)
			}
		}
	}
	check(reflect.ValueOf(*merged), "")
}

func TestWriteAnnotatedRoundTrip(t *testing.T) {
	global, project := annotateFixture(t)
	merged := Merge(global, project)

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, merged); err != nil {
		t.Fatal(err)
	}

	var got Config
	md, err := toml.Decode(b.String(), &got)
	if err != nil {
		t.Fatalf("output is not valid TOML: %v\n%s", err, b.String())
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		t.Errorf("output has keys Config does not know: %v", undecoded)
	}

	want := *merged
	want.Build.CustomStepOrigins, want.Build.RootStepOrigins = nil, nil
	want.EnvironmentOrigins, want.SecretOrigins = nil, nil
	want.MCPOrigins, want.PluginOrigins, want.MCPServerOrigins = nil, nil, nil
	want.ConnectorOrigins, want.GitOrigins, want.NetworkOrigins = nil, nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip differs\n got: %+v\nwant: %+v\noutput:\n%s", got, want, b.String())
	}
}

func TestWriteAnnotatedNotes(t *testing.T) {
	global, project := annotateFixture(t)
	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, Merge(global, project)); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	for _, want := range []string{
		`agent = "codex"  # project (overrides global: "claude")`,
		`runtime = "docker"  # global`,
		`tmux = false  # project (overrides global: true)`,
		`cpus = 4  # project (overrides global: 2)`,
		`protect_git = false  # project (overrides global: true)`,
		`  "8080",  # global`,
		`  "3001:3000",  # project`,
		`  "GITHUB_TOKEN",  # global`,
		`  "NPM_TOKEN",  # project`,
		`nodejs = "24-slim"  # project (overrides global: "22-slim")`,
		`python = ""  # global`,
		`uv = ""  # project`,
		`  "RUN echo global-root",  # global`,
		`  "RUN echo \"quoted\" \\\n  && tab\there",  # project`,
		"[[volumes]]  # global\nhost = \"~/.aws\"",
		`[[volumes]]  # project (overrides global: host = "~/global-data")`,
		`[[volumes]]  # project (overrides earlier project: host = "~/old")`,
		`AWS_PROFILE = "dev"  # global`,
		`REGION = "project"  # project (overrides global: "global")`,
		`"has.dot" = "x"  # project`,
		`  "global-ref",  # global`,
		`  "shared-ref",  # project`,
		`[git]`,
		`key = "op://Private/GitHub/private key"  # global`,
		`name = "Project Name"  # project (overrides global: "Global Name")`,
		`email = "global@example.com"  # global`,
		`signing_key = "~/.ssh/sign"  # project`,
		`sign = false  # project (overrides global: true)`,
		`enabled = true  # project`,
		`gateway_image = "mirror.example.com/gateway"  # global`,
		`[[git.hosts]]  # global and project`,
		`push = []  # project (overrides global: ["me/app", "me/lib"])`,
		`fetch = ["org/shared"]  # global`,
		`public = false  # project (overrides global: true)`,
		`[[git.hosts]]  # global`,
		`port = 2222  # global`,
		`host_key = "` + testHostKey + `"  # global`,
		`[[git.hosts]]  # project`,
		`fetch = ["grp/sub/repo"]  # project`,
		`[network]`,
		`enabled = true  # project`,
		`unknown = "judge"  # project (overrides global: "deny")`,
		`  "@github",  # global`,
		`  "@npm",  # project`,
		`  "docs.example.com",  # global`,
		`  "10.20.0.15:5432",  # global`,
		`  "db.example.com:5432",  # project`,
		`  "*.evil.example.com",  # project`,
		`allow_runtime_socket = true  # project (overrides global: false)`,
		`purpose = "Project purpose."  # project (overrides global: "Global purpose.")`,
		`proxy_image = "mirror.example.com/proxy"  # global`,
		`proxy_memory = "3g"  # global`,
		`max_connections = 32  # project (overrides global: 16)`,
		"[network.credentials]\n",
		`GH_TOKEN = ["api.github.com"]  # project (overrides global: ["github.com"])`,
		`NPM_TOKEN = ["registry.npmjs.org"]  # global`,
		`url = "http://host.docker.internal:8000"  # global`,
		`threshold = 1.0  # project (overrides global: 0.9)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
}

// A container path the global file lists twice is in merged twice (see
// Merge), and a launch mounts it twice. The dump must show both, not one.
func TestWriteAnnotatedDuplicateGlobalVolume(t *testing.T) {
	global := &Config{Volumes: []Volume{
		{Host: "~/a", Container: "/data"},
		{Host: "~/b", Container: "/data"},
	}}
	project := &Config{}
	merged := Merge(global, project)

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, merged); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	var got Config
	if _, err := toml.Decode(out, &got); err != nil {
		t.Fatalf("output is not valid TOML: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(got.Volumes, merged.Volumes) {
		t.Errorf("volumes differ\n got: %+v\nwant: %+v\noutput:\n%s", got.Volumes, merged.Volumes, out)
	}

	for _, want := range []string{
		`[[volumes]]  # global (overrides earlier global: host = "~/a")`,
		`[[volumes]]  # global (duplicate container path: a launch mounts "/data" twice and the container fails to start)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
}

func TestWriteAnnotatedDefaultsAndUnset(t *testing.T) {
	global, project := &Config{}, &Config{}
	merged := Merge(global, project)
	merged.Agent = "claude" // what dump and a launch fill in

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, merged); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), "agent = \"claude\"  # default\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWriteAnnotatedSecretsTurnedOff(t *testing.T) {
	global := &Config{Secrets: map[string]SecretRefs{"1password": {"a", "b"}}}
	project := &Config{Secrets: map[string]SecretRefs{"1password": {}}}

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, Merge(global, project)); err != nil {
		t.Fatal(err)
	}
	want := `1password = []  # project (turns off global refs: "a", "b")`
	if !strings.Contains(b.String(), want) {
		t.Errorf("output lacks %q\n%s", want, b.String())
	}
}

func TestQuote(t *testing.T) {
	in := "a\"b\\c\x01\x7fé\r\f\b"
	var got struct{ S string }
	if _, err := toml.Decode("S = "+quote(in), &got); err != nil {
		t.Fatalf("quote(%q) = %s is not valid TOML: %v", in, quote(in), err)
	}
	if got.S != in {
		t.Errorf("round trip = %q, want %q", got.S, in)
	}
}

func TestWriteAnnotatedMCPNotes(t *testing.T) {
	global, project := annotateFixture(t)
	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, Merge(global, project)); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"  \"github\",  # global",
		"  \"docs\",  # project",
		`plugins = []  # project (turns off global entries: "global-plugin")`,
		`account_connectors = false  # project (overrides global: true)`,
		`bearer_token_env = "ACME_TOKEN"  # project (overrides global: "GITHUB_TOKEN")`,
		`url = "https://mcp.example.com/mcp"  # global`,
		`x-org = "project"  # project (overrides global: "global")`,
		`args = []  # project (overrides global: ["docs-server"])`,
		`  "NPM_TOKEN",  # project`,
		`LANG = "C"  # global`,
		`[mcp_servers.moved]  # project changes command or url: nothing inherited from the global entry`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
	// Top-level keys must come before any table, or TOML scopes them inside it.
	table := strings.Index(out, "\n[")
	for _, key := range []string{"mcp = ", "plugins = ", "account_connectors = "} {
		if i := strings.Index(out, key); i < 0 || i > table {
			t.Errorf("%q is missing or after the first table\n%s", key, out)
		}
	}
}

// Missing, empty and filled lists must each decode to what Merge built.
func TestWriteAnnotatedListStates(t *testing.T) {
	tests := []struct {
		name            string
		global, project []string
		wantLine        string
	}{
		{"missing", nil, nil, ""},
		{"empty from global", []string{}, nil, "mcp = []  # global"},
		{"empty from project", nil, []string{}, "mcp = []  # project\n"},
		{"project clears global", []string{"a"}, []string{}, `mcp = []  # project (turns off global entries: "a")`},
		{"filled", []string{"a"}, []string{"b"}, "  \"b\",  # project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			global, project := &Config{MCP: tt.global, Plugins: tt.global}, &Config{MCP: tt.project, Plugins: tt.project}
			merged := Merge(global, project)
			var b strings.Builder
			if err := WriteAnnotated(&b, global, project, merged); err != nil {
				t.Fatal(err)
			}
			var got Config
			if _, err := toml.Decode(b.String(), &got); err != nil {
				t.Fatalf("output is not valid TOML: %v\n%s", err, b.String())
			}
			for key, list := range map[string][]string{"mcp": got.MCP, "plugins": got.Plugins} {
				if (list == nil) != (merged.MCP == nil) || !reflect.DeepEqual(list, merged.MCP) {
					t.Errorf("%s decodes to %#v, merged has %#v\n%s", key, list, merged.MCP, b.String())
				}
			}
			if tt.wantLine != "" && !strings.Contains(b.String(), tt.wantLine) {
				t.Errorf("output lacks %q\n%s", tt.wantLine, b.String())
			}
		})
	}
}

func TestWriteAnnotatedAccountConnectors(t *testing.T) {
	tests := []struct {
		name            string
		global, project *AccountConnectors
		want            []string
	}{
		{"both lists", ConnectorsList("HubSpot", "Gmail"), ConnectorsList("Gmail", "Google Calendar"),
			[]string{"account_connectors = [\n", `  "HubSpot",  # global`, `  "Gmail",  # global`, `  "Google Calendar",  # project`}},
		{"project empty over list", ConnectorsList("HubSpot"), ConnectorsList(),
			[]string{`account_connectors = []  # project (turns off global entries: "HubSpot")`}},
		{"project false over list", ConnectorsList("HubSpot"), ConnectorsNone(),
			[]string{`account_connectors = false  # project (overrides global: ["HubSpot"])`}},
		{"project names over true", ConnectorsAll(), ConnectorsList("HubSpot"),
			[]string{"account_connectors = [  # project (overrides global: true)\n", `  "HubSpot",  # project`}},
		{"project true over names", ConnectorsList("HubSpot"), ConnectorsAll(),
			[]string{`account_connectors = true  # project (overrides global: ["HubSpot"])`}},
		{"global list only", ConnectorsList("HubSpot"), nil,
			[]string{"account_connectors = [\n", `  "HubSpot",  # global`}},
		{"global empty only", ConnectorsList(), nil, []string{`account_connectors = []  # global`}},
		{"project empty only", nil, ConnectorsList(), []string{`account_connectors = []  # project`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			global, project := &Config{AccountConnectors: tt.global}, &Config{AccountConnectors: tt.project}
			merged := Merge(global, project)
			var b strings.Builder
			if err := WriteAnnotated(&b, global, project, merged); err != nil {
				t.Fatal(err)
			}
			for _, w := range tt.want {
				if !strings.Contains(b.String(), w) {
					t.Errorf("output lacks %q\n%s", w, b.String())
				}
			}
			var got Config
			if _, err := toml.Decode(b.String(), &got); err != nil {
				t.Fatalf("output is not valid TOML: %v\n%s", err, b.String())
			}
			if !reflect.DeepEqual(got.AccountConnectors, merged.AccountConnectors) {
				t.Errorf("decodes to %#v, merged has %#v", got.AccountConnectors, merged.AccountConnectors)
			}
		})
	}
}
