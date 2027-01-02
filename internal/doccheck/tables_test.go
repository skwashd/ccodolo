package doccheck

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
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// docTable returns the rows of the first table of the page at path (from the
// repository root) whose header row starts with header, as trimmed cells. The
// table ends at the first line that is not a row. Each test names the page
// its table is on, so a table that moves fails here and says where it was.
func docTable(t *testing.T, path, header string) [][]string {
	t.Helper()
	text := readDoc(t, path)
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
		t.Fatalf("%s has no table whose header starts with %q: was it renamed or moved?", path, header)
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
	Connectors string // "" (none), "all" or "listed"
	Stops      bool   // the launch stops
}

// text is the cell as the docs write it.
func (c connCell) text(listed string) string {
	switch {
	case c.Stops:
		return "The launch stops: set `mcp`"
	case c.Connectors == "listed" && c.Configured == "none":
		return "The listed connectors only"
	case c.Connectors == "listed":
		return "`" + listed + "`, and the listed connectors"
	case c.Configured == "all" && c.Connectors == "":
		return "All configured servers"
	case c.Configured == "all":
		return "All configured servers, and account connectors"
	case c.Configured == "none" && c.Connectors == "":
		return "Nothing"
	case c.Configured == "none":
		return "Account connectors only"
	case c.Connectors == "":
		return "`" + listed + "` only"
	}
	return "`" + listed + "`, and account connectors"
}

var connectorsTable = []struct {
	Label           string // first column
	MCP             []string
	Off, On, ByName connCell
}{
	{"Not set", nil, connCell{Configured: "all"}, connCell{"all", "all", false}, connCell{Stops: true}},
	{"`[]`", []string{}, connCell{Configured: "none"}, connCell{"none", "all", false}, connCell{"none", "listed", false}},
	{"`[\"github\"]`", []string{"github"}, connCell{Configured: "listed"}, connCell{"listed", "all", false}, connCell{"listed", "listed", false}},
}

// The connectors the table of a list test holds: HubSpot is listed, Gmail is
// not and has another URL.
const (
	testHubSpotURL = "https://mcp.hubspot.com/anthropic"
	testGmailURL   = "https://gmailmcp.googleapis.com/mcp/v1"
	testGitHubURL  = "https://mcp.example.com/mcp"
)

// claudeLoads works out from a real Plan for Claude Code what the launch
// loads: servers beyond the listed ones when nothing blocks them, which
// servers the ccodolo file lists, and whether the connectors can load. mode
// is "off", "all" or "list" (the list names HubSpot).
func claudeLoads(t *testing.T, mcp []string, mode string) connCell {
	t.Helper()
	project, workdir := t.TempDir(), t.TempDir()
	writeFile(t, project, ".claude.json", `{"mcpServers":{"agent-server":{}}}`)
	writeFile(t, workdir, ".mcp.json", `{"mcpServers":{"repo-server":{}}}`)
	cfg := &config.Config{
		MCP:        mcp,
		MCPServers: map[string]config.MCPServer{"github": {URL: testGitHubURL, BearerTokenEnv: "GITHUB_TOKEN"}},
	}
	switch mode {
	case "off":
		cfg.AccountConnectors = config.ConnectorsNone()
	case "all":
		cfg.AccountConnectors = config.ConnectorsAll()
	case "list":
		cfg.AccountConnectors = config.ConnectorsList("HubSpot")
		if err := extensions.WriteConnectors(project, agent.Claude, []extensions.Connector{
			{Name: "HubSpot", URL: testHubSpotURL}, {Name: "Gmail", URL: testGmailURL},
		}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := extensions.Plan(agent.Claude, cfg, project, workdir)
	if mode == "list" && mcp == nil {
		if err == nil || !strings.Contains(err.Error(), "mcp must be set too") {
			t.Errorf("a list without mcp: Plan gives %v, want an error that says mcp must be set", err)
		}
		return connCell{Stops: true}
	}
	if err != nil {
		t.Fatalf("Plan(claude, mcp=%v, connectors=%s): %v", mcp, mode, err)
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
	got := connCell{Connectors: ""}
	if mode == "list" {
		// The managed file is the limit: it must be mounted read-only where
		// Claude Code reads it, and it allows only the URLs it names.
		if strict {
			t.Errorf("mcp = %v, a list: strict mode would block the connectors", mcp)
		}
		var allowed []string
		onlyManaged, mounted := false, false
		for _, f := range l.Files {
			if filepath.Base(f.Path) != "50-ccodolo.json" {
				continue
			}
			var doc struct {
				Only    bool `json:"allowManagedMcpServersOnly"`
				Allowed []struct {
					URL string `json:"serverUrl"`
				} `json:"allowedMcpServers"`
				Denied []struct {
					Name string `json:"serverName"`
				} `json:"deniedMcpServers"`
			}
			if err := json.Unmarshal(f.Data, &doc); err != nil {
				t.Fatal(err)
			}
			onlyManaged = doc.Only
			for _, a := range doc.Allowed {
				allowed = append(allowed, a.URL)
			}
			for _, d := range doc.Denied {
				allowed = append(allowed, "denied:"+d.Name)
			}
		}
		for _, m := range l.Mounts {
			if m.Container == "/etc/claude-code/managed-settings.d/50-ccodolo.json" && m.ReadOnly {
				mounted = true
			}
		}
		if !onlyManaged || !mounted {
			t.Errorf("mcp = %v, a list: managed file only = %v, mounted read-only = %v", mcp, onlyManaged, mounted)
		}
		if slices.Contains(allowed, testGmailURL) || slices.Contains(allowed, "repo-server") {
			t.Errorf("mcp = %v, a list: the allowlist %v names more than the listed servers", mcp, allowed)
		}
		if slices.Contains(allowed, testHubSpotURL) && !disabled {
			got.Connectors = "listed"
		}
		got.Configured = "none"
		if slices.Contains(allowed, testGitHubURL) {
			got.Configured = "listed"
		}
		if mcpConfig && got.Configured == "none" && len(listed) != 0 {
			t.Errorf("mcp = %v: ccodolo-mcp.json lists %v, the allowlist does not", mcp, listed)
		}
		return got
	}
	if got.Connectors = ""; !strict && !disabled {
		got.Connectors = "all"
	}
	if mcpConfig && !strict && !denied {
		t.Errorf("mcp = %v, connectors %v: nothing blocks the servers outside the list", mcp, mode)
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

// connControl is the table of what the key controls for each agent, as the
// docs write it: the first column is the agent or agents, then what true
// and false control, then what a list of names does.
var connControl = []struct {
	Agents        string
	Agent         []agent.Agent
	Controls, Per string
}{
	{"`claude`", []agent.Agent{agent.Claude}, "claude.ai connectors, and plugins synced from your claude.ai account", "Only the listed ones load. Needs `mcp`"},
	{"`codex`", []agent.Agent{agent.Codex}, "Apps", "Only the listed apps load"},
	{"`copilot`", []agent.Agent{agent.Copilot}, "The built in GitHub MCP servers", "Not applied. The built in servers stay off, and a notice says so"},
	{"`opencode`", []agent.Agent{agent.OpenCode}, "Servers from a `.well-known` login", "Not applied. With a `.well-known` login saved, the launch stops"},
	{"`antigravity`, `kiro`", []agent.Agent{agent.Antigravity, agent.Kiro}, "No effect", "Not enforced. A notice says so"},
}

// The docs table of mcp against account_connectors is the one the code
// gives, and Claude Code's real Plan agrees with each cell.
func TestDocsAccountConnectorsTable(t *testing.T) {
	rows := docTable(t, "docs/account-connectors.md", "| `mcp` | `account_connectors` not set")
	if len(rows) != len(connectorsTable) {
		t.Fatalf("the docs have %d rows, the code table has %d", len(rows), len(connectorsTable))
	}
	for i, want := range connectorsTable {
		row := rows[i]
		if len(row) != 4 || row[0] != want.Label {
			t.Errorf("row %d: %q, want 4 cells and label %q", i, row, want.Label)
			continue
		}
		for c, k := range []struct {
			cell connCell
			mode string
			what string
		}{{want.Off, "off", "off"}, {want.On, "all", "true"}, {want.ByName, "list", "a list"}} {
			if got := k.cell.text("github"); row[c+1] != got {
				t.Errorf("row %q, %s: the docs say %q, the code table says %q", want.Label, k.what, row[c+1], got)
			}
			if got := claudeLoads(t, want.MCP, k.mode); got != k.cell {
				t.Errorf("row %q, %s: Plan gives %+v, the table says %+v", want.Label, k.what, got, k.cell)
			}
		}
	}

	// The table of what the key controls, per agent. Each cell is exact, and
	// each statement it makes is checked against Plan.
	ctl := docTable(t, "docs/account-connectors.md", "| Agent | `true` and `false` control | A list of names |")
	if len(ctl) != len(connControl) {
		t.Fatalf("the docs have %d agent rows, the code table has %d", len(ctl), len(connControl))
	}
	for i, want := range connControl {
		if len(ctl[i]) != 3 || ctl[i][0] != want.Agents || ctl[i][1] != want.Controls || ctl[i][2] != want.Per {
			t.Errorf("row %d: the docs say %q, the code table says %q", i, ctl[i], []string{want.Agents, want.Controls, want.Per})
		}
	}
	for _, a := range []agent.Agent{agent.Antigravity, agent.Kiro} {
		for _, cc := range []*config.AccountConnectors{config.ConnectorsNone(), config.ConnectorsAll()} {
			l, err := extensions.Plan(a, &config.Config{AccountConnectors: cc}, t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatalf("%s: %v", a, err)
			}
			if len(l.Args)+len(l.Changes)+len(l.Env)+len(l.Mounts)+len(l.Files)+len(l.Notices) != 0 {
				t.Errorf("the docs say true and false have no effect for %s, but Plan returns %+v", a, l)
			}
		}
	}
	for _, a := range []agent.Agent{agent.Claude, agent.Codex, agent.Copilot} {
		l, err := extensions.Plan(a, &config.Config{AccountConnectors: config.ConnectorsNone()}, t.TempDir(), t.TempDir())
		if err != nil || len(l.Args)+len(l.Changes) == 0 {
			t.Errorf("the docs say false controls something for %s, but Plan returns %+v, %v", a, l, err)
		}
	}
}

// What a list of names does for each agent but Claude Code (whose cells the
// table above runs): the "A list of names" column of the docs is true of Plan.
func TestDocsAccountConnectorsListPerAgent(t *testing.T) {
	list := config.ConnectorsList("HubSpot")
	plan := func(a agent.Agent, cfg *config.Config, setup func(project string)) (extensions.Launch, error) {
		project := t.TempDir()
		if setup != nil {
			setup(project)
		}
		return extensions.Plan(a, cfg, project, t.TempDir())
	}
	hasNotice := func(l extensions.Launch) bool { return len(l.Notices) > 0 }

	// Codex: only the listed apps load, and mcp is not needed.
	l, err := plan(agent.Codex, &config.Config{AccountConnectors: list}, func(p string) {
		if err := extensions.WriteConnectors(p, agent.Codex, []extensions.Connector{{Name: "HubSpot", ID: "app-hubspot"}, {Name: "Gmail", ID: "app-gmail"}}); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatalf("codex, a list without mcp: %v", err)
	}
	joined := strings.Join(l.Args, " ")
	if !strings.Contains(joined, `apps={_default={enabled=false},"app-hubspot"={enabled=true}}`) || strings.Contains(joined, "app-gmail") || strings.Contains(joined, "--disable") {
		t.Errorf("codex, a list: args = %q, want only the listed app turned on", l.Args)
	}
	// A name that is not in the table leaves apps off, with a notice.
	l, err = plan(agent.Codex, &config.Config{AccountConnectors: list}, nil)
	if err != nil || !slices.Contains(l.Args, "apps") || !hasNotice(l) {
		t.Errorf("codex, a name not in the table: %+v, %v; want apps off and a notice", l, err)
	}

	// Copilot: not applied, the built-in servers stay off, a notice says so.
	l, err = plan(agent.Copilot, &config.Config{AccountConnectors: list}, nil)
	if err != nil || !slices.Contains(l.Args, "--disable-builtin-mcps") || !hasNotice(l) {
		t.Errorf("copilot, a list: %+v, %v; want --disable-builtin-mcps and a notice", l, err)
	}

	// Kiro and Antigravity: a notice and nothing else.
	for _, a := range []agent.Agent{agent.Kiro, agent.Antigravity} {
		l, err = plan(a, &config.Config{AccountConnectors: list}, nil)
		if err != nil || !hasNotice(l) || len(l.Args)+len(l.Changes)+len(l.Env)+len(l.Mounts)+len(l.Files) != 0 {
			t.Errorf("%s, a list: %+v, %v; want a notice and nothing else", a, l, err)
		}
	}

	// OpenCode: a saved .well-known login stops the launch when mcp or a list
	// is set, warns otherwise, and is accepted by true.
	login := func(p string) {
		writeFile(t, p, ".local/share/opencode/auth.json", `{"https://corp.example":{"type":"wellknown","key":"k","token":"t"}}`)
	}
	for name, c := range map[string]struct {
		cfg   *config.Config
		stops bool
		warns bool
	}{
		"a list":    {&config.Config{AccountConnectors: list}, true, false},
		"mcp = []":  {&config.Config{MCP: []string{}}, true, false},
		"neither":   {&config.Config{}, false, true},
		"true":      {&config.Config{AccountConnectors: config.ConnectorsAll(), MCP: []string{}}, false, false},
		"false, []": {&config.Config{AccountConnectors: config.ConnectorsNone()}, false, true},
	} {
		l, err := plan(agent.OpenCode, c.cfg, login)
		if (err != nil) != c.stops || (len(l.Warnings) > 0) != c.warns {
			t.Errorf("opencode with a .well-known login, %s: error %v, warnings %v; want stops = %v, warns = %v", name, err, l.Warnings, c.stops, c.warns)
		}
	}
	if l, err := plan(agent.OpenCode, &config.Config{AccountConnectors: list}, nil); err != nil || len(l.Warnings) != 0 {
		t.Errorf("opencode with no login and a list: %+v, %v", l, err)
	}
}

// ---- Agent support table ----

// supportTable is the agent support table. It names no version: the pin in
// internal/agent is the one place that does, and an updates.yml bump PR
// changes only that. "(tested)" is checked against the pin and the CI
// workflow below. A cell that says an agent stops the launch is checked
// against Plan, and so is each cell that says "No effect".
var supportTable = map[agent.Agent][3]string{
	agent.Claude:      {"Enforced (tested). With `account_connectors = true`, plugin servers still load unless `plugins` is set", "Enforced (tested)", "Off unless set, and `true` loads all. A list loads only the listed ones and needs `mcp` (tested with a real login outside a container; not in one)"},
	agent.Codex:       {"Enforced (tested). Plugin servers still load unless `plugins` is set", "Enforced, per plugin and with `[]` (tested)", "`--disable apps`. A list turns on only the listed apps (tested against a fake backend; untested with a real login)"},
	agent.Copilot:     {"Enforced (tested). Plugin servers still load unless `plugins` is set", "Enforced (tested)", "`--disable-builtin-mcps` (flag accepted; untested with a real account). A list is not applied"},
	agent.OpenCode:    {"Enforced (tested)", "Only `[]`, none of the configured ones listed (or none configured), or all listed (tested); otherwise stops the launch", "Stops the launch for a saved `.well-known` login when `mcp` or a list is set (tested with fake account servers). Servers from an organisation account are not limited"},
	agent.Kiro:        {"Enforced by a covered repository file and a project file (documented, not tested; latest release, not pinned). Stops the launch for repository settings it cannot cover", "Stops the launch", "A list is not enforced: a notice says so (documented, not tested)"},
	agent.Antigravity: {"Same (documented, not tested). Stops the launch for a server that needs a variable", "Stops the launch", "A list is not enforced: a notice says so (documented, not tested)"},
}

// checkTestedStatus checks what the docs say about "tested": no page names a
// pinned version (a version bump changes only internal/agent), the agent
// support page says where the pin lives, and CI runs the real agents on every change.
func checkTestedStatus(t *testing.T) {
	t.Helper()
	for _, a := range agent.All() {
		v := pin(t, a)
		if v == "" {
			continue
		}
		re := regexp.MustCompile(`(^|[^0-9.])v?` + regexp.QuoteMeta(v) + `($|[^0-9]|\.[^0-9])`)
		for _, d := range userDocs(t) {
			if re.MatchString(d.Text) {
				t.Errorf("%s repeats the pinned version of %s (%s): say \"the pinned version\". A bump PR changes only internal/agent", d.Path, a, v)
			}
		}
	}
	text := readDoc(t, "docs/agent-support.md")
	if !strings.Contains(text, "internal/agent/agent.go") || !strings.Contains(text, "scripts/verify.sh agents") {
		t.Error("docs/agent-support.md must say that the tested agents are the ones pinned in internal/agent/agent.go, and that scripts/verify.sh agents tests them")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "validate.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(data)
	if !strings.Contains(wf, "scripts/verify.sh agents") || !strings.Contains(wf, "pull_request:") || !strings.Contains(wf, "push:") {
		t.Error("docs/agent-support.md says CI runs the real agents on every pull request and push, but .github/workflows/validate.yml does not run scripts/verify.sh agents on both")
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

// The agent support table of the docs is the code's, and its "stops the launch",
// "No effect" and "Enforced" cells are true of Plan. "Tested" is true of an
// agent that is pinned, and CI runs the real agents on every change; the
// docs repeat no pinned version, so a bump PR does not break it.
func TestDocsAgentSupportTable(t *testing.T) {
	rows := docTable(t, "docs/agent-support.md", "| Agent | `mcp` | `plugins` | `account_connectors` |")
	got := map[string][]string{}
	for _, r := range rows {
		if len(r) != 4 {
			t.Fatalf("row %q has %d cells, want 4", r, len(r))
		}
		got[strings.Trim(r[0], "`")] = r[1:]
	}
	if len(got) != len(agent.All()) {
		t.Errorf("the docs list %d agents, there are %d", len(got), len(agent.All()))
	}
	for _, a := range agent.All() {
		want, ok := supportTable[a]
		if !ok {
			t.Errorf("the code table has no row for %s", a)
			continue
		}
		cells, ok := got[string(a)]
		if !ok {
			t.Errorf("the docs have no row for %s", a)
			continue
		}
		for i, w := range want {
			if cells[i] != w {
				t.Errorf("%s, column %d: the docs say %q, the code table says %q", a, i+1, cells[i], w)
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
				t.Errorf("%s: plugins %v: the docs say %q, Plan error = %v", a, plugins, cells[1], err)
			}
		}
		// Enforced mcp: a listed server produces something to run.
		if strings.HasPrefix(cells[0], "Enforced") {
			l, err := plan(a, &config.Config{MCP: []string{"s"}}, nil)
			if err != nil || len(l.Args)+len(l.Changes)+len(l.Env) == 0 {
				t.Errorf("%s: the docs say mcp is enforced, but Plan(mcp = [s]) gives %+v, %v", a, l, err)
			}
		}
	}
	// A server that needs a variable stops Antigravity, and not Kiro.
	if _, err := plan(agent.Antigravity, &config.Config{MCP: []string{"v"}}, nil); err == nil {
		t.Error("the docs say Antigravity stops for a server that needs a variable, but Plan does not")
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
			t.Errorf("OpenCode plugins, %s: the docs say stops = %v, Plan error = %v", name, c.stops, err)
		}
	}
}

// ---- Merge table ----

func bp(b bool) *bool { return &b }

// mergeRow is one row of the merge table: the label and the start of the
// strategy text as the docs write them, and a check of what Merge does.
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
	{"`cpus`", "Project overrides global", func(t *testing.T) {
		two, four := 2, 4
		expect(t, "cpus", *config.Merge(&config.Config{CPUs: &two}, &config.Config{CPUs: &four}).CPUs, 4)
		expect(t, "cpus kept", *config.Merge(&config.Config{CPUs: &two}, &config.Config{}).CPUs, 2)
	}},
	{"`protect_git`", "Project overrides global", func(t *testing.T) {
		expect(t, "protect_git", config.Merge(&config.Config{ProtectGit: bp(false)}, &config.Config{ProtectGit: bp(true)}).GitProtected(), true)
		expect(t, "protect_git unset", config.Merge(&config.Config{}, &config.Config{}).GitProtected(), true)
	}},
	{"`ports`", "Union, global entries first. A project entry replaces a global one with the same host or container port. A project list that is present but empty", func(t *testing.T) {
		merge := func(g, p []string) []string {
			return config.Merge(&config.Config{Ports: g}, &config.Config{Ports: p}).Ports
		}
		expect(t, "union", merge([]string{"1"}, []string{"2"}), []string{"1", "2"})
		expect(t, "same container port", merge([]string{"3000", "1"}, []string{"3001:3000"}), []string{"1", "3001:3000"})
		expect(t, "same host port", merge([]string{"3000"}, []string{"3000:80"}), []string{"3000:80"})
		expect(t, "turned off", merge([]string{"3000"}, []string{}), []string{})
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
	{"`account_connectors`", "Project not set: the global value. Project `false` or `[]`: none. Project `true`: all. Names in both: union, global names first. Project names with a global `true`, `false` or nothing: the project's names.", func(t *testing.T) {
		names := func(c *config.AccountConnectors) []string { return c.List() }
		merge := func(g, p *config.AccountConnectors) *config.AccountConnectors {
			return config.Merge(&config.Config{AccountConnectors: g}, &config.Config{AccountConnectors: p}).AccountConnectors
		}
		// Project not set: the global value, whatever its form.
		expect(t, "not set, global names", names(merge(config.ConnectorsList("a"), nil)), []string{"a"})
		expect(t, "not set, global true", merge(config.ConnectorsAll(), nil).IsAll(), true)
		if merge(nil, nil) != nil {
			t.Error("nothing set in either file should stay not set")
		}
		// Project false or []: none, global names included.
		for name, p := range map[string]*config.AccountConnectors{"false": config.ConnectorsNone(), "[]": config.ConnectorsList()} {
			for gname, g := range map[string]*config.AccountConnectors{"names": config.ConnectorsList("a"), "true": config.ConnectorsAll()} {
				m := merge(g, p)
				if m.IsAll() || len(m.List()) != 0 {
					t.Errorf("project %s, global %s: got %+v, want none", name, gname, m)
				}
			}
		}
		// Project true: all.
		expect(t, "project true", merge(config.ConnectorsList("a"), config.ConnectorsAll()).IsAll(), true)
		// Names in both: union, global first, deduplicated.
		expect(t, "union", names(merge(config.ConnectorsList("a", "b"), config.ConnectorsList("b", "c"))), []string{"a", "b", "c"})
		// Project names over a global true, false or nothing: the project's names.
		for gname, g := range map[string]*config.AccountConnectors{"true": config.ConnectorsAll(), "false": config.ConnectorsNone(), "nothing": nil} {
			m := merge(g, config.ConnectorsList("c"))
			if m.IsAll() {
				t.Errorf("global %s with project names: got all", gname)
			}
			expect(t, "project names over global "+gname, names(m), []string{"c"})
		}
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
	{"`key`, `signing_key`, `name`, `email`, `sign`, `gateway_image`, `enabled` (in `[git]`)", "Project overrides global", func(t *testing.T) {
		g := config.Config{Git: &config.GitConfig{Key: "g", SigningKey: "g", Name: "g", Email: "g", Sign: bp(true), GatewayImage: "g", Enabled: bp(true)}}
		p := config.Config{Git: &config.GitConfig{Key: "p", SigningKey: "p", Name: "p", Email: "p", Sign: bp(false), GatewayImage: "p", Enabled: bp(false)}}
		m := config.Merge(&g, &p).Git
		expect(t, "overridden", [6]string{m.Key, m.SigningKey, m.Name, m.Email, m.GatewayImage, fmt.Sprint(*m.Sign, *m.Enabled)}, [6]string{"p", "p", "p", "p", "p", "false false"})
		m = config.Merge(&g, &config.Config{Git: &config.GitConfig{Name: "p"}}).Git
		expect(t, "kept", [3]string{m.Key, m.Email, m.Name}, [3]string{"g", "g", "p"})
	}},
	{"`hosts` (in `[git]`)", "Union by host and port. For a host in both files, each field the project sets replaces the global one", func(t *testing.T) {
		g := config.Config{Git: &config.GitConfig{Hosts: []config.GitHost{{Host: "a.example.com", HostKey: "g"}, {Host: "b.example.com", Port: 2222}}}}
		p := config.Config{Git: &config.GitConfig{Hosts: []config.GitHost{{Host: "a.example.com", Push: []string{"p/r"}}, {Host: "b.example.com"}, {Host: "c.example.com"}}}}
		hosts := config.Merge(&g, &p).Git.Hosts
		expect(t, "count", len(hosts), 4)
		expect(t, "host in both keeps the global host_key", [2]string{hosts[0].HostKey, hosts[0].Push[0]}, [2]string{"g", "p/r"})
		expect(t, "another port is another host", [2]int{hosts[1].Port, hosts[2].Port}, [2]int{2222, 0})
	}},
	{"`push`, `fetch`, `public` (in a host)", "The project value replaces the global one for that host. It is not a union", func(t *testing.T) {
		host := func(push, fetch []string, public *bool) *config.Config {
			return &config.Config{Git: &config.GitConfig{Hosts: []config.GitHost{{Host: "github.com", Push: push, Fetch: fetch, Public: public}}}}
		}
		h := config.Merge(host([]string{"a/b"}, []string{"a/c"}, bp(true)), host([]string{"x/y"}, nil, bp(false))).Git.Hosts[0]
		expect(t, "push replaced", h.Push, []string{"x/y"})
		expect(t, "fetch kept", h.Fetch, []string{"a/c"})
		expect(t, "public replaced", *h.Public, false)
		h = config.Merge(host([]string{"a/b"}, nil, nil), host([]string{}, nil, nil)).Git.Hosts[0]
		expect(t, "empty list means none", h.Push, []string{})
	}},
	{"`unknown`, `purpose`, `proxy_image`, `proxy_memory`, `max_connections`, `allow_runtime_socket`, `enabled` (in `[network]`)", "Project overrides global", func(t *testing.T) {
		g := config.Config{Network: &config.NetworkConfig{Unknown: "g", Purpose: "g", ProxyImage: "g", ProxyMemory: "3g", MaxConnections: 16, AllowRuntimeSocket: bp(true), Enabled: bp(true)}}
		p := config.Config{Network: &config.NetworkConfig{Unknown: "p", Purpose: "p", ProxyImage: "p", ProxyMemory: "4g", MaxConnections: 32, AllowRuntimeSocket: bp(false), Enabled: bp(false)}}
		m := config.Merge(&g, &p).Network
		expect(t, "overridden", [7]string{m.Unknown, m.Purpose, m.ProxyImage, m.ProxyMemory, fmt.Sprint(m.MaxConnections), fmt.Sprint(*m.AllowRuntimeSocket), fmt.Sprint(*m.Enabled)}, [7]string{"p", "p", "p", "4g", "32", "false", "false"})
		m = config.Merge(&g, &config.Config{Network: &config.NetworkConfig{Purpose: "p"}}).Network
		expect(t, "kept", [5]string{m.Unknown, m.ProxyImage, m.ProxyMemory, fmt.Sprint(m.MaxConnections), m.Purpose}, [5]string{"g", "g", "3g", "16", "p"})
	}},
	{"`allow`, `tcp`, `deny` (in `[network]`)", "Union, global entries first", func(t *testing.T) {
		g := config.Config{Network: &config.NetworkConfig{Unknown: "deny", Allow: []string{"a.example.com"}, TCP: []string{"10.0.0.5:5432"}, Deny: []string{"d.example.com"}}}
		p := config.Config{Network: &config.NetworkConfig{Allow: []string{"a.example.com", "b.example.com"}, TCP: []string{"db.example.com:5432"}, Deny: []string{"a.example.com"}}}
		m := config.Merge(&g, &p).Network
		expect(t, "allow", m.Allow, []string{"a.example.com", "b.example.com"})
		expect(t, "tcp", m.TCP, []string{"10.0.0.5:5432", "db.example.com:5432"})
		expect(t, "deny", m.Deny, []string{"d.example.com", "a.example.com"})
		// deny wins: the policy of the merge has no a.example.com and no tcp entry for 10.0.0.5.
		in, err := config.Merge(&g, &config.Config{Network: &config.NetworkConfig{Deny: []string{"a.example.com", "10.0.0.5"}}}).NetworkInput()
		if err != nil {
			t.Fatal(err)
		}
		pol, err := netpolicy.Build(in)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, "deny wins", [3]bool{pol.AllowsHost("a.example.com"), pol.AllowedTCP("10.0.0.5", 5432), pol.Denied("a.example.com", 443)}, [3]bool{false, false, true})
	}},
	{"`blocklists` (in `[network]`)", "Union, global entries first", func(t *testing.T) {
		g := config.Config{Network: &config.NetworkConfig{Blocklists: []string{"https://lists.example.com/a.txt"}}}
		p := config.Config{Network: &config.NetworkConfig{Blocklists: []string{"https://lists.example.com/a.txt", "https://lists.example.com/b.txt"}}}
		expect(t, "blocklists", config.Merge(&g, &p).Network.Blocklists, []string{"https://lists.example.com/a.txt", "https://lists.example.com/b.txt"})
		// A project cannot remove a global list: an empty project list changes nothing.
		expect(t, "kept", config.Merge(&g, &config.Config{Network: &config.NetworkConfig{Blocklists: []string{}}}).Network.Blocklists, []string{"https://lists.example.com/a.txt"})
	}},
	{"`credentials` (in `[network]`)", "By name", func(t *testing.T) {
		g := config.Config{Network: &config.NetworkConfig{Credentials: map[string][]string{"A": {"a.example.com", "b.example.com"}, "B": {"b.example.com"}}}}
		p := config.Config{Network: &config.NetworkConfig{Credentials: map[string][]string{"A": {"c.example.com"}}}}
		expect(t, "credentials", config.Merge(&g, &p).Network.Credentials, map[string][]string{"A": {"c.example.com"}, "B": {"b.example.com"}})
	}},
	{"`url`, `threshold`, `key` (in `[network.judge]`)", "Project overrides global, each on its own", func(t *testing.T) {
		thr := func(f float64) *float64 { return &f }
		g := config.Config{Network: &config.NetworkConfig{Judge: &config.NetworkJudge{URL: "http://g", Key: "G_KEY", Threshold: thr(0.5)}}}
		p := config.Config{Network: &config.NetworkConfig{Judge: &config.NetworkJudge{Threshold: thr(1)}}}
		j := config.Merge(&g, &p).Network.Judge
		expect(t, "judge", [3]any{j.URL, j.Key, *j.Threshold}, [3]any{"http://g", "G_KEY", 1.0})
		p2 := config.Config{Network: &config.NetworkConfig{Judge: &config.NetworkJudge{Key: "P_KEY"}}}
		expect(t, "key", config.Merge(&g, &p2).Network.Judge.Key, "P_KEY")
	}},
}

// The merge table of the docs has the code table's rows, in order, with the
// strategy text the code table starts them with, and Merge does what each
// row says.
func TestDocsMergeTable(t *testing.T) {
	rows := docTable(t, "docs/configuration.md", "| Field | Strategy |")
	var labels, want []string
	for _, r := range mergeTable {
		want = append(want, r.Label)
	}
	for _, r := range rows {
		labels = append(labels, r[0])
	}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("the merge table rows in the docs:\n  %q\nthe code table:\n  %q", labels, want)
	}
	for i, r := range mergeTable {
		if !strings.HasPrefix(rows[i][1], r.Strategy) {
			t.Errorf("row %s: the docs say %q, the code table starts it with %q", r.Label, rows[i][1], r.Strategy)
		}
		t.Run(fmt.Sprint(i, " ", r.Label), r.Check)
	}
}
