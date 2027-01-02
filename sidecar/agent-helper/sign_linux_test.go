//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWithSessionVars(t *testing.T) {
	pid1 := []byte("PATH=/bin\x00CCODOLO_GIT_GATEWAY=10.0.0.2:2222\x00CCODOLO_GIT_SESSION=tok123\x00CCODOLO_GIT_HOST=ssh-ed25519 AAAA\x00OTHER=x\x00CCODOLO_EMPTY=\x00")
	t.Run("fills in what is missing, and only the session variables", func(t *testing.T) {
		got := withSessionVars([]string{"HOME=/home/coder"}, pid1)
		for _, want := range []string{"HOME=/home/coder", "CCODOLO_GIT_GATEWAY=10.0.0.2:2222", "CCODOLO_GIT_SESSION=tok123", "CCODOLO_GIT_HOST=ssh-ed25519 AAAA"} {
			if !slices.Contains(got, want) {
				t.Errorf("missing %q in %q", want, got)
			}
		}
		if slices.Contains(got, "OTHER=x") || slices.Contains(got, "PATH=/bin") {
			t.Errorf("took a variable that is not a session variable: %q", got)
		}
	})
	t.Run("the process's own value wins", func(t *testing.T) {
		got := withSessionVars([]string{"CCODOLO_GIT_SESSION=mine"}, pid1)
		if slices.Contains(got, "CCODOLO_GIT_SESSION=tok123") || !slices.Contains(got, "CCODOLO_GIT_SESSION=mine") {
			t.Errorf("got %q", got)
		}
	})
	t.Run("an empty variable counts as missing and is replaced", func(t *testing.T) {
		got := withSessionVars([]string{"A=b", "CCODOLO_GIT_SESSION=", "CCODOLO_GIT_HOST=mine"}, pid1)
		if slices.Contains(got, "CCODOLO_GIT_SESSION=") || !slices.Contains(got, "CCODOLO_GIT_SESSION=tok123") {
			t.Errorf("got %q", got)
		}
		if !slices.Contains(got, "CCODOLO_GIT_HOST=mine") || slices.Contains(got, "CCODOLO_GIT_HOST=ssh-ed25519 AAAA") {
			t.Errorf("a variable with a value was changed: %q", got)
		}
		n := 0
		for _, e := range got {
			if strings.HasPrefix(e, "CCODOLO_GIT_SESSION=") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d entries for the session variable", n)
		}
	})
	t.Run("an empty variable that PID 1 lacks stays as it was", func(t *testing.T) {
		got := withSessionVars([]string{"CCODOLO_GIT_SESSION="}, []byte("PATH=/bin\x00"))
		if !slices.Equal(got, []string{"CCODOLO_GIT_SESSION="}) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("nothing to read", func(t *testing.T) {
		if got := withSessionVars([]string{"A=b"}, nil); !slices.Equal(got, []string{"A=b"}) {
			t.Errorf("got %q", got)
		}
	})
}

// fakeSSH writes a program that stands in for ssh: it records its arguments
// and environment, copies standard input to a file, and does what body says.
func fakeSSH(t *testing.T, body string) (prog, rec string) {
	t.Helper()
	dir := t.TempDir()
	prog, rec = filepath.Join(dir, "ssh"), filepath.Join(dir, "rec")
	script := "#!/bin/sh\n{ for a in \"$@\"; do echo \"arg:$a\"; done; env | grep '^CCODOLO_GIT_' | sed 's/=.*//' | sed 's/^/var:/'; } > " + rec + "\ncat > " + rec + ".stdin\n" + body
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return prog, rec
}

func TestSignFile(t *testing.T) {
	const sig = "-----BEGIN SSH SIGNATURE-----\nAAAA\n-----END SSH SIGNATURE-----\n"
	buffer := func(t *testing.T) string {
		p := filepath.Join(t.TempDir(), ".git_signing_buffer_tmpX")
		if err := os.WriteFile(p, []byte("tree 1\n\nmsg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("writes the reply next to the buffer", func(t *testing.T) {
		prog, rec := fakeSSH(t, "printf '%s' '"+sig+"'\n")
		buf := buffer(t)
		var stderr bytes.Buffer
		if err := signFile(prog, buf, []string{"CCODOLO_GIT_SESSION=x", "PATH=/usr/bin:/bin"}, &stderr); err != nil {
			t.Fatalf("%v: %s", err, stderr.String())
		}
		got, err := os.ReadFile(buf + ".sig")
		if err != nil || string(got) != sig {
			t.Fatalf("sig = %q, %v", got, err)
		}
		in, _ := os.ReadFile(rec + ".stdin")
		if string(in) != "tree 1\n\nmsg\n" {
			t.Errorf("the gateway was sent %q", in)
		}
		args, _ := os.ReadFile(rec)
		for _, want := range []string{"arg:ccodolo-sign.invalid\n", "arg:ccodolo-sign\n", "arg:BatchMode=yes\n"} {
			if !strings.Contains(string(args), want) {
				t.Errorf("ssh arguments lack %q:\n%s", want, args)
			}
		}
	})
	t.Run("a refusal prints the gateway's message and leaves no file", func(t *testing.T) {
		prog, _ := fakeSSH(t, "echo 'ccodolo: the committer is not the address this session may sign for.' >&2\nexit 1\n")
		buf := buffer(t)
		// A stale file from an earlier call must not survive.
		_ = os.WriteFile(buf+".sig", []byte("old"), 0o600)
		var stderr bytes.Buffer
		if err := signFile(prog, buf, nil, &stderr); err == nil {
			t.Fatal("no error")
		}
		if !strings.Contains(stderr.String(), "not the address this session may sign for") {
			t.Errorf("stderr = %q", stderr.String())
		}
		if _, err := os.Stat(buf + ".sig"); err == nil {
			t.Error("a .sig file was left")
		}
	})
	t.Run("a reply that is not a signature is refused", func(t *testing.T) {
		prog, _ := fakeSSH(t, "echo hello\n")
		buf := buffer(t)
		var stderr bytes.Buffer
		if err := signFile(prog, buf, nil, &stderr); err == nil {
			t.Fatal("no error")
		}
		if _, err := os.Stat(buf + ".sig"); err == nil {
			t.Error("a .sig file was left")
		}
		if !strings.Contains(stderr.String(), "git gateway") {
			t.Errorf("stderr = %q", stderr.String())
		}
	})
	t.Run("control characters in a message are dropped", func(t *testing.T) {
		prog, _ := fakeSSH(t, "printf 'bad \\033[31mred\\n' >&2\nexit 1\n")
		var stderr bytes.Buffer
		_ = signFile(prog, buffer(t), nil, &stderr)
		if strings.ContainsRune(stderr.String(), 0x1b) {
			t.Errorf("stderr = %q", stderr.String())
		}
	})
	t.Run("no ssh says so, and not that the gateway stopped", func(t *testing.T) {
		var stderr bytes.Buffer
		buf := buffer(t)
		if err := signFile("/nonexistent/ssh", buf, nil, &stderr); err == nil {
			t.Fatal("no error")
		}
		msg := stderr.String()
		if !strings.Contains(msg, "cannot run /nonexistent/ssh") || !strings.Contains(msg, "no SSH client") || strings.Contains(msg, "still running") {
			t.Errorf("stderr = %q", msg)
		}
	})
	t.Run("a hung ssh with a child that holds its output is ended soon", func(t *testing.T) {
		old, oldWait := signTimeout, signWaitDelay
		signTimeout, signWaitDelay = 300*time.Millisecond, 300*time.Millisecond
		defer func() { signTimeout, signWaitDelay = old, oldWait }()
		// The child, as a ProxyCommand would be, inherits stdout and stderr and
		// outlives ssh.
		prog, _ := fakeSSH(t, "sleep 30 &\nsleep 30\n")
		buf := buffer(t)
		var stderr bytes.Buffer
		start := time.Now()
		err := signFile(prog, buf, []string{"PATH=/usr/bin:/bin"}, &stderr)
		if err == nil {
			t.Fatal("no error")
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("signFile took %s", d)
		}
		if !strings.Contains(stderr.String(), "did not answer") {
			t.Errorf("stderr = %q", stderr.String())
		}
		if _, err := os.Stat(buf + ".sig"); err == nil {
			t.Error("a .sig file was left")
		}
	})
}

// Run as ccodolo-ssh-sign, the real program takes git's arguments, uses the
// ssh that the test build names, and passes anything else to ssh-keygen.
func TestProgramCalledAsSSHSign(t *testing.T) {
	bin := helperBinaryTagged(t)
	link := filepath.Join(t.TempDir(), "ccodolo-ssh-sign")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	t.Run("sign", func(t *testing.T) {
		prog, rec := fakeSSH(t, "printf '%s\\n' '-----BEGIN SSH SIGNATURE-----' 'AAAA' '-----END SSH SIGNATURE-----'\n")
		dir := t.TempDir()
		buf := filepath.Join(dir, "buffer")
		_ = os.WriteFile(buf, []byte("x\n\ny\n"), 0o600)
		cmd := exec.Command(link, "-Y", "sign", "-n", "git", "-f", filepath.Join(dir, "key"), "-U", buf)
		cmd.Env = []string{"CCODOLO_TEST_SSH=" + prog, "PATH=/usr/bin:/bin", "CCODOLO_GIT_SESSION=s", "CCODOLO_GIT_GATEWAY=g", "CCODOLO_GIT_HOST=h"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if _, err := os.Stat(buf + ".sig"); err != nil {
			t.Fatal(err)
		}
		args, _ := os.ReadFile(rec)
		if !strings.Contains(string(args), "var:CCODOLO_GIT_SESSION") {
			t.Errorf("ssh did not get the session variables:\n%s", args)
		}
		if strings.Contains(string(args), "tok") {
			t.Error("a value was recorded")
		}
	})
	t.Run("verify is handed to ssh-keygen, with the same arguments", func(t *testing.T) {
		bindir := t.TempDir()
		out := filepath.Join(bindir, "out")
		script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + out + "\nexit 7\n"
		if err := os.WriteFile(filepath.Join(bindir, "ssh-keygen"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(link, "-Y", "verify", "-n", "git", "-f", "signers", "-I", "me", "-s", "sig")
		cmd.Env = []string{"PATH=" + bindir + ":/usr/bin:/bin"}
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 7 {
			t.Fatalf("err = %v, want the exit status of ssh-keygen", err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != "-Y\nverify\n-n\ngit\n-f\nsigners\n-I\nme\n-s\nsig\n" {
			t.Errorf("ssh-keygen got %q", got)
		}
	})
	t.Run("no ssh-keygen says so", func(t *testing.T) {
		cmd := exec.Command(link, "-Y", "check-novalidate", "-n", "git", "-s", "sig")
		cmd.Env = []string{"PATH=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "ssh-keygen is not installed") {
			t.Errorf("%v: %s", err, out)
		}
	})
	t.Run("usage", func(t *testing.T) {
		out, err := exec.Command(link, "-Y", "sign").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "last argument") {
			t.Errorf("%v: %s", err, out)
		}
	})
	t.Run("under its own name it is not the signer", func(t *testing.T) {
		out, err := exec.Command(bin, "version").CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "ccodolo-agent ") {
			t.Errorf("%v: %s", err, out)
		}
	})
}

// helperBinaryTagged builds the program with the ccodolotest tag, which lets
// the tests name the ssh to run.
func helperBinaryTagged(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ccodolo-agent")
	out, err := exec.Command("go", "build", "-tags", "ccodolotest", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}
