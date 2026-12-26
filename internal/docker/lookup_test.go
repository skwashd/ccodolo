package docker

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

func lookupFixture(t *testing.T, a agent.Agent) (agent.Meta, string) {
	t.Helper()
	meta, err := agent.Get(a)
	if err != nil {
		t.Fatal(err)
	}
	projectPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectPath, meta.ConfigDir), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range meta.ExtraFiles {
		if err := os.WriteFile(filepath.Join(projectPath, f), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range meta.ExtraDirs {
		if err := os.MkdirAll(filepath.Join(projectPath, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return meta, projectPath
}

func TestLookupArgs(t *testing.T) {
	t.Setenv("LOOKUP_PASS", "x")
	extra := []string{"--setting-sources", "", "mcp", "list"}
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		t.Run(string(rt), func(t *testing.T) {
			meta, projectPath := lookupFixture(t, agent.Claude)
			cfg := &config.Config{
				Agent:           "claude",
				Memory:          "2g",
				Environment:     map[string]string{"A": "b"},
				PassthroughVars: []string{"LOOKUP_PASS"},
				Volumes:         []config.Volume{{Host: t.TempDir(), Container: "/data"}},
			}
			got, err := lookupArgs(rt, cfg, meta, projectPath, "ccodolo-demo-lookup-202601021504", "img:1", defaultCPUs, extra)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got[:3], []string{"run", "--rm", "-i"}) {
				t.Errorf("start = %q", got[:3])
			}
			for _, bad := range []string{"-t", "-it", "-ti", "--detach-keys"} {
				if slices.Contains(got, bad) {
					t.Errorf("%s in %q", bad, got)
				}
			}
			joined := strings.Join(got, "\n")
			for _, bad := range []string{"ccodolo.", "/workspace/", "/data", "/commandhistory", "/home/coder/project"} {
				if strings.Contains(joined, bad) {
					t.Errorf("%q in args: %q", bad, got)
				}
			}
			for _, want := range [][]string{
				{"--memory", "2g"},
				{"--name", "ccodolo-demo-lookup-202601021504"},
				{"-w", "/tmp"},
				{"-e", "A=b"},
				{"-e", "CCODOLO_TMUX=0"},
				{"-e", "LOOKUP_PASS"},
			} {
				if !containsSeq(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
			// The agent's own state only: the config directory, the
			// .claude.json file and the plugin directory.
			var dsts []string
			for i, a := range got {
				if a == "--mount" || a == "-v" {
					dsts = append(dsts, got[i+1])
				}
			}
			if len(dsts) != 3 {
				t.Errorf("mounts = %q, want 3", dsts)
			}
			for _, d := range []string{"/home/coder/.claude", "/home/coder/.claude.json", "/home/coder/.claude-plugin"} {
				if !strings.Contains(strings.Join(dsts, "\n"), d) {
					t.Errorf("no mount for %s in %q", d, dsts)
				}
			}
			// The image, then the extra arguments, the empty one included.
			tail := got[len(got)-5:]
			if !slices.Equal(tail, append([]string{"img:1"}, extra...)) {
				t.Errorf("tail = %q", tail)
			}
			if !slices.Contains(got, "") {
				t.Error("the empty argument is missing")
			}
		})
	}
}

func TestLookupArgsAppleDefaultMemory(t *testing.T) {
	meta, projectPath := lookupFixture(t, agent.Codex)
	got, err := lookupArgs(RuntimeApple, &config.Config{Agent: "codex"}, meta, projectPath, "n", "img", defaultCPUs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !containsSeq(got, []string{"--memory", defaultAppleMemory}) {
		t.Errorf("args = %q", got)
	}
	docker, err := lookupArgs(RuntimeDocker, &config.Config{Agent: "codex"}, meta, projectPath, "n", "img", defaultCPUs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(docker, "--memory") {
		t.Errorf("docker args = %q", docker)
	}
}

func TestLookupContainerName(t *testing.T) {
	at := time.Date(2026, 1, 2, 15, 4, 0, 0, time.UTC)
	if got := lookupContainerName("demo", at); got != "ccodolo-demo-lookup-202601021504" {
		t.Errorf("name = %q", got)
	}
	long := lookupContainerName(strings.Repeat("p", 100), at)
	if len(long) != maxContainerNameLen || !strings.HasPrefix(long, "ccodolo-") || !strings.HasSuffix(long, "-lookup-202601021504") {
		t.Errorf("long name = %q (%d)", long, len(long))
	}
}

// helperCommand re-runs the test binary as the process under test, so these
// tests need no shell and run on every platform.
func helperCommand(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	return helperCommandContext(t, context.Background(), mode)
}

func helperCommandContext(t *testing.T, ctx context.Context, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestLookupHelperProcess")
	cmd.Env = append(os.Environ(), "LOOKUP_HELPER="+mode)
	return cmd
}

// TestLookupHelperProcess is the process runLookup starts. It does nothing in
// a normal test run.
func TestLookupHelperProcess(t *testing.T) {
	mode := os.Getenv("LOOKUP_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "echo":
		_, _ = os.Stdout.WriteString("hello\n")
		_, _ = os.Stderr.WriteString("warn\n")
	case "fail":
		_, _ = os.Stdout.WriteString("partial\n")
		os.Exit(3)
	case "answer-after-eof":
		// Ends at end of input, and answers only before that, like
		// `codex app-server` is told to: it needs the input kept open.
		_, _ = os.Stdout.WriteString("ready\n")
		buf := make([]byte, 4096)
		n, _ := os.Stdin.Read(buf)
		_, _ = os.Stdout.WriteString("got:" + strings.TrimSpace(string(buf[:n])) + "\n")
		_, _ = os.Stdout.WriteString("ANSWER\n")
		for {
			if m, err := os.Stdin.Read(buf); m == 0 && err != nil {
				break
			}
		}
		_, _ = os.Stdout.WriteString("closed\n")
	case "pages":
		// Answers one request with a page that names the next one, and the
		// next request with the last page.
		in := bufio.NewReader(os.Stdin)
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				break
			}
			switch strings.TrimSpace(line) {
			case "first":
				_, _ = os.Stdout.WriteString("PAGE1 next=second\n")
			case "second":
				_, _ = os.Stdout.WriteString("PAGE2 end\n")
			default:
				_, _ = os.Stdout.WriteString("unexpected:" + line)
			}
		}
		_, _ = os.Stdout.WriteString("closed\n")
	case "never-answers":
		_, _ = os.Stdout.WriteString("nothing\n")
		time.Sleep(time.Minute)
	case "no-answer-exits":
		_, _ = os.Stdout.WriteString("bye\n")
	}
	os.Exit(0)
}

func TestRunLookupStdoutAndStderr(t *testing.T) {
	var stderr bytes.Buffer
	out, err := runLookup(context.Background(), helperCommand(t, "echo"), LookupSpec{}, &stderr)
	if err != nil || out != "hello\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if stderr.String() != "warn\n" {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunLookupNonZeroExit(t *testing.T) {
	out, err := runLookup(context.Background(), helperCommand(t, "fail"), LookupSpec{}, &bytes.Buffer{})
	if err == nil || out != "" {
		t.Fatalf("out = %q, err = %v, want an error and no output", out, err)
	}
}

// The input stays open until the answer is in the output, then closes.
func TestRunLookupClosesInputWhenAnswered(t *testing.T) {
	spec := LookupSpec{
		Stdin:    "request\n",
		Answered: func(out string) bool { return strings.Contains(out, "ANSWER") },
	}
	done := make(chan struct{})
	var out string
	var err error
	go func() {
		defer close(done)
		out, err = runLookup(context.Background(), helperCommand(t, "answer-after-eof"), spec, &bytes.Buffer{})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("runLookup did not return: the input was not closed")
	}
	if err != nil {
		t.Fatal(err)
	}
	if want := "ready\ngot:request\nANSWER\nclosed\n"; out != want {
		t.Errorf("out = %q, want %q", out, want)
	}
}

// An answer in pages: More gives the request for the next page, it is written
// once, and the input closes after the last page.
func TestRunLookupAsksForMore(t *testing.T) {
	spec := LookupSpec{
		Stdin: "first\n",
		More: func(out string) string {
			if strings.Contains(out, "PAGE1") && !strings.Contains(out, "PAGE2") {
				return "second\n"
			}
			return ""
		},
		Answered: func(out string) bool { return strings.Contains(out, "PAGE2") },
	}
	done := make(chan struct{})
	var out string
	var err error
	go func() {
		defer close(done)
		out, err = runLookup(context.Background(), helperCommand(t, "pages"), spec, &bytes.Buffer{})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("runLookup did not return")
	}
	if err != nil {
		t.Fatal(err)
	}
	if want := "PAGE1 next=second\nPAGE2 end\nclosed\n"; out != want {
		t.Errorf("out = %q, want %q", out, want)
	}
}

// The same request is not written again while its answer is on the way, and
// the output is only looked at when a line ends.
func TestAnswerWriterSendsEachRequestOnce(t *testing.T) {
	var sent []string
	asked := 0
	w := &answerWriter{
		more: func(s string) string {
			asked++
			if strings.Contains(s, "p2") {
				return "three\n"
			}
			return "two\n"
		},
		send:    func(s string) { sent = append(sent, s) },
		closeIn: func() {},
	}
	for _, chunk := range []string{"p", "1\n", "noise\n", "p2\n", "noise"} {
		_, _ = w.Write([]byte(chunk))
	}
	if !slices.Equal(sent, []string{"two\n", "three\n"}) || asked != 3 {
		t.Errorf("sent = %q, asked %d times", sent, asked)
	}
}

// A process that ends without answering leaves nothing waiting.
func TestRunLookupProcessEndsWithoutAnswer(t *testing.T) {
	spec := LookupSpec{Stdin: "request\n", Answered: func(string) bool { return false }}
	out, err := runLookup(context.Background(), helperCommand(t, "no-answer-exits"), spec, &bytes.Buffer{})
	if err != nil || out != "bye\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}

func TestRunLookupTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	cmd := helperCommandContext(t, ctx, "never-answers")
	spec := LookupSpec{Stdin: "request\n", Answered: func(string) bool { return false }}
	start := time.Now()
	if _, err := runLookup(ctx, cmd, spec, &bytes.Buffer{}); err == nil {
		t.Fatal("want an error")
	}
	if time.Since(start) > 15*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
}

func TestAnswerWriterClosesOnce(t *testing.T) {
	closed := 0
	w := &answerWriter{
		answered: func(s string) bool { return strings.Contains(s, "done") },
		closeIn:  func() { closed++ },
	}
	for _, chunk := range []string{"do", "ne\n", "more\n"} {
		if n, err := w.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatal(n, err)
		}
	}
	if closed != 1 {
		t.Errorf("closed %d times", closed)
	}
	if w.buf.String() != "done\nmore\n" {
		t.Errorf("buf = %q", w.buf.String())
	}
}
