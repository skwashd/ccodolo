//go:build linux

package main

import (
	"bufio"
	"bytes"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const testToken = "0123456789abcdef0123456789abcdef0123"

// fakeGateway accepts one connection, records the token line, and answers
// with reply (when it is not empty) after it has read to the end of the
// client's input, so the test sees a half close work.
type fakeGateway struct {
	addr  string
	line  chan string
	input chan string
}

func startFakeGateway(t *testing.T, reply string) *fakeGateway {
	t.Helper()
	l, addr := listen(t)
	g := &fakeGateway{addr: addr, line: make(chan string, 1), input: make(chan string, 1)}
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		br := bufio.NewReader(c)
		line, _ := br.ReadString('\n')
		g.line <- line
		if reply == "" {
			return
		}
		_, _ = io.WriteString(c, "banner\n")
		rest, _ := io.ReadAll(br) // until the client closes its write half
		g.input <- string(rest)
		_, _ = io.WriteString(c, reply)
	}()
	return g
}

func connectEnv(addr string) []string {
	return []string{"CCODOLO_GIT_GATEWAY=" + addr, "CCODOLO_GIT_SESSION=" + testToken}
}

func TestConnectSendsTheTokenLineAndJoinsTheStreams(t *testing.T) {
	g := startFakeGateway(t, "the answer\n")
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runConnect([]string{"github.com", "22"}, connectEnv(g.addr), strings.NewReader("client bytes"), &out, &errb)
	}()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("connect did not end")
	}
	if got := <-g.line; got != testToken+" github.com 22\n" {
		t.Errorf("token line = %q", got)
	}
	// The client's input arrived after the line, and its end closed only the
	// write half: the reply after it still came back.
	if got := <-g.input; got != "client bytes" {
		t.Errorf("input = %q", got)
	}
	if out.String() != "banner\nthe answer\n" {
		t.Errorf("output = %q", out.String())
	}
	if strings.Contains(errb.String(), testToken) {
		t.Error("the token is in the error output")
	}
}

func TestConnectToAStoppedGatewayExplainsAndHasNoOtherRoute(t *testing.T) {
	l, addr := listen(t)
	_ = l.Close() // nothing listens any more
	var out, errb bytes.Buffer
	code := runConnect([]string{"github.com", "22"}, connectEnv(addr), strings.NewReader(""), &out, &errb)
	if code != 1 || out.Len() != 0 {
		t.Fatalf("exit %d, output %q", code, out.String())
	}
	for _, want := range []string{"gateway", "stopped", "no other route", "never falls back"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("message lacks %q: %s", want, errb.String())
		}
	}
	if strings.Contains(errb.String(), testToken) {
		t.Error("the token is in the error output")
	}
}

func TestConnectWhenTheGatewayClosesAtOnce(t *testing.T) {
	g := startFakeGateway(t, "") // closes after the token line
	var out, errb bytes.Buffer
	code := runConnect([]string{"github.com", "22"}, connectEnv(g.addr), strings.NewReader(""), &out, &errb)
	<-g.line
	if code != 1 || !strings.Contains(errb.String(), "without an answer") || !strings.Contains(errb.String(), "never falls back") {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}

func TestConnectArgumentsAndEnvironment(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  []string
		code int
		want string
	}{
		{"no arguments", nil, connectEnv("127.0.0.1:1"), 2, "usage"},
		{"host with a space", []string{"a b", "22"}, connectEnv("127.0.0.1:1"), 2, "usage"},
		{"bad port", []string{"github.com", "ssh"}, connectEnv("127.0.0.1:1"), 2, "not a port"},
		{"port out of range", []string{"github.com", "70000"}, connectEnv("127.0.0.1:1"), 2, "not a port"},
		{"no gateway variable", []string{"github.com", "22"}, []string{"CCODOLO_GIT_SESSION=" + testToken}, 1, "not started with a git gateway"},
		{"empty token", []string{"github.com", "22"}, []string{"CCODOLO_GIT_GATEWAY=127.0.0.1:1", "CCODOLO_GIT_SESSION="}, 1, "not started with a git gateway"},
		{"short token", []string{"github.com", "22"}, []string{"CCODOLO_GIT_GATEWAY=127.0.0.1:1", "CCODOLO_GIT_SESSION=short"}, 1, "not usable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errb bytes.Buffer
			if code := runConnect(tc.args, tc.env, strings.NewReader(""), io.Discard, &errb); code != tc.code || !strings.Contains(errb.String(), tc.want) {
				t.Errorf("exit %d: %s", code, errb.String())
			}
			if strings.Contains(errb.String(), "short") && tc.name != "short token" {
				t.Errorf("a token value is in the error: %s", errb.String())
			}
		})
	}
}

func TestKnownHostsPrintsTheAliasAndTheKey(t *testing.T) {
	var out, errb bytes.Buffer
	env := []string{"CCODOLO_GIT_HOST=ssh-ed25519 AAAAC3Nza comment ignored"}
	if code := runKnownHosts(env, &out, &errb); code != 0 || out.String() != "ccodolo-gateway ssh-ed25519 AAAAC3Nza\n" {
		t.Errorf("exit %d, output %q, error %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := runKnownHosts([]string{"CCODOLO_GIT_HOST="}, &out, &errb); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "CCODOLO_GIT_HOST") {
		t.Errorf("exit %d, output %q, error %q", code, out.String(), errb.String())
	}
}

// The built program runs both commands, and takes the session variables from
// PID 1's environment through sessionEnv when they are missing.
func TestBuiltProgramRunsTheNewCommands(t *testing.T) {
	bin := helperBinary(t)
	cmd := execIn(bin, []string{"CCODOLO_GIT_HOST=ssh-ed25519 KEY"}, "known-hosts")
	out, err := cmd.Output()
	if err != nil || string(out) != "ccodolo-gateway ssh-ed25519 KEY\n" {
		t.Errorf("known-hosts: %q, %v", out, err)
	}
	g := startFakeGateway(t, "ok\n")
	c := execIn(bin, connectEnv(g.addr), "connect", "example.com", "2222")
	c.Stdin = strings.NewReader("")
	got, err := c.Output()
	if err != nil || string(got) != "banner\nok\n" {
		t.Errorf("connect: %q, %v", got, err)
	}
	if line := <-g.line; line != testToken+" example.com 2222\n" {
		t.Errorf("token line = %q", line)
	}
}

func execIn(bin string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(bin, args...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	return cmd
}
