package embedded

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The forwarder of the tcp entries is started by setpriv, so it is coder with nothing from
// its first instruction, and it holds the lifeline on 127.0.0.1:7000, which the agent's hold
// waits for. The script waits for nothing and writes no file.
func TestLockForwarder(t *testing.T) {
	args := append([]string{
		"--tcp-ip", "10.20.0.15", "--forward-proxy", "192.168.64.3:7001",
		"--bind", "127.0.1.1:5432=1", "--bind", "10.20.0.15:5432=2",
	}, baseArgs("192.168.64.3")...)

	r := newLockRig(t)
	r.setRoutes(routeLines("192.168.64.3")...)
	r.install("exit 0")
	lines, code := r.run(cleanEnv(), args...)
	if code != 0 {
		t.Fatalf("exit %d: %q", code, lines)
	}
	wantFwd := "setpriv " + dropArgs + " [/usr/local/bin/ccodolo-agent] [forward] [--proxy] [192.168.64.3:7001] [--lifeline] [127.0.0.1:7000] [--wait] [30s] [127.0.1.1:5432=1] [10.20.0.15:5432=2]"
	// Up to the route check the order is fixed. The forwarder runs beside the command, so
	// their log lines can come in either order.
	if len(lines) != 7 || !strings.HasPrefix(lines[3], "ip [-4] [-o] [route] [show]") {
		t.Fatalf("calls = %q", lines)
	}
	seen := map[string]bool{}
	for _, l := range lines[4:] {
		switch {
		case l == wantFwd:
			seen["forwarder"] = true
		case strings.HasPrefix(l, "setpriv "+dropArgs+" [/usr/bin/sh]") || strings.HasPrefix(l, "setpriv "+dropArgs+" [/bin/sh]"):
			seen["command"] = true
		case strings.HasPrefix(l, "final "):
			seen["final"] = true
		default:
			t.Errorf("an unexpected call after the route check: %q", l)
		}
	}
	if len(seen) != 3 {
		t.Errorf("the forwarder, the command and its environment are not all there: %q", lines[4:])
	}
	// Nothing was written outside the rig's own files, and nothing paused: the wait is the
	// lifeline, and not a sleep.
	entries, _ := os.ReadDir(r.dir)
	for _, e := range entries {
		switch e.Name() {
		case "bin", "proc", "log", "routes", "lock.sh":
		default:
			t.Errorf("the script left %q behind", e.Name())
		}
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "sleep") {
			t.Errorf("the script slept: %q", lines)
		}
	}
}

// No process that the script leaves behind starts before the drop: a background job is
// setpriv itself, so the forked shell becomes coder with nothing at once, and no subshell
// or file write follows the drop.
func TestLockLeavesNoRootProcessBehind(t *testing.T) {
	src, err := Scripts.ReadFile("scripts/lock.sh")
	if err != nil {
		t.Fatal(err)
	}
	var stmts []string
	cur := ""
	for _, l := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		if strings.HasSuffix(l, "\\") {
			cur += strings.TrimSuffix(l, "\\") + " "
			continue
		}
		stmts = append(stmts, strings.TrimSpace(cur+l))
		cur = ""
	}
	background := regexp.MustCompile(` &$`)
	jobs := 0
	for _, st := range stmts {
		if background.MatchString(st) {
			jobs++
			if !strings.HasPrefix(st, `"$SETPRIV" $FWDDROP -- `) {
				t.Errorf("a background job that is not the drop: %q", st)
			}
		}
		// The forwarder's drop is the one drop, or the one drop that keeps NET_BIND_SERVICE.
		if strings.HasPrefix(st, "FWDDROP=") && st != "FWDDROP=$DROP" && st != `FWDDROP=$(drop_args ",+net_bind_service")` {
			t.Errorf("the forwarder's drop is something else: %q", st)
		}
		// The agent and every exec use the one drop as it is.
		if strings.Contains(st, "$SETPRIV") && !strings.Contains(st, "$DROP") && !strings.Contains(st, "$FWDDROP") {
			t.Errorf("setpriv without the drop: %q", st)
		}
		if strings.HasPrefix(st, "DROP=") && st != `DROP=$(drop_args "")` {
			t.Errorf("the drop keeps something: %q", st)
		}
		for _, bad := range []string{"( ", "nohup", "disown", "/tmp", "FLAGDIR", "kill -0", "sleep"} {
			if strings.Contains(st, bad) {
				t.Errorf("lock.sh has %q: %q", bad, st)
			}
		}
	}
	if jobs != 1 {
		t.Errorf("%d background jobs, want the one forwarder", jobs)
	}
	// The drop is in one place, for the agent, the forwarder and every exec.
	if n := strings.Count(string(src), "--bounding-set=-all"); n != 1 {
		t.Errorf("the drop is written %d times, want once", n)
	}
}

// --- the exec entry point ---

func asCoderArgs() []string {
	return []string{"--as-coder", "--workdir", "/workspace/p/wd", "--", "/usr/bin/tmux", "attach-session"}
}

// Every exec goes through the same drop, in the workspace, and runs no route command.
func TestAsCoderDropsAndChangesDirectory(t *testing.T) {
	r := newLockRig(t)
	r.install("exit 0")
	lines, code := r.run(cleanEnv(), asCoderArgs()...)
	if code != 0 || len(lines) != 2 {
		t.Fatalf("exit %d: %q", code, lines)
	}
	if !strings.HasPrefix(lines[0], "setpriv "+dropArgs+" [") || !strings.HasSuffix(lines[0], " [-c] [cd \"$1\" && shift && exec \"$@\"] [sh] [/workspace/p/wd] [/usr/bin/tmux] [attach-session]") {
		t.Errorf("setpriv call = %q", lines[0])
	}
	if lines[1] != "final PATH=[/agent/bin:/usr/bin:/bin] HOME=[/home/coder] USER=[coder] LD=[]" {
		t.Errorf("environment = %q", lines[1])
	}
	// It is the same drop as the lock gives the agent.
	lr := newLockRig(t)
	lr.setRoutes(routeLines("192.168.64.3")...)
	lr.install("exit 0")
	llines, _ := lr.run(cleanEnv(), baseArgs("192.168.64.3")...)
	lockSet := llines[len(llines)-2]
	if strings.SplitN(lockSet, " [-c]", 2)[0] != strings.SplitN(lines[0], " [-c]", 2)[0] {
		t.Errorf("the drop differs:\n lock %q\n exec %q", lockSet, lines[0])
	}
}

// With an argument that is wrong, or a tool missing, nothing runs.
func TestAsCoderRefusesBeforeRunningAnything(t *testing.T) {
	for name, args := range map[string][]string{
		"a relative workdir":  {"--as-coder", "--workdir", "w", "--", "/bin/true"},
		"no workdir":          {"--as-coder", "--", "/bin/true"},
		"no command":          {"--as-coder", "--workdir", "/w"},
		"a relative command":  {"--as-coder", "--workdir", "/w", "--", "true"},
		"a sidecar":           {"--as-coder", "--sidecar", "10.0.0.2", "--workdir", "/w", "--", "/bin/true"},
		"a tcp address":       {"--as-coder", "--tcp-ip", "10.0.0.2", "--workdir", "/w", "--", "/bin/true"},
		"low ports":           {"--as-coder", "--low-ports", "--workdir", "/w", "--", "/bin/true"},
		"an unknown argument": {"--as-coder", "--user", "root", "--workdir", "/w", "--", "/bin/true"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLockRig(t)
			r.install("exit 0")
			lines, code := r.run(cleanEnv(), args...)
			if code == 0 || len(lines) != 0 {
				t.Errorf("exit %d, calls %q", code, lines)
			}
		})
	}
	// No setpriv, so no command: the exec does not fall back to running it as root.
	r := newLockRig(t)
	r.install("exit 0")
	if err := os.Remove(filepath.Join(r.bin, "setpriv")); err != nil {
		t.Fatal(err)
	}
	if lines, code := r.run(cleanEnv(), asCoderArgs()...); code == 0 || len(lines) != 0 {
		t.Errorf("without setpriv: exit %d, calls %q", code, lines)
	}
}

// Nothing in the exec's environment changes what runs as root: the variables that change how
// a program loads are gone before anything runs, and the tool path is the script's own.
func TestAsCoderIgnoresTheEnvironment(t *testing.T) {
	evil := t.TempDir()
	marker := filepath.Join(evil, "ran")
	for _, tool := range []string{"setpriv", "env", "sh"} {
		if err := os.WriteFile(filepath.Join(evil, tool), []byte("#!/bin/sh\necho "+tool+" >> "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := newLockRig(t)
	r.install("exit 0")
	env := append(cleanEnv(), "PATH="+evil+":/agent/bin:/usr/bin:/bin", "LD_PRELOAD=/nonexistent.so", "LD_LIBRARY_PATH=/x",
		"GLIBC_TUNABLES=x", "BASH_ENV=/x", "TOOLPATH="+evil, "PROC="+evil, "HOME=/root", "USER=root")
	lines, code := r.run(env, asCoderArgs()...)
	if code != 0 || len(lines) != 2 {
		t.Fatalf("exit %d: %q", code, lines)
	}
	if !strings.HasSuffix(lines[1], "HOME=[/home/coder] USER=[coder] LD=[]") {
		t.Errorf("environment = %q", lines[1])
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a program from the environment's PATH ran")
	}
}
