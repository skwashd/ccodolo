package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/logline"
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
	rows := Summarize(lines, hosts)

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
		"agent.StepLogin", `Where: "WHERE"`, `Date: "2026-05-06"`, "Session 0a1b2c3d, agent claude, pass record"} {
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
