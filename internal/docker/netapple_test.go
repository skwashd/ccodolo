package docker

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// These tests cover the launch of [network] on Apple's runtime against fakeApple.
// None of it has run on a Mac. The stop in cmd/network.go stays until
// scripts/verify.sh apple has.

func startApple(t *testing.T, spec NetSessionSpec) (*fakeApple, *NetSession) {
	t.Helper()
	f := newFakeApple()
	s, err := f.backend().StartNetwork(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return f, s
}

const (
	appleOut = "ccodolosc-net-a1b2c3d4"
	appleIn  = "ccodolosc-net-a1b2c3d4-in"
)

func TestAppleStartNetworkOrderAndArgv(t *testing.T) {
	f, s := startApple(t, netSpec(t, nil))
	want := []string{
		"network create --label ccodolo.role=network --label ccodolo.session=a1b2c3d4 " + appleOut,
		"network create --internal --label ccodolo.role=network --label ccodolo.session=a1b2c3d4 " + appleIn,
		"network inspect " + appleIn,
		"network inspect " + appleOut,
		// The outside network is first: it gets the default route.
		"run -d --rm --name ccodolosc-proxy-a1b2c3d4 --network " + appleOut + " --network " + appleIn +
			" --label ccodolo.role=proxy --label ccodolo.session=a1b2c3d4 --cap-drop ALL --cap-add NET_BIND_SERVICE --memory 4341m" +
			" -v /home/u/.ccodolo/projects/p/sidecar/logs:/var/log/ccodolo docker.io/skwashd/ccodolo-proxy:v1 -log-dir /var/log/ccodolo -session a1b2c3d4",
		"inspect ccodolosc-proxy-a1b2c3d4",
		"inspect ccodolosc-proxy-a1b2c3d4",
		"exec -i ccodolosc-proxy-a1b2c3d4 /usr/local/bin/ccodolo-proxy load",
		"network inspect " + appleIn,
		"network inspect " + appleOut,
	}
	if got := f.argvs(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The addresses are what the runtime gave: the first container of each network is at .2.
	if s.ProxyOutside != "192.168.65.2" || s.ProxyInside != "192.168.66.2" {
		t.Errorf("addresses = %s, %s", s.ProxyOutside, s.ProxyInside)
	}
	// The agent's first address is the Mac's, which is what the lock has to cut off.
	if s.First.String() != "192.168.66.1" || s.Subnet.String() != "192.168.66.0/24" {
		t.Errorf("first, subnet = %s, %s", s.First, s.Subnet)
	}
	if !reflect.DeepEqual(s.Lock, &LockSpec{Sidecars: []string{"192.168.66.2"}}) {
		t.Errorf("lock = %+v", s.Lock)
	}
}

// Nothing in the Apple path is a flag or a call that Apple's CLI lacks: the fake
// refuses an option that the reference does not list, and `network connect`.
func TestAppleCallsUseOnlyWhatAppleHas(t *testing.T) {
	spec := withGit(t, withHolder(t, netSpec(t, nil)))
	spec.Ports = []PortMap{{Host: 3000, Container: 3000}, {Host: 8081, Container: 8080}}
	f, _ := startApple(t, spec)
	for _, a := range f.argvs() {
		for _, bad := range []string{"connect", "--ip", "--sysctl", "--security-opt", "--pids-limit", "--read-only", "--tmpfs", "--mount", "--subnet", "--ipv6", "isolated", "gateway_mode", "--user"} {
			if strings.Contains(" "+a+" ", " "+bad+" ") || (bad == "gateway_mode" && strings.Contains(a, bad)) {
				t.Errorf("%q has %q, which Apple's runtime does not take here", a, bad)
			}
		}
	}
	for _, c := range f.calls {
		if c.Args[0] == "network" && c.Args[1] != "create" && c.Args[1] != "inspect" && c.Args[1] != "delete" {
			t.Errorf("network %s is not a command that ccodolo uses on Apple", c.Args[1])
		}
	}
}

func TestAppleProxyPublishesPortsAndOpensLowPorts(t *testing.T) {
	spec := netSpec(t, nil)
	spec.Ports = []PortMap{{Host: 3000, Container: 3000}, {Host: 8081, Container: 8080}}
	f, _ := startApple(t, spec)
	proxy := f.argvs()[4]
	for _, want := range []string{"--publish 127.0.0.1:3000:3000", "--publish 127.0.0.1:8081:8080", "--cap-add NET_BIND_SERVICE", "--cap-drop ALL"} {
		if !strings.Contains(proxy, want) {
			t.Errorf("proxy argv lacks %q: %s", want, proxy)
		}
	}
	if !strings.Contains(proxy, "--network "+appleOut+" --network "+appleIn+" ") {
		t.Errorf("the outside network is not first: %s", proxy)
	}
}

func TestAppleGatewayIsOnBothNetworksAndTheLockHasBoth(t *testing.T) {
	f, s := startApple(t, withGit(t, netSpec(t, nil)))
	var gw string
	for _, a := range f.argvs() {
		if strings.HasPrefix(a, "run -d --rm --name ccodolosc-git-") {
			gw = a
		}
	}
	if !strings.Contains(gw, "--network "+appleOut+" --network "+appleIn+" ") {
		t.Errorf("gateway argv = %s", gw)
	}
	if strings.Contains(gw, "--cap-add") {
		t.Errorf("the gateway was given a capability: %s", gw)
	}
	if want := []string{s.ProxyInside, s.GatewayInside}; !reflect.DeepEqual(s.Lock.Sidecars, want) {
		t.Errorf("lock sidecars = %v, want %v", s.Lock.Sidecars, want)
	}
	if s.GatewayInside != "192.168.66.3" || s.GitReply.HostKey == "" {
		t.Errorf("gateway = %q, reply %+v", s.GatewayInside, s.GitReply)
	}
}

// A tcp entry rides the lock: the IP addresses go on lo, and the forwarder runs in the
// agent's container. There is no holder, and no container that adds addresses.
func TestAppleTCPEntriesRideTheLock(t *testing.T) {
	f, s := startApple(t, withHolder(t, netSpec(t, nil)))
	want := &LockSpec{
		Sidecars: []string{"192.168.66.2"}, TCPIPs: []string{"10.20.0.15"},
		Binds: []string{"127.0.1.1:5432=1", "10.20.0.15:5432=2"}, ForwardProxy: "192.168.66.2:7001",
	}
	if !reflect.DeepEqual(s.Lock, want) {
		t.Errorf("lock = %+v, want %+v", s.Lock, want)
	}
	for _, a := range f.argvs() {
		if strings.Contains(a, "hold-") || strings.Contains(a, "addr-") {
			t.Errorf("a holder or address container was started on Apple: %s", a)
		}
	}
	if s.Holder != "" {
		t.Error("a holder is named")
	}
	// A port below 1024 needs the forwarder to have NET_BIND_SERVICE, so the container gets
	// it, and gets it for nothing else.
	low := LockSpec{Binds: []string{"127.0.1.1:443=1"}, ForwardProxy: "10.0.0.2:7001"}
	if !low.lowPorts() || (LockSpec{Binds: []string{"127.0.1.1:5432=1"}}).lowPorts() {
		t.Error("lowPorts is wrong")
	}
	base := "--user root --cap-add NET_ADMIN --cap-add SETUID --cap-add SETGID --cap-add SETPCAP"
	if got := strings.Join(lockContainerArgs(false), " "); got != base+" --entrypoint /etc/ccodolo/lock.sh" {
		t.Errorf("without a low port: %s", got)
	}
	if got := strings.Join(lockContainerArgs(true), " "); got != base+" --cap-add NET_BIND_SERVICE --entrypoint /etc/ccodolo/lock.sh" {
		t.Errorf("with a low port: %s", got)
	}
	if got := strings.Join((&NetSession{Lock: &low}).LockContainerArgs(), " "); !strings.Contains(got, "--cap-add NET_BIND_SERVICE") {
		t.Errorf("a session with a low port: %s", got)
	}
	if got := strings.Join((&NetSession{}).LockContainerArgs(), " "); strings.Contains(got, "NET_BIND_SERVICE") {
		t.Errorf("a session with no lock: %s", got)
	}
}

func TestLockSpecArgs(t *testing.T) {
	l := LockSpec{
		Sidecars: []string{"192.168.66.2", "192.168.66.3"}, TCPIPs: []string{"10.20.0.15"},
		Binds: []string{"127.0.1.1:443=1", "10.20.0.15:5432=2"}, ForwardProxy: "192.168.66.2:7001",
	}
	got := l.args("/workspace/p/wd", []string{"/usr/local/bin/ccodolo-startup", "claude", "--flag"})
	want := []string{
		"--sidecar", "192.168.66.2", "--sidecar", "192.168.66.3", "--tcp-ip", "10.20.0.15", "--low-ports",
		"--forward-proxy", "192.168.66.2:7001", "--bind", "127.0.1.1:443=1", "--bind", "10.20.0.15:5432=2",
		"--workdir", "/workspace/p/wd", "--", "/usr/local/bin/ccodolo-startup", "claude", "--flag",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args =\n%q\nwant\n%q", got, want)
	}
	got = LockSpec{Sidecars: []string{"192.168.66.2"}}.args("/w", []string{"/c"})
	if want := []string{"--sidecar", "192.168.66.2", "--workdir", "/w", "--", "/c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q", got)
	}
}

// The read back of each network: the agent's must be host only, the other nat,
// and both need a subnet and a gateway. Anything else stops the launch and removes
// everything.
func TestAppleNetworksAreReadBack(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(f *fakeApple)
		want string
	}{
		"the agent's network is not host only": {func(f *fakeApple) { f.modeOf = map[string]string{appleIn: "nat"} }, "the mode is \"nat\" and it must be hostOnly"},
		"the outside network is host only":     {func(f *fakeApple) { f.modeOf = map[string]string{appleOut: "hostOnly"} }, "the mode is \"hostOnly\" and it must be nat"},
		"no gateway":                           {func(f *fakeApple) { f.noGateway = true }, "no IPv4 subnet or gateway"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeApple()
			tc.set(f)
			_, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if left := f.left(); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
			for _, a := range f.argvs() {
				if strings.HasPrefix(a, "run ") {
					t.Errorf("a container was started on a network that was refused: %s", a)
				}
			}
		})
	}
	// The hostOnly word is matched without regard to case.
	if err := (appleNet{Name: "n", Mode: "hostonly", Subnet: mustPrefix("10.0.0.0/24"), Gateway: mustAddr("10.0.0.1")}).check("n", "hostOnly"); err != nil {
		t.Error(err)
	}
}

// A sidecar that has the Mac's address, or a tcp entry's, makes the lock cut off or
// shadow the wrong thing.
func TestAppleRefusesAnAddressThatClashes(t *testing.T) {
	f := newFakeApple()
	f.proxyAtGateway = true
	if _, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil)); err == nil || !strings.Contains(err.Error(), "the Mac's address") {
		t.Errorf("err = %v", err)
	}
	if left := f.left(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	// The lock refuses a sidecar at an address that a tcp entry lists, whatever else was checked.
	s := &NetSession{First: mustAddr("192.168.66.1"), ProxyInside: "192.168.66.2"}
	if _, err := s.lockSpecFrom(NetSessionSpec{TCPIPs: []netip.Addr{mustAddr("192.168.66.2")}}); err == nil || !strings.Contains(err.Error(), "A sidecar's address cannot be listed") {
		t.Errorf("err = %v", err)
	}
}

// A tcp IP address that could not work on this runtime is refused before any sidecar starts:
// the Mac's address on the agent's network, and any address inside the subnet of the
// agent's network or of the outside network, which the runtime chooses. One elsewhere is not.
func TestAppleRefusesATCPAddressThatWouldNotWork(t *testing.T) {
	for name, tc := range map[string]struct {
		ip   string
		want string // "" means accepted
	}{
		"the Mac's own address":            {"192.168.66.1", "is the Mac's address on the agent's network"},
		"another address of the subnet":    {"192.168.66.77", "inside 192.168.66.0/24, the subnet that Apple's runtime chose for the agent's network"},
		"a sidecar's address":              {"192.168.66.2", "inside 192.168.66.0/24"},
		"the outside network's gateway":    {"192.168.65.1", "the proxy's outside network"},
		"an address of the outside subnet": {"192.168.65.9", "inside 192.168.65.0/24, the subnet that Apple's runtime chose for the proxy's outside network"},
		"an address elsewhere":             {"10.20.0.15", ""},
		"a public address":                 {"203.0.113.7", ""},
	} {
		t.Run(name, func(t *testing.T) {
			spec := withHolder(t, netSpec(t, nil))
			spec.TCPIPs = []netip.Addr{mustAddr(tc.ip)}
			spec.Layout.Addresses = []string{tc.ip}
			f := newFakeApple()
			_, err := f.backend().StartNetwork(context.Background(), spec)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if left := f.left(); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
			for _, a := range f.argvs() {
				if strings.HasPrefix(a, "run ") {
					t.Errorf("a sidecar was started for an address that was refused: %s", a)
				}
			}
		})
	}
}

// A tcp entry holds the lifeline of its forwarder, so the agent's hold waits for the forwarder
// to listen before it starts the agent, and the forwarder ends with the container. Without a
// tcp entry there is nothing to wait for.
func TestAppleTheForwardersLifelineIsHeld(t *testing.T) {
	_, s := startApple(t, withHolder(t, netSpec(t, nil)))
	env := strings.Join(s.RunExtras(testToken).Env, "\n")
	if !strings.Contains(env, "CCODOLO_LIFELINE="+s.ProxyInside+":7000 127.0.0.1:7000\n") {
		t.Errorf("the lifeline list lacks the forwarder's: %s", env)
	}
	_, s = startApple(t, netSpec(t, nil))
	if env := strings.Join(s.RunExtras(testToken).Env, "\n"); strings.Contains(env, "127.0.0.1:7000") {
		t.Errorf("a lifeline for a forwarder that does not exist: %s", env)
	}
}

// The container says that every exec goes through the lock, with the workspace it starts in.
func TestAppleAgentIsLabelledForExec(t *testing.T) {
	_, s := startApple(t, netSpec(t, nil))
	got, err := appleAgentArgv(t, &config.Config{Agent: "claude"}, s.RunExtras(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, " --label ccodolo.lock=/workspace/p/wd ") {
		t.Errorf("no lock label: %s", got)
	}
	// Without the lock there is no label, so exec is as it was.
	f := newFakeCLI(RuntimeApple)
	gs, err := f.backend().StartGit(context.Background(), gitSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := appleAgentArgv(t, &config.Config{Agent: "claude"}, gs.RunExtras(testToken), nil); strings.Contains(got, "ccodolo.lock") {
		t.Errorf("a lock label without the lock: %s", got)
	}
}

func TestAppleTheCAKeyIsOnlyOnStandardInput(t *testing.T) {
	f, _ := startApple(t, withGit(t, withHolder(t, netSpec(t, nil))))
	loads := 0
	for i, c := range f.calls {
		hasKey := strings.Contains(string(f.stdins[i]), "CAKEYCAKEY")
		isLoad := c.Args[0] == "exec" && strings.Contains(strings.Join(c.Args, " "), "ccodolo-proxy")
		if hasKey != isLoad {
			t.Errorf("call %d (%v): key on stdin = %v, want %v", i, c.Args, hasKey, isLoad)
		}
		if isLoad {
			loads++
		}
		for _, a := range c.Args {
			if strings.Contains(a, "CAKEY") || strings.Contains(a, testToken) {
				t.Errorf("a secret is in argv of call %d: %v", i, c.Args)
			}
		}
		if len(c.Env) != 0 {
			t.Errorf("call %d has an environment: %v", i, c.Env)
		}
	}
	if loads != 1 {
		t.Errorf("proxy loads = %d", loads)
	}
}

func TestAppleEveryStepThatFailsCleansUp(t *testing.T) {
	for name, build := range map[string]func(*testing.T) NetSessionSpec{
		"network":         func(t *testing.T) NetSessionSpec { return netSpec(t, nil) },
		"network and git": func(t *testing.T) NetSessionSpec { return withGit(t, netSpec(t, nil)) },
		"all three":       func(t *testing.T) NetSessionSpec { return withGit(t, withHolder(t, netSpec(t, nil))) },
	} {
		t.Run(name, func(t *testing.T) {
			clean := newFakeApple()
			if _, err := clean.backend().StartNetwork(context.Background(), build(t)); err != nil {
				t.Fatal(err)
			}
			total := len(clean.calls)
			if total < 9 {
				t.Fatalf("only %d calls in a good launch", total)
			}
			for step := 1; step <= total; step++ {
				t.Run("fails#"+strconv.Itoa(step), func(t *testing.T) {
					f := newFakeApple()
					f.failFrom = step
					if _, err := f.backend().StartNetwork(context.Background(), build(t)); err == nil {
						t.Fatal("the launch went on after a failure")
					}
					if left := f.left(); len(left) != 0 {
						t.Errorf("left behind after call %d failed (%v): %v", step, clean.calls[step-1].Args, left)
					}
				})
				t.Run("Ctrl+C#"+strconv.Itoa(step), func(t *testing.T) {
					f := newFakeApple()
					ctx, cancel := context.WithCancel(context.Background())
					f.cancel, f.cancelAt = cancel, step
					_, err := f.backend().StartNetwork(ctx, build(t))
					if err == nil || !errors.Is(err, context.Canceled) {
						t.Fatalf("err = %v", err)
					}
					if left := f.left(); len(left) != 0 {
						t.Errorf("left behind after Ctrl+C at call %d: %v", step, left)
					}
				})
			}
		})
	}
}

func TestAppleStopRemovesEverythingOnce(t *testing.T) {
	f, s := startApple(t, withGit(t, netSpec(t, nil)))
	before := len(f.calls)
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if left := f.left(); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	n := len(f.calls)
	if err := s.Stop(); err != nil || len(f.calls) != n {
		t.Errorf("a second Stop made %d calls and said %v", len(f.calls)-n, err)
	}
	// The sidecars go before the networks: a network with a container cannot be deleted.
	var firstNet, lastCtr int
	for i, a := range f.argvs()[before:n] {
		if strings.HasPrefix(a, "network delete") && firstNet == 0 {
			firstNet = i + 1
		}
		if strings.HasPrefix(a, "delete --force") {
			lastCtr = i + 1
		}
	}
	if firstNet == 0 || lastCtr == 0 || lastCtr > firstNet {
		t.Errorf("the networks were deleted before the containers: %v", f.argvs()[before:n])
	}
}

func TestAppleRunExtras(t *testing.T) {
	_, s := startApple(t, withGit(t, withHolder(t, netSpec(t, nil))))
	x := s.RunExtras(testToken)
	if x.Network != appleIn || x.DNS != s.ProxyInside || x.IP != "" || x.JoinContainer != "" || !x.NoPublish || x.Lock != s.Lock {
		t.Errorf("extras = %+v", x)
	}
	env := strings.Join(x.Env, "\n")
	for _, want := range []string{
		"CCODOLO_LIFELINE=" + s.ProxyInside + ":7000 " + s.GatewayInside + ":7000 127.0.0.1:7000\n",
		"CCODOLO_NET_PROOF=" + s.First.String() + "\n",
		"CCODOLO_GIT_GATEWAY=" + s.GatewayInside + ":2222\n",
	} {
		if !strings.Contains(env+"\n", want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	// There is no holder, but the forwarder of the tcp entries holds the lifeline on the loopback.
	if len(x.Secrets) != 1 || x.Secrets[0].Name != GitSessionVar || strings.Contains(env, testToken) {
		t.Errorf("secrets = %+v", x.Secrets)
	}
}

// --- the agent's argv ---

func appleAgentArgv(t *testing.T, cfg *config.Config, extras *RunExtras, extraArgs []string) (string, error) {
	t.Helper()
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "")
	t.Setenv("WT_SESSION", "")
	projectPath, workdir := t.TempDir(), t.TempDir()
	projectPath, _ = filepath.EvalSymlinks(projectPath)
	workdir, _ = filepath.EvalSymlinks(workdir)
	var names []string
	if extras != nil {
		names = secrets.Names(extras.Secrets)
	}
	args, err := runArgs(RuntimeApple, cfg, claudeMeta(t), "p", projectPath, workdir, "ccodolo-p-wd-202612271200", "/workspace/p/wd", "img", 2, names, extraArgs, extras)
	if err != nil {
		return "", err
	}
	s := strings.Join(args, " ")
	s = strings.ReplaceAll(s, projectPath, "$P")
	return goldenPaths(strings.ReplaceAll(s, workdir, "$W")), nil
}

func TestAppleAgentArgvGolden(t *testing.T) {
	_, s := startApple(t, withGit(t, withHolder(t, netSpec(t, nil))))
	x := s.RunExtras(testToken)
	cfg := &config.Config{Agent: "claude", Ports: []string{"3000"}}
	got, err := appleAgentArgv(t, cfg, x, []string{"--resume"})
	if err != nil {
		t.Fatal(err)
	}
	meta := claudeMeta(t)
	want := "run --rm -it --memory 4g --cpus 2 --cap-drop ALL" +
		" --user root --cap-add NET_ADMIN --cap-add SETUID --cap-add SETGID --cap-add SETPCAP --entrypoint /etc/ccodolo/lock.sh" +
		" --name ccodolo-p-wd-202612271200 --label ccodolo.project=p --label ccodolo.workdir=$W --label ccodolo.agent=claude --label ccodolo.tmux=1 --label ccodolo.lock=/workspace/p/wd" +
		" --network " + appleIn + " --dns 192.168.66.2 -w /" +
		" -v $W:/workspace/p/wd -v $P/commandhistory:/commandhistory -v $P/common:/home/coder/project -v $P/.claude:/home/coder/.claude" +
		" -e CCODOLO_LIFELINE=192.168.66.2:7000 192.168.66.3:7000 127.0.0.1:7000 -e CCODOLO_NET_PROOF=192.168.66.1" +
		" -e CCODOLO_NET_PROOF_TARGETS=1.1.1.1:443 8.8.8.8:443 9.9.9.9:443" +
		" -e CCODOLO_GIT_GATEWAY=192.168.66.3:2222 -e CCODOLO_GIT_HOST=ssh-ed25519 AAAAgatewayhostkey -e CCODOLO_GIT_SESSION -e TERM=xterm-256color" +
		" img --sidecar 192.168.66.2 --sidecar 192.168.66.3 --tcp-ip 10.20.0.15" +
		" --forward-proxy 192.168.66.2:7001 --bind 127.0.1.1:5432=1 --bind 10.20.0.15:5432=2" +
		" --workdir /workspace/p/wd -- /usr/local/bin/ccodolo-startup " + strings.Join(meta.Entrypoint, " ") + " --resume"
	if got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	// The agent publishes nothing, has no --ip, and no Docker only flag.
	for _, bad := range []string{"--publish", "--ip", "--security-opt", "--pids-limit", "--mount", "container:", "--detach-keys"} {
		if strings.Contains(" "+got+" ", " "+bad) {
			t.Errorf("the agent's argv has %s", bad)
		}
	}
	// The only things after the image are the lock's own arguments and the command.
	if i := strings.Index(got, " img "); i < 0 || !strings.HasPrefix(got[i+5:], "--sidecar ") {
		t.Error("the lock's arguments do not follow the image")
	}
}

// Everything that could change what the lock runs as root comes from arguments, which
// come after the image and which no -e can reach. A hostile name is refused before any
// argument is built, wherever it comes from.
func TestAppleLockRefusesVariablesThatChangeHowRootStarts(t *testing.T) {
	_, s := startApple(t, netSpec(t, nil))
	for _, name := range []string{"LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "GLIBC_TUNABLES", "BASH_ENV", "ENV", "IFS", "GCONV_PATH", "HOSTALIASES", "SHELLOPTS"} {
		for where, cfg := range map[string]*config.Config{
			"environment":      {Agent: "claude", Environment: map[string]string{name: "x"}},
			"passthrough_vars": {Agent: "claude", PassthroughVars: []string{name}},
		} {
			t.Run(name+" in "+where, func(t *testing.T) {
				if _, err := appleAgentArgv(t, cfg, s.RunExtras(testToken), nil); err == nil || !strings.Contains(err.Error(), name) {
					t.Errorf("err = %v", err)
				}
			})
		}
		t.Run(name+" as a secret", func(t *testing.T) {
			x := s.RunExtras(testToken)
			x.Secrets = append(x.Secrets, secrets.Var{Name: name, Value: "v"})
			if _, err := appleAgentArgv(t, &config.Config{Agent: "claude"}, x, nil); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("err = %v", err)
			}
		})
	}
	// An ordinary name, and one that only looks like it, are fine.
	for _, ok := range []string{"HOME", "PATH", "NODE_OPTIONS", "LDAP_URL", "MY_LD_PRELOAD", "ENVIRONMENT"} {
		if lockUnsafeName(ok) {
			t.Errorf("%s was refused", ok)
		}
	}
	// No value is in the message.
	err := checkLockEnvironment([]string{"LD_PRELOAD"})
	if err == nil || strings.Contains(err.Error(), "=") {
		t.Errorf("err = %v", err)
	}
}

func TestAppleLockIsRefusedWhereItDoesNotBelong(t *testing.T) {
	_, s := startApple(t, netSpec(t, nil))
	cfg := &config.Config{Agent: "claude"}
	projectPath, workdir := t.TempDir(), t.TempDir()
	if _, err := runArgs(RuntimeDocker, cfg, claudeMeta(t), "p", projectPath, workdir, "n", "/workspace/p/wd", "img", 2, nil, nil, s.RunExtras(testToken)); err == nil {
		t.Error("Docker was given the route lock")
	}
	x := s.RunExtras(testToken)
	x.IP = "10.0.0.5"
	if _, err := runArgs(RuntimeApple, cfg, claudeMeta(t), "p", projectPath, workdir, "n", "/workspace/p/wd", "img", 2, nil, nil, x); err == nil {
		t.Error("an address was accepted on Apple's runtime, which has no --ip")
	}
	x = s.RunExtras(testToken)
	x.JoinContainer = "holder"
	if _, err := runArgs(RuntimeApple, cfg, claudeMeta(t), "p", projectPath, workdir, "n", "/workspace/p/wd", "img", 2, nil, nil, x); err == nil {
		t.Error("a shared network was accepted on Apple's runtime")
	}
}

// Without the lock, Apple's argv for a launch with [git] alone is unchanged: the
// agent is not root, there is no entrypoint, and the workdir is the project's.
func TestAppleGitAloneAgentIsNotLocked(t *testing.T) {
	f := newFakeCLI(RuntimeApple)
	s, err := f.backend().StartGit(context.Background(), gitSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := appleAgentArgv(t, &config.Config{Agent: "claude"}, s.RunExtras(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"--user", "--cap-add", "--entrypoint", "lock.sh", "-w /"} {
		if strings.Contains(" "+got+" ", " "+bad+" ") {
			t.Errorf("a launch with [git] alone has %q: %s", bad, got)
		}
	}
	if !slices.Contains(strings.Fields(got), "/workspace/p/wd") {
		t.Errorf("the workdir is not the project's: %s", got)
	}
}

func mustPrefix(s string) netip.Prefix { return netip.MustParsePrefix(s) }
func mustAddr(s string) netip.Addr     { return netip.MustParseAddr(s) }
