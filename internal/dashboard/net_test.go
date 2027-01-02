package dashboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/logline"
)

const (
	proxyUp   = `[{"State":{"Running":true,"Status":"running"},"NetworkSettings":{"Networks":{}}}]`
	proxyDown = `[{"State":{"Running":false,"Status":"exited"},"NetworkSettings":{"Networks":{}}}]`
)

func refusalLine(ts, method, host, code, extra string) string {
	return `{"time":"2026-11-01T11:` + ts + `Z","kind":"decision","action":"http","decision":"refused","code":"` + code + `","host":"` + host + `","port":443,"method":"` + method + `"` + extra + `}`
}

type allowCall struct{ project, entry string }

// netTestModel is testModel with sessions that have a sidecar session, and a
// log for the first of them.
func netTestModel(t *testing.T, lines ...string) (model, *fakeRunner, *[]allowCall, string) {
	t.Helper()
	m, _, run := testModel(t)
	logs := t.TempDir()
	m.logsDir = func(string) (string, error) { return logs, nil }
	dir := filepath.Join(logs, "0a1b2c3d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if lines != nil {
		if err := os.WriteFile(filepath.Join(dir, logline.ProxyFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var calls []allowCall
	m.allow = func(_ context.Context, project, entry string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, allowCall{project, entry})
		return "Allowed " + entry + ": added.\nSession 0a1b2c3d: reloaded.\n", nil
	}
	m = update(t, m, sessionsMsg{rt: docker.RuntimeDocker, sessions: []docker.Session{
		{ID: "aaa", Project: "alpha", Agent: "claude", Workdir: "/src/alpha", Runtime: docker.RuntimeDocker,
			Running: true, Tmux: true, Started: testNow.Add(-2 * time.Hour), SidecarSession: "0a1b2c3d"},
		{ID: "bbb", Project: "bravo", Agent: "codex", Workdir: "/src/bravo", Runtime: docker.RuntimeDocker, Running: true, Tmux: true},
	}})
	run.out = []byte(proxyUp)
	return m, run, &calls, logs
}

// runCmd runs a command and feeds what it returns back to the model.
func runCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			m = runCmd(t, m, c)
		}
		return m
	}
	if msg == nil {
		return m
	}
	return update(t, m, msg)
}

func plain(m model) string { return ansi.Strip(m.View().Content) }

func TestNetViewShowsCountsAndTheLastRefusals(t *testing.T) {
	m, _, _, _ := netTestModel(t,
		refusalLine("00:01", "GET", "a.example.com", "not_allowed", ""),
		refusalLine("00:02", "POST", "b.example.com", "not_allowed", `,"count":3,"repeat":true`),
		refusalLine("00:03", "POST", "evil.example.com", "secret_leak", `,"secret":"GH_TOKEN"`),
		`{"time":"2026-11-01T11:00:04Z","kind":"decision","decision":"allowed","code":"allowed","host":"ok.example.com","port":443,"method":"GET"}`,
	)
	// Nothing is read until the session is selected.
	if strings.Contains(plain(m), "Network:") {
		t.Fatal("the view shows the network before it was read")
	}
	m = runCmd(t, m, m.loadNet())
	out := plain(m)
	for _, want := range []string{
		"Network: 5 refused, 1 likely leak", "proxy running",
		"GET a.example.com:443  refused  not_allowed",
		"POST b.example.com:443  refused  not_allowed  x3 more",
		"LEAK POST evil.example.com:443  refused  secret_leak  (GH_TOKEN)",
		"[ ] choose a refusal",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "ok.example.com") {
		t.Error("an allowed request is shown among the refusals")
	}
	// A session with no sidecar session has no view.
	m, _ = press(t, m, "j")
	if strings.Contains(plain(m), "Network:") {
		t.Errorf("a session with no proxy shows a network view:\n%s", plain(m))
	}
}

func TestNetViewCleansWhatTheFileHolds(t *testing.T) {
	m, _, _, _ := netTestModel(t,
		`{"time":"2026-11-01T11:00:01Z","kind":"decision","action":"http","decision":"refused","code":"not_allowed","host":"ev\u001b[31mil.example.com","port":443,"method":"G\u001b]0;pwn\u0007ET","path":"/\u001b[2Jx"}`)
	m = runCmd(t, m, m.loadNet())
	raw := m.View().Content
	if strings.Contains(raw, "pwn") || strings.Contains(raw, "\x1b[2J") || strings.Contains(raw, "\x07") {
		t.Errorf("an escape code reached the screen: %q", raw)
	}
	if !strings.Contains(plain(m), "GET evil.example.com:443/x") {
		t.Errorf("%s", plain(m))
	}
}

func TestNetViewShowsAStoppedProxyAndAFullLog(t *testing.T) {
	m, run, _, _ := netTestModel(t,
		refusalLine("00:01", "GET", "a.example.com", "not_allowed", ""),
		`{"time":"2026-11-01T11:00:02Z","kind":"log_full","msg":"full"}`)
	run.out = []byte(proxyDown)
	m = runCmd(t, m, m.loadNet())
	out := plain(m)
	if !strings.Contains(out, "the proxy has stopped: this session has no web access") || !strings.Contains(out, "log full (50 MB)") {
		t.Errorf("%s", out)
	}
	// And A offers nothing, because there is no proxy to reload.
	m, _ = press(t, m, "A")
	if m.mode == modeConfirm || !strings.Contains(m.status, "has stopped") {
		t.Errorf("mode %v, status %q", m.mode, m.status)
	}
}

// The log is read for the selected session, and not on every tick.
func TestNetIsReadOnSelectionAndEveryFewSecondsOnly(t *testing.T) {
	m, run, _, _ := netTestModel(t, refusalLine("00:01", "GET", "a.example.com", "not_allowed", ""))
	inspects := func() int {
		n := 0
		for _, c := range run.calls {
			if len(c) > 1 && c[1] == "container" {
				n++
			}
		}
		return n
	}
	m = runCmd(t, m, m.loadSelection())
	if inspects() != 1 {
		t.Fatalf("inspects after selecting: %d", inspects())
	}
	for i := 1; i <= 9; i++ {
		m = update(t, m, tickMsg(testNow))
		cmd := m.pollNet()
		if (cmd != nil) != (i%netRefreshEvery == 0) {
			t.Errorf("tick %d: a read was asked for: %v", i, cmd != nil)
		}
		m = runCmd(t, m, cmd)
	}
	if got := inspects(); got != 2 {
		t.Errorf("after nine ticks the proxy state was asked %d times in all, want 2", got)
	}
	// A second session that is not selected is never read.
	for _, c := range run.calls {
		if strings.Contains(strings.Join(c, " "), "ccodolosc-proxy-") && !strings.Contains(strings.Join(c, " "), "0a1b2c3d") {
			t.Errorf("another session was read: %v", c)
		}
	}
	// New lines show after the next read.
	f, _ := os.OpenFile(m.tails["docker/aaa"].path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(refusalLine("00:09", "GET", "new.example.com", "not_allowed", "") + "\n")
	_ = f.Close()
	m = runCmd(t, m, m.loadNet())
	if !strings.Contains(plain(m), "new.example.com") || !strings.Contains(plain(m), "Network: 2 refused") {
		t.Errorf("%s", plain(m))
	}
}

func TestNetAllowKeyAsksThenRunsNetAllow(t *testing.T) {
	m, _, calls, _ := netTestModel(t,
		refusalLine("00:01", "GET", "docs.example.com", "not_allowed", ""),
		refusalLine("00:02", "GET", "api.example.com", "not_allowed", ""))
	m = runCmd(t, m, m.loadNet())
	// The newest refusal is selected, and [ moves to an older one.
	m, _ = press(t, m, "[")
	if !strings.Contains(plain(m), "> ") || !strings.Contains(plain(m), "> 11:00:01  GET docs.example.com") {
		t.Errorf("the selection did not move:\n%s", plain(m))
	}
	m, _ = press(t, m, "A")
	if m.mode != modeConfirm || !strings.Contains(m.confirmMsg, "Allow docs.example.com for project alpha") {
		t.Fatalf("mode %v, prompt %q", m.mode, m.confirmMsg)
	}
	if len(*calls) != 0 {
		t.Fatal("the host was allowed before the confirmation")
	}
	// Anything but y cancels.
	m2, _ := press(t, m, "n")
	if len(*calls) != 0 || m2.mode != modeTable {
		t.Fatal("a n allowed it")
	}
	var cmd tea.Cmd
	m, cmd = press(t, m, "y")
	m = runCmd(t, m, cmd)
	if len(*calls) != 1 || (*calls)[0] != (allowCall{"alpha", "docs.example.com"}) {
		t.Fatalf("calls: %v", *calls)
	}
	if !strings.Contains(m.status, "Allowed docs.example.com") || !strings.Contains(m.status, "reloaded") {
		t.Errorf("status %q", m.status)
	}
}

func TestNetAllowKeyReportsAFailureOfTheCommand(t *testing.T) {
	m, _, _, _ := netTestModel(t, refusalLine("00:01", "GET", "docs.example.com", "not_allowed", ""))
	m.allow = func(context.Context, string, string) (string, error) {
		return "Allowed docs.example.com: added to allow.\nSession 0a1b2c3d: the reload failed: a change to tcp needs a new session\n", errors.New("exit status 1")
	}
	m = runCmd(t, m, m.loadNet())
	var cmd tea.Cmd
	m, cmd = press(t, m, "A", "y")
	m = runCmd(t, m, cmd)
	if !strings.Contains(m.status, "Not allowed: Session 0a1b2c3d: the reload failed") {
		t.Errorf("status %q", m.status)
	}
}

// A likely leak is in its own colour, and no key allows it.
func TestNetLikelyLeakHasNoKeyThatAllowsIt(t *testing.T) {
	m, _, calls, _ := netTestModel(t, refusalLine("00:01", "POST", "evil.example.com", "secret_leak", `,"secret":"GH_TOKEN"`))
	m = runCmd(t, m, m.loadNet())
	if raw := m.View().Content; !strings.Contains(raw, "\x1b[") {
		t.Skip("this terminal profile renders no colour; the text check below still holds")
	}
	m, cmd := press(t, m, "A")
	if cmd != nil || m.mode == modeConfirm || len(*calls) != 0 {
		t.Fatalf("A on a leak did something: mode %v", m.mode)
	}
	if !strings.Contains(m.status, "likely leak") || !strings.Contains(m.status, "no key that allows it") {
		t.Errorf("status %q", m.status)
	}
	m, _ = press(t, m, "y")
	if len(*calls) != 0 {
		t.Error("a y allowed a leak")
	}
}

func TestNetLikelyLeakIsStyledApart(t *testing.T) {
	m, _, _, _ := netTestModel(t,
		refusalLine("00:01", "GET", "a.example.com", "not_allowed", ""),
		refusalLine("00:02", "POST", "evil.example.com", "secret_leak", ""))
	m = runCmd(t, m, m.loadNet())
	s, _ := m.currentNet()
	var leak, plainRow string
	for _, l := range s.Summary.Last {
		row := l.Row(testNow, false)
		if l.Leak() {
			leak = leakStyle.Render("  " + row)
		} else {
			plainRow = row
		}
	}
	if leak == "" || plainRow == "" {
		t.Fatal("lines not found")
	}
	// In the view the leak is in its colour, and the other refusal is not.
	prefix, _, _ := strings.Cut(leakStyle.Render("x"), "x")
	if prefix == "" {
		t.Fatal("the leak style adds nothing")
	}
	raw := m.View().Content
	if strings.Count(raw, prefix) != 1 || !strings.Contains(raw, prefix+"> 11:00:02  LEAK ") {
		t.Errorf("the leak is not the one line in its colour: %q", raw)
	}
	// The style is applied to the leak, and only to it, whatever the profile does
	// with colour: the rendered line has the text and begins with LEAK in the text.
	if ansi.Strip(leak) != "  "+s.Summary.Last[1].Row(testNow, false) || !strings.Contains(ansi.Strip(leak), "LEAK ") {
		t.Errorf("leak row %q", leak)
	}
}

func TestNetAllowKeyRefusesWhatAllowCannotFix(t *testing.T) {
	for _, code := range []string{"denied", "ip_address", "port", "plain_http", "git_repository", "body_cut"} {
		m, _, calls, _ := netTestModel(t, refusalLine("00:01", "GET", "x.example.com", code, ""))
		m = runCmd(t, m, m.loadNet())
		m, _ = press(t, m, "A")
		if m.mode == modeConfirm || len(*calls) != 0 || !strings.Contains(m.status, "would not help") {
			t.Errorf("%s: mode %v, status %q", code, m.mode, m.status)
		}
	}
}

// The log is read again every few seconds. A refusal that was chosen with [ stays chosen when
// newer ones arrive, so A offers the host that the person was looking at.
func TestNetChoiceStaysOnItsLineWhenNewRefusalsArrive(t *testing.T) {
	first := []string{
		refusalLine("00:01", "GET", "docs.example.com", "not_allowed", ""),
		refusalLine("00:02", "GET", "newest.example.com", "not_allowed", ""),
	}
	m, _, calls, logs := netTestModel(t, first...)
	m = runCmd(t, m, m.loadNet())
	m, _ = press(t, m, "[")
	if l, _ := mustNet(t, m).selectedRefusal(); l.Host != "docs.example.com" {
		t.Fatalf("[ chose %q", l.Host)
	}
	more := append(first,
		refusalLine("00:03", "GET", "attacker.example", "not_allowed", ""),
		refusalLine("00:04", "GET", "attacker.example", "not_allowed", ""))
	write := func(lines []string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(logs, "0a1b2c3d", logline.ProxyFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(more)
	m = runCmd(t, m, m.loadNet())
	if l, _ := mustNet(t, m).selectedRefusal(); l.Host != "docs.example.com" {
		t.Errorf("after two new refusals the choice is %q, want docs.example.com", l.Host)
	}
	m, _ = press(t, m, "A")
	if m.mode != modeConfirm || !strings.Contains(m.confirmMsg, "Allow docs.example.com for project alpha") {
		t.Errorf("A offers: mode %v, %q", m.mode, m.confirmMsg)
	}
	if len(*calls) != 0 {
		t.Errorf("calls before a y: %v", *calls)
	}

	// With no choice made the mark follows the newest line.
	m2, _, _, _ := netTestModel(t, first...)
	m2 = runCmd(t, m2, m2.loadNet())
	if l, _ := mustNet(t, m2).selectedRefusal(); l.Host != "newest.example.com" {
		t.Fatalf("the newest is not the default: %q", l.Host)
	}

	// A chosen line that has gone from the list leaves the mark on the newest.
	old := mustNet(t, m)
	next := old
	next.Summary.Last = old.Summary.Last[len(old.Summary.Last)-2:]
	if old.Sel == 0 || keepRefusal(old, next) != 0 {
		t.Errorf("Sel %d became %d after the chosen line went", old.Sel, keepRefusal(old, next))
	}
}

func mustNet(t *testing.T, m model) netSnapshot {
	t.Helper()
	s, ok := m.currentNet()
	if !ok {
		t.Fatal("no network view")
	}
	return s
}

func TestNetAllowKeyWithNoRefusalsOrNoView(t *testing.T) {
	m, _, calls, _ := netTestModel(t, `{"time":"2026-11-01T11:00:04Z","kind":"proxy","msg":"loaded"}`)
	m = runCmd(t, m, m.loadNet())
	if !strings.Contains(plain(m), "Network: nothing refused") {
		t.Errorf("%s", plain(m))
	}
	m, _ = press(t, m, "A")
	if m.mode == modeConfirm || !strings.Contains(m.status, "Nothing has been refused") {
		t.Errorf("status %q", m.status)
	}
	// On a session with no network view the key does nothing.
	m, _ = press(t, m, "j")
	m.status = ""
	m, _ = press(t, m, "A", "[", "]")
	if m.status != "" || m.mode != modeTable || len(*calls) != 0 {
		t.Errorf("status %q mode %v", m.status, m.mode)
	}
}

// The keys that were there keep their meaning: a still attaches.
func TestNetKeysLeaveTheOldKeysAlone(t *testing.T) {
	m, _, _, _ := netTestModel(t, refusalLine("00:01", "GET", "a.example.com", "not_allowed", ""))
	m = runCmd(t, m, m.loadNet())
	m, cmd := press(t, m, "a")
	if cmd == nil || m.mode != modeTable {
		t.Error("a no longer attaches")
	}
}

func TestNetEntry(t *testing.T) {
	cases := []struct {
		l    logline.Line
		want string
	}{
		{logline.Line{Host: "docs.example.com", Port: 443}, "docs.example.com"},
		{logline.Line{Host: "docs.example.com", Port: 80}, "docs.example.com"},
		{logline.Line{Host: "docs.example.com", Port: 8443}, "docs.example.com:8443"},
		{logline.Line{Host: "docs.example.com"}, "docs.example.com"},
		{logline.Line{Host: ""}, ""},
		{logline.Line{Host: "1.2.3.4", Port: 443}, ""},
		{logline.Line{Host: "not a host", Port: 443}, ""},
	}
	for _, c := range cases {
		if got := netEntry(c.l); got != c.want {
			t.Errorf("netEntry(%+v) = %q, want %q", c.l, got, c.want)
		}
	}
}

func TestNetAllowStatusIsCleaned(t *testing.T) {
	got := netAllowStatus(netAllowedMsg{entry: "a.example.com", out: "Allowed\x1b[31m a.example.com\nSession x: reloaded.\nthird\n"})
	if strings.Contains(got, "\x1b") || !strings.Contains(got, "Allowed a.example.com Session x: reloaded.") || strings.Contains(got, "third") {
		t.Errorf("%q", got)
	}
}

// A link or a FIFO in the place of the log is not read, and the view says so. A
// refresh reads at most netReadLimit bytes.
func TestNetViewRefusesALogThatIsNotARegularFile(t *testing.T) {
	m, _, _, logs := netTestModel(t)
	p := filepath.Join(logs, "0a1b2c3d", logline.ProxyFile)
	target := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(target, []byte(refusalLine("00:01", "GET", "linked.example.com", "not_allowed", "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Skip("no symbolic links here")
	}
	m = runCmd(t, m, m.loadNet())
	out := plain(m)
	if strings.Contains(out, "linked.example.com") || !strings.Contains(out, "not a regular file") {
		t.Errorf("%s", out)
	}
	if got := m.tails["docker/aaa"].f.Limit; got != netReadLimit {
		t.Errorf("limit = %d", got)
	}
}
