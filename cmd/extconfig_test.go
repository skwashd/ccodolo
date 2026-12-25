package cmd

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/extensions"
)

// The tests drive the model the way internal/dashboard/model_test.go drives
// its own: plain data, injected functions, key messages, and assertions on
// its state, its result and its text. No terminal, no Docker, no login.

func keyFor(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(k)[0]
	return tea.KeyPressMsg{Code: r, Text: k}
}

func send(m extConfigModel, msg tea.Msg) (extConfigModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(extConfigModel), cmd
}

func press(t *testing.T, m extConfigModel, keys ...string) extConfigModel {
	t.Helper()
	for _, k := range keys {
		m, _ = send(m, keyFor(k))
	}
	return m
}

// typeText types a string, one key per character.
func typeText(t *testing.T, m extConfigModel, s string) extConfigModel {
	t.Helper()
	for _, r := range s {
		if r == ' ' {
			m = press(t, m, "space")
			continue
		}
		m = press(t, m, string(r))
	}
	return m
}

func viewText(m extConfigModel) string { return ansi.Strip(m.View().Content) }

// containsLines reports whether the lines of text, each trimmed, hold want as
// consecutive lines.
func containsLines(text string, want ...string) bool {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		lines = append(lines, strings.TrimSpace(l))
	}
	for i := 0; i+len(want) <= len(lines); i++ {
		if slices.Equal(lines[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// finishFetch runs the screen's fetch and delivers its answer, as the
// program would.
func finishFetch(m extConfigModel) extConfigModel {
	if m.in.Fetch == nil {
		return m
	}
	list, err := m.in.Fetch()
	m, _ = send(m, fetchDoneMsg{gen: m.fetchGen, list: list, err: err})
	return m
}

// rowIndex finds a row by its label.
func rowIndex(m extConfigModel, label string) int {
	for i, r := range m.rows() {
		if r.label == label {
			return i
		}
	}
	return -1
}

// goTo moves the cursor to a row with the arrow keys.
func goTo(t *testing.T, m extConfigModel, label string) extConfigModel {
	t.Helper()
	want := rowIndex(m, label)
	if want < 0 {
		t.Fatalf("no row %q in:\n%s", label, viewText(m))
	}
	for i := 0; i < 100 && m.cursor != want; i++ {
		if m.cursor < want {
			m = press(t, m, "down")
		} else {
			m = press(t, m, "up")
		}
	}
	if m.cursor != want {
		t.Fatalf("cannot reach %q", label)
	}
	return m
}

// tick moves to a row and presses space there.
func tick(t *testing.T, m extConfigModel, label string) extConfigModel {
	t.Helper()
	return press(t, goTo(t, m, label), "space")
}

func labels(m extConfigModel) []string {
	var out []string
	for _, r := range m.rows() {
		out = append(out, r.label)
	}
	return out
}

func ticked(m extConfigModel, label string) bool {
	i := rowIndex(m, label)
	return i >= 0 && m.rows()[i].checked
}

var (
	gmail     = extensions.Connector{Name: "Gmail"}
	gmail72   = extensions.Connector{Name: "Gmail 72fb64fa"}
	hubspot   = extensions.Connector{Name: "HubSpot"}
	slack     = extensions.Connector{Name: "Slack"}
	baseTable = []extensions.Connector{hubspot, gmail72, gmail, slack}
)

func screenInput(global, proj *config.Config) extScreenInput {
	if global == nil {
		global = &config.Config{}
	}
	if proj == nil {
		proj = &config.Config{}
	}
	if proj.Agent == "" {
		proj.Agent = "claude"
	}
	return extScreenInput{Agent: proj.Agent, Project: "demo", Global: global, Cfg: proj, Table: baseTable}
}

func openScreen(global, proj *config.Config) extConfigModel {
	return newExtConfigModel(screenInput(global, proj))
}

func fmtMCP(l []string) string {
	switch {
	case l == nil:
		return "unset"
	case len(l) == 0:
		return "[]"
	}
	return "[" + strings.Join(l, ",") + "]"
}

func fmtConn(c *config.AccountConnectors) string {
	switch {
	case c == nil:
		return "unset"
	case c.IsAll():
		return "true"
	case c.IsList():
		return "[" + strings.Join(c.Names, ",") + "]"
	}
	return "false"
}

func saved(t *testing.T, m extConfigModel) *config.Config {
	t.Helper()
	m = press(t, m, "enter")
	if m.outcome != outcomeSaved || m.result == nil {
		t.Fatalf("enter did not save: outcome %d\n%s", m.outcome, viewText(m))
	}
	return m.result
}

var (
	globalNone  = &config.Config{MCPServers: map[string]config.MCPServer{"linear": {URL: "https://l.example/mcp"}, "glob": {Command: "glob"}}}
	globalNames = &config.Config{
		AccountConnectors: config.ConnectorsList("Slack"),
		MCPServers:        globalNone.MCPServers,
	}
	globalTrue = &config.Config{
		AccountConnectors: config.ConnectorsAll(),
		MCPServers:        globalNone.MCPServers,
	}
	globalMCP = &config.Config{
		MCP:               []string{"glob"},
		AccountConnectors: config.ConnectorsList("Slack"),
		MCPServers:        globalNone.MCPServers,
	}
)

// Every cell of the table of what gets saved, with and without entries in the
// global config. A cell the screen starts in is the identity case: the project
// keeps its own value (see TestEnterWithoutChangesIsTheIdentity).
func TestSavedResultForEveryCell(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global *config.Config
		// start: what the screen opens on, so the cells equal to it are the
		// identity case.
		startConn, startLimit bool
		offOff, onOff         [2]string // mcp, account_connectors
		offOn, onOn           [2]string // nothing ticked
		offOnTicked           [2]string // linear ticked
		onOnTicked            [2]string // Gmail and linear ticked
	}{
		{
			name: "no global entries", global: globalNone,
			offOff: [2]string{"unset", "unset"}, onOff: [2]string{"unset", "true"},
			offOn: [2]string{"[]", "unset"}, onOn: [2]string{"[]", "[]"},
			offOnTicked: [2]string{"[linear]", "unset"}, onOnTicked: [2]string{"[linear]", "[Gmail]"},
		},
		{
			name: "global connectors names", global: globalNames, startConn: true,
			offOff: [2]string{"unset", "false"}, onOff: [2]string{"unset", "unset"}, // the start: P unchanged
			offOn: [2]string{"[]", "false"}, onOn: [2]string{"[]", "unset"},
			offOnTicked: [2]string{"[linear]", "false"}, onOnTicked: [2]string{"[linear]", "[Gmail]"},
		},
		{
			name: "global connectors true", global: globalTrue, startConn: true,
			offOff: [2]string{"unset", "false"}, onOff: [2]string{"unset", "unset"},
			offOn: [2]string{"[]", "false"}, onOn: [2]string{"[]", "[]"},
			offOnTicked: [2]string{"[linear]", "false"}, onOnTicked: [2]string{"[linear]", "[Gmail]"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(conn, limit bool, ticks ...string) *config.Config {
				m := openScreen(tc.global, nil)
				if m.connOn != conn {
					m = tick(t, m, "Enable claude.ai connectors")
				}
				if m.limitOn != limit {
					m = tick(t, m, "Limit MCPs to the ones I choose")
				}
				// The global true starts with every connector ticked: clear
				// them, so "nothing ticked" is nothing ticked.
				if conn && limit && tc.global == globalTrue {
					for _, c := range []string{"Connector: Gmail", "Connector: Gmail 72fb64fa", "Connector: HubSpot", "Connector: Slack"} {
						if ticked(m, c) {
							m = tick(t, m, c)
						}
					}
				}
				for _, tk := range ticks {
					m = tick(t, m, tk)
				}
				return saved(t, m)
			}
			for _, c := range []struct {
				name        string
				conn, limit bool
				ticks       []string
				want        [2]string
			}{
				{"off/off", false, false, nil, tc.offOff},
				{"on/off", true, false, nil, tc.onOff},
				{"off/on", false, true, nil, tc.offOn},
				{"on/on", true, true, nil, tc.onOn},
				{"off/on ticked", false, true, []string{"Server: linear"}, tc.offOnTicked},
				{"on/on ticked", true, true, []string{"Connector: Gmail", "Server: linear"}, tc.onOnTicked},
			} {
				got := run(c.conn, c.limit, c.ticks...)
				if g := [2]string{fmtMCP(got.MCP), fmtConn(got.AccountConnectors)}; g != c.want {
					t.Errorf("%s: saved mcp, account_connectors = %v, want %v", c.name, g, c.want)
				}
			}
		})
	}
}

// With global entries in mcp the limit is locked on: the cells with the limit
// off do not exist, and global entries are never written to the project.
func TestSavedResultWithGlobalMCP(t *testing.T) {
	// The model shares its maps between copies, as bubbletea hands it on one
	// way only: every case starts from a fresh screen.
	m := func() extConfigModel { return openScreen(globalMCP, nil) }
	// Nothing ticked beyond the global entries: the key is left unset.
	got := saved(t, tick(t, m(), "Enable claude.ai connectors")) // off
	if fmtMCP(got.MCP) != "unset" || fmtConn(got.AccountConnectors) != "false" {
		t.Errorf("off/on: %s %s", fmtMCP(got.MCP), fmtConn(got.AccountConnectors))
	}
	got = saved(t, tick(t, m(), "Server: linear"))
	if fmtMCP(got.MCP) != "[linear]" || got.AccountConnectors != nil {
		t.Errorf("linear: %s %s", fmtMCP(got.MCP), fmtConn(got.AccountConnectors))
	}
	got = saved(t, tick(t, tick(t, m(), "Connector: HubSpot"), "Server: linear"))
	if fmtMCP(got.MCP) != "[linear]" || fmtConn(got.AccountConnectors) != "[HubSpot]" {
		t.Errorf("on/on: %s %s", fmtMCP(got.MCP), fmtConn(got.AccountConnectors))
	}
	// Connectors on, nothing but the global ones ticked: unset.
	got = saved(t, tick(t, m(), "Server: linear"))
	if fmtConn(got.AccountConnectors) != "unset" {
		t.Errorf("connectors = %s", fmtConn(got.AccountConnectors))
	}
	// An empty global list of mcp is still a limit, and nothing ticked is [].
	em := openScreen(&config.Config{MCP: []string{}}, nil)
	if !em.limitOn || !em.lockLimit {
		t.Error("an empty global mcp must lock the limit")
	}
	// The project's own mcp stays unset: the global [] already says it.
	got = saved(t, tick(t, em, "Enable claude.ai connectors"))
	if fmtMCP(got.MCP) != "unset" || fmtConn(got.AccountConnectors) != "[]" {
		t.Errorf("mcp = %s, connectors = %s", fmtMCP(got.MCP), fmtConn(got.AccountConnectors))
	}
}

// Pressing enter without a change leaves the project exactly as it was, for
// every starting state: no key is added, removed or rewritten.
func TestEnterWithoutChangesIsTheIdentity(t *testing.T) {
	servers := map[string]config.MCPServer{"mine": {Command: "m"}}
	for _, tc := range []struct {
		name   string
		global *config.Config
		proj   config.Config
	}{
		{"empty", globalNone, config.Config{}},
		{"empty, global names", globalNames, config.Config{}},
		{"empty, global true", globalTrue, config.Config{}},
		{"empty, global mcp", globalMCP, config.Config{}},
		{"mcp []", globalNone, config.Config{MCP: []string{}}},
		{"mcp servers", globalNone, config.Config{MCP: []string{"mine", "linear"}, MCPServers: servers}},
		{"mcp with a global entry", globalMCP, config.Config{MCP: []string{"glob", "mine"}, MCPServers: servers}},
		{"mcp [] with global mcp", globalMCP, config.Config{MCP: []string{}}},
		{"connectors false", globalNone, config.Config{AccountConnectors: config.ConnectorsNone()}},
		{"connectors false, global names", globalNames, config.Config{AccountConnectors: config.ConnectorsNone()}},
		{"connectors true", globalNone, config.Config{AccountConnectors: config.ConnectorsAll()}},
		{"connectors true with mcp", globalNone, config.Config{MCP: []string{"mine"}, MCPServers: servers, AccountConnectors: config.ConnectorsAll()}},
		{"connectors []", globalNone, config.Config{AccountConnectors: config.ConnectorsList()}},
		{"connectors [] with mcp []", globalNone, config.Config{MCP: []string{}, AccountConnectors: config.ConnectorsList()}},
		{"connectors names", globalNone, config.Config{AccountConnectors: config.ConnectorsList("Old", "Gmail")}},
		{"connectors names with mcp", globalNone, config.Config{MCP: []string{"mine"}, MCPServers: servers, AccountConnectors: config.ConnectorsList("Old", "Gmail")}},
		{"connectors names with a global one", globalNames, config.Config{MCP: []string{}, AccountConnectors: config.ConnectorsList("Slack", "Gmail")}},
		{"codex connectors", globalNone, config.Config{Agent: "codex", AccountConnectors: config.ConnectorsList("Gmail")}},
		{"codex true", globalNone, config.Config{Agent: "codex", AccountConnectors: config.ConnectorsAll()}},
		{"copilot with mcp", globalNone, config.Config{Agent: "copilot", MCP: []string{config.GitHubMCPServer}}},
		{"opencode with connectors key", globalNone, config.Config{Agent: "opencode", AccountConnectors: config.ConnectorsList("X")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proj := tc.proj
			want := proj
			got := saved(t, openScreen(tc.global, &proj))
			if !reflect.DeepEqual(got.MCP, want.MCP) || !reflect.DeepEqual(got.AccountConnectors, want.AccountConnectors) ||
				!reflect.DeepEqual(got.MCPServers, want.MCPServers) {
				t.Errorf("mcp %s -> %s, account_connectors %s -> %s", fmtMCP(want.MCP), fmtMCP(got.MCP), fmtConn(want.AccountConnectors), fmtConn(got.AccountConnectors))
			}
		})
	}
}

// Toggling a box off and back on is no change either.
func TestEnterAfterTogglingBackIsTheIdentity(t *testing.T) {
	proj := &config.Config{AccountConnectors: config.ConnectorsList("Old")}
	m := openScreen(globalNone, proj)
	m = tick(t, tick(t, m, "Limit MCPs to the ones I choose"), "Limit MCPs to the ones I choose")
	m = tick(t, tick(t, m, "Enable claude.ai connectors"), "Enable claude.ai connectors")
	got := saved(t, m)
	if fmtConn(got.AccountConnectors) != "[Old]" || got.MCP != nil {
		t.Errorf("%s %s", fmtMCP(got.MCP), fmtConn(got.AccountConnectors))
	}
}

func TestEscLeavesAndCtrlCAborts(t *testing.T) {
	m := tick(t, openScreen(globalNone, nil), "Limit MCPs to the ones I choose")
	m = press(t, m, "esc")
	if m.outcome != outcomeLeft || m.result != nil {
		t.Errorf("esc: outcome %d, result %v", m.outcome, m.result)
	}
	m = press(t, openScreen(globalNone, nil), "ctrl+c")
	if m.outcome != outcomeAborted {
		t.Errorf("ctrl+c: outcome %d", m.outcome)
	}
	// Ctrl+C aborts from inside the form too.
	m = openScreen(globalNone, nil)
	m = press(t, tick(t, m, "Limit MCPs to the ones I choose"), "down")
	m = press(t, goTo(t, m, extAddServerText), "enter", "ctrl+c")
	if m.outcome != outcomeAborted {
		t.Errorf("ctrl+c in the form: outcome %d", m.outcome)
	}
}

func TestRowOneOnlyForAgentsWithConnectors(t *testing.T) {
	for agentName, want := range map[string]string{
		"claude": "Enable claude.ai connectors", "codex": "Enable ChatGPT apps", "copilot": "", "opencode": "", "kiro": "",
	} {
		m := openScreen(nil, &config.Config{Agent: agentName})
		got := labels(m)
		if want == "" {
			if len(got) != 1 || got[0] != "Limit MCPs to the ones I choose" {
				t.Errorf("%s rows = %q", agentName, got)
			}
			continue
		}
		if got[0] != want {
			t.Errorf("%s first row = %q", agentName, got[0])
		}
	}
}

func TestListAppearsAndDisappearsWithTheLimit(t *testing.T) {
	m := openScreen(globalNames, &config.Config{AccountConnectors: config.ConnectorsList("Gmail")})
	// Connectors on (names), limit off: no list at all.
	if v := viewText(m); strings.Contains(v, "Server: linear") || strings.Contains(v, "Connector: Gmail") || strings.Contains(v, extAddServerText) {
		t.Errorf("the list must be hidden:\n%s", v)
	}
	m = tick(t, m, "Limit MCPs to the ones I choose")
	for _, want := range []string{"Server: linear", "Connector: Gmail", "Connector: HubSpot", extAddServerText, "Connector: Slack"} {
		if !strings.Contains(viewText(m), want) {
			t.Errorf("%q missing:\n%s", want, viewText(m))
		}
	}
	// Connector rows follow row 1.
	m = tick(t, m, "Enable claude.ai connectors")
	if v := viewText(m); strings.Contains(v, "Connector:") || !strings.Contains(v, "Server: linear") {
		t.Errorf("connector rows must go with row 1:\n%s", v)
	}
	m = tick(t, m, "Limit MCPs to the ones I choose")
	if strings.Contains(viewText(m), "Server: linear") {
		t.Error("the list must go with the limit")
	}
}

func TestGlobalEntriesFirstOrangeAndLocked(t *testing.T) {
	m := openScreen(globalMCP, &config.Config{AccountConnectors: config.ConnectorsList("Gmail")})
	got := labels(m)
	want := []string{
		"Enable claude.ai connectors", "Limit MCPs to the ones I choose",
		"Server: glob", "Connector: Slack", "Connector: Gmail", "Connector: Gmail 72fb64fa", "Connector: HubSpot",
		"Server: linear", extAddServerText,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %q\nwant   %q", got, want)
	}
	rows := m.rows()
	for _, i := range []int{2, 3} {
		if !rows[i].orange || !rows[i].locked || rows[i].kind != rowGlobal || rows[i].suffix != "(from global config, always on)" {
			t.Errorf("row %q = %+v", rows[i].label, rows[i])
		}
	}
	for _, i := range []int{4, 5, 6, 7} {
		if rows[i].orange || rows[i].locked {
			t.Errorf("row %q must be a plain checkbox: %+v", rows[i].label, rows[i])
		}
	}
	text := viewText(m)
	for _, line := range []string{"✓ Server: glob   (from global config, always on)", "✓ Connector: Slack   (from global config, always on)", "[x] Connector: Gmail", "[ ] Connector: Gmail 72fb64fa", "[ ] Server: linear"} {
		if !strings.Contains(text, line) {
			t.Errorf("%q missing:\n%s", line, text)
		}
	}
	// The orange colour is on the line; the plain lines have none.
	for _, line := range strings.Split(m.View().Content, "\n") {
		hasOrange := strings.Contains(line, "38;5;208")
		plain := ansi.Strip(line)
		if want := strings.Contains(plain, "always on") || strings.Contains(plain, "Limit MCPs"); hasOrange != want {
			t.Errorf("orange = %v on %q", hasOrange, ansi.Strip(line))
		}
	}
	// The cursor can rest on a global entry, and space does nothing.
	before := fmt.Sprint(m.servers, m.conns, m.connOn, m.limitOn)
	m = tick(t, m, "Server: glob")
	m = tick(t, m, "Connector: Slack")
	if after := fmt.Sprint(m.servers, m.conns, m.connOn, m.limitOn); after != before || m.cursor != rowIndex(m, "Connector: Slack") {
		t.Errorf("a global entry changed: %s -> %s", before, after)
	}
}

func TestLockedLimitBox(t *testing.T) {
	m := openScreen(globalMCP, nil)
	r := m.rows()[rowIndex(m, "Limit MCPs to the ones I choose")]
	if !r.checked || !r.orange || !r.locked || r.suffix != "(from global config)" {
		t.Errorf("row = %+v", r)
	}
	if !strings.Contains(viewText(m), "[x] Limit MCPs to the ones I choose   (from global config)") {
		t.Errorf("view:\n%s", viewText(m))
	}
	m = tick(t, m, "Limit MCPs to the ones I choose")
	if !m.limitOn {
		t.Error("space must not lift a limit the global config sets")
	}
	// Not locked without a global mcp, even when the project sets one.
	m = openScreen(globalNone, &config.Config{MCP: []string{"linear"}})
	if r := m.rows()[rowIndex(m, "Limit MCPs to the ones I choose")]; r.locked || r.orange || !r.checked {
		t.Errorf("row = %+v", r)
	}
}

func TestInitialState(t *testing.T) {
	for _, tc := range []struct {
		name         string
		global       *config.Config
		proj         *config.Config
		conn, limit  bool
		wantTicked   []string
		wantUnticked []string
	}{
		{"nothing", globalNone, &config.Config{}, false, false, nil, nil},
		{"project mcp", globalNone, &config.Config{MCP: []string{"linear"}}, false, true, []string{"Server: linear"}, []string{"Server: glob"}},
		{"global mcp", globalMCP, &config.Config{}, true, true, nil, nil},
		{"connectors true", globalNone, &config.Config{AccountConnectors: config.ConnectorsAll(), MCP: []string{}}, true, true, []string{"Connector: Gmail", "Connector: HubSpot"}, nil},
		{"connectors list", globalNone, &config.Config{AccountConnectors: config.ConnectorsList("HubSpot"), MCP: []string{}}, true, true, []string{"Connector: HubSpot"}, []string{"Connector: Gmail"}},
		{"connectors false", globalNone, &config.Config{AccountConnectors: config.ConnectorsNone()}, false, false, nil, nil},
		{"connectors empty list", globalNone, &config.Config{AccountConnectors: config.ConnectorsList(), MCP: []string{}}, false, true, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := openScreen(tc.global, tc.proj)
			if m.connOn != tc.conn || m.limitOn != tc.limit {
				t.Errorf("boxes = %v %v, want %v %v", m.connOn, m.limitOn, tc.conn, tc.limit)
			}
			for _, l := range tc.wantTicked {
				if !ticked(m, l) {
					t.Errorf("%q must start ticked:\n%s", l, viewText(m))
				}
			}
			for _, l := range tc.wantUnticked {
				if ticked(m, l) {
					t.Errorf("%q must start unticked", l)
				}
			}
		})
	}
}

// With connectors on as true, ticking the limit keeps every connector on, and
// the first change to a connector row leaves the rest ticked.
func TestLimitOnKeepsAllConnectorsTicked(t *testing.T) {
	proj := &config.Config{AccountConnectors: config.ConnectorsAll()}
	m := tick(t, openScreen(globalNone, proj), "Limit MCPs to the ones I choose")
	for _, c := range []string{"Gmail", "Gmail 72fb64fa", "HubSpot", "Slack"} {
		if !ticked(m, "Connector: "+c) {
			t.Errorf("%s must start ticked", c)
		}
	}
	got := saved(t, m)
	if fmtMCP(got.MCP) != "[]" || fmtConn(got.AccountConnectors) != "[Gmail,Gmail 72fb64fa,HubSpot,Slack]" {
		t.Errorf("saved %s %s", fmtMCP(got.MCP), fmtConn(got.AccountConnectors))
	}
	m = tick(t, m, "Connector: Gmail 72fb64fa")
	if ticked(m, "Connector: Gmail 72fb64fa") || !ticked(m, "Connector: Gmail") || !ticked(m, "Connector: HubSpot") {
		t.Errorf("view:\n%s", viewText(m))
	}
	got = saved(t, m)
	if fmtConn(got.AccountConnectors) != "[Gmail,HubSpot,Slack]" {
		t.Errorf("saved %s", fmtConn(got.AccountConnectors))
	}
	// Once a connector row has been touched, ticking the limit again leaves
	// the ticks alone.
	m = tick(t, tick(t, m, "Limit MCPs to the ones I choose"), "Limit MCPs to the ones I choose")
	if ticked(m, "Connector: Gmail 72fb64fa") {
		t.Error("the ticks of the user must stay")
	}
}

func TestRowLabels(t *testing.T) {
	proj := &config.Config{
		MCP:               []string{"mine", "ghost", config.GitHubMCPServer},
		MCPServers:        map[string]config.MCPServer{"mine": {Command: "m"}},
		AccountConnectors: config.ConnectorsList("Old One", "Gmail"),
	}
	m := openScreen(globalNone, proj)
	text := viewText(m)
	for _, want := range []string{
		"[x] Connector: Gmail",
		"[x] Connector: Old One   (not in your account's list)",
		"[ ] Server: glob   (from global config)",
		"[ ] Server: linear   (from global config)",
		"[x] Server: mine",
		"[x] Server: ghost   (not defined under [mcp_servers])",
		"[x] Server: github-mcp-server (Copilot's built-in server)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q missing:\n%s", want, text)
		}
	}
	// Connectors come before servers, each sorted by name.
	got := labels(m)
	order := []string{"Connector: Gmail", "Connector: Gmail 72fb64fa", "Connector: HubSpot", "Connector: Slack", "Connector: Old One", "Server: ghost", "Server: github-mcp-server (Copilot's built-in server)", "Server: glob", "Server: linear", "Server: mine"}
	var seen []string
	for _, l := range got {
		if slices.Contains(order, l) {
			seen = append(seen, l)
		}
	}
	if !slices.Equal(seen, order) {
		t.Errorf("order = %q\nwant    %q", seen, order)
	}
	// Copilot offers its built-in server without the project listing it.
	m = openScreen(nil, &config.Config{Agent: "copilot", MCP: []string{}})
	if rowIndex(m, "Server: github-mcp-server (Copilot's built-in server)") < 0 {
		t.Errorf("copilot rows = %q", labels(m))
	}
	if rowIndex(openScreen(nil, &config.Config{MCP: []string{}}), "Server: github-mcp-server (Copilot's built-in server)") >= 0 {
		t.Error("claude does not have the built-in server")
	}
}

// ----- the fetch -----

type fetcher struct {
	calls atomic.Int32
	list  []extensions.Connector
	err   error
}

func (f *fetcher) fetch() ([]extensions.Connector, error) {
	f.calls.Add(1)
	return f.list, f.err
}

func fetchScreen(f *fetcher, global, proj *config.Config) extConfigModel {
	in := screenInput(global, proj)
	in.Table = []extensions.Connector{{Name: "Saved One"}}
	in.Fetch = f.fetch
	return newExtConfigModel(in)
}

func TestLoadingLineCyclesAndIsReplaced(t *testing.T) {
	f := &fetcher{list: []extensions.Connector{gmail, hubspot}}
	proj := &config.Config{MCP: []string{"linear"}, AccountConnectors: config.ConnectorsList("Gmail")}
	m := fetchScreen(f, globalNone, proj)
	if m.Init() == nil {
		t.Fatal("Init must start the fetch and the dots")
	}
	view := viewText(m)
	if !strings.Contains(view, "loading.\n") || strings.Contains(view, "loading..") {
		t.Errorf("view:\n%s", view)
	}
	// The rows of the saved table are not shown while loading, and the
	// servers are there and usable.
	if strings.Contains(view, "Saved One") || strings.Contains(view, "Connector: Gmail") || !strings.Contains(view, "Server: linear") {
		t.Errorf("view:\n%s", view)
	}
	for _, want := range []string{"loading..", "loading...", "loading."} {
		var cmd tea.Cmd
		m, cmd = send(m, dotsMsg{gen: m.fetchGen})
		if cmd == nil {
			t.Error("the dots must go on")
		}
		if !containsLines(viewText(m), want) {
			t.Errorf("want %q:\n%s", want, viewText(m))
		}
	}
	// Still usable while loading.
	m = tick(t, m, "Server: glob")
	if !ticked(m, "Server: glob") {
		t.Error("a server must be tickable while loading")
	}
	m = tick(t, m, "Enable claude.ai connectors")
	m = tick(t, m, "Enable claude.ai connectors")
	// The answer replaces the line; the project's names are ticked.
	m = finishFetch(m)
	view = viewText(m)
	if strings.Contains(view, "loading") || !strings.Contains(view, "[x] Connector: Gmail") || !strings.Contains(view, "[ ] Connector: HubSpot") || strings.Contains(view, "Saved One") {
		t.Errorf("view:\n%s", view)
	}
	// A late tick of the dots after the answer does nothing.
	if _, cmd := send(m, dotsMsg{gen: m.fetchGen}); cmd != nil {
		t.Error("the dots must stop")
	}
}

func TestTicksSurviveARefresh(t *testing.T) {
	f := &fetcher{list: []extensions.Connector{gmail, hubspot}}
	m := fetchScreen(f, globalNone, &config.Config{MCP: []string{}, AccountConnectors: config.ConnectorsList("Gmail")})
	m = finishFetch(m)
	m = tick(t, m, "Connector: HubSpot")
	m = tick(t, m, "Connector: Gmail") // off
	// The refresh brings another list: HubSpot stays ticked, Gmail off.
	f.list = []extensions.Connector{gmail, hubspot, slack}
	var cmd tea.Cmd
	m, cmd = send(m, keyFor("r"))
	if cmd == nil || !m.fetching || !containsLines(viewText(m), "loading.") {
		t.Fatalf("r must start a fetch:\n%s", viewText(m))
	}
	m = finishFetch(m)
	if !ticked(m, "Connector: HubSpot") || ticked(m, "Connector: Gmail") || ticked(m, "Connector: Slack") {
		t.Errorf("view:\n%s", viewText(m))
	}
	// A ticked name the new list lacks is kept, and marked.
	f.list = []extensions.Connector{gmail}
	m, _ = send(m, keyFor("r"))
	m = finishFetch(m)
	if !strings.Contains(viewText(m), "[x] Connector: HubSpot   (not in your account's list)") {
		t.Errorf("view:\n%s", viewText(m))
	}
	got := saved(t, m)
	if fmtConn(got.AccountConnectors) != "[HubSpot]" {
		t.Errorf("saved %s", fmtConn(got.AccountConnectors))
	}
}

func TestRefreshIsIgnoredWhileFetchingAndTypesInTheForm(t *testing.T) {
	f := &fetcher{}
	m := fetchScreen(f, globalNone, &config.Config{MCP: []string{}})
	gen := m.fetchGen
	m, cmd := send(m, keyFor("r"))
	if cmd != nil || m.fetchGen != gen || f.calls.Load() != 0 {
		t.Error("r must be ignored while a fetch runs")
	}
	// In the form, r, j, k and space are text.
	m = openForm(t, m)
	m = typeText(t, m, "rjk x")
	if got := m.inputs[0].Value(); got != "rjk x" {
		t.Errorf("name = %q", got)
	}
	if m.fetching != true || m.fetchGen != gen {
		t.Error("r in the form must not refresh")
	}
}

func TestFetchFailure(t *testing.T) {
	f := &fetcher{err: errors.New("the lookup container failed: exit status 1\nstderr noise SECRET")}
	m := fetchScreen(f, globalNone, &config.Config{MCP: []string{}, AccountConnectors: config.ConnectorsList("Saved One")})
	m = finishFetch(m)
	text := viewText(m)
	head := `No connectors found. Start a session, log in to the agent, then run "ccodolo --project demo --reconfigure".`
	if !containsLines(text, head, "the lookup container failed: exit status 1") {
		t.Errorf("view:\n%s", text)
	}
	if strings.Contains(text, "SECRET") {
		t.Error("only the first line of the error may show")
	}
	// The saved table's rows are shown below the message.
	if !strings.Contains(text, "[x] Connector: Saved One") || strings.Index(text, "[x] Connector: Saved One") < strings.Index(text, head) {
		t.Errorf("view:\n%s", text)
	}
	// r tries again, and a success clears the message.
	f.err, f.list = nil, []extensions.Connector{gmail}
	m, _ = send(m, keyFor("r"))
	m = finishFetch(m)
	if strings.Contains(viewText(m), "No connectors found") {
		t.Errorf("view:\n%s", viewText(m))
	}
}

// A lookup that read the account and found nothing linked (Codex) is not a
// login problem: one line says so, and the line about logging in is left out.
func TestFetchFindsNoLinkedApps(t *testing.T) {
	f := &fetcher{err: extensions.ErrNoLinkedApps}
	in := screenInput(globalNone, &config.Config{AccountConnectors: config.ConnectorsList("Saved One")})
	in.Agent = "codex"
	in.Fetch = f.fetch
	m := finishFetch(newExtConfigModel(in))
	m, _ = send(m, keyFor("down"))
	m, _ = send(m, keyFor("space")) // the limit box: the list shows
	text := viewText(m)
	if !strings.Contains(text, extNoLinkedApps) || strings.Contains(text, "No connectors found") || strings.Contains(text, "log in to the agent") {
		t.Errorf("view:\n%s", text)
	}
	// The saved table's rows still show, and a later success clears the line.
	if !strings.Contains(text, "[x] Connector: Saved One") {
		t.Errorf("view:\n%s", text)
	}
	f.err, f.list = nil, []extensions.Connector{{Name: "Saved One", ID: "one"}}
	m, _ = send(m, keyFor("r"))
	m = finishFetch(m)
	if strings.Contains(viewText(m), extNoLinkedApps) {
		t.Errorf("view:\n%s", viewText(m))
	}
}

func TestBuildFailureOpensWithoutAFetch(t *testing.T) {
	in := screenInput(globalNone, &config.Config{MCP: []string{}, AccountConnectors: config.ConnectorsList("Saved One")})
	in.FetchErr = errors.New("building image: no space left on device")
	m := newExtConfigModel(in)
	if m.fetching || m.Init() != nil {
		t.Error("no fetch without an image")
	}
	if !containsLines(viewText(m), `No connectors found. Start a session, log in to the agent, then run "ccodolo --project demo --reconfigure".`, "building image: no space left on device") {
		t.Errorf("view:\n%s", viewText(m))
	}
	// r cannot fetch without an image; it does not hang.
	m, cmd := send(m, keyFor("r"))
	if cmd != nil || m.fetching {
		t.Error("r without a fetch must do nothing but reload")
	}
}

func TestEnterWhileFetchingSavesWhatIsShown(t *testing.T) {
	f := &fetcher{}
	m := fetchScreen(f, globalNone, nil)
	m = tick(t, m, "Limit MCPs to the ones I choose")
	m = tick(t, m, "Server: linear")
	got := saved(t, m)
	if fmtMCP(got.MCP) != "[linear]" {
		t.Errorf("saved %s", fmtMCP(got.MCP))
	}
	if f.calls.Load() != 0 {
		t.Error("the screen must not run the fetch itself: the program does")
	}
}

func TestNoFetchForANewProject(t *testing.T) {
	in := screenInput(globalMCP, &config.Config{})
	in.IsNew, in.Table = true, nil
	m := newExtConfigModel(in)
	if m.fetching || m.Init() != nil {
		t.Error("a new project has no login to ask")
	}
	// Row 1 is not ticked yet (the global names make it ticked; use none).
	in = screenInput(globalNone, &config.Config{})
	in.IsNew, in.Table = true, nil
	m = newExtConfigModel(in)
	m = tick(t, tick(t, m, "Enable claude.ai connectors"), "Limit MCPs to the ones I choose")
	note := `Log in to the agent in a session, then run "ccodolo --project demo --reconfigure" to choose from your account.`
	if !containsLines(viewText(m), note) {
		t.Errorf("view:\n%s", viewText(m))
	}
	// With a global entry: it shows, then the note.
	in = screenInput(globalMCP, &config.Config{})
	in.IsNew, in.Table = true, nil
	text := viewText(newExtConfigModel(in))
	if strings.Index(text, "✓ Connector: Slack") >= strings.Index(text, "Log in to the agent") || strings.Contains(text, "loading") {
		t.Errorf("view:\n%s", text)
	}
	// No note without row 1, or without the limit.
	m = openScreen(globalNone, nil)
	m.in.IsNew = true
	if strings.Contains(viewText(m), "Log in to the agent") {
		t.Error("the note belongs to the connector area")
	}
}

func TestRefreshReadsTheDefinitionsAgain(t *testing.T) {
	reloads := 0
	var fail error
	in := screenInput(globalNone, &config.Config{MCP: []string{}, MCPServers: map[string]config.MCPServer{"mine": {Command: "m"}}})
	in.Reload = func() (map[string]config.MCPServer, map[string]config.MCPServer, error) {
		reloads++
		if fail != nil {
			return nil, nil, fail
		}
		return map[string]config.MCPServer{"linear": {URL: "https://l.example/mcp"}, "fresh": {Command: "f"}},
			map[string]config.MCPServer{"mine": {Command: "m"}, "also": {Command: "a"}}, nil
	}
	m := newExtConfigModel(in)
	if rowIndex(m, "Server: fresh") >= 0 {
		t.Fatal("fresh does not exist yet")
	}
	// A server added on this screen survives the reload.
	m = press(t, goTo(t, m, extAddServerText), "enter")
	m = typeText(t, m, "added")
	m = press(t, m, "tab")
	m = typeText(t, m, "added-cmd")
	m = press(t, m, "enter", "enter")
	m = press(t, m, "r")
	if reloads != 1 {
		t.Fatalf("reloads = %d", reloads)
	}
	for _, want := range []string{"Server: fresh   (from global config)", "Server: also", "Server: added"} {
		if !strings.Contains(viewText(m), "] "+want) {
			t.Errorf("%q missing:\n%s", want, viewText(m))
		}
	}
	if rowIndex(m, "Server: glob") >= 0 {
		t.Error("glob is gone from the global file")
	}
	// A failed reload keeps what is there and says so.
	fail = errors.New("parse error at line 3")
	m = press(t, m, "r")
	if rowIndex(m, "Server: also") < 0 || !strings.Contains(viewText(m), "Could not read the config files again: parse error at line 3") {
		t.Errorf("view:\n%s", viewText(m))
	}
	// Saving writes the added server, and only that one.
	got := saved(t, m)
	if _, ok := got.MCPServers["added"]; !ok || len(got.MCPServers) != 2 {
		t.Errorf("servers = %v", got.MCPServers)
	}
}

// ----- adding a server -----

func openForm(t *testing.T, m extConfigModel) extConfigModel {
	t.Helper()
	if !m.limitOn {
		m = tick(t, m, "Limit MCPs to the ones I choose")
	}
	m = goTo(t, m, extAddServerText)
	m = press(t, m, "enter")
	if !m.adding {
		t.Fatalf("the form did not open:\n%s", viewText(m))
	}
	return m
}

func TestAddServerURL(t *testing.T) {
	m := openForm(t, openScreen(globalNone, nil))
	text := viewText(m)
	// The inputs sit directly under the row.
	lines := strings.Split(text, "\n")
	addAt := -1
	for i, l := range lines {
		if strings.Contains(l, extAddServerText) {
			addAt = i
		}
	}
	if addAt < 0 || !strings.Contains(lines[addAt+1], "Name:") || !strings.Contains(lines[addAt+3], "URL or command:") {
		t.Errorf("view:\n%s", text)
	}
	// Before a URL is typed the third label is the command one.
	if !strings.Contains(text, "Variables to pass on (optional, comma-separated)") || !strings.Contains(text, "never their values") {
		t.Errorf("view:\n%s", text)
	}
	m = typeText(t, m, "acme")
	m = press(t, m, "tab")
	m = typeText(t, m, "https://acme.example/mcp")
	m = press(t, m, "down")
	text = viewText(m)
	if !strings.Contains(text, "Bearer token variable (optional)") || strings.Contains(text, "Variables to pass on") || !strings.Contains(text, "never the token itself") {
		t.Errorf("view:\n%s", text)
	}
	m = typeText(t, m, "ACME_TOKEN")
	m = press(t, m, "enter")
	if m.adding || m.outcome != outcomeOpen {
		t.Fatalf("the server was not added:\n%s", viewText(m))
	}
	if !ticked(m, "Server: acme") || m.rows()[m.cursor].label != "Server: acme" {
		t.Errorf("the new server must be ticked and under the cursor:\n%s", viewText(m))
	}
	got := saved(t, m)
	want := config.MCPServer{URL: "https://acme.example/mcp", BearerTokenEnv: "ACME_TOKEN"}
	if !serverEqual(got.MCPServers["acme"], want) || fmtMCP(got.MCP) != "[acme]" {
		t.Errorf("saved %v, mcp %s", got.MCPServers, fmtMCP(got.MCP))
	}
}

func TestAddServerCommandAndShortcutEnter(t *testing.T) {
	m := openForm(t, openScreen(nil, nil))
	m = typeText(t, m, "local")
	m = press(t, m, "tab")
	m = typeText(t, m, "npx -y @acme/mcp --flag")
	// Enter on the first field submits when the others are filled; here the
	// third is empty, so enter moves on.
	m = press(t, m, "shift+tab", "enter")
	if m.focus != 1 {
		t.Errorf("enter must move on, focus = %d", m.focus)
	}
	m = press(t, m, "tab")
	m = typeText(t, m, "API_KEY, API_URL")
	m = press(t, m, "shift+tab", "shift+tab")
	if m.focus != 0 {
		t.Errorf("focus = %d", m.focus)
	}
	m = press(t, m, "enter") // the others are filled: adds
	if m.adding {
		t.Fatalf("not added:\n%s", viewText(m))
	}
	got := saved(t, m)
	srv := got.MCPServers["local"]
	if srv.Command != "npx" || !slices.Equal(srv.Args, []string{"-y", "@acme/mcp", "--flag"}) || !slices.Equal(srv.EnvVars, []string{"API_KEY", "API_URL"}) {
		t.Errorf("server = %+v", srv)
	}
}

func TestAddServerErrorKeepsTheForm(t *testing.T) {
	m := openForm(t, openScreen(globalNone, &config.Config{MCPServers: map[string]config.MCPServer{"mine": {Command: "m"}}}))
	m = typeText(t, m, "mine")
	m = press(t, m, "tab")
	m = typeText(t, m, "cmd")
	m = press(t, m, "tab", "enter")
	if !m.adding || !strings.Contains(viewText(m), `a server named "mine" is already defined in this project`) {
		t.Fatalf("view:\n%s", viewText(m))
	}
	// The message is on the line under the inputs, and the inputs keep their text.
	lines := strings.Split(viewText(m), "\n")
	last := -1
	for i, l := range lines {
		if strings.Contains(l, "Variables to pass on") {
			last = i
		}
	}
	if !strings.Contains(lines[last+2], "already defined") {
		t.Errorf("the message must follow the inputs:\n%s", viewText(m))
	}
	if m.inputs[0].Value() != "mine" || m.inputs[1].Value() != "cmd" {
		t.Error("the inputs must keep their text")
	}
	// Another error, from the build.
	m.inputs[1].SetValue("https://u:p@host.example/x")
	m = press(t, m, "enter")
	if !strings.Contains(viewText(m), "user information") {
		t.Errorf("view:\n%s", viewText(m))
	}
	m.inputs[1].SetValue("")
	m = press(t, m, "enter")
	if !m.adding || !strings.Contains(viewText(m), "give a URL (http:// or https://) or a command") {
		t.Errorf("view:\n%s", viewText(m))
	}
	// Nothing was added to the result.
	m = press(t, m, "esc")
	got := saved(t, goTo(t, m, "Server: mine"))
	if len(got.MCPServers) != 1 {
		t.Errorf("servers = %v", got.MCPServers)
	}
}

func TestEscInTheFormClosesOnlyTheForm(t *testing.T) {
	m := openForm(t, openScreen(globalNone, nil))
	m = typeText(t, m, "abc")
	m = press(t, m, "esc")
	if m.adding || m.outcome != outcomeOpen {
		t.Errorf("adding %v, outcome %d", m.adding, m.outcome)
	}
	if strings.Contains(viewText(m), "Name:") || len(m.added) != 0 {
		t.Errorf("view:\n%s", viewText(m))
	}
	// A second esc leaves the screen.
	if m = press(t, m, "esc"); m.outcome != outcomeLeft {
		t.Errorf("outcome %d", m.outcome)
	}
}

func TestEnterOnAddOpensTheFormAndOtherRowsSave(t *testing.T) {
	m := tick(t, openScreen(globalNone, nil), "Limit MCPs to the ones I choose")
	m = goTo(t, m, extAddServerText)
	m = press(t, m, "space") // space does nothing on the row
	if m.adding || m.outcome != outcomeOpen {
		t.Error("space must not open the form")
	}
	m = press(t, m, "enter")
	if !m.adding {
		t.Error("enter opens the form")
	}
}

// ----- scrolling -----

func TestScrollingKeepsTheCursorVisible(t *testing.T) {
	servers := map[string]config.MCPServer{}
	for i := 0; i < 30; i++ {
		servers[fmt.Sprintf("srv%02d", i)] = config.MCPServer{Command: "c"}
	}
	m := openScreen(&config.Config{MCPServers: servers}, &config.Config{MCP: []string{}})
	m, _ = send(m, tea.WindowSizeMsg{Width: 90, Height: 10})
	shows := func(label string) bool { return strings.Contains(viewText(m), label) }
	if got := strings.Count(viewText(m), "\n") + 1; got > 10 {
		t.Errorf("the view has %d lines in a window of 10", got)
	}
	if !shows("MCP configuration") || !shows("esc: leave unchanged") || shows("srv29") {
		t.Errorf("view:\n%s", viewText(m))
	}
	for i := 0; i < 20; i++ {
		m = press(t, m, "down")
	}
	row := m.rows()[m.cursor].label
	if !shows(row) || !shows("> [ ] "+row) && !shows(">     [ ] "+row) {
		t.Errorf("the cursor row %q must show:\n%s", row, viewText(m))
	}
	if lines := strings.Count(viewText(m), "\n") + 1; lines > 10 {
		t.Errorf("%d lines", lines)
	}
	if shows("Server: srv00") {
		t.Error("the top must have scrolled away")
	}
	// To the end, then back to the top.
	for i := 0; i < 40; i++ {
		m = press(t, m, "down")
	}
	if !shows(extAddServerText) {
		t.Errorf("view:\n%s", viewText(m))
	}
	for i := 0; i < 60; i++ {
		m = press(t, m, "up")
	}
	if !shows("Limit MCPs to the ones I choose") || m.top != 0 {
		t.Errorf("top = %d\n%s", m.top, viewText(m))
	}
	// A smaller window follows the cursor too.
	m = goTo(t, m, "Server: srv10")
	m, _ = send(m, tea.WindowSizeMsg{Width: 70, Height: 6})
	if !shows("Server: srv10") {
		t.Errorf("view:\n%s", viewText(m))
	}
}

func TestScrollingFollowsTheForm(t *testing.T) {
	servers := map[string]config.MCPServer{}
	for i := 0; i < 12; i++ {
		servers[fmt.Sprintf("srv%02d", i)] = config.MCPServer{Command: "c"}
	}
	m := openScreen(&config.Config{MCPServers: servers}, &config.Config{MCP: []string{}})
	m, _ = send(m, tea.WindowSizeMsg{Width: 80, Height: 9})
	m = openForm(t, m)
	if !strings.Contains(viewText(m), "Name:") {
		t.Errorf("the focused input must show:\n%s", viewText(m))
	}
	m = press(t, m, "tab", "tab")
	if !strings.Contains(viewText(m), "Variables to pass on") {
		t.Errorf("view:\n%s", viewText(m))
	}
}

func TestHelpLineAndTitle(t *testing.T) {
	text := viewText(openScreen(nil, nil))
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if lines[0] != "MCP configuration" || lines[len(lines)-1] != "↑/↓: move   space: tick   r: refresh   enter: save   esc: leave unchanged" {
		t.Errorf("view:\n%s", text)
	}
	if !strings.Contains(text, "[ ] Enable claude.ai connectors") || !strings.Contains(text, "> [ ] Enable claude.ai connectors") {
		t.Errorf("view:\n%s", text)
	}
	m := openForm(t, openScreen(nil, nil))
	if !strings.Contains(viewText(m), "esc: close the form") {
		t.Errorf("view:\n%s", viewText(m))
	}
}

// A project's empty list turns the global entries off too. The screen must
// not call them always on until something is ticked, and saving without a
// change keeps the empty list.
func TestGlobalEntriesTurnedOffByAnEmptyProjectList(t *testing.T) {
	m := openScreen(globalMCP, &config.Config{MCP: []string{}})
	v := viewText(m)
	if !strings.Contains(v, "- Server: glob   "+extGlobalOff) || strings.Contains(v, "✓ Server: glob") {
		t.Errorf("an empty project list: the global entry must read as turned off:\n%s", v)
	}
	out, err := m.build()
	if err != nil || out.MCP == nil || len(out.MCP) != 0 {
		t.Errorf("unchanged: mcp = %v, err = %v", out.MCP, err)
	}
	// Ticking a server saves a list that adds to the global one.
	m = tick(t, m, "Server: linear")
	if v := viewText(m); !strings.Contains(v, "✓ Server: glob   "+extGlobalAlways) {
		t.Errorf("with a server ticked the global entry is on again:\n%s", v)
	}
}

// "All connectors" can only become a list of names when there is a list.
// With no table (a new project, a lookup still running or failed), ticking
// the limit keeps every connector on instead of saving an empty list.
func TestLimitWithAllConnectorsAndNoTableKeepsThemOn(t *testing.T) {
	// The global config turns every connector on; a new project.
	in := screenInput(&config.Config{AccountConnectors: config.ConnectorsAll()}, nil)
	in.Table, in.IsNew = nil, true
	m := tick(t, newExtConfigModel(in), "Limit MCPs to the ones I choose")
	out, err := m.build()
	if err != nil || out.AccountConnectors != nil {
		t.Errorf("global true: project account_connectors = %+v, err = %v, want it left unset", out.AccountConnectors, err)
	}
	if out.MCP == nil {
		t.Error("the limit must set mcp")
	}
	// The project itself has true, and the table is empty.
	in = screenInput(nil, &config.Config{AccountConnectors: config.ConnectorsAll()})
	in.Table = nil
	m = tick(t, newExtConfigModel(in), "Limit MCPs to the ones I choose")
	out, err = m.build()
	if err != nil || !out.AccountConnectors.IsAll() {
		t.Errorf("project true: account_connectors = %+v, err = %v, want true", out.AccountConnectors, err)
	}
}

// When the lookup ends, rows appear above the cursor. The cursor stays on
// the row it was on, so enter and space act on what the user chose.
func TestCursorStaysOnItsRowWhenTheLookupEnds(t *testing.T) {
	in := screenInput(nil, &config.Config{MCP: []string{}, AccountConnectors: config.ConnectorsList("Gmail")})
	in.Fetch = func() ([]extensions.Connector, error) { return baseTable, nil }
	m := newExtConfigModel(in)
	if !m.fetching {
		t.Fatal("the screen must open with the lookup running")
	}
	m = goTo(t, m, extAddServerText)
	m = finishFetch(m)
	if got := m.rows()[m.cursor].label; got != extAddServerText {
		t.Errorf("after the lookup the cursor is on %q, want %q", got, extAddServerText)
	}
	// A failed lookup shows the saved rows: the same holds.
	in.Fetch = func() ([]extensions.Connector, error) { return nil, errors.New("no login") }
	m = goTo(t, newExtConfigModel(in), extAddServerText)
	m = finishFetch(m)
	if got := m.rows()[m.cursor].label; got != extAddServerText {
		t.Errorf("after a failed lookup the cursor is on %q, want %q", got, extAddServerText)
	}
}
