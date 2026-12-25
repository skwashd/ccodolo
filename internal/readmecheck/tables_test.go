package readmecheck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/extensions"
)

// readmeTable returns the rows of the first table whose header row starts
// with header, as trimmed cells. The table ends at the first line that is
// not a row.
func readmeTable(t *testing.T, text, header string) [][]string {
	t.Helper()
	var rows [][]string
	in := false
	for _, l := range splitMarkdown(text) {
		if l.Fence {
			continue
		}
		line := strings.TrimSpace(l.Text)
		if !in {
			if strings.HasPrefix(line, header) {
				in = true
			}
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		if strings.HasPrefix(line, "|--") || strings.HasPrefix(line, "| --") {
			continue
		}
		line = strings.Trim(line, "|")
		cells := strings.Split(strings.ReplaceAll(line, `\|`, "\x00"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(strings.ReplaceAll(cells[i], "\x00", "|"))
		}
		rows = append(rows, cells)
	}
	if !in {
		t.Fatalf("README.md has no table whose header starts with %q: was it renamed or moved?", header)
	}
	return rows
}

// pin is the version of the agent that internal/agent installs.
func pin(t *testing.T, a agent.Agent) string {
	t.Helper()
	m, err := agent.Get(a)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`npm install -g \S+@v?([0-9][0-9.]*)`)
	if m := re.FindStringSubmatch(m.InstallCmd); m != nil {
		return m[1]
	}
	return ""
}

// ---- Account connectors table ----

// connCell is what a launch loads for one combination.
type connCell struct {
	Configured string // "all", "listed" or "none"
	Connectors bool
}

// text is the cell as the README writes it.
func (c connCell) text(listed string) string {
	switch {
	case c.Configured == "all" && !c.Connectors:
		return "All configured servers"
	case c.Configured == "all":
		return "All configured servers, and account connectors"
	case c.Configured == "none" && !c.Connectors:
		return "Nothing"
	case c.Configured == "none":
		return "Account connectors only"
	case !c.Connectors:
		return "`" + listed + "` only"
	}
	return "`" + listed + "`, and account connectors"
}

var connectorsTable = []struct {
	Label   string // first column
	MCP     []string
	Off, On connCell
}{
	{"Not set", nil, connCell{"all", false}, connCell{"all", true}},
	{"`[]`", []string{}, connCell{"none", false}, connCell{"none", true}},
	{"`[\"github\"]`", []string{"github"}, connCell{"listed", false}, connCell{"listed", true}},
}

// claudeLoads works out from a real Plan for Claude Code what the launch
// loads: servers beyond the listed ones when nothing blocks them, which
// servers the ccodolo file lists, and whether the connectors can load.
func claudeLoads(t *testing.T, mcp []string, connectors bool) connCell {
	t.Helper()
	project, workdir := t.TempDir(), t.TempDir()
	writeFile(t, project, ".claude.json", `{"mcpServers":{"agent-server":{}}}`)
	writeFile(t, workdir, ".mcp.json", `{"mcpServers":{"repo-server":{}}}`)
	cfg := &config.Config{
		MCP:               mcp,
		AccountConnectors: &config.AccountConnectors{All: connectors},
		MCPServers:        map[string]config.MCPServer{"github": {URL: "https://mcp.example.com/mcp", BearerTokenEnv: "GITHUB_TOKEN"}},
	}
	l, err := extensions.Plan(agent.Claude, cfg, project, workdir)
	if err != nil {
		t.Fatalf("Plan(claude, mcp=%v, connectors=%v): %v", mcp, connectors, err)
	}
	strict := slices.Contains(l.Args, "--strict-mcp-config")
	mcpConfig := slices.Contains(l.Args, "--mcp-config=/home/coder/.claude/ccodolo-mcp.json")
	denied := false
	for _, a := range l.Args {
		if s, ok := strings.CutPrefix(a, "--settings="); ok {
			var m map[string]any
			if err := json.Unmarshal([]byte(s), &m); err != nil {
				t.Fatal(err)
			}
			_, denied = m["deniedMcpServers"]
		}
	}
	var listed []string
	disabled := false
	for _, ch := range l.Changes {
		var doc map[string]any
		if err := json.Unmarshal(ch.Data, &doc); err != nil {
			continue
		}
		switch filepath.Base(ch.Path) {
		case "ccodolo-mcp.json":
			for name := range doc["mcpServers"].(map[string]any) {
				listed = append(listed, name)
			}
		case "settings.json":
			disabled = doc["disableClaudeAiConnectors"] == true
		}
	}
	got := connCell{Connectors: !strict && !disabled}
	if mcpConfig && !strict && !denied {
		t.Errorf("mcp = %v, connectors %v: nothing blocks the servers outside the list", mcp, connectors)
	}
	switch {
	case !mcpConfig:
		got.Configured = "all"
	case len(listed) == 0:
		got.Configured = "none"
	default:
		got.Configured = "listed"
	}
	return got
}

// The README table of mcp against account_connectors is the one the code
// gives, and Claude Code's real Plan agrees with each cell.
func TestREADMEAccountConnectorsTable(t *testing.T) {
	rows := readmeTable(t, readREADME(t), "| `mcp` | `account_connectors` not set")
	if len(rows) != len(connectorsTable) {
		t.Fatalf("README has %d rows, the code table has %d", len(rows), len(connectorsTable))
	}
	for i, want := range connectorsTable {
		row := rows[i]
		if len(row) != 3 || row[0] != want.Label {
			t.Errorf("row %d: %q, want label %q", i, row, want.Label)
			continue
		}
		if got := want.Off.text("github"); row[1] != got {
			t.Errorf("row %q, connectors off: README says %q, the code table says %q", want.Label, row[1], got)
		}
		if got := want.On.text("github"); row[2] != got {
			t.Errorf("row %q, connectors on: README says %q, the code table says %q", want.Label, row[2], got)
		}
		if got := claudeLoads(t, want.MCP, false); got != want.Off {
			t.Errorf("row %q, off: Plan gives %+v, the table says %+v", want.Label, got, want.Off)
		}
		if got := claudeLoads(t, want.MCP, true); got != want.On {
			t.Errorf("row %q, on: Plan gives %+v, the table says %+v", want.Label, got, want.On)
		}
	}

	// The table of what the key controls, per agent.
	ctl := readmeTable(t, readREADME(t), "| Agent | What the key controls |")
	byAgent := map[string]string{}
	for _, r := range ctl {
		byAgent[strings.Trim(r[0], "`")] = r[1]
	}
	for _, a := range []agent.Agent{agent.Claude, agent.Codex, agent.Copilot} {
		if byAgent[string(a)] == "" || byAgent[string(a)] == "No effect" {
			t.Errorf("README says the key has no effect for %s, but Plan uses it", a)
		}
	}
	for _, r := range ctl {
		if strings.Contains(r[0], "antigravity") && r[1] != "No effect" {
			t.Errorf("README says %q for %s", r[1], r[0])
		}
	}
	for _, a := range []agent.Agent{agent.Antigravity, agent.Kiro, agent.OpenCode} {
		for _, on := range []bool{false, true} {
			l, err := extensions.Plan(a, &config.Config{AccountConnectors: &config.AccountConnectors{All: on}}, t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatalf("%s: %v", a, err)
			}
			if len(l.Args)+len(l.Changes)+len(l.Env)+len(l.Mounts)+len(l.Files) != 0 {
				t.Errorf("README says account_connectors has no effect for %s, but Plan (on=%v) returns %+v", a, on, l)
			}
		}
	}
}

// ---- Agent support table ----

// supportTable is the agent support table. It names no version: the pin in
// internal/agent is the one place that does, and an updates.yml bump PR
// changes only that. "(tested)" is checked against the pin and the CI
// workflow below. A cell that says an agent stops the launch is checked
// against Plan, and so is each cell that says "No effect".
var supportTable = map[agent.Agent][3]string{
	agent.Claude:      {"Enforced (tested). With `account_connectors = true`, plugin servers still load unless `plugins` is set", "Enforced (tested)", "Enforced for claude.ai connectors (settings written; untested with a real account)"},
	agent.Codex:       {"Enforced (tested). Plugin servers still load unless `plugins` is set", "Enforced, per plugin and with `[]` (tested)", "`--disable apps` (flag accepted; untested with a real account)"},
	agent.Copilot:     {"Enforced (tested). Plugin servers still load unless `plugins` is set", "Enforced (tested)", "`--disable-builtin-mcps` (flag accepted; untested with a real account)"},
	agent.OpenCode:    {"Enforced (tested)", "Only `[]`, none of the configured ones listed (or none configured), or all listed (tested); otherwise stops the launch", "No effect"},
	agent.Kiro:        {"Enforced by a covered repository file and a project file (documented, not tested; latest release, not pinned). Stops the launch for repository settings it cannot cover", "Stops the launch", "No effect"},
	agent.Antigravity: {"Same (documented, not tested). Stops the launch for a server that needs a variable", "Stops the launch", "No effect"},
}

// checkTestedStatus checks what the README says about "tested": it names no
// pinned version (a version bump changes only internal/agent), it says where
// the pin lives, and CI runs the real agents on every change.
func checkTestedStatus(t *testing.T) {
	t.Helper()
	text := readREADME(t)
	for _, a := range agent.All() {
		v := pin(t, a)
		if v == "" {
			continue
		}
		if regexp.MustCompile(`(^|[^0-9.])v?` + regexp.QuoteMeta(v) + `($|[^0-9]|\.[^0-9])`).MatchString(text) {
			t.Errorf("README.md repeats the pinned version of %s (%s): say \"the pinned version\". A bump PR changes only internal/agent", a, v)
		}
	}
	if !strings.Contains(text, "internal/agent/agent.go") || !strings.Contains(text, "scripts/verify.sh agents") {
		t.Error("README.md must say that the tested agents are the ones pinned in internal/agent/agent.go, and that scripts/verify.sh agents tests them")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "validate.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(data)
	if !strings.Contains(wf, "scripts/verify.sh agents") || !strings.Contains(wf, "pull_request:") || !strings.Contains(wf, "push:") {
		t.Error("README.md says CI runs the real agents on every pull request and push, but .github/workflows/validate.yml does not run scripts/verify.sh agents on both")
	}
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The README agent support table is the code's, and its "stops the launch",
// "No effect" and "Enforced" cells are true of Plan. "Tested" is true of an
// agent that is pinned, and CI runs the real agents on every change; the
// README repeats no pinned version, so a bump PR does not break it.
func TestREADMEAgentSupportTable(t *testing.T) {
	rows := readmeTable(t, readREADME(t), "| Agent | `mcp` | `plugins` | `account_connectors` |")
	got := map[string][]string{}
	for _, r := range rows {
		if len(r) != 4 {
			t.Fatalf("row %q has %d cells, want 4", r, len(r))
		}
		got[strings.Trim(r[0], "`")] = r[1:]
	}
	if len(got) != len(agent.All()) {
		t.Errorf("README lists %d agents, there are %d", len(got), len(agent.All()))
	}
	for _, a := range agent.All() {
		want, ok := supportTable[a]
		if !ok {
			t.Errorf("the code table has no row for %s", a)
			continue
		}
		cells, ok := got[string(a)]
		if !ok {
			t.Errorf("README has no row for %s", a)
			continue
		}
		for i, w := range want {
			if cells[i] != w {
				t.Errorf("%s, column %d: README says %q, the code table says %q", a, i+1, cells[i], w)
			}
		}
		// "(tested)" is for an agent with a pin, and an agent without one is
		// documented only.
		tested := strings.Contains(strings.Join(want[:], " "), "(tested)")
		if tested != (pin(t, a) != "") {
			t.Errorf("%s: the table says tested = %v, and the pin in internal/agent is %q", a, tested, pin(t, a))
		}
		if !tested && !strings.Contains(want[0], "not tested") {
			t.Errorf("%s: not pinned, so the mcp cell must say not tested: %q", a, want[0])
		}
	}

	checkTestedStatus(t)

	servers := map[string]config.MCPServer{"s": {Command: "x"}, "v": {Command: "x", EnvVars: []string{"TOKEN"}}}
	plan := func(a agent.Agent, cfg *config.Config, setup func(project, workdir string)) (extensions.Launch, error) {
		project, workdir := t.TempDir(), t.TempDir()
		if setup != nil {
			setup(project, workdir)
		}
		cfg.MCPServers = servers
		return extensions.Plan(a, cfg, project, workdir)
	}
	for _, a := range agent.All() {
		cells := supportTable[a]
		// "Stops the launch" for plugins, and "Enforced" otherwise.
		for _, plugins := range [][]string{{}, {"p@m"}} {
			_, err := plan(a, &config.Config{Plugins: plugins}, nil)
			if stops := strings.HasPrefix(cells[1], "Stops the launch"); stops != (err != nil) {
				t.Errorf("%s: plugins %v: README says %q, Plan error = %v", a, plugins, cells[1], err)
			}
		}
		// Enforced mcp: a listed server produces something to run.
		if strings.HasPrefix(cells[0], "Enforced") {
			l, err := plan(a, &config.Config{MCP: []string{"s"}}, nil)
			if err != nil || len(l.Args)+len(l.Changes)+len(l.Env) == 0 {
				t.Errorf("%s: README says mcp is enforced, but Plan(mcp = [s]) gives %+v, %v", a, l, err)
			}
		}
	}
	// A server that needs a variable stops Antigravity, and not Kiro.
	if _, err := plan(agent.Antigravity, &config.Config{MCP: []string{"v"}}, nil); err == nil {
		t.Error("README says Antigravity stops for a server that needs a variable, but Plan does not")
	}
	if _, err := plan(agent.Kiro, &config.Config{MCP: []string{"v"}}, nil); err != nil {
		t.Errorf("Kiro should take a server that needs a variable: %v", err)
	}
	// OpenCode's plugins: all listed, none listed and "[]" work, a mix stops.
	opencode := func(plugins []string) error {
		_, err := plan(agent.OpenCode, &config.Config{Plugins: plugins}, func(project, workdir string) {
			writeFile(t, project, ".opencode/opencode.json", `{"plugin":["pkg-a","pkg-b"]}`)
		})
		return err
	}
	for name, c := range map[string]struct {
		plugins []string
		stops   bool
	}{"empty": {[]string{}, false}, "none listed": {[]string{"other"}, false}, "all listed": {[]string{"pkg-a", "pkg-b"}, false}, "a mix": {[]string{"pkg-a"}, true}} {
		if err := opencode(c.plugins); (err != nil) != c.stops {
			t.Errorf("OpenCode plugins, %s: README says stops = %v, Plan error = %v", name, c.stops, err)
		}
	}
}

// ---- Merge table ----

func bp(b bool) *bool { return &b }

// mergeRow is one row of the merge table: the label and the start of the
// strategy text as the README writes them, and a check of what Merge does.
type mergeRow struct {
	Label    string
	Strategy string
	Check    func(t *testing.T)
}

func srv(s config.MCPServer) map[string]config.MCPServer { return map[string]config.MCPServer{"s": s} }

func expect(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %#v, want %#v", what, got, want)
	}
}

var mergeTable = []mergeRow{
	{"`agent`", "Project overrides global", func(t *testing.T) {
		expect(t, "agent", config.Merge(&config.Config{Agent: "claude"}, &config.Config{Agent: "codex"}).Agent, "codex")
		expect(t, "agent kept", config.Merge(&config.Config{Agent: "claude"}, &config.Config{}).Agent, "claude")
	}},
	{"`runtime`", "Project overrides global", func(t *testing.T) {
		expect(t, "runtime", config.Merge(&config.Config{Runtime: "docker"}, &config.Config{Runtime: "apple"}).Runtime, "apple")
	}},
	{"`memory`", "Project overrides global", func(t *testing.T) {
		expect(t, "memory", config.Merge(&config.Config{Memory: "2g"}, &config.Config{Memory: "8g"}).Memory, "8g")
	}},
	{"`tmux`", "Project overrides global", func(t *testing.T) {
		expect(t, "tmux", *config.Merge(&config.Config{Tmux: bp(true)}, &config.Config{Tmux: bp(false)}).Tmux, false)
	}},
	{"`tools`", "Union, deduplicated by name. Project version overrides.", func(t *testing.T) {
		m := config.Merge(&config.Config{Tools: map[string]string{"python": "3.11", "uv": ""}}, &config.Config{Tools: map[string]string{"python": "3.12", "nodejs": ""}})
		expect(t, "tools", m.Tools, map[string]string{"python": "3.12", "uv": "", "nodejs": ""})
	}},
	{"`build.root_steps`", "Concatenated (global first, then project)", func(t *testing.T) {
		g := config.Config{Build: config.BuildConfig{RootSteps: []string{"RUN a"}}}
		p := config.Config{Build: config.BuildConfig{RootSteps: []string{"RUN b"}}}
		expect(t, "root_steps", config.Merge(&g, &p).Build.RootSteps, []string{"RUN a", "RUN b"})
	}},
	{"`build.custom_steps`", "Concatenated (global first, then project)", func(t *testing.T) {
		g := config.Config{Build: config.BuildConfig{CustomSteps: []string{"RUN a"}}}
		p := config.Config{Build: config.BuildConfig{CustomSteps: []string{"RUN b"}}}
		expect(t, "custom_steps", config.Merge(&g, &p).Build.CustomSteps, []string{"RUN a", "RUN b"})
	}},
	{"`volumes`", "Union (project overrides if same container path)", func(t *testing.T) {
		g := config.Config{Volumes: []config.Volume{{Host: "/g", Container: "/c"}, {Host: "/g2", Container: "/c2"}}}
		p := config.Config{Volumes: []config.Volume{{Host: "/p", Container: "/c"}}}
		expect(t, "volumes", config.Merge(&g, &p).Volumes, []config.Volume{{Host: "/p", Container: "/c"}, {Host: "/g2", Container: "/c2"}})
	}},
	{"`environment`", "Merged (project keys override global)", func(t *testing.T) {
		m := config.Merge(&config.Config{Environment: map[string]string{"A": "g", "B": "g"}}, &config.Config{Environment: map[string]string{"B": "p"}})
		expect(t, "environment", m.Environment, map[string]string{"A": "g", "B": "p"})
	}},
	{"`passthrough_vars`", "Union, deduplicated, order preserved. Global entries first.", func(t *testing.T) {
		m := config.Merge(&config.Config{PassthroughVars: []string{"A", "B"}}, &config.Config{PassthroughVars: []string{"B", "C"}})
		expect(t, "passthrough_vars", m.PassthroughVars, []string{"A", "B", "C"})
	}},
	{"`mcp`, `plugins`", "Union, deduplicated, global entries first. A project list that is present but empty", func(t *testing.T) {
		g := config.Config{MCP: []string{"a", "b"}, Plugins: []string{"x"}}
		m := config.Merge(&g, &config.Config{MCP: []string{"b", "c"}, Plugins: []string{"y"}})
		expect(t, "mcp", m.MCP, []string{"a", "b", "c"})
		expect(t, "plugins", m.Plugins, []string{"x", "y"})
		m = config.Merge(&g, &config.Config{MCP: []string{}, Plugins: []string{}})
		expect(t, "mcp cleared", m.MCP, []string{})
		expect(t, "plugins cleared", m.Plugins, []string{})
		m = config.Merge(&config.Config{MCP: []string{}}, &config.Config{})
		expect(t, "empty global, no project list", m.MCP, []string{})
	}},
	{"`account_connectors`", "Project overrides global", func(t *testing.T) {
		expect(t, "connectors", config.Merge(&config.Config{AccountConnectors: config.ConnectorsAll()}, &config.Config{AccountConnectors: config.ConnectorsNone()}).AccountConnectors.IsAll(), false)
	}},
	{"`mcp_servers`", "Union by name.", func(t *testing.T) {
		g := config.Config{MCPServers: map[string]config.MCPServer{"a": {Command: "x"}}}
		p := config.Config{MCPServers: map[string]config.MCPServer{"b": {URL: "https://b"}}}
		m := config.Merge(&g, &p)
		if len(m.MCPServers) != 2 || m.MCPServers["a"].Command != "x" || m.MCPServers["b"].URL != "https://b" {
			t.Errorf("servers = %+v", m.MCPServers)
		}
	}},
	{"`command`, `args`, `url`, `bearer_token_env` (in a server)", "Project overrides global", func(t *testing.T) {
		g := config.MCPServer{URL: "https://g", BearerTokenEnv: "G"}
		m := config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{BearerTokenEnv: "P"})})
		expect(t, "url kept, token replaced", [2]string{m.MCPServers["s"].URL, m.MCPServers["s"].BearerTokenEnv}, [2]string{"https://g", "P"})
		g = config.MCPServer{Command: "uvx", Args: []string{"a"}}
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{Command: "uvx", Args: []string{"b"}})})
		expect(t, "args", m.MCPServers["s"].Args, []string{"b"})
	}},
	{"`env`, `headers`, `env_headers` (in a server)", "Merged by key; project keys override global.", func(t *testing.T) {
		g := config.MCPServer{URL: "https://g", Headers: map[string]string{"A": "g", "B": "g"}}
		p := config.MCPServer{Headers: map[string]string{"B": "p"}}
		m := config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(p)})
		expect(t, "headers", m.MCPServers["s"].Headers, map[string]string{"A": "g", "B": "p"})
		g = config.MCPServer{Command: "x", Env: map[string]string{"A": "g"}}
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{Env: map[string]string{"A": "p", "C": "p"}})})
		expect(t, "env", m.MCPServers["s"].Env, map[string]string{"A": "p", "C": "p"})
		g = config.MCPServer{URL: "https://g", EnvHeaders: map[string]string{"X-A": "A"}}
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{EnvHeaders: map[string]string{"X-B": "B"}})})
		expect(t, "env_headers", m.MCPServers["s"].EnvHeaders, map[string]string{"X-A": "A", "X-B": "B"})
		// Header names compare case-insensitively.
		g = config.MCPServer{URL: "https://g", Headers: map[string]string{"X-Team": "g"}}
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{Headers: map[string]string{"x-team": "p"}})})
		expect(t, "case-insensitive", m.MCPServers["s"].Headers, map[string]string{"x-team": "p"})
	}},
	{"`env_vars` (in a server)", "Union", func(t *testing.T) {
		g := config.MCPServer{Command: "x", EnvVars: []string{"A", "B"}}
		m := config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{EnvVars: []string{"B", "C"}})})
		expect(t, "env_vars", m.MCPServers["s"].EnvVars, []string{"A", "B", "C"})
	}},
	{"Changing `command` or `url`", "The project server starts afresh", func(t *testing.T) {
		g := config.MCPServer{URL: "https://g", BearerTokenEnv: "G", Headers: map[string]string{"X": "1"}}
		m := config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{URL: "https://other"})})
		expect(t, "new url", m.MCPServers["s"], config.MCPServer{URL: "https://other"})
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{Command: "x"})})
		expect(t, "url to command", m.MCPServers["s"], config.MCPServer{Command: "x"})
		// Restating the same url is not a change.
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{URL: "https://g"})})
		expect(t, "restated url", m.MCPServers["s"].BearerTokenEnv, "G")
	}},
	{"A header or variable set in one field", "Replaces the same name from any other global field", func(t *testing.T) {
		g := config.MCPServer{URL: "https://g", BearerTokenEnv: "G"}
		p := config.MCPServer{EnvHeaders: map[string]string{"Authorization": "P"}}
		m := config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(p)})
		expect(t, "bearer_token_env dropped", m.MCPServers["s"].BearerTokenEnv, "")
		expect(t, "env_headers", m.MCPServers["s"].EnvHeaders, map[string]string{"Authorization": "P"})
		g = config.MCPServer{Command: "x", EnvVars: []string{"TOKEN"}}
		m = config.Merge(&config.Config{MCPServers: srv(g)}, &config.Config{MCPServers: srv(config.MCPServer{Env: map[string]string{"TOKEN": "lit"}})})
		expect(t, "env_vars entry replaced", m.MCPServers["s"].EnvVars, []string(nil))
		expect(t, "env", m.MCPServers["s"].Env, map[string]string{"TOKEN": "lit"})
	}},
	{"`secrets`", "Per provider key, global refs then project refs", func(t *testing.T) {
		g := config.Config{Secrets: map[string]config.SecretRefs{"1password": {"g1", "both"}}}
		m := config.Merge(&g, &config.Config{Secrets: map[string]config.SecretRefs{"1password": {"both", "p1"}}})
		if got := m.Secrets["1password"]; len(got) != 3 || !slices.Contains(got, "g1") || !slices.Contains(got, "p1") {
			t.Errorf("secrets = %v", got)
		}
		m = config.Merge(&g, &config.Config{Secrets: map[string]config.SecretRefs{"1password": {}}})
		if len(m.Secrets["1password"]) != 0 {
			t.Errorf("an empty project list should turn the provider off: %v", m.Secrets)
		}
	}},
}

// The README merge table has the code table's rows, in order, with the
// strategy text the code table starts them with, and Merge does what each
// row says.
func TestREADMEMergeTable(t *testing.T) {
	rows := readmeTable(t, readREADME(t), "| Field | Strategy |")
	var labels, want []string
	for _, r := range mergeTable {
		want = append(want, r.Label)
	}
	for _, r := range rows {
		labels = append(labels, r[0])
	}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("README merge table rows:\n  %q\nthe code table:\n  %q", labels, want)
	}
	for i, r := range mergeTable {
		if !strings.HasPrefix(rows[i][1], r.Strategy) {
			t.Errorf("row %s: README says %q, the code table starts it with %q", r.Label, rows[i][1], r.Strategy)
		}
		t.Run(fmt.Sprint(i, " ", r.Label), r.Check)
	}
}
