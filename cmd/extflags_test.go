package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// resetExtFlags clears --mcps and --connectors, and whether they were given,
// now and when the test ends.
func resetExtFlags(t *testing.T) {
	t.Helper()
	reset := func() {
		for _, name := range []string{"mcps", "connectors"} {
			f := rootCmd.Flags().Lookup(name)
			f.Changed = false
			_ = f.Value.Set("")
			f.Changed = false
		}
	}
	reset()
	t.Cleanup(reset)
}

func setExtFlag(t *testing.T, name, value string) {
	t.Helper()
	if err := rootCmd.Flags().Set(name, value); err != nil {
		t.Fatal(err)
	}
}

const (
	extGlobal = `mcp = ["gl"]
account_connectors = ["Gmail"]

[mcp_servers.gl]
url = "https://g.example.com/mcp"

[mcp_servers.gdef]
command = "gdef"
`
	// A project with settings of its own, to show they stay.
	extProject = projectClaude + `mcp = ["mine"]
account_connectors = ["Old"]
passthrough_vars = ["HOME"]

[tools]
python = ""

[environment]
FOO = "bar"

[mcp_servers.mine]
command = "mine"

[mcp_servers.other]
command = "other"
`
)

// lines of the saved file that are not about the two keys.
var extKeyLines = regexp.MustCompile(`(?m)^(mcp|account_connectors) = .*\n`)

func withoutExtKeys(text string) string { return extKeyLines.ReplaceAllString(text, "") }

// savedProject returns the project's own config as ccodolo writes it back,
// before the run, so a later run can be compared byte for byte.
func normalizedProject(t *testing.T, projectPath string) string {
	t.Helper()
	cfg, err := config.LoadProjectOnly(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Save(cfg, config.ProjectConfigPath(projectPath)); err != nil {
		t.Fatal(err)
	}
	return readFile(t, config.ProjectConfigPath(projectPath))
}

func projectKeyLine(text, key string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, key+" = ") {
			return l
		}
	}
	return ""
}

func TestFlagsReconfigureChangeOnlyTheirKey(t *testing.T) {
	for _, tc := range []struct {
		name       string
		flag       string
		value      string
		wantLine   string // the saved line of the flag's key
		otherKey   string
		otherUnset bool
	}{
		{"mcps", "mcps", "other, gl", `mcp = ["other"]`, "account_connectors", false},
		{"mcps empty", "mcps", "", `mcp = []`, "account_connectors", false},
		{"mcps equal to global", "mcps", "gl", ``, "account_connectors", false},
		{"connectors", "connectors", "HubSpot,Google Calendar,Gmail", `account_connectors = ["HubSpot", "Google Calendar"]`, "mcp", false},
		{"connectors empty", "connectors", "", `account_connectors = []`, "mcp", false},
		{"connectors equal to global", "connectors", "Gmail", ``, "mcp", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, projectPath := setupLaunch(t, extGlobal, extProject)
			before := normalizedProject(t, projectPath)
			flagReconfigure = true
			setExtFlag(t, tc.flag, tc.value)

			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			after := readFile(t, config.ProjectConfigPath(projectPath))
			if got := projectKeyLine(after, map[string]string{"mcps": "mcp", "connectors": "account_connectors"}[tc.flag]); got != tc.wantLine {
				t.Errorf("saved line = %q, want %q\n%s", got, tc.wantLine, after)
			}
			// The other key and everything else are byte for byte as before.
			if projectKeyLine(after, tc.otherKey) != projectKeyLine(before, tc.otherKey) {
				t.Errorf("%s changed: %q -> %q", tc.otherKey, projectKeyLine(before, tc.otherKey), projectKeyLine(after, tc.otherKey))
			}
			if withoutExtKeys(after) != withoutExtKeys(before) {
				t.Errorf("other settings changed:\n--- before\n%s\n--- after\n%s", before, after)
			}
			// The launch went on with what was saved.
			if len(rec.calls) == 0 || rec.calls[len(rec.calls)-1] != "run" {
				t.Errorf("calls = %v", rec.calls)
			}
		})
	}
}

func TestFlagsNewProject(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agent     string
		mcps      *string
		conns     *string
		wantMCP   string
		wantConn  string
		wantError string
	}{
		{name: "both", agent: "claude", mcps: ptr("gdef,gl"), conns: ptr("Gmail,HubSpot"), wantMCP: `mcp = ["gdef"]`, wantConn: `account_connectors = ["HubSpot"]`},
		{name: "empty values", agent: "claude", mcps: ptr(""), conns: ptr(""), wantMCP: `mcp = []`, wantConn: `account_connectors = []`},
		{name: "codex connectors only", agent: "codex", conns: ptr("HubSpot"), wantConn: `account_connectors = ["HubSpot"]`},
		{name: "mcps only", agent: "claude", mcps: ptr("gl,gdef"), wantMCP: `mcp = ["gdef"]`},
		{name: "undefined server", agent: "claude", mcps: ptr("gl,nope"), wantError: `"nope"`},
		{name: "claude connectors without mcps", agent: "claude", conns: ptr("HubSpot"), wantError: "--mcps"},
		// A flag adds to the global list: gl stays on, and only gdef is saved.
		{name: "fewer than global", agent: "claude", mcps: ptr("gdef"), wantMCP: `mcp = ["gdef"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The global config sets neither list here, so the rules for new
			// projects show without the global entries.
			global := "[mcp_servers.gl]\nurl = \"https://g.example.com/mcp\"\n[mcp_servers.gdef]\ncommand = \"gdef\"\n"
			if tc.name == "mcps only" || tc.name == "both" || tc.name == "fewer than global" {
				global = extGlobal
			}
			rec, _ := setupLaunch(t, global, projectClaude)
			flagProject, flagCreateNew, flagAgent = "fresh", true, tc.agent
			if tc.mcps != nil {
				setExtFlag(t, "mcps", *tc.mcps)
			}
			if tc.conns != nil {
				setExtFlag(t, "connectors", *tc.conns)
			}
			freshPath, err := config.ProjectPath("fresh")
			if err != nil {
				t.Fatal(err)
			}

			err = runRoot(rootCmd, nil)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("err = %v, want %q", err, tc.wantError)
				}
				if _, statErr := os.Stat(freshPath); statErr == nil {
					t.Error("the project was created before the flags were checked")
				}
				if len(rec.calls) != 0 {
					t.Errorf("calls = %v", rec.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			saved := readFile(t, config.ProjectConfigPath(freshPath))
			if got := projectKeyLine(saved, "mcp"); got != tc.wantMCP {
				t.Errorf("mcp line = %q, want %q\n%s", got, tc.wantMCP, saved)
			}
			if got := projectKeyLine(saved, "account_connectors"); got != tc.wantConn {
				t.Errorf("connectors line = %q, want %q\n%s", got, tc.wantConn, saved)
			}
			// What the launch got has the keys merged with the global file.
			if rec.runCfg == nil {
				t.Fatalf("no run: calls = %v", rec.calls)
			}
		})
	}
}

func ptr(s string) *string { return &s }

// A new project saved with the flags and no others has the keys of the
// run before it: nothing of the global config is copied in.
func TestFlagsNewProjectKeepsGlobalOut(t *testing.T) {
	_, _ = setupLaunch(t, extGlobal, projectClaude)
	flagProject, flagCreateNew = "fresh", true
	setExtFlag(t, "mcps", "gl,gdef")
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	freshPath, _ := config.ProjectPath("fresh")
	saved := readFile(t, config.ProjectConfigPath(freshPath))
	for _, bad := range []string{"mcp_servers", "gl", "Gmail", "account_connectors"} {
		if strings.Contains(saved, bad) {
			t.Errorf("%q must not be in the project file:\n%s", bad, saved)
		}
	}
}

func TestFlagsErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func()
		flag   [2]string
		want   []string
		saved  bool // the project file must stay as it was
		reconf bool
	}{
		{"existing project without --reconfigure", func() {}, [2]string{"mcps", "other"}, []string{"--mcps", "--reconfigure"}, true, false},
		{"connectors on an existing project without --reconfigure", func() {}, [2]string{"connectors", "X"}, []string{"--connectors", "--reconfigure"}, true, false},
		{"--exec", func() { flagExec = true }, [2]string{"mcps", "other"}, []string{"--mcps", "--exec"}, true, false},
		{"--build-only", func() { flagBuildOnly = true }, [2]string{"connectors", "X"}, []string{"--connectors", "--build-only"}, true, false},
		{"--reconfigure --exec", func() { flagExec = true }, [2]string{"mcps", "other"}, []string{"--reconfigure", "--exec"}, true, true},
		{"undefined server", func() {}, [2]string{"mcps", "nope"}, []string{`"nope"`, "defined: gdef, gl, mine, other"}, true, true},
		{"claude prefix", func() {}, [2]string{"connectors", "Gmail,claude.ai X"}, []string{"prefix"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, projectPath := setupLaunch(t, extGlobal, extProject)
			before := readFile(t, config.ProjectConfigPath(projectPath))
			tc.setup()
			flagReconfigure = tc.reconf
			setExtFlag(t, tc.flag[0], tc.flag[1])

			err := runRoot(rootCmd, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
			if after := readFile(t, config.ProjectConfigPath(projectPath)); after != before {
				t.Errorf("the project file changed:\n%s", after)
			}
			for _, c := range rec.calls {
				if c == "build" || c == "run" {
					t.Errorf("calls = %v", rec.calls)
				}
			}
		})
	}
}

func TestReconfigureNonInteractiveNeedsAFlag(t *testing.T) {
	_, projectPath := setupLaunch(t, "", projectClaude)
	before := readFile(t, config.ProjectConfigPath(projectPath))
	flagReconfigure = true
	err := runRoot(rootCmd, nil)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, w := range []string{"--agent", "--tools", "--mcps", "--connectors", "non-interactive"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not name %q", err, w)
		}
	}
	if readFile(t, config.ProjectConfigPath(projectPath)) != before {
		t.Error("the project file changed")
	}
}

// Without a flag for a key, a run with no terminal leaves it alone, whatever
// else it changes.
func TestToolsFlagLeavesExtensionKeysAlone(t *testing.T) {
	_, projectPath := setupLaunch(t, extGlobal, extProject)
	before := normalizedProject(t, projectPath)
	flagReconfigure, flagTools = true, "uv"
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	after := readFile(t, config.ProjectConfigPath(projectPath))
	for _, key := range []string{"mcp", "account_connectors"} {
		if projectKeyLine(after, key) != projectKeyLine(before, key) {
			t.Errorf("%s changed", key)
		}
	}
	if !strings.Contains(after, "uv") || strings.Contains(before, "uv") {
		t.Errorf("--tools did not apply:\n%s", after)
	}
}

// Claude Code needs mcp with connector names: --connectors alone on a project
// that has no mcp, and no mcp in the global config, is an error before saving.
func TestFlagsClaudeConnectorsNeedMCP(t *testing.T) {
	for _, tc := range []struct {
		agent   string
		wantErr bool
	}{{"claude", true}, {"codex", false}} {
		t.Run(tc.agent, func(t *testing.T) {
			_, projectPath := setupLaunch(t, "", "agent = \""+tc.agent+"\"\n")
			before := readFile(t, config.ProjectConfigPath(projectPath))
			flagReconfigure = true
			setExtFlag(t, "connectors", "HubSpot")
			err := runRoot(rootCmd, nil)
			after := readFile(t, config.ProjectConfigPath(projectPath))
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "--mcps") || !strings.Contains(err.Error(), "--mcps=") {
					t.Fatalf("err = %v", err)
				}
				if after != before {
					t.Error("the file changed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if projectKeyLine(after, "account_connectors") != `account_connectors = ["HubSpot"]` {
				t.Errorf("saved:\n%s", after)
			}
		})
	}
	// With --mcps= it is fine.
	_, projectPath := setupLaunch(t, "", projectClaude)
	flagReconfigure = true
	setExtFlag(t, "connectors", "HubSpot")
	setExtFlag(t, "mcps", "")
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	after := readFile(t, config.ProjectConfigPath(projectPath))
	if projectKeyLine(after, "mcp") != "mcp = []" || projectKeyLine(after, "account_connectors") != `account_connectors = ["HubSpot"]` {
		t.Errorf("saved:\n%s", after)
	}
}

// A server defined in the project file itself can be named by --mcps.
func TestFlagsMCPsAcceptsProjectServers(t *testing.T) {
	_, projectPath := setupLaunch(t, "", extProject)
	flagReconfigure = true
	setExtFlag(t, "mcps", "other")
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	if got := projectKeyLine(readFile(t, config.ProjectConfigPath(projectPath)), "mcp"); got != `mcp = ["other"]` {
		t.Errorf("mcp line = %q", got)
	}
	_ = filepath.Join
}

// ----- which flags show the screens -----

// terminal fakes a terminal: isInteractive says yes, stdin answers the
// confirmation, and the three screens record that they were shown.
type terminal struct {
	calls     []string
	agentTool func() (reconfigResult, error)
	tools     func() ([]config.ToolEntry, error)
	screen    func(extScreenInput) (extScreenResult, error)
}

func fakeTerminal(t *testing.T, answers string) *terminal {
	t.Helper()
	tm := &terminal{
		agentTool: func() (reconfigResult, error) { return reconfigResult{agent: "claude"}, nil },
		tools:     func() ([]config.ToolEntry, error) { return nil, nil },
		screen:    func(extScreenInput) (extScreenResult, error) { return extScreenResult{}, nil },
	}
	oldI, oldA, oldT, oldS, oldStdin := isInteractive, agentToolTUI, toolTUI, extScreen, os.Stdin
	t.Cleanup(func() {
		isInteractive, agentToolTUI, toolTUI, extScreen, os.Stdin = oldI, oldA, oldT, oldS, oldStdin
	})
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.WriteString(answers); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	os.Stdin = in
	isInteractive = func() bool { return true }
	agentToolTUI = func(*config.Config) (reconfigResult, error) {
		tm.calls = append(tm.calls, "agent and tools")
		return tm.agentTool()
	}
	toolTUI = func(*config.Config) ([]config.ToolEntry, error) {
		tm.calls = append(tm.calls, "tools")
		return tm.tools()
	}
	extScreen = func(in extScreenInput) (extScreenResult, error) {
		tm.calls = append(tm.calls, "mcp screen")
		return tm.screen(in)
	}
	return tm
}

// A terminal and any of --agent, --tools, --mcps, --connectors: no screen at
// all. The flags are applied, and the summary is confirmed.
func TestReconfigureWithAnyFlagShowsNoScreens(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flag  string
		value string
		want  string // text that must be in the saved file
	}{
		{"agent", "agent", "codex", `agent = "codex"`},
		{"tools", "tools", "uv", "uv"},
		{"mcps", "mcps", "other", `mcp = ["other"]`},
		{"connectors", "connectors", "HubSpot", `account_connectors = ["HubSpot"]`},
		{"empty mcps", "mcps", "", `mcp = []`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, projectPath := setupLaunch(t, extGlobal, extProject)
			tm := fakeTerminal(t, "y\n")
			before := readFile(t, config.ProjectConfigPath(projectPath))
			flagReconfigure = true
			switch tc.flag {
			case "agent":
				flagAgent = tc.value
			case "tools":
				flagTools = tc.value
			default:
				setExtFlag(t, tc.flag, tc.value)
			}
			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			if len(tm.calls) != 0 {
				t.Errorf("screens shown: %v", tm.calls)
			}
			after := readFile(t, config.ProjectConfigPath(projectPath))
			if after == before || !strings.Contains(after, tc.want) {
				t.Errorf("saved:\n%s", after)
			}
			// A key without a flag is never changed.
			for _, key := range []string{"mcp", "account_connectors"} {
				if tc.flag == "mcps" && key == "mcp" || tc.flag == "connectors" && key == "account_connectors" {
					continue
				}
				if projectKeyLine(after, key) != projectKeyLine(before, key) {
					t.Errorf("%s changed: %q -> %q", key, projectKeyLine(before, key), projectKeyLine(after, key))
				}
			}
		})
	}
}

// A terminal and no flag: the agent screen, the tools screen, the MCP screen,
// then the summary and the confirmation.
func TestReconfigureWithoutFlagsShowsTheScreensInOrder(t *testing.T) {
	_, projectPath := setupLaunch(t, extGlobal, extProject)
	tm := fakeTerminal(t, "y\n")
	tm.agentTool = func() (reconfigResult, error) {
		return reconfigResult{agent: "claude", tools: []config.ToolEntry{{Name: "python"}}}, nil
	}
	tm.screen = func(in extScreenInput) (extScreenResult, error) {
		if in.IsNew || in.Project != "demo" || in.Agent != "claude" {
			t.Errorf("input = %+v", in)
		}
		return extScreenResult{Cfg: &config.Config{MCP: []string{"other"}, AccountConnectors: config.ConnectorsNone(), MCPServers: map[string]config.MCPServer{"other": {Command: "other"}, "mine": {Command: "mine"}}}}, nil
	}
	flagReconfigure = true
	_ = projectPath
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tm.calls, []string{"agent and tools", "mcp screen"}) {
		t.Errorf("calls = %v", tm.calls)
	}
	after := readFile(t, config.ProjectConfigPath(projectPath))
	if projectKeyLine(after, "mcp") != `mcp = ["other"]` || projectKeyLine(after, "account_connectors") != "account_connectors = false" {
		t.Errorf("saved:\n%s", after)
	}
}

// Esc on the screen leaves the keys as they are and the run goes on; Ctrl+C
// stops it without saving.
func TestReconfigureScreenEscAndCtrlC(t *testing.T) {
	_, projectPath := setupLaunch(t, extGlobal, extProject)
	tm := fakeTerminal(t, "y\n")
	tm.agentTool = func() (reconfigResult, error) {
		return reconfigResult{agent: "claude", tools: []config.ToolEntry{{Name: "python"}}}, nil
	}
	before := normalizedProject(t, projectPath)
	flagReconfigure = true
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	after := readFile(t, config.ProjectConfigPath(projectPath))
	if withoutExtKeys(after) != withoutExtKeys(before) || projectKeyLine(after, "mcp") != projectKeyLine(before, "mcp") {
		t.Errorf("esc changed the file:\n%s", after)
	}

	rec, projectPath := setupLaunch(t, extGlobal, extProject)
	tm = fakeTerminal(t, "y\n")
	tm.screen = func(extScreenInput) (extScreenResult, error) { return extScreenResult{}, errAborted }
	before = readFile(t, config.ProjectConfigPath(projectPath))
	flagReconfigure = true
	var err error
	stderr := captureStderr(t, func() { err = runRoot(rootCmd, nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "Aborted.") || readFile(t, config.ProjectConfigPath(projectPath)) != before {
		t.Errorf("stderr = %q", stderr)
	}
	for _, c := range rec.calls {
		if c == "run" {
			t.Errorf("calls = %v: an aborted run must not launch", rec.calls)
		}
	}
	_ = tm
}

func TestNewProjectScreens(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags func(t *testing.T)
		want  []string
	}{
		{"no flags", func(*testing.T) {}, []string{"tools", "mcp screen"}},
		{"--tools", func(*testing.T) { flagTools = "uv" }, nil},
		{"--mcps", func(t *testing.T) { setExtFlag(t, "mcps", "gl") }, []string{"tools"}},
		{"--connectors", func(t *testing.T) { setExtFlag(t, "connectors", "HubSpot"); setExtFlag(t, "mcps", "") }, []string{"tools"}},
		{"--agent", func(*testing.T) { flagAgent = "codex" }, []string{"tools", "mcp screen"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, _ := setupLaunch(t, extGlobal, projectClaude)
			tm := fakeTerminal(t, "")
			flagProject, flagCreateNew = "fresh", true
			tc.flags(t)
			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(tm.calls, tc.want) {
				t.Errorf("calls = %v, want %v", tm.calls, tc.want)
			}
			if len(rec.calls) == 0 || rec.calls[len(rec.calls)-1] != "run" {
				t.Errorf("launch calls = %v", rec.calls)
			}
		})
	}
}

// Ctrl+C on the screen of a new project stops the run. ccodolo deletes
// nothing: the directory stays, with no config saved in it.
func TestNewProjectCtrlCOnTheScreen(t *testing.T) {
	rec, _ := setupLaunch(t, extGlobal, projectClaude)
	tm := fakeTerminal(t, "")
	tm.screen = func(extScreenInput) (extScreenResult, error) { return extScreenResult{}, errAborted }
	flagProject, flagCreateNew = "fresh", true
	freshPath, _ := config.ProjectPath("fresh")
	var err error
	stderr := captureStderr(t, func() { err = runRoot(rootCmd, nil) })
	if err != nil || !strings.Contains(stderr, "Aborted.") {
		t.Errorf("err = %v, stderr = %q", err, stderr)
	}
	if !exists(freshPath) || exists(config.ProjectConfigPath(freshPath)) {
		t.Error("the directory must stay, with no ccodolo.toml in it")
	}
	for _, c := range rec.calls {
		if c == "build" || c == "run" {
			t.Errorf("calls = %v", rec.calls)
		}
	}
}

// Without a terminal there is never a screen, whatever the flags.
func TestNoScreenWithoutATerminal(t *testing.T) {
	setupLaunch(t, extGlobal, extProject)
	old := extScreen
	t.Cleanup(func() { extScreen = old })
	extScreen = func(extScreenInput) (extScreenResult, error) {
		t.Fatal("a screen was shown without a terminal")
		return extScreenResult{}, nil
	}
	flagReconfigure = true
	setExtFlag(t, "mcps", "other")
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	flagProject, flagCreateNew, flagReconfigure = "fresh", true, false
	setExtFlag(t, "mcps", "gdef")
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
}
