//go:build linux

package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// helperBinary builds the program once for the tests that run it for real.
func helperBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ccodolo-agent")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func listen(t *testing.T) (net.Listener, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, l.Addr().String()
}

func accept(t *testing.T, l net.Listener) net.Conn {
	t.Helper()
	ch := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			ch <- nil
			return
		}
		ch <- c
	}()
	select {
	case c := <-ch:
		if c == nil {
			t.Fatal("accept failed")
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("nothing connected")
		return nil
	}
}

// closedWithin reports whether the peer's end reads end of file in d.
func closedWithin(c net.Conn, d time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(d))
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	if err == nil {
		return false
	}
	return !errors.As(err, &ne) || !ne.Timeout()
}

func TestHoldKeepsConnectionForTheLifeOfTheCommand(t *testing.T) {
	bin := helperBinary(t)
	l, addr := listen(t)

	// The command signals through a file, so the test knows when it runs.
	started := filepath.Join(t.TempDir(), "started")
	release := filepath.Join(t.TempDir(), "release")
	cmd := exec.Command(bin, "hold", addr, "--", "sh", "-c",
		"touch "+started+"; while [ ! -e "+release+" ]; do sleep 0.05; done; exit 7")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	conn := accept(t, l)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The command runs in the same process, so the connection is still open.
	if closedWithin(conn, 300*time.Millisecond) {
		t.Fatal("the connection closed while the command ran")
	}

	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not end")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("exit code: got %v, want 7", err)
	}
	if !closedWithin(conn, 5*time.Second) {
		t.Fatal("the connection stayed open after the command ended")
	}
}

func TestHoldHoldsEveryAddress(t *testing.T) {
	bin := helperBinary(t)
	l1, a1 := listen(t)
	l2, a2 := listen(t)
	cmd := exec.Command(bin, "hold", a1, a2, "--", "sh", "-c", "sleep 0.5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c1, c2 := accept(t, l1), accept(t, l2)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if !closedWithin(c1, 5*time.Second) || !closedWithin(c2, 5*time.Second) {
		t.Fatal("a connection stayed open after the command ended")
	}
}

func TestHoldReplacesItself(t *testing.T) {
	bin := helperBinary(t)
	_, addr := listen(t)
	// The command prints its own parent: it is the test, not a helper process.
	out, err := exec.Command(bin, "hold", addr, "--", "sh", "-c", "ps -o comm= -p $PPID; echo $$").Output()
	if err != nil {
		t.Skipf("ps not available: %v", err)
	}
	if strings.Contains(string(out), "ccodolo-agent") {
		t.Errorf("the helper stayed as the parent: %q", out)
	}
}

func TestHoldFailsWithNothingListeningAndRunsNothing(t *testing.T) {
	bin := helperBinary(t)
	l, addr := listen(t)
	_ = l.Close() // nothing is on the address now
	marker := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command(bin, "hold", "--wait", "600ms", addr, "--", "touch", marker)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("want a non zero exit, got %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %v, the wait was 600ms", took)
	}
	if !strings.Contains(stderr.String(), addr) {
		t.Errorf("the message should name the address: %q", stderr.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although the address did not answer")
	}
}

func TestHoldRetriesUntilTheSidecarIsUp(t *testing.T) {
	bin := helperBinary(t)
	l, addr := listen(t)
	_ = l.Close()
	cmd := exec.Command(bin, "hold", "--wait", "10s", addr, "--", "true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	l2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("the port was taken: %v", err)
	}
	defer func() { _ = l2.Close() }()
	accept(t, l2)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestExportWritesTheProgram(t *testing.T) {
	bin := helperBinary(t)
	want, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command(bin, "export").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("export did not write the program's own file")
	}
}

func TestVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "interface "+interfaceVersion) {
		t.Errorf("version output %q should name the interface", out.String())
	}
}
