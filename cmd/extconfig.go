package cmd

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/extensions"
)

// This file is the one screen for MCP servers and account connectors, for a
// new project and for --reconfigure. It is a bubbletea model that holds plain
// data and gets its side effects (the connector lookup, reading the config
// files again) as functions, so tests send it key messages and read its state
// and its text. runExtConfig, at the bottom, is the only code that starts a
// program.

// extScreenInput is what the screen is built from.
type extScreenInput struct {
	Agent   string
	Project string
	Global  *config.Config
	// Cfg is the project file's own config. The screen works on copies.
	Cfg   *config.Config
	IsNew bool
	// Table is the saved connector table of the agent.
	Table []extensions.Connector
	// Fetch asks the account for its connectors and saves the table. It runs
	// while the screen is shown, so it must not write to the terminal. Nil
	// means no fetch (a new project has no login).
	Fetch func() ([]extensions.Connector, error)
	// FetchErr is why there is no Fetch although there should be one (the
	// image did not build). The screen shows it as the failure.
	FetchErr error
	// Reload reads the server definitions of the global and the project file
	// again.
	Reload func() (global, project map[string]config.MCPServer, err error)
}

// extScreenResult is what the screen decided. Cfg is nil when the user left
// with esc: the settings stay as they were.
type extScreenResult struct {
	Cfg *config.Config
}

type extOutcome int

const (
	outcomeOpen extOutcome = iota
	outcomeSaved
	outcomeLeft
	outcomeAborted
)

var (
	extTitleStyle  = lipgloss.NewStyle().Bold(true)
	extFaintStyle  = lipgloss.NewStyle().Faint(true)
	extCursorStyle = lipgloss.NewStyle().Bold(true)
	// 208 is orange in the 256-colour palette. Entries from the global
	// config wear it.
	extOrangeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("208"))
)

const extDotsInterval = 500 * time.Millisecond

// Texts of the screen.
const (
	extNotInAccount = "(not in your account's list)"
	extNotDefined   = "(not defined under [mcp_servers])"
	extGlobalAlways = "(from global config, always on)"
	// extGlobalOff marks a global entry that this project's empty list turns
	// off. Ticking an entry of the project's own brings the global ones back.
	extGlobalOff     = "(from global config, turned off by this project's empty list; ticking an entry turns it back on)"
	extAddServerText = "+ Add a server…"
	// extNoLinkedApps is shown when the lookup read the account and it has no
	// app linked (Codex).
	extNoLinkedApps = "No apps are linked to your ChatGPT account. Link one in ChatGPT, then press r."
	extHelp         = "↑/↓: move   space: tick   r: refresh   enter: save   esc: leave unchanged"
	extHelpAdding   = "tab/shift+tab: next/previous field   enter: add the server   esc: close the form"
)

type rowKind int

const (
	rowConnBox rowKind = iota
	rowLimitBox
	rowGlobal
	rowConn
	rowServer
	rowAdd
	rowInfo
)

// extRow is one line of the list.
type extRow struct {
	kind    rowKind
	name    string // connector or server name
	label   string
	suffix  string
	checked bool
	orange  bool
	locked  bool // space does nothing
	off     bool // a global entry the project's empty list turns off
}

func (r extRow) selectable() bool { return r.kind != rowInfo }

type dotsMsg struct{ gen int }

type fetchDoneMsg struct {
	gen  int
	list []extensions.Connector
	err  error
}

type extConfigModel struct {
	in     extScreenInput
	global *config.Config // copy; its server definitions can be read again
	proj   *config.Config // copy; gets the servers added here

	connAgent bool
	connLabel string
	lockLimit bool // the global config sets mcp, so the project cannot lift the limit
	initIsAll bool // the merged account_connectors was true when the screen opened

	connOn, limitOn bool
	servers         map[string]bool // ticked, by name; global entries are not in it
	conns           map[string]bool
	connAll         bool // every connector row counts as ticked
	connTouched     bool
	added           map[string]config.MCPServer

	start struct {
		connOn, limitOn, connAll bool
		servers, conns           map[string]bool
	}

	table    []extensions.Connector
	fetching bool
	fetchGen int
	frame    int
	failure  string // why the last fetch failed, "" when it did not
	noLinked bool   // the last fetch read the account and found nothing linked
	notice   string

	cursor, top   int
	width, height int

	adding  bool
	inputs  [3]textinput.Model
	focus   int
	addErr  string
	outcome extOutcome
	result  *config.Config
}

func newExtConfigModel(in extScreenInput) extConfigModel {
	m := extConfigModel{
		in:      in,
		global:  cloneConfigServers(in.Global),
		proj:    cloneConfigServers(in.Cfg),
		servers: map[string]bool{},
		conns:   map[string]bool{},
		added:   map[string]config.MCPServer{},
		table:   in.Table,
		width:   80,
	}
	m.connAgent = connectorAgent(in.Agent)
	m.connLabel = "Enable claude.ai connectors"
	if in.Agent == "codex" {
		m.connLabel = "Enable ChatGPT apps"
	}
	merged := config.Merge(in.Global, in.Cfg)
	m.lockLimit = in.Global.MCP != nil
	m.limitOn = merged.MCP != nil || m.lockLimit
	if m.connAgent {
		mc := merged.AccountConnectors
		m.connOn = connectorsOn(mc)
		m.initIsAll = mc.IsAll()
		m.connAll = m.connOn && m.initIsAll
	}
	for _, n := range in.Cfg.MCP {
		if !slices.Contains(in.Global.MCP, n) {
			m.servers[n] = true
		}
	}
	for _, n := range in.Cfg.AccountConnectors.List() {
		if !slices.Contains(in.Global.AccountConnectors.List(), n) {
			m.conns[n] = true
		}
	}
	m.start.connOn, m.start.limitOn, m.start.connAll = m.connOn, m.limitOn, m.connAll
	m.start.servers, m.start.conns = maps.Clone(m.servers), maps.Clone(m.conns)

	if m.connAgent && in.Fetch != nil {
		m.fetching = true
	}
	if m.connAgent && in.FetchErr != nil {
		m.failure = firstLine(in.FetchErr.Error())
		m.noLinked = errors.Is(in.FetchErr, extensions.ErrNoLinkedApps)
	}
	for i := range m.inputs {
		ti := textinput.New()
		ti.Prompt = ""
		ti.CharLimit = 1024
		ti.SetWidth(40)
		m.inputs[i] = ti
	}
	return m
}

// cloneConfigServers copies a config with its own server map, so adding a
// server to the copy leaves the original alone.
func cloneConfigServers(c *config.Config) *config.Config {
	cp := *c
	cp.MCPServers = maps.Clone(c.MCPServers)
	return &cp
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(s)
}

func (m extConfigModel) Init() tea.Cmd {
	if !m.fetching {
		return nil
	}
	return tea.Batch(m.fetchCmd(), m.dotsCmd())
}

func (m extConfigModel) dotsCmd() tea.Cmd {
	gen := m.fetchGen
	return tea.Tick(extDotsInterval, func(time.Time) tea.Msg { return dotsMsg{gen: gen} })
}

func (m extConfigModel) fetchCmd() tea.Cmd {
	gen, fetch := m.fetchGen, m.in.Fetch
	return func() tea.Msg {
		list, err := fetch()
		return fetchDoneMsg{gen: gen, list: list, err: err}
	}
}

// ----- rows -----

func (m extConfigModel) loadingText() string {
	return "loading" + strings.Repeat(".", m.frame%3+1)
}

// connectorNames lists the connector rows: the saved table, then the names
// ticked that the table lacks. Names from the global list are not among them.
func (m extConfigModel) connectorNames() (names, missing []string) {
	globalList := m.in.Global.AccountConnectors.List()
	inTable := map[string]bool{}
	for _, c := range m.table {
		if !inTable[c.Name] && !slices.Contains(globalList, c.Name) {
			inTable[c.Name] = true
			names = append(names, c.Name)
		}
	}
	slices.Sort(names)
	for _, n := range slices.Sorted(maps.Keys(m.conns)) {
		if !inTable[n] {
			missing = append(missing, n)
		}
	}
	return names, missing
}

func (m extConfigModel) connTicked(name string) bool { return m.connAll || m.conns[name] }

// globalsOff reports, for mcp and for account_connectors, whether saving now
// would leave an empty list in the project, which turns the global entries
// off as well.
func (m extConfigModel) globalsOff() (mcp, conn bool) {
	out, err := m.build()
	if err != nil {
		return false, false
	}
	mcp = out.MCP != nil && len(out.MCP) == 0
	ac := out.AccountConnectors
	conn = ac != nil && !ac.IsAll() && len(ac.Names) == 0
	return mcp, conn
}

func (m extConfigModel) rows() []extRow {
	var rows []extRow
	if m.connAgent {
		rows = append(rows, extRow{kind: rowConnBox, label: m.connLabel, checked: m.connOn})
	}
	limit := extRow{kind: rowLimitBox, label: "Limit MCPs to the ones I choose", checked: m.limitOn}
	if m.lockLimit {
		limit.orange, limit.locked, limit.suffix = true, true, fromGlobal
	}
	rows = append(rows, limit)
	if !m.limitOn {
		return rows
	}
	// An empty project list turns the global entries off too, so they are
	// only "always on" when what would be saved is not an empty list.
	mcpOff, connOff := m.globalsOff()
	globalRow := func(label string, off bool) extRow {
		r := extRow{kind: rowGlobal, label: label, suffix: extGlobalAlways, orange: true, locked: true}
		if off {
			r.suffix, r.off = extGlobalOff, true
		}
		return r
	}
	for _, n := range m.in.Global.MCP {
		r := globalRow("Server: "+n, mcpOff)
		r.name = n
		rows = append(rows, r)
	}
	if m.connAgent && m.connOn {
		for _, n := range m.in.Global.AccountConnectors.List() {
			r := globalRow("Connector: "+n, connOff)
			r.name = n
			rows = append(rows, r)
		}
		switch {
		case m.in.IsNew:
			rows = append(rows, extRow{kind: rowInfo, label: fmt.Sprintf("Log in to the agent in a session, then run \"ccodolo --project %s --reconfigure\" to choose from your account.", m.in.Project)})
		case m.fetching:
			rows = append(rows, extRow{kind: rowInfo, label: m.loadingText()})
		default:
			switch {
			case m.noLinked:
				// The agent is logged in, so logging in is not the answer.
				rows = append(rows, extRow{kind: rowInfo, label: extNoLinkedApps})
			case m.failure != "":
				rows = append(rows,
					extRow{kind: rowInfo, label: fmt.Sprintf("No connectors found. Start a session, log in to the agent, then run \"ccodolo --project %s --reconfigure\".", m.in.Project)},
					extRow{kind: rowInfo, label: m.failure})
			}
			names, missing := m.connectorNames()
			for _, n := range names {
				rows = append(rows, extRow{kind: rowConn, name: n, label: "Connector: " + n, checked: m.connTicked(n)})
			}
			for _, n := range missing {
				rows = append(rows, extRow{kind: rowConn, name: n, label: "Connector: " + n, suffix: extNotInAccount, checked: m.connTicked(n)})
			}
		}
	}
	rows = append(rows, m.serverRows()...)
	rows = append(rows, extRow{kind: rowAdd, label: extAddServerText})
	return rows
}

func (m extConfigModel) serverRows() []extRow {
	merged := config.Merge(m.global, m.proj)
	seen := map[string]bool{}
	var names []string
	add := func(n string) {
		if !seen[n] && !slices.Contains(m.in.Global.MCP, n) {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(merged.MCPServers)) {
		add(n)
	}
	if m.in.Agent == "copilot" || m.servers[config.GitHubMCPServer] {
		add(config.GitHubMCPServer)
	}
	for _, n := range slices.Sorted(maps.Keys(m.servers)) {
		add(n)
	}
	slices.Sort(names)
	var rows []extRow
	for _, n := range names {
		r := extRow{kind: rowServer, name: n, label: "Server: " + n, checked: m.servers[n]}
		_, defined := merged.MCPServers[n]
		switch {
		case n == config.GitHubMCPServer:
			r.label += " (Copilot's built-in server)"
		case !defined:
			r.suffix = extNotDefined
		default:
			if _, inG := m.global.MCPServers[n]; inG {
				if _, inP := m.proj.MCPServers[n]; !inP {
					r.suffix = fromGlobal
				}
			}
		}
		rows = append(rows, r)
	}
	return rows
}

// ----- updating -----

func (m extConfigModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		for i := range m.inputs {
			m.inputs[i].SetWidth(max(min(m.width-40, 60), 12))
		}
		m.ensureVisible()
		return m, nil

	case dotsMsg:
		if msg.gen != m.fetchGen || !m.fetching {
			return m, nil
		}
		m.frame++
		return m, m.dotsCmd()

	case fetchDoneMsg:
		if msg.gen != m.fetchGen || !m.fetching {
			return m, nil
		}
		at := m.cursorRow()
		m.fetching = false
		if msg.err != nil {
			m.failure = firstLine(msg.err.Error())
			if m.failure == "" {
				m.failure = "the lookup failed"
			}
			m.noLinked = errors.Is(msg.err, extensions.ErrNoLinkedApps)
		} else {
			m.failure, m.noLinked = "", false
			m.table = msg.list
		}
		m.restoreCursor(at)
		m.ensureVisible()
		return m, nil

	case tea.KeyPressMsg:
		var cmd tea.Cmd
		if m.adding {
			m, cmd = m.handleAddKey(msg)
		} else {
			m, cmd = m.handleKey(msg)
		}
		m.ensureVisible()
		return m, cmd
	}
	if m.adding {
		var cmd tea.Cmd
		m.inputs[m.focus], cmd = m.inputs[m.focus].Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m extConfigModel) quit(o extOutcome) (extConfigModel, tea.Cmd) {
	m.outcome = o
	return m, tea.Quit
}

func (m extConfigModel) handleKey(msg tea.KeyPressMsg) (extConfigModel, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quit(outcomeAborted)
	case "esc":
		return m.quit(outcomeLeft)
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "space", " ":
		m.toggle()
	case "r":
		return m.refresh()
	case "enter":
		rows := m.rows()
		if m.cursor < len(rows) && rows[m.cursor].kind == rowAdd {
			return m.openAdd()
		}
		cfg, err := m.build()
		if err != nil {
			m.notice = err.Error()
			return m, nil
		}
		m.result = cfg
		return m.quit(outcomeSaved)
	}
	return m, nil
}

func (m *extConfigModel) move(delta int) {
	rows := m.rows()
	for i := m.cursor + delta; i >= 0 && i < len(rows); i += delta {
		if rows[i].selectable() {
			m.cursor = i
			return
		}
	}
}

// cursorRow is the row under the cursor, to find it again after the rows
// change: a lookup that ends puts rows above it.
func (m extConfigModel) cursorRow() extRow {
	rows := m.rows()
	if m.cursor < 0 || m.cursor >= len(rows) {
		return extRow{kind: rowInfo}
	}
	return rows[m.cursor]
}

// restoreCursor puts the cursor back on the row it was on, by kind and name.
// If that row is gone, the cursor stays where it is, inside the list.
func (m *extConfigModel) restoreCursor(was extRow) {
	if was.selectable() {
		for i, r := range m.rows() {
			if r.kind == was.kind && r.name == was.name {
				m.cursor = i
				return
			}
		}
	}
	m.clampCursor()
}

func (m *extConfigModel) clampCursor() {
	rows := m.rows()
	if m.cursor >= len(rows) {
		m.cursor = len(rows) - 1
	}
	for m.cursor > 0 && !rows[m.cursor].selectable() {
		m.cursor--
	}
}

func (m *extConfigModel) toggle() {
	rows := m.rows()
	if m.cursor >= len(rows) {
		return
	}
	r := rows[m.cursor]
	if r.locked {
		return
	}
	switch r.kind {
	case rowConnBox:
		m.connOn = !m.connOn
	case rowLimitBox:
		m.limitOn = !m.limitOn
		// Turning the limit on with every connector on keeps them on.
		if m.limitOn && !m.connTouched && m.initIsAll {
			m.connAll = true
		}
	case rowConn:
		if m.connAll {
			// From here the ticks are the user's: every row counts as ticked
			// now, and this one is flipped below.
			names, missing := m.connectorNames()
			for _, n := range slices.Concat(names, missing) {
				m.conns[n] = true
			}
			m.connAll = false
		}
		m.connTouched = true
		m.conns[r.name] = !m.conns[r.name]
	case rowServer:
		m.servers[r.name] = !m.servers[r.name]
	}
	m.clampCursor()
}

// refresh asks the account again and reads the server definitions again.
func (m extConfigModel) refresh() (extConfigModel, tea.Cmd) {
	if m.fetching {
		return m, nil
	}
	m.notice = ""
	if m.in.Reload != nil {
		g, p, err := m.in.Reload()
		if err != nil {
			m.notice = "Could not read the config files again: " + firstLine(err.Error())
		} else {
			m.global.MCPServers = maps.Clone(g)
			m.proj.MCPServers = maps.Clone(p)
			if len(m.added) > 0 && m.proj.MCPServers == nil {
				m.proj.MCPServers = map[string]config.MCPServer{}
			}
			for n, s := range m.added {
				if _, ok := m.proj.MCPServers[n]; !ok {
					m.proj.MCPServers[n] = s
				}
			}
		}
	}
	if m.connAgent && m.in.Fetch != nil {
		m.fetching = true
		m.fetchGen++
		m.frame = 0
		m.clampCursor()
		return m, tea.Batch(m.fetchCmd(), m.dotsCmd())
	}
	return m, nil
}

// ----- adding a server -----

func (m extConfigModel) openAdd() (extConfigModel, tea.Cmd) {
	m.adding, m.focus, m.addErr = true, 0, ""
	for i := range m.inputs {
		m.inputs[i].SetValue("")
		m.inputs[i].Blur()
	}
	return m, m.inputs[0].Focus()
}

func (m extConfigModel) setFocus(i int) (extConfigModel, tea.Cmd) {
	n := len(m.inputs)
	m.inputs[m.focus].Blur()
	m.focus = (i%n + n) % n
	return m, m.inputs[m.focus].Focus()
}

func (m extConfigModel) handleAddKey(msg tea.KeyPressMsg) (extConfigModel, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quit(outcomeAborted)
	case "esc":
		m.adding, m.addErr = false, ""
		for i := range m.inputs {
			m.inputs[i].Blur()
		}
		return m, nil
	case "tab", "down":
		return m.setFocus(m.focus + 1)
	case "shift+tab", "up":
		return m.setFocus(m.focus - 1)
	case "enter":
		last := m.focus == len(m.inputs)-1
		othersFilled := true
		for i, in := range m.inputs {
			if i != m.focus && strings.TrimSpace(in.Value()) == "" {
				othersFilled = false
			}
		}
		if last || othersFilled {
			return m.submitServer()
		}
		return m.setFocus(m.focus + 1)
	}
	var cmd tea.Cmd
	m.inputs[m.focus], cmd = m.inputs[m.focus].Update(msg)
	return m, cmd
}

func (m extConfigModel) submitServer() (extConfigModel, tea.Cmd) {
	in := serverInput{Name: m.inputs[0].Value(), Target: m.inputs[1].Value(), Vars: m.inputs[2].Value()}
	name, srv, err := in.build()
	if err == nil {
		err = addServerTo(m.proj, m.global, name, srv)
	}
	if err != nil {
		m.addErr = err.Error()
		return m, nil
	}
	m.added[name] = srv
	m.servers[name] = true
	m.adding, m.addErr = false, ""
	for i := range m.inputs {
		m.inputs[i].Blur()
	}
	for i, r := range m.rows() {
		if r.kind == rowServer && r.name == name {
			m.cursor = i
		}
	}
	return m, nil
}

// thirdLabel is the label of the third input, which depends on the second.
func (m extConfigModel) thirdLabel() (label, hint string) {
	if isURLTarget(strings.TrimSpace(m.inputs[1].Value())) {
		return "Bearer token variable (optional)", "the NAME of the variable that holds the token, never the token itself"
	}
	return "Variables to pass on (optional, comma-separated)", "the NAMES of variables the server reads, never their values"
}

// ----- the result -----

// build turns the screen's state into the project's config. A key the user
// did not touch keeps the value it had, in the form it had.
func (m extConfigModel) build() (*config.Config, error) {
	out := *m.in.Cfg
	g := m.in.Global
	if len(m.added) > 0 {
		out.MCPServers = maps.Clone(m.in.Cfg.MCPServers)
		if out.MCPServers == nil {
			out.MCPServers = map[string]config.MCPServer{}
		}
		maps.Copy(out.MCPServers, m.added)
	}

	mcpSame := m.limitOn == m.start.limitOn && (!m.limitOn || sameTicks(m.servers, m.start.servers))
	if !mcpSame {
		out.MCP = nil
		if m.limitOn {
			want := slices.Concat(g.MCP, orderLike(m.in.Cfg.MCP, tickedNames(m.servers)))
			if err := setMCP(&out, g, want, "mcp"); err != nil {
				return nil, err
			}
		}
	}

	if m.connAgent {
		pairSame := m.connOn == m.start.connOn && m.limitOn == m.start.limitOn
		namesSame := !m.limitOn || !m.connOn || (m.connAll == m.start.connAll && sameTicks(m.conns, m.start.conns))
		if !pairSame || !namesSame {
			gc := g.AccountConnectors
			switch {
			case !m.connOn:
				out.AccountConnectors = nil
				if connectorsOn(gc) {
					out.AccountConnectors = config.ConnectorsNone()
				}
			case !m.limitOn:
				out.AccountConnectors = config.ConnectorsAll()
				if gc.IsAll() {
					out.AccountConnectors = nil
				}
			default:
				var names []string
				if m.connAll {
					all, missing := m.connectorNames()
					names = slices.Concat(all, missing)
					if len(names) == 0 {
						// No list to turn "all" into names (a new project,
						// a lookup that is still running or that failed):
						// an empty list would turn every connector off.
						out.AccountConnectors = config.ConnectorsAll()
						if gc.IsAll() {
							out.AccountConnectors = nil
						}
						break
					}
				} else {
					names = tickedNames(m.conns)
				}
				want := slices.Concat(gc.List(), orderLike(m.in.Cfg.AccountConnectors.List(), names))
				if err := setConnectors(&out, g, want, "account_connectors"); err != nil {
					return nil, err
				}
			}
		}
	}
	return &out, nil
}

func tickedNames(ticks map[string]bool) []string {
	var out []string
	for _, n := range slices.Sorted(maps.Keys(ticks)) {
		if ticks[n] {
			out = append(out, n)
		}
	}
	return out
}

func sameTicks(a, b map[string]bool) bool {
	return slices.Equal(tickedNames(a), tickedNames(b))
}

// ----- drawing -----

// layout returns every line of the list, and the index of the line the
// cursor (or the focused input) is on.
func (m extConfigModel) layout() (lines []string, focusLine int) {
	rows := m.rows()
	for i, r := range rows {
		if i == m.cursor {
			focusLine = len(lines)
		}
		lines = append(lines, m.renderRow(r, i == m.cursor && !m.adding))
		if r.kind == rowAdd && m.adding {
			in, focus := m.renderInputs()
			focusLine = len(lines) + focus
			lines = append(lines, in...)
		}
	}
	if m.notice != "" {
		lines = append(lines, "", "  "+m.notice)
	}
	return lines, focusLine
}

func (m extConfigModel) renderRow(r extRow, selected bool) string {
	marker := "  "
	if selected {
		marker = "> "
	}
	indent := ""
	if r.kind != rowConnBox && r.kind != rowLimitBox {
		indent = "    "
	}
	var text string
	switch r.kind {
	case rowInfo:
		return marker + indent + extFaintStyle.Render(r.label)
	case rowAdd:
		text = r.label
	case rowGlobal:
		text = "  ✓ " + r.label
		if r.off {
			text = "  - " + r.label
		}
	default:
		box := "[ ] "
		if r.checked {
			box = "[x] "
		}
		text = box + r.label
	}
	if r.suffix != "" {
		text += "   " + r.suffix
	}
	if r.orange {
		text = extOrangeStyle.Render(text)
	}
	line := marker + indent + text
	if selected {
		line = marker + indent + extCursorStyle.Render(text)
	}
	return line
}

func (m extConfigModel) renderInputs() (lines []string, focusLine int) {
	pad := "          "
	thirdLabel, thirdHint := m.thirdLabel()
	labels := []string{"Name", "URL or command", thirdLabel}
	hints := []string{"letters, digits, - and _ only", "a URL starts with http:// or https://; anything else is a command with its arguments", thirdHint}
	for i, in := range m.inputs {
		if i == m.focus {
			focusLine = len(lines)
		}
		lines = append(lines, pad+labels[i]+": "+in.View())
		if i == m.focus || i == 2 {
			lines = append(lines, pad+"  "+extFaintStyle.Render(hints[i]))
		}
	}
	if m.addErr != "" {
		lines = append(lines, pad+m.addErr)
	}
	return lines, focusLine
}

func (m extConfigModel) bodyHeight() int {
	if m.height <= 0 {
		return 1 << 30
	}
	return max(m.height-4, 1)
}

// ensureVisible scrolls the list so the cursor (or the focused input) shows.
func (m *extConfigModel) ensureVisible() {
	lines, focus := m.layout()
	h := m.bodyHeight()
	if focus < m.top {
		m.top = focus
	}
	if focus >= m.top+h {
		m.top = focus - h + 1
	}
	m.top = max(min(m.top, len(lines)-h), 0)
}

func (m extConfigModel) View() tea.View {
	if m.outcome != outcomeOpen {
		return tea.NewView("")
	}
	lines, _ := m.layout()
	h := m.bodyHeight()
	end := min(m.top+h, len(lines))
	visible := lines[min(m.top, end):end]
	help := extHelp
	if m.adding {
		help = extHelpAdding
	}
	if m.width > 0 {
		help = ansi.Truncate(help, m.width, "…")
	}
	var b strings.Builder
	b.WriteString(extTitleStyle.Render("MCP configuration") + "\n\n")
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	b.WriteString("\n" + extFaintStyle.Render(help))
	return tea.NewView(b.String())
}

// ----- running it -----

// runExtConfig shows the screen on stderr (stdout may be redirected) and
// returns what the user decided: errAborted for ctrl+c.
func runExtConfig(in extScreenInput) (extScreenResult, error) {
	p := tea.NewProgram(newExtConfigModel(in), tea.WithOutput(os.Stderr))
	final, err := p.Run()
	if err != nil {
		return extScreenResult{}, err
	}
	m, ok := final.(extConfigModel)
	if !ok {
		return extScreenResult{}, errors.New("the MCP configuration screen ended in an unexpected state")
	}
	switch m.outcome {
	case outcomeSaved:
		return extScreenResult{Cfg: m.result}, nil
	case outcomeAborted:
		return extScreenResult{}, errAborted
	}
	return extScreenResult{}, nil
}

// connectorsOn reports whether an account_connectors value turns connectors
// on: true, or a list with names.
func connectorsOn(c *config.AccountConnectors) bool {
	return c.IsAll() || (c != nil && len(c.Names) > 0)
}
