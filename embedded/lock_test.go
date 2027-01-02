package embedded

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// These tests run the route lock (scripts/lock.sh) as a person without root
// can: against stand ins for ip, setpriv and sleep, and a directory for /proc.
// The two lines at the top of the script that name the tool path and /proc are
// replaced in a copy, which is the only way to change them. The stand ins write
// the argv of each call to a log, and can be made to fail.
//
// What this does not test: that the real ip and setpriv do what the argv asks,
// which needs root, a network namespace and the capabilities. That is
// `scripts/verify.sh container` on Linux and `scripts/verify.sh apple` on a
// Mac, and neither has run.

const (
	toolPathLine = "TOOLPATH=/usr/sbin:/usr/bin:/sbin:/bin\n"
	procLine     = "PROC=/proc\n"
)

type lockRig struct {
	t      *testing.T
	dir    string
	script string
	bin    string
	proc   string
	log    string
	routes string
	// failIP is a shell case pattern over the arguments of ip that makes it
	// fail. Empty never fails.
	failIP string
}

func newLockRig(t *testing.T) *lockRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("lock.sh runs in Linux containers only")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	r := &lockRig{t: t, dir: t.TempDir()}
	r.bin = filepath.Join(r.dir, "bin")
	r.proc = filepath.Join(r.dir, "proc")
	r.log = filepath.Join(r.dir, "log")
	r.routes = filepath.Join(r.dir, "routes")
	for _, d := range []string{r.bin, filepath.Join(r.proc, "sys/net/ipv6/conf/all"), filepath.Join(r.proc, "sys/net/ipv6/conf/default"), filepath.Join(r.proc, "sys/net/ipv4")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"sys/net/ipv6/conf/all/disable_ipv6", "sys/net/ipv6/conf/default/disable_ipv6", "sys/net/ipv4/ip_unprivileged_port_start"} {
		r.write(filepath.Join(r.proc, f), "0\n")
	}
	if err := os.WriteFile(r.log, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	src, err := Scripts.ReadFile("scripts/lock.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, line := range []string{toolPathLine, procLine} {
		if strings.Count(s, line) != 1 {
			t.Fatalf("lock.sh must hold the line %q exactly once, for these tests to replace", line)
		}
	}
	s = strings.Replace(s, toolPathLine, "TOOLPATH="+r.bin+":/usr/bin:/bin\n", 1)
	s = strings.Replace(s, procLine, "PROC="+r.proc+"\n", 1)
	r.script = filepath.Join(r.dir, "lock.sh")
	r.write(r.script, s)
	return r
}

func (r *lockRig) write(path, content string) {
	r.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

// install writes the stand ins. They are made after the rig is set up, so a
// test can set failIP and the routes first.
func (r *lockRig) install(setprivForward string) {
	r.t.Helper()
	r.write(filepath.Join(r.bin, "ip"), fmt.Sprintf(`#!/bin/sh
printf 'ip' >> %[1]q
for a in "$@"; do printf ' [%%s]' "$a" >> %[1]q; done
echo >> %[1]q
case "$*" in
%[3]s) exit 1 ;;
esac
case "$*" in
"-4 -o route show table main") cat %[2]q ;;
esac
exit 0
`, r.log, r.routes, orNever(r.failIP)))
	// setpriv does not run what it is given. For the forwarder it stays alive
	// for a moment, as a forwarder does, or ends at once when asked to.
	r.write(filepath.Join(r.bin, "setpriv"), fmt.Sprintf(`#!/bin/sh
line=setpriv
for a in "$@"; do line="$line [$a]"; done
# One write, so two calls at once do not mix their lines.
printf '%%s\n' "$line" >> %[1]q
case "$*" in
*ccodolo-agent*)
	%[2]s
	;;
*)
	printf 'final PATH=[%%s] HOME=[%%s] USER=[%%s] LD=[%%s]\n' "$PATH" "$HOME" "$USER" "$LD_PRELOAD" >> %[1]q
	;;
esac
`, r.log, setprivForward))
}

func orNever(p string) string {
	if p == "" {
		return "'__never__'"
	}
	return p
}

// run runs the script with the arguments and the environment, and returns what
// the stand ins logged, one call to a line, and the exit status.
func (r *lockRig) run(env []string, args ...string) ([]string, int) {
	r.t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		r.t.Skip("no sh")
	}
	cmd := exec.Command(sh, append([]string{r.script}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	code := 0
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	default:
		r.t.Fatal(err)
	}
	r.t.Logf("exit %d, output %q", code, out)
	data, rerr := os.ReadFile(r.log)
	if rerr != nil {
		r.t.Fatal(rerr)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines, code
}

func cleanEnv() []string {
	return []string{"PATH=/agent/bin:/usr/bin:/bin", "LANG=C"}
}

const (
	finalCmdArg = `[sh] [/workspace/p/wd] [/usr/local/bin/ccodolo-startup] [claude] [--flag]`
	dropArgs    = `[--reuid] [coder] [--regid] [coder] [--init-groups] [--inh-caps=-all] [--ambient-caps=-all] [--bounding-set=-all] [--no-new-privs] [--]`
)

func baseArgs(sidecars ...string) []string {
	var a []string
	for _, s := range sidecars {
		a = append(a, "--sidecar", s)
	}
	return append(a, "--workdir", "/workspace/p/wd", "--", "/usr/local/bin/ccodolo-startup", "claude", "--flag")
}

func (r *lockRig) setRoutes(lines ...string) {
	r.write(r.routes, strings.Join(lines, "\n")+"\n")
}

func routeLines(sidecars ...string) []string {
	var l []string
	for _, s := range sidecars {
		l = append(l, s+" dev eth0 scope link")
	}
	return l
}

// finalCall is the last call: setpriv, which becomes the command, then the log
// line that the stand in adds about its environment.
func finalPrefix(t *testing.T, lines []string) (calls []string, final string) {
	t.Helper()
	if len(lines) < 2 || !strings.HasPrefix(lines[len(lines)-1], "final ") {
		t.Fatalf("the script did not reach setpriv: %q", lines)
	}
	return lines[:len(lines)-2], lines[len(lines)-1]
}

func TestLockOneSidecarOrder(t *testing.T) {
	r := newLockRig(t)
	r.setRoutes(routeLines("192.168.64.3")...)
	r.install("exit 0")
	lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...)
	if code != 0 {
		t.Fatalf("exit %d, log %q", code, lines)
	}
	want := []string{
		"ip [-4] [route] [flush] [table] [main]",
		"ip [-4] [route] [add] [192.168.64.3/32] [dev] [eth0] [scope] [link]",
		"ip [-4] [-o] [route] [show] [table] [main]",
	}
	calls, final := finalPrefix(t, lines)
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
	last := lines[len(lines)-2]
	if !strings.HasPrefix(last, "setpriv "+dropArgs+" [") || !strings.HasSuffix(last, " [-c] [cd \"$1\" && shift && exec \"$@\"] "+finalCmdArg) {
		t.Errorf("setpriv call = %q", last)
	}
	// The agent's own PATH comes back for the command, and it is coder's home.
	if final != "final PATH=[/agent/bin:/usr/bin:/bin] HOME=[/home/coder] USER=[coder] LD=[]" {
		t.Errorf("environment of the command: %q", final)
	}
	// IPv6 was turned off by the sysctl, so the rule was not needed.
	for _, f := range []string{"all", "default"} {
		got, _ := os.ReadFile(filepath.Join(r.proc, "sys/net/ipv6/conf", f, "disable_ipv6"))
		if strings.TrimSpace(string(got)) != "1" {
			t.Errorf("disable_ipv6 of %s = %q", f, got)
		}
	}
}

func TestLockTwoSidecarsAndTCPAddresses(t *testing.T) {
	r := newLockRig(t)
	r.setRoutes(routeLines("192.168.64.3", "192.168.64.4")...)
	r.install("exit 0")
	args := append([]string{"--tcp-ip", "10.20.0.15", "--tcp-ip", "10.20.0.16"}, baseArgs("192.168.64.3", "192.168.64.4")...)
	lines, code := r.run(cleanEnv(), args...)
	if code != 0 {
		t.Fatalf("exit %d, log %q", code, lines)
	}
	want := []string{
		"ip [-4] [route] [flush] [table] [main]",
		"ip [-4] [route] [add] [192.168.64.3/32] [dev] [eth0] [scope] [link]",
		"ip [-4] [route] [add] [192.168.64.4/32] [dev] [eth0] [scope] [link]",
		"ip [addr] [add] [10.20.0.15/32] [dev] [lo]",
		"ip [addr] [add] [10.20.0.16/32] [dev] [lo]",
		"ip [-4] [-o] [route] [show] [table] [main]",
	}
	calls, _ := finalPrefix(t, lines)
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

// Every step that can fail ends the script before setpriv: no step is skipped
// and none is optional.
func TestLockAnyFailingStepStopsBeforeSetpriv(t *testing.T) {
	steps := []struct {
		name, pattern string
		wantCalls     int
	}{
		{"flush", `"-4 route flush table main"`, 1},
		{"first route", `"-4 route add 192.168.64.3/32 dev eth0 scope link"`, 2},
		{"second route", `"-4 route add 192.168.64.4/32 dev eth0 scope link"`, 3},
		{"tcp address", `"addr add 10.20.0.15/32 dev lo"`, 4},
		{"read back", `"-4 -o route show table main"`, 5},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			r := newLockRig(t)
			r.failIP = st.pattern
			r.setRoutes(routeLines("192.168.64.3", "192.168.64.4")...)
			r.install("exit 0")
			args := append([]string{"--tcp-ip", "10.20.0.15"}, baseArgs("192.168.64.3", "192.168.64.4")...)
			lines, code := r.run(cleanEnv(), args...)
			if code == 0 {
				t.Fatalf("exit 0 with %s failing; log %q", st.name, lines)
			}
			for _, l := range lines {
				if strings.HasPrefix(l, "setpriv") || strings.HasPrefix(l, "final") {
					t.Errorf("setpriv ran after %s failed: %q", st.name, lines)
				}
			}
			if len(lines) != st.wantCalls {
				t.Errorf("%s: %d calls, want %d (no step may be skipped or repeated): %q", st.name, len(lines), st.wantCalls, lines)
			}
		})
	}
}

func TestLockRouteCountMismatchStops(t *testing.T) {
	for name, routes := range map[string][]string{
		"one too many":             routeLines("192.168.64.3", "192.168.64.4"),
		"none":                     nil,
		"a route that is not ours": {"192.168.64.3 dev eth0 scope link", "default via 192.168.64.1 dev eth0"},
		"the mac's subnet":         {"192.168.64.0/24 dev eth0 proto kernel scope link src 192.168.64.5"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLockRig(t)
			r.setRoutes(routes...)
			if routes == nil {
				r.write(r.routes, "")
			}
			r.install("exit 0")
			lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...)
			if code == 0 {
				t.Fatalf("exit 0; log %q", lines)
			}
			for _, l := range lines {
				if strings.HasPrefix(l, "setpriv") {
					t.Errorf("setpriv ran: %q", lines)
				}
			}
		})
	}
	// A route that carries its prefix length is still the sidecar's.
	r := newLockRig(t)
	r.setRoutes("192.168.64.3/32 dev eth0 scope link")
	r.install("exit 0")
	if lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...); code != 0 {
		t.Errorf("a /32 route was refused: %q", lines)
	}
}

func TestLockRefusesWithNoSidecar(t *testing.T) {
	r := newLockRig(t)
	r.install("exit 0")
	lines, code := r.run(cleanEnv(), "--workdir", "/workspace/p/wd", "--", "/usr/local/bin/ccodolo-startup")
	if code == 0 {
		t.Error("the lock started with no sidecar")
	}
	if len(lines) != 0 {
		t.Errorf("a tool ran: %q", lines)
	}
}

func TestLockRefusesBadArguments(t *testing.T) {
	cmd := []string{"--workdir", "/w", "--", "/bin/true"}
	for name, args := range map[string][]string{
		"injection":          append([]string{"--sidecar", "1.2.3.4; touch /x"}, cmd...),
		"an option":          append([]string{"--sidecar", "-h"}, cmd...),
		"leading zero":       append([]string{"--sidecar", "010.0.0.1"}, cmd...),
		"too big":            append([]string{"--sidecar", "1.2.3.256"}, cmd...),
		"three parts":        append([]string{"--sidecar", "1.2.3"}, cmd...),
		"empty":              append([]string{"--sidecar", ""}, cmd...),
		"a name":             append([]string{"--sidecar", "proxy"}, cmd...),
		"ipv6":               append([]string{"--sidecar", "fe80::1"}, cmd...),
		"bad tcp address":    append([]string{"--sidecar", "10.0.0.2", "--tcp-ip", "x"}, cmd...),
		"unknown argument":   append([]string{"--sidecar", "10.0.0.2", "--shell"}, cmd...),
		"no workdir":         {"--sidecar", "10.0.0.2", "--", "/bin/true"},
		"relative workdir":   {"--sidecar", "10.0.0.2", "--workdir", "w", "--", "/bin/true"},
		"no command":         {"--sidecar", "10.0.0.2", "--workdir", "/w"},
		"relative command":   {"--sidecar", "10.0.0.2", "--workdir", "/w", "--", "true"},
		"bind with no proxy": append([]string{"--sidecar", "10.0.0.2", "--bind", "127.0.1.1:5432=1"}, cmd...),
		"bad bind":           append([]string{"--sidecar", "10.0.0.2", "--forward-proxy", "10.0.0.2:7001", "--bind", "127.0.1.1:5432"}, cmd...),
		"bad proxy":          append([]string{"--sidecar", "10.0.0.2", "--forward-proxy", "10.0.0.2", "--bind", "127.0.1.1:5432=1"}, cmd...),
	} {
		t.Run(name, func(t *testing.T) {
			r := newLockRig(t)
			r.install("exit 0")
			lines, code := r.run(cleanEnv(), args...)
			if code == 0 {
				t.Error("the script accepted it")
			}
			if len(lines) != 0 {
				t.Errorf("a tool ran before the arguments were refused: %q", lines)
			}
		})
	}
}

// IPv6: the sysctl first, a rule when it cannot be written, nothing when the
// kernel has no IPv6, and a stop when the rule fails too.
func TestLockIPv6(t *testing.T) {
	routes := routeLines("192.168.64.3")
	t.Run("sysctl cannot be written, so the rule", func(t *testing.T) {
		r := newLockRig(t)
		// A directory cannot be written as a file.
		p := filepath.Join(r.proc, "sys/net/ipv6/conf/all/disable_ipv6")
		_ = os.Remove(p)
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		r.setRoutes(routes...)
		r.install("exit 0")
		lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...)
		if code != 0 {
			t.Fatalf("exit %d: %q", code, lines)
		}
		if lines[2] != "ip [-6] [rule] [add] [pref] [1] [unreachable]" {
			t.Errorf("the rule is not the third call, after the routes: %q", lines)
		}
	})
	t.Run("rule fails too", func(t *testing.T) {
		r := newLockRig(t)
		p := filepath.Join(r.proc, "sys/net/ipv6/conf/all/disable_ipv6")
		_ = os.Remove(p)
		_ = os.Mkdir(p, 0o755)
		r.failIP = `"-6 rule add pref 1 unreachable"`
		r.setRoutes(routes...)
		r.install("exit 0")
		lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...)
		if code == 0 {
			t.Errorf("IPv6 could not be turned off and the script went on: %q", lines)
		}
		for _, l := range lines {
			if strings.HasPrefix(l, "setpriv") {
				t.Errorf("setpriv ran: %q", lines)
			}
		}
	})
	t.Run("a sysctl that does not hold the value", func(t *testing.T) {
		r := newLockRig(t)
		// The file takes the write but reads back something else.
		p := filepath.Join(r.proc, "sys/net/ipv6/conf/all/disable_ipv6")
		_ = os.Remove(p)
		if err := os.Symlink("/dev/null", p); err != nil {
			t.Fatal(err)
		}
		r.setRoutes(routes...)
		r.install("exit 0")
		lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...)
		if code != 0 {
			t.Fatalf("exit %d: %q", code, lines)
		}
		if lines[2] != "ip [-6] [rule] [add] [pref] [1] [unreachable]" {
			t.Errorf("a value that did not read back was trusted: %q", lines)
		}
	})
	t.Run("no IPv6 in the kernel", func(t *testing.T) {
		r := newLockRig(t)
		if err := os.RemoveAll(filepath.Join(r.proc, "sys/net/ipv6")); err != nil {
			t.Fatal(err)
		}
		r.setRoutes(routes...)
		r.install("exit 0")
		lines, code := r.run(cleanEnv(), baseArgs("192.168.64.3")...)
		if code != 0 {
			t.Fatalf("exit %d: %q", code, lines)
		}
		for _, l := range lines {
			if strings.Contains(l, "-6") {
				t.Errorf("a call for IPv6 with none in the kernel: %q", lines)
			}
		}
	})
}

// A tcp entry on a port below 1024 needs its forwarder to listen there. The forwarder is
// coder, so with --low-ports it keeps NET_BIND_SERVICE in every set, and it alone: the agent's
// drop is the same as ever. The lock writes no sysctl, which Apple's runtime would refuse
// (/proc/sys is read only there: a person's run of scripts/verify.sh apple).
func TestLockLowPorts(t *testing.T) {
	r := newLockRig(t)
	// The sysctl holds something that is not 0, and is not there at all in the second run.
	port := filepath.Join(r.proc, "sys/net/ipv4/ip_unprivileged_port_start")
	r.write(port, "1024\n")
	r.setRoutes(routeLines("192.168.64.3")...)
	r.install("exit 0")
	args := append([]string{
		"--low-ports", "--tcp-ip", "10.20.0.15", "--forward-proxy", "192.168.64.3:7001", "--bind", "10.20.0.15:443=1",
	}, baseArgs("192.168.64.3")...)
	const keep = `[--inh-caps=-all,+net_bind_service] [--ambient-caps=-all,+net_bind_service] [--bounding-set=-all,+net_bind_service]`
	wantFwd := "setpriv [--reuid] [coder] [--regid] [coder] [--init-groups] " + keep + " [--no-new-privs] [--] [/usr/local/bin/ccodolo-agent] [forward] [--proxy] [192.168.64.3:7001] [--lifeline] [127.0.0.1:7000] [--wait] [30s] [10.20.0.15:443=1]"
	check := func(lines []string, code int) {
		t.Helper()
		if code != 0 {
			t.Fatalf("exit %d: %q", code, lines)
		}
		fwd, agent := 0, 0
		for _, l := range lines {
			switch {
			case l == wantFwd:
				fwd++
			case strings.HasPrefix(l, "setpriv "+dropArgs+" [") && strings.HasSuffix(l, finalCmdArg):
				agent++
			case strings.HasPrefix(l, "setpriv "):
				t.Errorf("a setpriv that is neither the forwarder's nor the agent's: %q", l)
			}
		}
		if fwd != 1 || agent != 1 {
			t.Errorf("%d forwarders with the capability and %d agents with nothing, want one of each: %q", fwd, agent, lines)
		}
	}
	lines, code := r.run(cleanEnv(), args...)
	check(lines, code)
	if got, _ := os.ReadFile(port); string(got) != "1024\n" {
		t.Errorf("the lock wrote ip_unprivileged_port_start: %q", got)
	}

	r2 := newLockRig(t)
	if err := os.RemoveAll(filepath.Join(r2.proc, "sys/net/ipv4")); err != nil {
		t.Fatal(err)
	}
	r2.setRoutes(routeLines("192.168.64.3")...)
	r2.install("exit 0")
	lines, code = r2.run(cleanEnv(), args...)
	check(lines, code)
}

// Nothing in the environment changes what runs as root. The script reads no
// variable for its inputs, finds its tools by a PATH of its own, and runs each
// with an empty environment.
func TestLockIgnoresTheEnvironment(t *testing.T) {
	evil := t.TempDir()
	marker := filepath.Join(evil, "ran")
	for _, tool := range []string{"ip", "setpriv", "env", "sh", "sleep"} {
		if err := os.WriteFile(filepath.Join(evil, tool), []byte("#!/bin/sh\necho "+tool+" >> "+marker+"\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk := func() *lockRig {
		r := newLockRig(t)
		r.setRoutes(routeLines("192.168.64.3")...)
		r.install("exit 0")
		return r
	}
	clean, code := mk().run(cleanEnv(), baseArgs("192.168.64.3")...)
	if code != 0 {
		t.Fatalf("clean run: exit %d %q", code, clean)
	}
	hostile := append(cleanEnv(),
		"PATH="+evil+":/agent/bin:/usr/bin:/bin",
		"TOOLPATH="+evil, "PROC="+evil, "IP="+filepath.Join(evil, "ip"), "SETPRIV="+filepath.Join(evil, "setpriv"),
		"ENVBIN="+filepath.Join(evil, "env"), "SH="+filepath.Join(evil, "sh"), "LD_PRELOAD=/nonexistent.so",
		"ENV="+filepath.Join(evil, "ip"), "BASH_ENV="+filepath.Join(evil, "ip"), "IFS=.",
		"CCODOLO_SIDECARS=9.9.9.9", "CCODOLO_LOCK_SIDECARS=9.9.9.9", "CCODOLO_LIFELINE=9.9.9.9:7000",
		"HOME=/root", "USER=root", "sidecars=9.9.9.9", "nsidecars=0", "count=0", "workdir=/etc", "tcpips=6.6.6.6",
	)
	got, code := mk().run(hostile, baseArgs("192.168.64.3")...)
	if code != 0 {
		t.Fatalf("hostile run: exit %d %q", code, got)
	}
	if len(got) != len(clean) {
		t.Fatalf("calls differ:\n%q\nvs\n%q", got, clean)
	}
	for i := range got {
		if i == len(got)-1 {
			// The command's own environment: coder's, and the agent's PATH.
			if !strings.HasSuffix(got[i], "HOME=[/home/coder] USER=[coder] LD=[]") {
				t.Errorf("the command's environment: %q", got[i])
			}
			continue
		}
		if got[i] != clean[i] {
			t.Errorf("call %d differs under a hostile environment:\n%q\nvs\n%q", i, got[i], clean[i])
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a program from the environment's PATH ran")
	}
}

// The script reads no variable of ccodolo's, and holds each of the two build
// time lines once.
func TestLockTakesNoInputFromTheEnvironment(t *testing.T) {
	src, err := Scripts.ReadFile("scripts/lock.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, bad := range []string{"CCODOLO_", "printenv", "getenv"} {
		if strings.Contains(s, bad) {
			t.Errorf("lock.sh mentions %q", bad)
		}
	}
	for _, want := range []string{"set -eu", "set -f", "--no-new-privs", "--bounding-set=-all", "--ambient-caps=-all", "--inh-caps=-all", "--init-groups", "rule add pref 1 unreachable"} {
		if !strings.Contains(s, want) {
			t.Errorf("lock.sh lacks %q", want)
		}
	}
}

func TestLockSyntax(t *testing.T) {
	r := newLockRig(t)
	r.install("exit 0")
	for _, shell := range []string{"sh", "dash", "bash"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		args := []string{"-n", r.script}
		if shell == "bash" {
			args = []string{"--posix", "-n", r.script}
		}
		if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
			t.Errorf("%s -n: %v\n%s", shell, err, out)
		}
	}
	// ShellCheck, when it is there. It is not needed to run the tests.
	if sc, err := exec.LookPath("shellcheck"); err == nil {
		if out, err := exec.Command(sc, "-s", "sh", filepath.Join(".", "scripts", "lock.sh")).CombinedOutput(); err != nil {
			t.Errorf("shellcheck: %v\n%s", err, out)
		}
	}
}
