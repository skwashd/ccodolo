package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

const netCmdGlobal = `
[network]
unknown = "deny"
allow = ["@github"]
deny = ["gist.github.com"]
`

const netProjectToml = `# a comment
agent = "claude"
passthrough_vars = ["FOO_TOKEN"]

[environment]
KEEP = "me"

[network]
allow = ["docs.example.com"]
tcp = ["10.20.0.15:5432"]
`

// netCmdFixture is a project with [network] on, a fake runtime that has some running
// proxies, and the logs of some sessions.
type netCmdFixture struct {
	t           *testing.T
	home        string
	projectPath string
	mu          sync.Mutex
	// running are the proxies that the runtime lists, by session id. Each has the
	// digest that it has loaded and the agent it was loaded for.
	running map[string]*fakeProxy
	// others are proxies of another project: listed by the runtime, but with no
	// directory in this project's logs.
	others   []string
	calls    []docker.Invocation
	psError  error
	reloads  map[string][][]byte
	statuses int
}

type fakeProxy struct {
	digest, agent string
	// focus is the focus that --focus gave the session, as status reports it.
	focus      string
	failReload string
	failStatus string
	// project is the label ccodolo.project of the proxy: empty for one that was
	// started before the label.
	project  string
	reply    *proxywire.ConnectionsReport
	noReport bool
}

func setupNetCmd(t *testing.T, global, project string) *netCmdFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	pp, err := config.ProjectPath("triage")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pp, 0o755); err != nil {
		t.Fatal(err)
	}
	gp, _ := config.GlobalConfigPath()
	if global != "" {
		if err := os.WriteFile(gp, []byte(global), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(config.ProjectConfigPath(pp), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &netCmdFixture{t: t, home: home, projectPath: pp, running: map[string]*fakeProxy{}, reloads: map[string][][]byte{}}
	old := gitBackend
	t.Cleanup(func() { gitBackend = old })
	gitBackend = func(rt docker.Runtime) docker.Backend {
		return docker.Backend{Runtime: rt, Run: f.run, Sleep: func(context.Context, time.Duration) error { return nil }}
	}
	oldNow := netNow
	t.Cleanup(func() { netNow = oldNow })
	netNow = func() time.Time { return time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC) }
	return f
}

// session makes the directory of a session, and a proxy for it that is running.
// A proxy that is not running has only the directory.
func (f *netCmdFixture) session(id string, running bool, lines ...string) {
	f.t.Helper()
	dir := filepath.Join(docker.SidecarDir(f.projectPath), "logs", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if len(lines) > 0 {
		if err := os.WriteFile(filepath.Join(dir, logline.ProxyFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	if running {
		pol := f.policy("claude")
		f.running[id] = &fakeProxy{digest: pol.Digest(), agent: "claude"}
	}
}

// policy is the policy that a launch of the project makes now.
func (f *netCmdFixture) policy(agent string) netpolicy.Policy {
	f.t.Helper()
	p, err := openNetProject("triage")
	if err != nil {
		f.t.Fatal(err)
	}
	pol, err := p.policyFor(agent, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return pol
}

func (f *netCmdFixture) run(_ context.Context, inv docker.Invocation) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, inv)
	a := inv.Args
	switch {
	case len(a) > 0 && a[0] == "ps":
		if f.psError != nil {
			return nil, f.psError
		}
		var names []string
		for id, px := range f.running {
			names = append(names, "ccodolosc-proxy-"+id+"\t"+px.project)
		}
		for _, id := range f.others {
			names = append(names, "ccodolosc-proxy-"+id+"\tother")
		}
		slices.Sort(names)
		return []byte(strings.Join(names, "\n") + "\n"), nil
	case len(a) > 0 && a[0] == "exec":
		name := ""
		for _, x := range a {
			if strings.HasPrefix(x, "ccodolosc-proxy-") {
				name = x
			}
		}
		id := strings.TrimPrefix(name, "ccodolosc-proxy-")
		px, ok := f.running[id]
		if !ok {
			return nil, &docker.CLIError{What: "exec", Err: errors.New("exit status 1"), Stderr: "No such container"}
		}
		switch a[len(a)-1] {
		case "status":
			f.statuses++
			if px.failStatus != "" {
				return nil, &docker.CLIError{What: "exec", Err: errors.New("exit status 1"), Stderr: "ccodolo-proxy: " + px.failStatus}
			}
			return []byte(fmt.Sprintf(`{"version":1,"policy":%q,"agent":%q,"session_focus":%q}`, px.digest, px.agent, px.focus)), nil
		case "reload":
			if px.failReload != "" {
				return nil, &docker.CLIError{What: "exec", Err: errors.New("exit status 1"), Stderr: "ccodolo-proxy: " + px.failReload}
			}
			var req proxywire.ReloadRequest
			if err := json.Unmarshal(inv.Stdin, &req); err != nil {
				f.t.Errorf("the reload document is not JSON: %v", err)
			}
			f.reloads[id] = append(f.reloads[id], inv.Stdin)
			pol, err := netpolicy.ParsePolicy(req.Policy)
			if err != nil {
				return nil, err
			}
			px.digest = pol.Digest()
			reply := proxywire.ReloadReply{Version: 1, Policy: px.digest}
			if !px.noReport {
				reply.Connections = px.reply
				if reply.Connections == nil {
					reply.Connections = &proxywire.ConnectionsReport{}
				}
			}
			b, _ := json.Marshal(reply)
			return b, nil
		}
	}
	return nil, fmt.Errorf("unexpected call %v", a)
}

func (f *netCmdFixture) projectFile() string {
	b, err := os.ReadFile(config.ProjectConfigPath(f.projectPath))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func change(f *netCmdFixture, entry string, deny bool) (string, error) {
	var out bytes.Buffer
	err := runNetChange(context.Background(), &out, "triage", entry, deny)
	return out.String(), err
}

func TestNetAllowChangesTheFileAndReloadsEverySessionOfTheProject(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.session("1b1b1b1b", true)
	f.session("2c2c2c2c", false) // a session that ended
	f.others = []string{"deadbeef"}
	out, err := change(f, "Api.Example.com", false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The file has the entry, and everything else it had.
	file := f.projectFile()
	if !strings.Contains(file, `"api.example.com"`) || !strings.Contains(file, `KEEP = "me"`) ||
		!strings.Contains(file, `FOO_TOKEN`) || !strings.Contains(file, "10.20.0.15:5432") {
		t.Errorf("the file:\n%s", file)
	}
	// Each running proxy of the project got the new rules on standard input, and
	// the proxy of another project got nothing.
	if len(f.reloads) != 2 || len(f.reloads["0a0a0a0a"]) != 1 || len(f.reloads["1b1b1b1b"]) != 1 {
		t.Fatalf("reloads: %v", f.reloads)
	}
	want := f.policy("claude")
	for id, docs := range f.reloads {
		var req proxywire.ReloadRequest
		_ = json.Unmarshal(docs[0], &req)
		got, err := netpolicy.ParsePolicy(req.Policy)
		if err != nil || got.Digest() != want.Digest() || !got.AllowsHost("api.example.com") {
			t.Errorf("%s got %+v, %v", id, got, err)
		}
	}
	// Nothing is in argv, and the policy is on standard input only.
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c.Args, " "), "api.example.com") {
			t.Errorf("the entry is in argv: %v", c.Args)
		}
		if c.Args[0] == "exec" && c.Args[len(c.Args)-1] == "reload" && !slices.Contains(c.Args, "-i") {
			t.Errorf("reload without -i: %v", c.Args)
		}
	}
	for _, id := range []string{"0a0a0a0a", "1b1b1b1b"} {
		if !strings.Contains(out, "Session "+id+": reloaded") {
			t.Errorf("no word on session %s:\n%s", id, out)
		}
	}
	if strings.Contains(out, "deadbeef") || strings.Contains(out, "2c2c2c2c") {
		t.Errorf("a session of another project, or an ended one, was named:\n%s", out)
	}
	if !strings.Contains(out, "comments and the order of keys are not kept") {
		t.Errorf("the output does not say what the rewrite loses:\n%s", out)
	}
}

func TestNetAllowWithNoSessionRunningChangesTheFileAndSaysSo(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	out, err := change(f, "docs2.example.com:8443", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.projectFile(), "docs2.example.com:8443") {
		t.Error("the file did not change")
	}
	if !strings.Contains(out, "No session of project triage is running, so nothing was reloaded") {
		t.Errorf("%s", out)
	}
	if len(f.reloads) != 0 {
		t.Error("something was reloaded")
	}
}

func TestNetAllowRefusals(t *testing.T) {
	cases := []struct {
		name, global, project, entry string
		deny                         bool
		want                         string
	}{
		{"a tcp entry from the list", netCmdGlobal, netProjectToml, "10.20.0.15:5432", false, "To change tcp, edit the tcp list"},
		{"an address that is not in tcp yet", netCmdGlobal, netProjectToml, "10.9.9.9:5432", false, "raw connection (tcp)"},
		{"the same entry in the global deny", netCmdGlobal, netProjectToml, "gist.github.com", false, "deny always wins"},
		{"covered by a wildcard in the global deny", strings.Replace(netCmdGlobal, `deny = ["gist.github.com"]`, `deny = ["gist.github.com", "*.example.net"]`, 1), netProjectToml, "a.example.net", false, `covered by "*.example.net" in deny (global file)`},
		{"not a host", netCmdGlobal, netProjectToml, "not a host!", false, "not"},
		{"deny of a tcp entry", netCmdGlobal, netProjectToml, "10.20.0.15", true, "To change tcp, edit the tcp list"},
		// The proxy refuses a name in both lists, so a wildcard or a preset that takes in a
		// tcp name is refused before the file is written, and not when the proxy reloads.
		{"a wildcard over a tcp name", netCmdGlobal, strings.Replace(netProjectToml, `"10.20.0.15:5432"`, `"10.20.0.15:5432", "db.internal.example.com:5432"`, 1), "*.example.com", false, "*.example.com takes in db.internal.example.com"},
		{"a preset with a tcp name", netCmdGlobal, strings.Replace(netProjectToml, `"10.20.0.15:5432"`, `"registry.npmjs.org:8443"`, 1), "@npm", false, "@npm takes in registry.npmjs.org"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := setupNetCmd(t, c.global, c.project)
			f.session("0a0a0a0a", true)
			before := f.projectFile()
			out, err := change(f, c.entry, c.deny)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q\n%s", err, c.want, out)
			}
			if f.projectFile() != before {
				t.Error("the file changed")
			}
			if len(f.reloads) != 0 || len(f.calls) != 0 {
				t.Errorf("the runtime was called: %v", f.calls)
			}
		})
	}
}

func TestNetAllowAndDenyRefuseTheOtherListOfTheSameFile(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, strings.Replace(netProjectToml, `allow = ["docs.example.com"]`, `allow = ["docs.example.com"]`+"\ndeny = [\"bad.example.com\"]", 1))
	before := f.projectFile()
	if _, err := change(f, "bad.example.com", false); err == nil || !strings.Contains(err.Error(), "is in deny (project file)") {
		t.Errorf("allow of an entry in deny: %v", err)
	}
	if _, err := change(f, "docs.example.com", true); err == nil || !strings.Contains(err.Error(), "is in allow in this project's file") {
		t.Errorf("deny of an entry in allow: %v", err)
	}
	if f.projectFile() != before {
		t.Error("the file changed")
	}
}

func TestNetDenyOfAnEntryThatOnlyTheGlobalFileAllows(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal+"\n", netProjectToml)
	// @github is allowed by the global file. A project deny of the same entry
	// wins and loads.
	if _, err := change(f, "@github", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.projectFile(), "@github") {
		t.Errorf("%s", f.projectFile())
	}
}

func TestNetAlreadyThereReloadsOnlyASessionThatIsBehind(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.session("1b1b1b1b", true)
	f.running["1b1b1b1b"].digest = "0000000000000000"
	before := f.projectFile()
	out, err := change(f, "docs.example.com", false)
	if err != nil {
		t.Fatal(err)
	}
	if f.projectFile() != before {
		t.Error("the file was written for an entry that is there")
	}
	if len(f.reloads["0a0a0a0a"]) != 0 || len(f.reloads["1b1b1b1b"]) != 1 {
		t.Errorf("reloads: %v", f.reloads)
	}
	if !strings.Contains(out, "is already in allow") || !strings.Contains(out, "Session 0a0a0a0a already has these rules") {
		t.Errorf("%s", out)
	}
}

func TestNetAllowReloadFailureSaysTheFileChangedAndTheSessionDidNot(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.session("1b1b1b1b", true)
	f.running["0a0a0a0a"].failReload = "a change to tcp needs a new session\x1b[31m"
	out, err := change(f, "api.example.com", false)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 sessions were not reloaded: 0a0a0a0a") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if !strings.Contains(f.projectFile(), "api.example.com") {
		t.Error("the file should have changed")
	}
	if !strings.Contains(out, "The file changed and session 0a0a0a0a did not") || !strings.Contains(out, "a change to tcp needs a new session") {
		t.Errorf("%s", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("the message of the sidecar was printed with an escape code: %q", out)
	}
	if len(f.reloads["1b1b1b1b"]) != 1 {
		t.Error("the other session was not reloaded")
	}
}

func TestNetAllowWhenTheRuntimeCannotBeAsked(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.psError = errors.New("Cannot connect to the Docker daemon")
	out, err := change(f, "api.example.com", false)
	if err == nil || !strings.Contains(out, "Could not look for running sessions") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if !strings.Contains(f.projectFile(), "api.example.com") {
		t.Error("the file should have changed")
	}
}

// A deny does not close what is open, unless the proxy says that it did.
func TestNetDenyNeverSaysAccessIsGoneWhileItMayNotBe(t *testing.T) {
	cases := []struct {
		name    string
		px      fakeProxy
		want    []string
		notWant []string
	}{
		{"closed", fakeProxy{reply: &proxywire.ConnectionsReport{Closed: []proxywire.ClosedHost{{Host: "example.com", Port: 443, Connections: 2}}}},
			[]string{"New requests to example.com are refused now.", "Closed 2 open connections: example.com:443 (2)."}, []string{"stay open"}},
		{"none open", fakeProxy{reply: &proxywire.ConnectionsReport{}},
			[]string{"No open connection to a host that this rule refuses was found."}, []string{"stay open"}},
		{"unmatched", fakeProxy{reply: &proxywire.ConnectionsReport{Unmatched: 3}},
			[]string{"3 open connections could not be matched to a host", "it stays open until it ends or the session restarts"}, []string{"No open connection"}},
		{"an old proxy that does not say", fakeProxy{noReport: true},
			[]string{"does not say what became of connections that were open", "may stay open until it ends or the session restarts"}, []string{"Closed", "No open connection"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := setupNetCmd(t, netCmdGlobal, netProjectToml)
			f.session("0a0a0a0a", true)
			px := c.px
			px.digest, px.agent = f.running["0a0a0a0a"].digest, "claude"
			f.running["0a0a0a0a"] = &px
			out, err := change(f, "example.com", true)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q in:\n%s", w, out)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(out, w) {
					t.Errorf("has %q in:\n%s", w, out)
				}
			}
			if strings.Contains(out, "access is gone") {
				t.Error("says that access is gone")
			}
			if !strings.Contains(f.projectFile(), "deny") || !strings.Contains(f.projectFile(), "example.com") {
				t.Errorf("deny is not in the file:\n%s", f.projectFile())
			}
		})
	}
}

// A session started with --agent has another agent than the file names, and a
// reload is built for the session's agent.
func TestNetReloadUsesTheAgentOfTheSession(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.running["0a0a0a0a"].agent = "codex"
	f.running["0a0a0a0a"].digest = f.policy("codex").Digest()
	if _, err := change(f, "api.example.com", false); err != nil {
		t.Fatal(err)
	}
	var req proxywire.ReloadRequest
	_ = json.Unmarshal(f.reloads["0a0a0a0a"][0], &req)
	pol, _ := netpolicy.ParsePolicy(req.Policy)
	if pol.Agent != "codex" {
		t.Errorf("the reload was for the agent %q", pol.Agent)
	}
	var out bytes.Buffer
	if err := runNetStatus(context.Background(), &out, "triage"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "matches the saved rules") || !strings.Contains(out.String(), "started with --agent codex") {
		t.Errorf("%s", out.String())
	}
}

func TestNetStatusShowsASessionThatIsBehind(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true, `{"time":"2026-12-27T11:00:00Z","kind":"decision","decision":"refused","code":"not_allowed","host":"a.example.com","port":443,"method":"GET"}`,
		`{"time":"2026-12-27T11:00:01Z","kind":"decision","decision":"refused","code":"secret_leak","host":"b.example.com","port":443,"method":"POST","count":4,"repeat":true}`,
		`{"time":"2026-12-27T11:00:02Z","kind":"log_full","msg":"full"}`)
	f.session("1b1b1b1b", true)
	f.session("2c2c2c2c", false)
	f.running["1b1b1b1b"].digest = "0000000000000000"
	var out bytes.Buffer
	if err := runNetStatus(context.Background(), &out, "triage"); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	saved := f.policy("claude").Digest()
	for _, want := range []string{
		"saved rules " + saved,
		"Session 0a0a0a0a: loaded " + saved + ", matches the saved rules",
		"5 requests refused, 4 of them likely leaks",
		"The log is full (50 MB)",
		"Session 1b1b1b1b: loaded 0000000000000000, differs from the saved rules",
		"1 earlier session's log is kept",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestNetStatusWithNothingRunning(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	var out bytes.Buffer
	if err := runNetStatus(context.Background(), &out, "triage"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No session of this project is running.") {
		t.Error(out.String())
	}
	_ = f
}

func TestNetNeedsNetworkOn(t *testing.T) {
	setupNetCmd(t, "", "agent = \"claude\"\n")
	for _, run := range []func() error{
		func() error {
			return runNetChange(context.Background(), &bytes.Buffer{}, "triage", "x.example.com", false)
		},
		func() error { return runNetStatus(context.Background(), &bytes.Buffer{}, "triage") },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "[network] is not on for project") {
			t.Errorf("got %v", err)
		}
	}
	if err := runNetChange(context.Background(), &bytes.Buffer{}, "nope", "x.example.com", false); err == nil || !strings.Contains(err.Error(), `project "nope" does not exist`) {
		t.Errorf("got %v", err)
	}
}

// The default does not change: with [network] off a project gets no logs
// directory from a plain launch, and net creates nothing.
func TestNetCreatesNothing(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	var out bytes.Buffer
	_ = runNetStatus(context.Background(), &out, "triage")
	_ = runNetLog(context.Background(), &out, "triage", false, false)
	if _, err := os.Stat(filepath.Join(f.projectPath, "sidecar")); err == nil {
		t.Error("a read of the log made the sidecar directory")
	}
}

// --- net log ---

func logLine(ts, host, code string, extra string) string {
	return fmt.Sprintf(`{"time":%q,"kind":"decision","action":"http","decision":"refused","code":%q,"host":%q,"port":443,"method":"GET"%s}`, ts, code, host, extra)
}

func TestNetLogShowsRefusalsNewestLastAndCleansWhatItReads(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	allowed := `{"time":"2026-12-27T11:00:03Z","kind":"decision","action":"http","decision":"allowed","code":"allowed","host":"ok.example.com","port":443,"method":"GET"}`
	f.session("0a0a0a0a", true,
		logLine("2026-12-27T11:00:02Z", "b.example.com", "not_allowed", `,"count":3,"repeat":true`),
		logLine("2026-12-27T11:00:01Z", "a.example.com", "not_allowed", `,"path":"/p"`),
		allowed,
		// The text of a hostile line, in a file that someone else wrote.
		`{"time":"2026-12-27T11:00:04Z","kind":"decision","action":"http","decision":"refused","code":"not_allowed","host":"ev\u001b[31mil.example.com","method":"G\u001b]0;x\u0007ET","path":"/a\u001b[2Jb"}`,
		`not json`,
		logLine("2026-12-27T11:00:05Z", "leak.example.com", "secret_leak", `,"secret":"GH_TOKEN"`))
	f.session("0b0b0b0b", false, logLine("2026-12-26T09:00:00Z", "old.example.com", "not_allowed", ""))
	var out bytes.Buffer
	if err := runNetLog(context.Background(), &out, "triage", false, false); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.ContainsAny(s, "\x1b\x07") {
		t.Errorf("an escape code reached the output: %q", s)
	}
	lines := strings.Split(strings.TrimSpace(s), "\n")
	want := []string{
		"11:00:01  GET a.example.com:443/p  refused  not_allowed",
		"11:00:02  GET b.example.com:443  refused  not_allowed  x3 more",
		"11:00:04  GET evil.example.com/ab  refused  not_allowed",
		"11:00:05  LEAK GET leak.example.com:443  refused  secret_leak  (GH_TOKEN)",
	}
	if len(lines) != len(want) {
		t.Fatalf("lines:\n%s", s)
	}
	for i := range want {
		if !strings.HasPrefix(lines[i], want[i]) {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
	if strings.Contains(s, "ok.example.com") || strings.Contains(s, "old.example.com") {
		t.Errorf("an allowed request, or a session that is not running, is in the refusals:\n%s", s)
	}

	out.Reset()
	if err := runNetLog(context.Background(), &out, "triage", true, false); err != nil {
		t.Fatal(err)
	}
	s = out.String()
	for _, w := range []string{"ok.example.com", "old.example.com", "[0b0b0b0b]", "[0a0a0a0a]"} {
		if !strings.Contains(s, w) {
			t.Errorf("--all lacks %q:\n%s", w, s)
		}
	}
	if strings.Index(s, "old.example.com") > strings.Index(s, "a.example.com") {
		t.Error("the old session's lines are not before the new")
	}
}

func TestNetLogWithNothingRunningShowsTheLatestSession(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0b0b0b0b", false, logLine("2026-12-26T09:00:00Z", "old.example.com", "not_allowed", ""))
	var out bytes.Buffer
	if err := runNetLog(context.Background(), &out, "triage", false, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2026-12-26 09:00:00  GET old.example.com:443") {
		t.Errorf("%s", out.String())
	}
	// And none at all.
	f2 := setupNetCmd(t, netCmdGlobal, netProjectToml)
	_ = f2
	out.Reset()
	_ = runNetLog(context.Background(), &out, "triage", false, false)
	if !strings.Contains(out.String(), "No log yet for project triage") {
		t.Errorf("%s", out.String())
	}
}

func TestNetLogShowsOnlyTheLastFiftyRefusals(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	var ls []string
	for i := range 60 {
		ls = append(ls, logLine(fmt.Sprintf("2026-12-27T11:%02d:00Z", i), fmt.Sprintf("h%d.example.com", i), "not_allowed", ""))
	}
	f.session("0a0a0a0a", true, ls...)
	var out bytes.Buffer
	_ = runNetLog(context.Background(), &out, "triage", false, false)
	if !strings.Contains(out.String(), "10 earlier refusals are not shown") || strings.Contains(out.String(), "h9.example.com") || !strings.Contains(out.String(), "h59.example.com") {
		t.Errorf("%s", out.String())
	}
}

// --follow shows what a running session adds, and a session that starts later,
// and stops with no error when the command is interrupted.
func TestNetLogFollowAcrossSessionsAndStopsCleanly(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true, logLine("2026-12-27T11:00:00Z", "first.example.com", "not_allowed", ""))
	oldEvery, oldScope := netFollowEvery, netScopeEvery
	t.Cleanup(func() { netFollowEvery, netScopeEvery = oldEvery, oldScope })
	netFollowEvery, netScopeEvery = 5*time.Millisecond, 10*time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &lockedOut{}
	done := make(chan error, 1)
	go func() { done <- runNetLog(ctx, out, "triage", false, true) }()
	waitFor(t, out, "first.example.com")

	appendLog := func(id, line string) {
		fh, err := os.OpenFile(filepath.Join(docker.SidecarDir(f.projectPath), "logs", id, logline.ProxyFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = fh.WriteString(line + "\n")
		_ = fh.Close()
	}
	appendLog("0a0a0a0a", logLine("2026-12-27T11:00:10Z", "second.example.com", "not_allowed", ""))
	waitFor(t, out, "second.example.com")
	// A second session starts.
	f.mu.Lock()
	f.session("1b1b1b1b", true, logLine("2026-12-27T11:00:20Z", "third.example.com", "denied", ""))
	f.mu.Unlock()
	waitFor(t, out, "third.example.com")
	if !strings.Contains(out.String(), "[1b1b1b1b]") {
		t.Errorf("a line from two sessions has no session:\n%s", out.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Ctrl+C is not an error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("--follow did not stop")
	}
}

type lockedOut struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedOut) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedOut) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func waitFor(t *testing.T, out *lockedOut, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), want) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%q did not appear:\n%s", want, out.String())
}

// Completion offers the subcommands, and the projects for --project.
func TestNetCompletion(t *testing.T) {
	setupNetCmd(t, netCmdGlobal, netProjectToml)
	run := func(args ...string) string {
		var out bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetErr(&out)
		rootCmd.SetArgs(append([]string{"__complete"}, args...))
		defer rootCmd.SetArgs(nil)
		_ = rootCmd.Execute()
		return out.String()
	}
	sub := run("net", "")
	for _, w := range []string{"log", "allow", "deny", "status"} {
		if !strings.Contains(sub, w+"\t") {
			t.Errorf("net does not complete to %q:\n%s", w, sub)
		}
	}
	for _, c := range []string{"log", "allow", "deny", "status"} {
		if got := run("net", c, "--project", ""); !strings.Contains(got, "triage") {
			t.Errorf("net %s --project does not complete the project:\n%s", c, got)
		}
	}
	// allow has no file names to offer.
	if got := run("net", "allow", "--project", "triage", ""); !strings.Contains(got, ":4") {
		t.Errorf("net allow offers files: %s", got)
	}
}

// A session whose status cannot be read is not reloaded: its agent is not known,
// and the rules for the wrong agent must not be sent.
func TestNetDoesNotReloadASessionWhoseStatusFails(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.session("1b1b1b1b", true)
	f.running["0a0a0a0a"].failStatus = "the control socket gave no usable reply"
	out, err := change(f, "api.example.com", false)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 sessions were not reloaded: 0a0a0a0a") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if len(f.reloads["0a0a0a0a"]) != 0 || len(f.reloads["1b1b1b1b"]) != 1 {
		t.Errorf("reloads: %v", f.reloads)
	}
	if !strings.Contains(out, "Session 0a0a0a0a was not reloaded: its proxy did not say which agent it is for") {
		t.Errorf("%s", out)
	}
}

// A session that is still starting is said to be, and is skipped.
func TestNetSaysASessionIsStillStarting(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	f.running["0a0a0a0a"].failStatus = proxywire.NotLoadedMessage
	out, err := change(f, "api.example.com", false)
	if err == nil || !strings.Contains(out, "Session 0a0a0a0a is still starting") || len(f.reloads) != 0 {
		t.Fatalf("got %v\n%s", err, out)
	}
	var st bytes.Buffer
	if err := runNetStatus(context.Background(), &st, "triage"); err != nil || !strings.Contains(st.String(), "Session 0a0a0a0a: still starting") {
		t.Errorf("status: %v\n%s", err, st.String())
	}
}

// A link in the place of a log is not followed, and net log says so once.
func TestNetLogDoesNotFollowALinkInPlaceOfTheLog(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true)
	dir := filepath.Join(docker.SidecarDir(f.projectPath), "logs", "0a0a0a0a")
	secret := filepath.Join(t.TempDir(), "other.txt")
	if err := os.WriteFile(secret, []byte(logLine("2026-12-27T11:00:00Z", "linked.example.com", "not_allowed", "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, logline.ProxyFile)); err != nil {
		t.Skip("no symbolic links here")
	}
	var out bytes.Buffer
	if err := runNetLog(context.Background(), &out, "triage", false, false); err != nil {
		t.Fatal(err)
	}
	// Session.Files skips a link, so there is nothing to read, and nothing from the target.
	if strings.Contains(out.String(), "linked.example.com") {
		t.Errorf("the link was followed:\n%s", out.String())
	}
}
