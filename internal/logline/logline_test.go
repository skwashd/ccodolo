package logline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const esc = "\x1b"

func TestCleanRemovesEscapeSequencesAndControls(t *testing.T) {
	cases := map[string]string{
		"plain":                               "plain",
		"a" + esc + "[31mred" + esc + "[0m":   "ared",
		esc + "]0;title\x07after":             "after",
		esc + "]8;;http://x" + esc + "\\link": "link",
		"x" + esc + "Pdcs" + esc + "\\y":      "xy",
		"x\u009b31my":                         "xy",
		"x\u009d0;t\u009cy":                   "xy",
		"a\r\nb\tc\x00d\x7fe":                 "abcde",
		"a\u202eb\u2066c\u200bd\ufeffe":       "abcde",
		esc + "[":                             "",
		"unterminated" + esc + "]0;never":     "unterminated",
		"bad\xffutf8":                         "bad?utf8",
		esc + "7ok" + esc + "(Bok":            "okok",
	}
	for in, want := range cases {
		if got := Clean(in, 200); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Clean(strings.Repeat("é", 100), 11); got != "éééé..." || len(got) > 11 {
		t.Errorf("a cut must end on a character: %q", got)
	}
}

func TestRedactPath(t *testing.T) {
	secret := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("s3cr3t"), []byte("[redacted KEY]")) }
	cases := []struct {
		name, raw string
		inAllow   bool
		redact    func([]byte) []byte
		want      string
	}{
		{"path only", "/v1/models", true, nil, "/v1/models"},
		{"query values dropped", "/v1?token=abc&page=2&x", true, nil, "/v1?token=&page=&x="},
		{"fragment dropped", "/a#frag", true, nil, "/a"},
		{"a host not in allow gets no path", "/private/path?a=b", false, nil, ""},
		{"absolute URL", "https://api.example.com/x/y?k=v", true, nil, "/x/y?k="},
		{"absolute URL with no path", "https://api.example.com", true, nil, ""},
		{"connect target", "//api.example.com:443", true, nil, ""},
		{"secret in the path", "/v1/s3cr3t/x", true, secret, "/v1/[redacted KEY]/x"},
		{"secret in a query name", "/v1?s3cr3t=1", true, secret, "/v1?[redacted KEY]="},
		{"secret split by an escape code", "/v1/s3" + esc + "[0mcr3t", true, secret, "/v1/[redacted KEY]"},
		{"escape codes in the path", "/a" + esc + "]0;owned\x07b" + esc + "[2Jc", true, nil, "/abc"},
		{"escape code in a query name", "/a?x" + esc + "[31m=1", true, nil, "/a?x="},
		{"percent codes are not decoded", "/a%1b[31m?q%1b=1", true, nil, "/a%1b[31m?q%1b="},
		{"newlines", "/a\r\nX-Injected: 1", true, nil, "/aX-Injected: 1"},
	}
	for _, c := range cases {
		if got := RedactPath(c.raw, c.inAllow, c.redact); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	long := RedactPath("/"+strings.Repeat("a", 5000), true, nil)
	if len(long) > maxPath {
		t.Errorf("a path of %d bytes was not cut", len(long))
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestWriter(o Options) (*Writer, *bytes.Buffer, *clock) {
	c := &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	o.Now = c.now
	var buf bytes.Buffer
	return NewWriter(&buf, o), &buf, c
}

func lines(t *testing.T, b *bytes.Buffer) []Line {
	t.Helper()
	var out []Line
	for _, raw := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if raw == "" {
			continue
		}
		var l Line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatalf("not JSON: %q", raw)
		}
		out = append(out, l)
	}
	return out
}

func refusal(host, path string) Line {
	return Line{Kind: KindDecision, Action: ActionHTTP, Host: host, Port: 443, Method: "GET", Path: path, Decision: DecisionRefused, Code: "not_allowed", Inspected: InspectedFull}
}

func TestWriterJoinsRepeatsWithinAMinute(t *testing.T) {
	w, buf, clk := newTestWriter(Options{Session: "0a1b2c3d", Policy: func() string { return "dig" }})
	for range 5 {
		w.Write(refusal("example.com", ""))
		clk.t = clk.t.Add(5 * time.Second)
	}
	// Another host, another method and another code are other refusals.
	w.Write(refusal("other.example.com", ""))
	m := refusal("example.com", "")
	m.Method = "POST"
	w.Write(m)
	c := refusal("example.com", "")
	c.Code = "denied"
	w.Write(c)
	if got := len(lines(t, buf)); got != 4 {
		t.Fatalf("the first of each refusal is written at once: got %d lines", got)
	}
	clk.t = clk.t.Add(time.Minute)
	w.Flush()
	ls := lines(t, buf)
	if len(ls) != 5 {
		t.Fatalf("one joined line is expected, got %d lines: %s", len(ls), buf)
	}
	j := ls[4]
	if !j.Repeat || j.Count != 4 || j.Host != "example.com" || j.Session != "0a1b2c3d" || j.Policy != "dig" {
		t.Errorf("joined line: %+v", j)
	}
	var sum Summarizer
	for _, l := range ls {
		sum.Add(l)
	}
	if sum.S.Refusals != 8 {
		t.Errorf("refusals counted: %d, want 8", sum.S.Refusals)
	}
}

func TestWriterJoinsOnTheMinuteAndAtExit(t *testing.T) {
	w, buf, clk := newTestWriter(Options{})
	w.Write(refusal("a.example.com", ""))
	w.Write(refusal("a.example.com", ""))
	clk.t = clk.t.Add(61 * time.Second)
	// A write after the window starts a new one, and the old one is flushed.
	w.Write(refusal("a.example.com", ""))
	ls := lines(t, buf)
	if len(ls) != 3 || !ls[1].Repeat || ls[1].Count != 1 || ls[2].Repeat {
		t.Fatalf("got %+v", ls)
	}
	w.Write(refusal("a.example.com", ""))
	w.Close()
	ls = lines(t, buf)
	if last := ls[len(ls)-1]; !last.Repeat || last.Count != 1 {
		t.Errorf("exit must write the line that was waiting: %+v", last)
	}
}

func TestWriterDoesNotJoinWhatIsNotARefusalOrAnotherPath(t *testing.T) {
	w, buf, _ := newTestWriter(Options{})
	ok := refusal("example.com", "")
	ok.Decision, ok.Code = DecisionAllowed, "allowed"
	w.Write(ok)
	w.Write(ok)
	w.Write(refusal("example.com", "/a"))
	w.Write(refusal("example.com", "/b"))
	w.Write(refusal("example.com", "/a"))
	w.Close()
	if got := len(lines(t, buf)); got != 5 {
		t.Errorf("got %d lines: %s", got, buf)
	}
}

func TestWriterHoldsAtMostMaxPending(t *testing.T) {
	w, buf, _ := newTestWriter(Options{MaxBytes: 1 << 30})
	for i := range maxPending + 50 {
		w.Write(refusal("example.com", fmt.Sprintf("/%d", i)))
	}
	if len(w.pending) != maxPending {
		t.Errorf("pending = %d", len(w.pending))
	}
	if got := len(lines(t, buf)); got != maxPending+50 {
		t.Errorf("every refusal must still be written once: %d", got)
	}
}

func TestWriterStopsAtTheLimitAndSaysSoOnce(t *testing.T) {
	w, buf, _ := newTestWriter(Options{MaxBytes: 6000})
	for i := range 100 {
		l := refusal("example.com", fmt.Sprintf("/%d", i))
		w.Write(l)
	}
	w.Close()
	if !w.Full() {
		t.Fatal("not full")
	}
	if buf.Len() > 6000 {
		t.Errorf("wrote %d bytes over a limit of 6000", buf.Len())
	}
	n := 0
	for _, l := range lines(t, buf) {
		if l.Kind == KindFull {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the notice must be written once, was written %d times", n)
	}
	var sum Summarizer
	for _, l := range lines(t, buf) {
		sum.Add(l)
	}
	if !sum.S.Full {
		t.Error("a reader must see that the file is full")
	}
	// A file that already holds most of its size starts with less room.
	w2, buf2, _ := newTestWriter(Options{MaxBytes: 6000, Size: 5000})
	w2.Write(refusal("example.com", "/x"))
	w2.Write(refusal("example.com", "/y"))
	if !w2.Full() || buf2.Len() > 1000 {
		t.Errorf("size at the start is not counted: full=%v len=%d", w2.Full(), buf2.Len())
	}
}

func TestWriterCleansWhatTheAgentControls(t *testing.T) {
	redact := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("s3cr3t"), []byte("[redacted KEY]")) }
	w, buf, _ := newTestWriter(Options{Redact: redact})
	w.Write(Line{
		Kind: KindDecision, Action: ActionHTTP, Decision: DecisionRefused, Code: "not_allowed",
		Host:   "ev" + esc + "[31mil.example.com",
		Method: "GE" + esc + "]0;x\x07T",
		Path:   "/p" + esc + "[2J/s3" + esc + "[0mcr3t",
		Msg:    "x\r\ny",
	})
	out := buf.String()
	if strings.ContainsAny(out, "\x1b\x07\r") || strings.Contains(out, "s3cr3t") || strings.Contains(out, `\u001b`) {
		t.Fatalf("not cleaned: %q", out)
	}
	l := lines(t, buf)[0]
	if l.Host != "evil.example.com" || l.Method != "GET" || l.Path != "/p/[redacted KEY]" || l.Msg != "xy" {
		t.Errorf("%+v", l)
	}
}

func TestParseCleansAFileSomeoneElseWrote(t *testing.T) {
	raw := `{"time":"t","kind":"decision","decision":"refused","code":"not_allowed","host":"a\u001b[31m.example.com","path":"/\u001b]0;x\u0007p","method":"G\u001bE","msg":"\u202eabc"}`
	l, ok := Parse([]byte(raw))
	if !ok {
		t.Fatal("not parsed")
	}
	if l.Host != "a.example.com" || l.Path != "/p" || l.Method != "G" || l.Msg != "abc" {
		t.Errorf("%+v", l)
	}
	for _, bad := range []string{"", "not json", "[1]", strings.Repeat("x", MaxLineBytes+1)} {
		if _, ok := Parse([]byte(bad)); ok {
			t.Errorf("%q is not a line", bad[:min(len(bad), 20)])
		}
	}
}

func TestFollowerReadsWhatIsAddedAndKeepsAHalfWrittenLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.log")
	f := NewFollower(path, "deadbeef")
	if got, err := f.Next(); err != nil || len(got) != 0 {
		t.Fatalf("no file yet: %v %v", got, err)
	}
	line := func(h string) string {
		return fmt.Sprintf(`{"time":"t","kind":"decision","decision":"refused","code":"not_allowed","host":%q}`+"\n", h)
	}
	if err := os.WriteFile(path, []byte(line("a.example.com")+line("b.example.com")[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := f.Next()
	if len(got) != 1 || got[0].Host != "a.example.com" || got[0].Session != "deadbeef" {
		t.Fatalf("first read: %+v", got)
	}
	fh, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = fh.WriteString(line("b.example.com")[20:] + "garbage\n" + line("c.example.com"))
	_ = fh.Close()
	got, _ = f.Next()
	if len(got) != 2 || got[0].Host != "b.example.com" || got[1].Host != "c.example.com" {
		t.Fatalf("second read: %+v", got)
	}
	if got, _ = f.Next(); len(got) != 0 {
		t.Errorf("nothing was added: %+v", got)
	}
	// A file that is shorter than before was replaced.
	_ = os.WriteFile(path, []byte(line("d.example.com")), 0o600)
	if got, _ = f.Next(); len(got) != 1 || got[0].Host != "d.example.com" {
		t.Errorf("replaced file: %+v", got)
	}
}

func TestPruneKeepsTheNewestSessions(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 35 {
		id := fmt.Sprintf("%08x", i+1)
		d := filepath.Join(dir, id)
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(d, ProxyFile)
		if err := os.WriteFile(f, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(f, mt, mt)
		_ = os.Chtimes(d, mt, mt)
	}
	// Things that are not sessions are left alone, and so is a link.
	_ = os.WriteFile(filepath.Join(dir, "proxy.log"), []byte("old"), 0o600)
	_ = os.Mkdir(filepath.Join(dir, "notes"), 0o700)
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600)
	_ = os.Symlink(outside, filepath.Join(dir, "ffffffff"))
	removed, err := Prune(dir, KeepSessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 5 {
		t.Fatalf("removed %v", removed)
	}
	for _, id := range []string{"00000001", "00000005"} {
		if _, err := os.Stat(filepath.Join(dir, id)); err == nil {
			t.Errorf("%s should be gone", id)
		}
	}
	for _, id := range []string{"00000006", "00000023", "notes", "proxy.log", "ffffffff"} {
		if _, err := os.Lstat(filepath.Join(dir, id)); err != nil {
			t.Errorf("%s should stay: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Error("a link must never be followed")
	}
	ss, _ := Sessions(dir)
	if len(ss) != 30 || ss[0].ID != "00000023" {
		t.Errorf("sessions: %d, first %s", len(ss), ss[0].ID)
	}
}

// Every text field of a line is cleaned, whatever name it has, and so would be
// one added later: the test reads the fields by reflection. A header name is
// text the agent chose, so it is one more of these.
func TestEveryTextFieldIsCleanedOnWriteAndOnRead(t *testing.T) {
	dirty := "x" + esc + "[31m" + esc + "]0;t\x07\x00y\u202e"
	var l Line
	v := reflectStrings(&l, dirty)
	if v == 0 {
		t.Fatal("no text fields found")
	}
	redact := func(b []byte) []byte { return b }
	w, buf, _ := newTestWriter(Options{Redact: redact})
	w.Write(l)
	for _, raw := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.ContainsAny(raw, "\x1b\x07\x00") || strings.Contains(raw, `\u001b`) || strings.Contains(raw, `\u202e`) {
			t.Errorf("the written line holds a control character: %s", raw)
		}
	}
	// And a file that was written some other way.
	raw, _ := json.Marshal(l)
	got, ok := Parse(raw)
	if !ok {
		t.Fatal("not parsed")
	}
	out, _ := json.Marshal(got)
	if strings.Contains(string(out), `\u001b`) || strings.Contains(string(out), `\u0007`) || strings.Contains(string(out), `\u202e`) {
		t.Errorf("a field was read with a control character in it: %s", out)
	}
}

func TestOpenFileIsReadableWhateverTheUmask(t *testing.T) {
	dir := t.TempDir()
	f, size, err := OpenFile(dir, ProxyFile)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("x\n")
	_ = f.Close()
	if size != 0 {
		t.Errorf("size = %d", size)
	}
	fi, _ := os.Stat(filepath.Join(dir, ProxyFile))
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
	// A file that was made with another mode is opened up, and its size is counted.
	_ = os.Chmod(filepath.Join(dir, ProxyFile), 0o600)
	f, size, err = OpenFile(dir, ProxyFile)
	if err != nil || size != 2 {
		t.Fatalf("%v %d", err, size)
	}
	_ = f.Close()
	fi, _ = os.Stat(filepath.Join(dir, ProxyFile))
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
		t.Errorf("mode after reopen = %v", fi.Mode().Perm())
	}
}

func TestBudgetLineDescribesNumbersAndADomain(t *testing.T) {
	l := Line{Kind: KindBudget, Host: "evil\x1b[31m.test", Counted: 120, Requests: 4, Rejected: 1}
	want := "[budget] evil.test  120 bytes counted, 4 requests, 1 refused"
	if got := l.Describe(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if l.IsRequest() || l.Refused() {
		t.Fatal("a budget line is not a request or a refusal")
	}
	if got := (Line{Kind: KindBudget, Msg: "total", Counted: 1}).Describe(); !strings.Contains(got, "all unknown hosts") {
		t.Fatalf("%q", got)
	}
}

// Two refusals that differ in any field that is not in joinIgnored are two
// lines, and two that differ only in an ignored field are one line with a count.
// The test reads the fields of Line by reflection, so a field that is added has to
// be placed in joinIgnored or left in the key on purpose: the list below says
// which, and the test fails for a field that is on neither list.
func TestJoinKeyClassifiesEveryField(t *testing.T) {
	inKey := []string{"Kind", "Inspected", "Action", "Host", "Port", "Method", "Path", "Decision", "Code", "Reason", "Rule", "Secret", "Entry", "Repository", "Key", "SignKind", "PayloadSHA256", "Subject", "Msg", "Level", "Error", "Status", "BodyUnreadable", "Counted", "Requests", "Rejected", "Lists", "Judged", "JudgeScore", "HasQuery", "HasBody", "URLMAC"}
	ty := reflect.TypeOf(Line{})
	for i := range ty.NumField() {
		name := ty.Field(i).Name
		if !joinIgnored[name] && !slices.Contains(inKey, name) {
			t.Errorf("Line.%s is on neither list: say whether two refusals that differ in it are one line", name)
		}
		if joinIgnored[name] && slices.Contains(inKey, name) {
			t.Errorf("Line.%s is on both lists", name)
		}
	}
	base := refusal("example.com", "/a")
	for i := range ty.NumField() {
		f := ty.Field(i)
		other := base
		v := reflect.ValueOf(&other).Elem().Field(i)
		switch v.Kind() {
		case reflect.String:
			v.SetString(v.String() + "-other")
		case reflect.Int, reflect.Int64:
			v.SetInt(v.Int() + 1)
		case reflect.Float64:
			v.SetFloat(v.Float() + 1)
		case reflect.Bool:
			v.SetBool(!v.Bool())
		default:
			t.Fatalf("Line.%s has a kind the test does not set", f.Name)
		}
		joined := joinKey(base) == joinKey(other)
		if joinIgnored[f.Name] != joined {
			t.Errorf("a difference in Line.%s: joined = %v, but ignored = %v", f.Name, joined, joinIgnored[f.Name])
		}
	}
	// And through the writer: a refused push to two repositories is two lines.
	w, buf, _ := newTestWriter(Options{})
	for _, repo := range []string{"org/a", "org/b", "org/a"} {
		l := Line{Kind: KindDecision, Action: ActionGitPush, Host: "github.com", Repository: repo, Decision: DecisionRefused, Reason: "not listed"}
		w.Write(l)
	}
	w.Close()
	ls := lines(t, buf)
	if len(ls) != 3 || ls[0].Repository != "org/a" || ls[1].Repository != "org/b" || !ls[2].Repeat || ls[2].Repository != "org/a" {
		t.Errorf("%+v", ls)
	}
}

// A session whose sidecar runs keeps its directory, however old its file is.
func TestPruneNeverRemovesARunningSession(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 31 {
		d := filepath.Join(dir, fmt.Sprintf("%08x", i+1))
		must(t, os.Mkdir(d, 0o700))
		mt := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(d, mt, mt)
	}
	removed, err := Prune(dir, KeepSessions, map[string]bool{"00000001": true})
	must(t, err)
	if len(removed) != 0 {
		t.Errorf("removed %v, but the only one over the limit is running", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "00000001")); err != nil {
		t.Error("the running session's directory is gone")
	}
	// Not running, it goes.
	removed, _ = Prune(dir, KeepSessions, map[string]bool{})
	if len(removed) != 1 || removed[0] != "00000001" {
		t.Errorf("removed %v", removed)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A line for a body that could not be read says so, and not only that it was
// read in part.
func TestDescribeSaysABodyWasNotRead(t *testing.T) {
	l := Line{Kind: KindDecision, Action: ActionHTTP, Method: "POST", Host: "a.example.com", Port: 443, Decision: DecisionAllowed, Code: "allowed", Inspected: InspectedPart, BodyUnreadable: true}
	if got := l.Describe(); !strings.Contains(got, "(body in a coding that is not read)") || strings.Contains(got, "(part)") {
		t.Errorf("%s", got)
	}
	l.BodyUnreadable = false
	if got := l.Describe(); !strings.Contains(got, "(part)") {
		t.Errorf("%s", got)
	}
}

// The fields of a request that went to the judge are numbers, flags and a hash, and
// reach the reader through Parse like any other.
func TestJudgeFieldsRoundTrip(t *testing.T) {
	in := Line{Kind: KindDecision, Action: ActionHTTP, Host: "example.com", Method: "GET", Decision: DecisionRefused, Code: "judge_refused",
		Judged: true, JudgeScore: 0.12, JudgeMS: 41.5, HasQuery: true, URLMAC: "0123456789abcdef"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := Parse(b)
	if !ok || out != in {
		t.Fatalf("%+v, %v", out, ok)
	}
	if got := out.Describe(); !strings.Contains(got, "(judge 0.12)") {
		t.Errorf("describe = %q", got)
	}
	if plain := (Line{Kind: KindDecision, Host: "a.test", Decision: DecisionAllowed}).Describe(); strings.Contains(plain, "judge") {
		t.Errorf("a line with no judge says %q", plain)
	}
	hostile := Line{Kind: KindDecision, URLMAC: "ab\x1b[31m\ncd"}
	hostile.Sanitize()
	if strings.ContainsAny(hostile.URLMAC, "\x1b\n") {
		t.Errorf("url_mac = %q", hostile.URLMAC)
	}
}

// A refusal for a secret shows the name of the variable in `ccodolo net log` and in the dashboard,
// which both print Describe and Row, so the cause of a likely leak is one glance away.
func TestALikelyLeakShowsTheVariableName(t *testing.T) {
	l := Line{Kind: KindDecision, Decision: "refused", Code: CodeSecretLeak, Host: "example.com", Port: 443, Secret: "NODE_ENV"}
	if got := l.Describe(); !strings.Contains(got, "secret_leak") || !strings.Contains(got, "(NODE_ENV)") {
		t.Errorf("Describe = %q", got)
	}
	if got := l.Row(time.Now(), false); !strings.Contains(got, "(NODE_ENV)") {
		t.Errorf("Row = %q", got)
	}
}
