package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netproof"
	"github.com/skwashd/ccodolo/internal/proxysidecar"
)

// writeLog writes a session's log with a real Writer, as the proxy does, and
// returns the session directory.
func writeLog(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "0a1b2c3d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, size, err := logline.OpenFile(dir, logline.ProxyFile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	clock := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	w := logline.NewWriter(f, logline.Options{Session: "0a1b2c3d", Size: size, Now: func() time.Time { return clock }})
	req := func(host string, port int, decision, code string) logline.Line {
		return logline.Line{Kind: logline.KindDecision, Action: logline.ActionHTTP, Host: host, Port: port, Method: "GET",
			Path: "/secret/path?token=abc123", Decision: decision, Code: code}
	}
	// A host the agent's list already has.
	w.Write(req("api.anthropic.com", 443, logline.DecisionAllowed, ""))
	w.Write(req("api.anthropic.com", 443, logline.DecisionAllowed, ""))
	// A refused host, three times: one line, then the repeats joined into one.
	for range 3 {
		w.Write(req("telemetry.example.com", 443, logline.DecisionRefused, "not_allowed"))
	}
	// A new host, allowed.
	w.Write(req("new.example.com", 443, logline.DecisionAllowed, ""))
	// The same name on another port is another row.
	w.Write(req("new.example.com", 8443, logline.DecisionRefused, "port_not_allowed"))
	// A raw connection.
	w.Write(logline.Line{Kind: logline.KindTCP, Action: logline.ActionTCP, Host: "10.0.0.5", Port: 5432, Decision: logline.DecisionAllowed})
	// What the sidecars log on their own account is not the agent's traffic: the
	// watchdog's request and the launch proof's (both for ProbeHost), the git
	// gateway's name for a signature, and the gateway's own lines.
	w.Write(req(proxysidecar.ProbeHost, 80, logline.DecisionRefused, "not_allowed"))
	w.Write(req(gitwire.SignHost, 22, logline.DecisionAllowed, ""))
	w.Write(logline.Line{Kind: logline.KindDecision, Action: logline.ActionGitFetch, Host: "github.com", Port: 22, Decision: logline.DecisionAllowed})
	// A budget line is not a request.
	w.Write(logline.Line{Kind: logline.KindBudget, Host: "budget.example.com", Counted: 100, Requests: 7})
	// Escape codes in a host.
	w.Write(req("evil\x1b[31m.example.com\x07", 443, logline.DecisionAllowed, ""))
	w.Close()
	return dir
}

func TestSummarize(t *testing.T) {
	dir := writeLog(t)
	lines, err := logline.ReadSession(logline.Session{ID: "0a1b2c3d", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	hosts := agent.NetworkHosts{Observed: true, Always: []string{"api.anthropic.com"}}
	rows := Summarize(lines, hosts, nil)

	got := map[string]Row{}
	for _, r := range rows {
		got[r.Host+":"+itoa(r.Port)] = r
	}
	if r := got["telemetry.example.com:443"]; r.Requests != 3 || r.Refused != 3 || strings.Join(r.Codes, ",") != "not_allowed" {
		t.Errorf("joined repeats: %+v", r)
	}
	if r := got["api.anthropic.com:443"]; r.Requests != 2 || r.Refused != 0 || r.Class != "always" {
		t.Errorf("agent host: %+v", r)
	}
	if r := got["new.example.com:443"]; r.Requests != 1 || r.Class != "" {
		t.Errorf("new host: %+v", r)
	}
	if r := got["new.example.com:8443"]; r.Requests != 1 || r.Refused != 1 || strings.Join(r.Codes, ",") != "port_not_allowed" {
		t.Errorf("second port: %+v", r)
	}
	if r := got["10.0.0.5:5432"]; r.Requests != 1 {
		t.Errorf("tcp line: %+v", r)
	}
	for _, own := range []string{proxysidecar.ProbeHost + ":80", gitwire.SignHost + ":22", "github.com:22"} {
		if _, ok := got[own]; ok {
			t.Errorf("%s is the sidecars' own, and is in the table", own)
		}
	}
	if _, ok := got["budget.example.com:0"]; ok {
		t.Error("a budget line was counted")
	}
	// Sorted: most requests first, then by name.
	if rows[0].Host != "telemetry.example.com" && rows[0].Requests < rows[len(rows)-1].Requests {
		t.Errorf("not sorted: %+v", rows)
	}
	for i := 1; i < len(rows); i++ {
		if rows[i-1].Requests < rows[i].Requests {
			t.Errorf("not sorted by requests: %+v", rows)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestRender(t *testing.T) {
	dir := writeLog(t)
	var out bytes.Buffer
	if err := run([]string{"-agent", "claude", "-logs", dir, "-date", "2026-05-06"}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"HOST", "REQUESTS", "telemetry.example.com", `"new.example.com", // 2 requests`, `"telemetry.example.com", // 3 requests`,
		"Step: StepLogin", `Where: "WHERE"`, `Date: "2026-05-06"`, "Session 0a1b2c3d, agent claude, pass record"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, `"10.0.0.5"`) {
		t.Errorf("a raw connection is in the snippet:\n%s", text)
	}
	// The agent's own host is in the table and not in the snippet.
	if strings.Contains(text, `"api.anthropic.com", //`) {
		t.Errorf("a host that is in a list is in the snippet:\n%s", text)
	}
	// No path, query or token, and no escape code.
	for _, bad := range []string{"secret/path", "abc123", "token", "\x1b", "\x07"} {
		if strings.Contains(text, bad) {
			t.Errorf("output holds %q:\n%s", bad, text)
		}
	}
	if !strings.Contains(text, "evil") {
		t.Errorf("the host with escape codes is missing:\n%s", text)
	}
	for _, r := range text {
		if r < ' ' && r != '\n' {
			t.Errorf("control character %q in the output", r)
		}
	}
}

func TestDenyPass(t *testing.T) {
	dir := writeLog(t)
	var out bytes.Buffer
	if err := run([]string{"-agent", "codex", "-pass", "deny", "-logs", dir}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "telemetry.example.com") || strings.Contains(text, "api.anthropic.com") {
		t.Errorf("deny pass lists what was refused only:\n%s", text)
	}
	if !strings.Contains(text, "needed only if something stopped working") {
		t.Errorf("the deny pass does not say what to look for:\n%s", text)
	}
}

// A logs directory holds sessions: the newest is read.
func TestLogsDirectoryAndEmpty(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	if err := run([]string{"-agent", "codex", "-logs", root}, &out); err == nil {
		t.Error("an empty logs directory is not an error")
	}
	d := filepath.Join(root, "deadbeef")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, logline.ProxyFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run([]string{"-agent", "codex", "-logs", root}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Nothing was recorded") {
		t.Errorf("an empty log:\n%s", out.String())
	}
	if err := run([]string{"-agent", "nope", "-logs", root}, &out); err == nil {
		t.Error("a bad agent")
	}
}

// The launch proof and the watchdog use one name. If they ever differ, the
// table has to skip both.
func TestProbeHostsAgree(t *testing.T) {
	if netproof.ProbeHost != proxysidecar.ProbeHost {
		t.Errorf("netproof.ProbeHost = %q, proxysidecar.ProbeHost = %q: ownHost skips only one", netproof.ProbeHost, proxysidecar.ProbeHost)
	}
}

// A launch that failed before a session started leaves only older sessions:
// the kit reads none of them.
func TestNoNewSession(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"aaaaaaaa", "bbbbbbbb"} {
		d := filepath.Join(root, id)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, logline.ProxyFile), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	err := run([]string{"-agent", "codex", "-logs", root, "-before", "aaaaaaaa,bbbbbbbb"}, &out)
	if err == nil || !strings.Contains(err.Error(), "no new session") || out.Len() != 0 {
		t.Fatalf("err = %v, output %q", err, out.String())
	}
	// A third session is read.
	d := filepath.Join(root, "cccccccc")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, logline.ProxyFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run([]string{"-agent", "codex", "-logs", root, "-before", "aaaaaaaa,bbbbbbbb"}, &out); err != nil || !strings.Contains(out.String(), "Session cccccccc") {
		t.Fatalf("err = %v, output %q", err, out.String())
	}
}

// A host passed with --hosts is marked, in the table and in the snippet, and a
// refusal that unknown = "allow" still makes is explained.
func TestAllowedForThisRecordingAndCodes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "0a1b2c3d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, size, err := logline.OpenFile(dir, logline.ProxyFile)
	if err != nil {
		t.Fatal(err)
	}
	w := logline.NewWriter(f, logline.Options{Session: "0a1b2c3d", Size: size})
	req := func(host, decision, code string) logline.Line {
		return logline.Line{Kind: logline.KindDecision, Action: logline.ActionHTTP, Host: host, Port: 443, Decision: decision, Code: code}
	}
	w.Write(req("api.provider.example", logline.DecisionAllowed, "allowed"))
	w.Write(req("other.example", logline.DecisionRefused, "budget_spent"))
	w.Write(req("ws.example", logline.DecisionRefused, "stream_uncounted"))
	w.Write(req("h.example", logline.DecisionRefused, "headers_excess"))
	w.Close()
	_ = f.Close()
	var out bytes.Buffer
	if err := run([]string{"-agent", "codex", "-logs", dir, "-allowed", "API.provider.example"}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"allowed for this recording",
		"\"api.provider.example\", // 1 request, allowed for this recording",
		"budget_spent: ", "stream_uncounted: ", "headers_excess: ",
		"not a complete record",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "every host the agent contacted") || strings.Contains(text, "recorded everything") {
		t.Errorf("the output claims a complete record:\n%s", text)
	}
}

// The rows that the kit tells a person to paste go in package agent, so they
// have to compile and pass its tests there. This puts them, with the
// placeholders filled in with fixed values, in a copy of the package.
func TestPastedRowsCompileInPackageAgent(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("NOT RUN: go is not on the path")
	}
	for _, a := range agent.All() {
		var out bytes.Buffer
		RenderRecord(&out, a, []Row{{Host: "h.example", Port: 443, Requests: 1}}, "2026-05-06")
		var rows []string
		for _, l := range strings.Split(out.String(), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "{Agent:") {
				rows = append(rows, l)
			}
		}
		if len(rows) != len(agent.Steps()) {
			t.Fatalf("%s: %d rows printed, want %d:\n%s", a, len(rows), len(agent.Steps()), out.String())
		}
		text := strings.Join(rows, "\n")
		text = strings.NewReplacer(
			"\"PASSED_OR_FAILED\"", "Passed", "\"VERSION\"", "\"1.2.3\"", "\"WHERE\"", "\"container\"",
			"\"WAY\"", "\""+agent.SignIns(a)[0]+"\"",
		).Replace(text)

		dir := t.TempDir()
		src := filepath.Join("..", "..", "..", "internal", "agent")
		ents, err := os.ReadDir(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(src, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if e.Name() == "netresults.go" {
				// The pasted rows go in with the rows that are recorded, and take the place of the
				// recorded rows of their own agent, so a step is not there twice.
				const open = "var recorded = []Result{\n"
				name := regexp.MustCompile(`Agent: (\w+),`).FindStringSubmatch(text)
				if !strings.Contains(string(b), open) || name == nil {
					t.Fatalf("netresults.go has no %q to put the rows in, or the rows name no agent", open)
				}
				b = regexp.MustCompile(`(?m)^\t\{Agent: `+name[1]+`,.*\n`).ReplaceAll(b, nil)
				b = []byte(strings.Replace(string(b), open, open+text+"\n", 1))
			}
			if err := os.WriteFile(filepath.Join(dir, e.Name()), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.test/agent\n\ngo 1.22\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("go", "test", "-count=1", "./...")
		c.Dir = dir
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s: the rows do not compile or pass in package agent: %v\n%s\nrows:\n%s", a, err, b, text)
		}
	}
}
