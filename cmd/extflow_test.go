package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/extensions"
)

const claudeListOutput = "Checking MCP server health...\n\nclaude.ai HubSpot: https://mcp.hubspot.com/anthropic - ✓ Connected\nclaude.ai Gmail: https://gmail.mcp.claude.com/mcp - ! Needs authentication\n"

const codexListOutput = `{"id":1,"result":{}}` + "\n" + `{"id":2,"result":{"data":[{"id":"asdk_app_1","name":"Gmail","isAccessible":true},{"id":"asdk_app_2","name":"Linear","isAccessible":true}],"nextCursor":null}}` + "\n"

type lookupRecorder struct {
	buildCfg  *config.Config
	buildCall int
	spec      docker.LookupSpec
	tag       string
	cpus      int
	calls     int
	limitCall int
}

func setupLookup(t *testing.T, out string, buildErr, lookupErr error) (*lookupRecorder, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	projectPath, err := config.ProjectPath("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := &lookupRecorder{}
	oldBuild, oldLookup, oldLimit := dockerBuild, dockerLookup, dockerCPULimit
	t.Cleanup(func() { dockerBuild, dockerLookup, dockerCPULimit = oldBuild, oldLookup, oldLimit })
	dockerCPULimit = func(docker.Runtime, *config.Config, io.Writer) int {
		rec.limitCall++
		return 3
	}
	dockerBuild = func(_ docker.Runtime, cfg *config.Config, _, _ string, _ bool) (string, error) {
		rec.buildCfg = cfg
		rec.buildCall++
		return "ccodolo:img", buildErr
	}
	dockerLookup = func(_ context.Context, _ docker.Runtime, _ *config.Config, _, _, tag string, cpus int, spec docker.LookupSpec, _ io.Writer) (string, error) {
		rec.calls++
		rec.spec, rec.tag, rec.cpus = spec, tag, cpus
		return out, lookupErr
	}
	return rec, projectPath
}

// refreshConnectors prepares and runs a lookup in one go: the two steps the
// screen takes apart. It returns how many connectors it found.
func refreshConnectors(project, projectPath string, a agent.Agent, merged *config.Config) (int, error) {
	run, err := prepareLookup(project, projectPath, a, merged)
	if err != nil {
		return 0, err
	}
	list, err := run.run(context.Background(), io.Discard)
	return len(list), err
}

func TestLookupForClaude(t *testing.T) {
	lk, err := lookupFor(agent.Claude)
	if err != nil {
		t.Fatal(err)
	}
	// The empty argument is what makes Claude Code skip the settings files.
	if want := []string{"--setting-sources", "", "mcp", "list"}; !slices.Equal(lk.spec.Args, want) || lk.spec.Stdin != "" {
		t.Errorf("spec = %+v", lk.spec)
	}
}

func TestLookupForCodex(t *testing.T) {
	lk, err := lookupFor(agent.Codex)
	if err != nil {
		t.Fatal(err)
	}
	argv, stdin := extensions.CodexAppListCommand()
	if !slices.Equal(lk.spec.Args, argv[1:]) || lk.spec.Args[0] != "app-server" || lk.spec.Stdin != stdin || stdin == "" {
		t.Errorf("spec = %+v", lk.spec)
	}
	// The input stays open until the answer is in the output.
	if lk.spec.Answered("") || lk.spec.Answered(`{"id":1,"result":{}}`+"\n") || !lk.spec.Answered(codexListOutput) {
		t.Error("Answered does not follow the app/list answer")
	}
	// A page with a cursor gets a request for the next page.
	paged := `{"id":2,"result":{"data":[],"nextCursor":"1000"}}` + "\n"
	if next := lk.spec.More(paged); !strings.Contains(next, `"cursor":"1000"`) || lk.spec.Answered(paged) || lk.spec.More(codexListOutput) != "" {
		t.Errorf("More does not follow the cursor: %q", next)
	}
	if _, err := lookupFor(agent.Copilot); err == nil {
		t.Error("copilot has no lookup")
	}
}

func TestRefreshConnectorsSavesTheTable(t *testing.T) {
	for _, tc := range []struct {
		agent agent.Agent
		out   string
		want  []string
	}{
		{agent.Claude, claudeListOutput, []string{"HubSpot", "Gmail"}},
		{agent.Codex, codexListOutput, []string{"Gmail", "Linear"}},
	} {
		t.Run(string(tc.agent), func(t *testing.T) {
			rec, projectPath := setupLookup(t, tc.out, nil, nil)
			merged := &config.Config{Agent: string(tc.agent), Tools: map[string]string{"python": ""}}
			n, err := refreshConnectors("demo", projectPath, tc.agent, merged)
			if err != nil || n != 2 {
				t.Fatalf("n = %d, err = %v", n, err)
			}
			table, err := extensions.ReadConnectors(projectPath, tc.agent)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, c := range table {
				names = append(names, c.Name)
			}
			if !slices.Equal(names, tc.want) {
				t.Errorf("table = %v", names)
			}
			// The image is built for the config chosen so far, then used.
			if rec.buildCall != 1 || rec.buildCfg != merged || rec.tag != "ccodolo:img" {
				t.Errorf("build calls = %d, tag = %q", rec.buildCall, rec.tag)
			}
			// The agent directory exists, so it can be mounted.
			meta, _ := agent.Get(tc.agent)
			if _, err := os.Stat(projectPath + "/" + meta.ConfigDir); err != nil {
				t.Error(err)
			}
		})
	}
}

// A failure of any kind leaves the saved table byte for byte as it was.
func TestRefreshConnectorsFailureLeavesTheTable(t *testing.T) {
	for _, tc := range []struct {
		name      string
		out       string
		buildErr  error
		lookupErr error
		agent     agent.Agent
	}{
		{"run error", "", nil, errors.New("exit status 1"), agent.Claude},
		{"timeout", "", nil, errors.New("the lookup did not finish within 2m0s"), agent.Claude},
		{"build error", "", errors.New("no space"), nil, agent.Claude},
		{"unparsable output", "garbage\nnothing useful\n", nil, nil, agent.Claude},
		{"empty output", "", nil, nil, agent.Claude},
		{"codex error answer", `{"id":2,"error":{"code":-32000,"message":"not logged in"}}` + "\n", nil, nil, agent.Codex},
		{"codex no answer", "warning\n", nil, nil, agent.Codex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, projectPath := setupLookup(t, tc.out, tc.buildErr, tc.lookupErr)
			old := []extensions.Connector{{Name: "Old", URL: "https://old.example/mcp"}}
			if err := extensions.WriteConnectors(projectPath, tc.agent, old); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(extensions.ConnectorsPath(projectPath))
			if err != nil {
				t.Fatal(err)
			}
			n, err := refreshConnectors("demo", projectPath, tc.agent, &config.Config{Agent: string(tc.agent)})
			if err == nil || n != 0 {
				t.Fatalf("n = %d, err = %v", n, err)
			}
			after, _ := os.ReadFile(extensions.ConnectorsPath(projectPath))
			if !bytes.Equal(before, after) {
				t.Errorf("the table changed:\n%s", after)
			}

			// Through the screen: the exact text, the reason on its own line.
			run, perr := prepareLookup("demo", projectPath, tc.agent, &config.Config{Agent: string(tc.agent)})
			in := extScreenInput{Agent: string(tc.agent), Project: "demo", Global: &config.Config{}, Cfg: &config.Config{Agent: string(tc.agent), MCP: []string{}, AccountConnectors: config.ConnectorsAll()}}
			if perr != nil {
				in.FetchErr = perr
			} else {
				in.Fetch = func() ([]extensions.Connector, error) { return run.run(context.Background(), io.Discard) }
			}
			m := finishFetch(newExtConfigModel(in))
			head := "No connectors found. Start a session, log in to the agent, then run \"ccodolo --project demo --reconfigure\"."
			if view := viewText(m); !containsLines(view, head, firstLine(err.Error())) {
				t.Errorf("view = %q", view)
			}
			after, _ = os.ReadFile(extensions.ConnectorsPath(projectPath))
			if !bytes.Equal(before, after) {
				t.Errorf("the table changed after the screen:\n%s", after)
			}
		})
	}
}

// The engine is asked for the CPU limit while the lookup is prepared, before a
// screen opens, and never again while the lookup runs behind one.
func TestPrepareLookupAsksTheCPULimitOnce(t *testing.T) {
	rec, projectPath := setupLookup(t, claudeListOutput, nil, nil)
	run, err := prepareLookup("demo", projectPath, agent.Claude, &config.Config{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.limitCall != 1 || rec.calls != 0 {
		t.Fatalf("after prepare: %d limit calls and %d lookups, want 1 and 0", rec.limitCall, rec.calls)
	}
	for range 2 {
		if _, err := run.run(context.Background(), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if rec.limitCall != 1 || rec.cpus != 3 {
		t.Errorf("after two lookups: %d limit calls, cpus = %d, want 1 and 3", rec.limitCall, rec.cpus)
	}
}

// Nothing from the output but names, URLs without a query, and IDs is saved.
func TestRefreshConnectorsSavesNoQueryString(t *testing.T) {
	out := "claude.ai Secret: https://mcp.example.com/mcp?token=SECRETVALUE - ✓ Connected\n"
	_, projectPath := setupLookup(t, out, nil, nil)
	if _, err := refreshConnectors("demo", projectPath, agent.Claude, &config.Config{Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(extensions.ConnectorsPath(projectPath))
	if strings.Contains(string(data), "SECRETVALUE") {
		t.Errorf("table:\n%s", data)
	}
}

// ----- the flow around the screen -----

// fakeScreen replaces the terminal: it records the input and answers with a
// script.
type fakeScreen struct {
	calls  []string // "prepare" and "screen", in order
	in     extScreenInput
	result extScreenResult
	err    error
	during func(in extScreenInput) // runs inside the screen
}

func (s *fakeScreen) install(t *testing.T) {
	t.Helper()
	old := extScreen
	t.Cleanup(func() { extScreen = old })
	extScreen = func(in extScreenInput) (extScreenResult, error) {
		s.calls = append(s.calls, "screen")
		s.in = in
		if s.during != nil {
			s.during(in)
		}
		return s.result, s.err
	}
}

func newTestFlow(t *testing.T, s *fakeScreen, global, proj *config.Config, isNew bool) (*extFlow, *bytes.Buffer) {
	t.Helper()
	s.install(t)
	var out bytes.Buffer
	return &extFlow{
		out: &out, screens: true, isNew: isNew, project: "demo", projectPath: t.TempDir(),
		global: global, projectCfg: proj,
		prepare: func(a agent.Agent, merged *config.Config) (*lookupRun, error) {
			s.calls = append(s.calls, "prepare")
			return &lookupRun{agent: a, merged: merged}, nil
		},
	}, &out
}

func TestFlowBuildsTheImageBeforeTheScreen(t *testing.T) {
	for _, name := range []string{"claude", "codex"} {
		s := &fakeScreen{}
		f, out := newTestFlow(t, s, &config.Config{}, &config.Config{Agent: name}, false)
		if err := f.run(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.calls, []string{"prepare", "screen"}) {
			t.Errorf("%s: calls = %v", name, s.calls)
		}
		if s.in.Fetch == nil || s.in.FetchErr != nil || s.in.IsNew || s.in.Agent != name {
			t.Errorf("%s: input = %+v", name, s.in)
		}
		if !strings.Contains(out.String(), "Preparing the image") {
			t.Errorf("out = %q", out.String())
		}
	}
}

func TestFlowBuildFailureStillOpensTheScreen(t *testing.T) {
	s := &fakeScreen{}
	f, _ := newTestFlow(t, s, &config.Config{}, &config.Config{}, false)
	f.prepare = func(agent.Agent, *config.Config) (*lookupRun, error) {
		return nil, errors.New("building image: no space")
	}
	if err := f.run(); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 1 || s.in.Fetch != nil || s.in.FetchErr == nil || !strings.Contains(s.in.FetchErr.Error(), "no space") {
		t.Errorf("calls = %v, input = %+v", s.calls, s.in)
	}
}

func TestFlowNoBuildForNewProjectsOrOtherAgents(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent string
		isNew bool
	}{{"new project", "claude", true}, {"copilot", "copilot", false}, {"opencode", "opencode", false}} {
		s := &fakeScreen{}
		f, _ := newTestFlow(t, s, &config.Config{}, &config.Config{Agent: tc.agent}, tc.isNew)
		if err := f.run(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.calls, []string{"screen"}) || s.in.Fetch != nil || s.in.FetchErr != nil || s.in.IsNew != tc.isNew {
			t.Errorf("%s: calls = %v, input = %+v", tc.name, s.calls, s.in)
		}
	}
}

func TestFlowAppliesTheResultAndChecksIt(t *testing.T) {
	proj := &config.Config{Agent: "claude", MCP: []string{"old"}}
	s := &fakeScreen{result: extScreenResult{Cfg: &config.Config{
		MCP: []string{"new"}, AccountConnectors: config.ConnectorsAll(),
		MCPServers: map[string]config.MCPServer{"new": {Command: "n"}},
	}}}
	f, _ := newTestFlow(t, s, &config.Config{}, proj, true)
	if err := f.run(); err != nil {
		t.Fatal(err)
	}
	if fmtMCP(proj.MCP) != "[new]" || fmtConn(proj.AccountConnectors) != "true" || proj.MCPServers["new"].Command != "n" {
		t.Errorf("project = %+v", proj)
	}
	// Esc: no result, nothing changes.
	proj = &config.Config{Agent: "claude", MCP: []string{"old"}}
	s = &fakeScreen{}
	f, _ = newTestFlow(t, s, &config.Config{}, proj, true)
	if err := f.run(); err != nil || fmtMCP(proj.MCP) != "[old]" {
		t.Errorf("err = %v, mcp = %s", err, fmtMCP(proj.MCP))
	}
	// Ctrl+C: the abort goes to the caller.
	s = &fakeScreen{err: errAborted}
	f, _ = newTestFlow(t, s, &config.Config{}, &config.Config{}, true)
	if err := f.run(); !errors.Is(err, errAborted) {
		t.Errorf("err = %v", err)
	}
	// The result still goes through the checks.
	s = &fakeScreen{result: extScreenResult{Cfg: &config.Config{AccountConnectors: config.ConnectorsList("HubSpot")}}}
	f, _ = newTestFlow(t, s, &config.Config{}, &config.Config{Agent: "claude"}, true)
	if err := f.run(); !errors.Is(err, errClaudeNeedsMCP) {
		t.Errorf("err = %v", err)
	}
}

// The lookup runs behind the screen with its standard error collected, and a
// lookup still running when the screen ends is stopped and waited for.
func TestFlowLookupRunsBehindTheScreenQuietly(t *testing.T) {
	_, projectPath := setupLookup(t, claudeListOutput, nil, nil)
	var gotStderr io.Writer
	dockerLookup = func(_ context.Context, _ docker.Runtime, _ *config.Config, _, _, _ string, _ int, _ docker.LookupSpec, stderr io.Writer) (string, error) {
		gotStderr = stderr
		return claudeListOutput, nil
	}
	s := &fakeScreen{}
	f := &extFlow{
		out: io.Discard, screens: true, project: "demo", projectPath: projectPath,
		global: &config.Config{}, projectCfg: &config.Config{Agent: "claude"},
		prepare: func(a agent.Agent, merged *config.Config) (*lookupRun, error) {
			return prepareLookup("demo", projectPath, a, merged)
		},
	}
	s.install(t)
	s.during = func(in extScreenInput) {
		list, err := in.Fetch()
		if err != nil || len(list) != 2 {
			t.Errorf("list = %v, err = %v", list, err)
		}
	}
	if err := f.run(); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotStderr.(*bytes.Buffer); !ok {
		t.Errorf("the lookup's standard error must be collected, got %T", gotStderr)
	}
	if table, _ := extensions.ReadConnectors(projectPath, agent.Claude); len(table) != 2 {
		t.Errorf("table = %v", table)
	}
}

func TestFlowStopsALookupWhenTheScreenEnds(t *testing.T) {
	_, projectPath := setupLookup(t, "", nil, nil)
	started := make(chan struct{})
	var ended atomic.Bool
	dockerLookup = func(ctx context.Context, _ docker.Runtime, _ *config.Config, _, _, _ string, _ int, _ docker.LookupSpec, _ io.Writer) (string, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		ended.Store(true)
		return "", ctx.Err()
	}
	s := &fakeScreen{}
	f := &extFlow{
		out: io.Discard, screens: true, project: "demo", projectPath: projectPath,
		global: &config.Config{}, projectCfg: &config.Config{Agent: "claude"},
		prepare: func(a agent.Agent, merged *config.Config) (*lookupRun, error) {
			return prepareLookup("demo", projectPath, a, merged)
		},
	}
	s.install(t)
	s.during = func(in extScreenInput) {
		go func() { _, _ = in.Fetch() }()
		<-started
	}
	if err := f.run(); err != nil {
		t.Fatal(err)
	}
	if !ended.Load() {
		t.Error("the flow must wait for the lookup to end")
	}
}

func TestFlowReloadServers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	projectPath, _ := config.ProjectPath("demo")
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	globalPath, _ := config.GlobalConfigPath()
	if err := os.WriteFile(globalPath, []byte("[mcp_servers.g]\ncommand = \"g\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.ProjectConfigPath(projectPath), []byte("[mcp_servers.p]\ncommand = \"p\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &extFlow{projectPath: projectPath, projectCfg: &config.Config{MCPServers: map[string]config.MCPServer{"unsaved": {Command: "u"}}}}
	g, p, err := f.reloadServers()
	if err != nil || g["g"].Command != "g" || p["p"].Command != "p" || len(p) != 1 {
		t.Errorf("g = %v, p = %v, err = %v", g, p, err)
	}
	// A new project has no file: its own servers stay.
	f.isNew = true
	if _, p, err = f.reloadServers(); err != nil || p["unsaved"].Command != "u" {
		t.Errorf("p = %v, err = %v", p, err)
	}
}
