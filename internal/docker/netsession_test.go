package docker

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

const (
	testCAKey  = "-----BEGIN PRIVATE KEY-----\nCAKEYCAKEYCAKEYCAKEYCAKEY\n-----END PRIVATE KEY-----\n"
	testSubnet = "172.25.125.0/24" // what ChooseInsideSubnet gives "a1b2c3d4" next to 172.17.0.0/16
)

// netSpec is a launch with [network] and nothing else on. LoadProxy records what
// it was given, and builds a document that holds the CA key.
func netSpec(t *testing.T, loads *[][2]string) NetSessionSpec {
	t.Helper()
	return NetSessionSpec{
		ID: "a1b2c3d4", ProxyImage: "docker.io/skwashd/ccodolo-proxy:v1", LogDir: "/home/u/.ccodolo/projects/p/sidecar/logs",
		LoadProxy: func(inside, outside string) ([]byte, error) {
			if loads != nil {
				*loads = append(*loads, [2]string{inside, outside})
			}
			return proxywire.EncodeLoad(proxywire.LoadRequest{Project: "p", Policy: []byte(`{"version":1}`), InsideIP: inside, OutsideIP: outside, CACert: "CERT"}, []byte(testCAKey))
		},
	}
}

func withGit(t *testing.T, s NetSessionSpec) NetSessionSpec {
	s.GatewayImage = "docker.io/skwashd/ccodolo-git-gateway:v1"
	s.GitDoc = testDoc(t)
	return s
}

func withHolder(t *testing.T, s NetSessionSpec) NetSessionSpec {
	t.Helper()
	l, err := rawtcp.LayoutOf([]rawtcp.Entry{{Host: "primary.db.example.com", Port: 5432}, {Host: "10.20.0.15", Port: 5432, IP: true}})
	if err != nil {
		t.Fatal(err)
	}
	s.Layout = l
	s.TCPIPs = []netip.Addr{netip.MustParseAddr("10.20.0.15")}
	return s
}

func TestStartNetworkOrderAndArgv(t *testing.T) {
	f := newFakeDocker()
	var loads [][2]string
	spec := netSpec(t, &loads)
	spec.Ports = []PortMap{{Host: 3000, Container: 3000}, {Host: 8081, Container: 8080}}
	s, err := f.backend().StartNetwork(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, len(f.calls))
	for i, c := range f.calls {
		kinds[i] = f.kind(c.Args)
	}
	want := []string{
		"version", "network create", "network ls", "network inspect", "network inspect",
		"network create", "network inspect",
		"run ccodolosc-proxy-a1b2c3d4", "network connect", "container inspect", "container inspect",
		"exec", "network inspect",
	}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("calls:\n got %v\nwant %v", kinds, want)
	}

	argv := f.argvs()
	if argv[0] != "version --format {{.Server.Version}}" {
		t.Errorf("version call = %q", argv[0])
	}
	if got := argv[1]; got != "network create --label ccodolo.role=network --label ccodolo.session=a1b2c3d4 ccodolosc-net-a1b2c3d4" {
		t.Errorf("outside network = %q", got)
	}
	if got := argv[5]; got != "network create --internal --subnet "+testSubnet+
		" -o com.docker.network.bridge.gateway_mode_ipv4=isolated -o com.docker.network.bridge.gateway_mode_ipv6=isolated --ipv6=false"+
		" --label ccodolo.role=network --label ccodolo.session=a1b2c3d4 ccodolosc-net-a1b2c3d4-in" {
		t.Errorf("inside network = %q", got)
	}
	wantProxy := []string{
		"run", "-d", "--rm", "--name", "ccodolosc-proxy-a1b2c3d4", "--network", "ccodolosc-net-a1b2c3d4",
		"--label", "ccodolo.role=proxy", "--label", "ccodolo.session=a1b2c3d4",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "4096",
		"--memory", "4341m", "--read-only", "--user", "65532:65532",
		"--sysctl", "net.ipv4.ip_unprivileged_port_start=0",
		"--publish", "127.0.0.1:3000:3000", "--publish", "127.0.0.1:8081:8080",
		"--tmpfs", "/run/ccodolo:rw,noexec,nosuid,uid=65532,gid=65532,mode=0700",
		"--mount", "type=bind,source=/home/u/.ccodolo/projects/p/sidecar/logs,target=/var/log/ccodolo",
		"docker.io/skwashd/ccodolo-proxy:v1", "-log-dir", "/var/log/ccodolo", "-session", "a1b2c3d4",
	}
	if !reflect.DeepEqual(f.call(7), wantProxy) {
		t.Errorf("proxy argv:\n got %v\nwant %v", f.call(7), wantProxy)
	}
	if got := f.call(8); !reflect.DeepEqual(got, []string{"network", "connect", "--ip", "172.25.125.2", "ccodolosc-net-a1b2c3d4-in", "ccodolosc-proxy-a1b2c3d4"}) {
		t.Errorf("connect = %v", got)
	}
	if got := f.call(11); !reflect.DeepEqual(got, []string{"exec", "-i", "ccodolosc-proxy-a1b2c3d4", "/usr/local/bin/ccodolo-proxy", "load"}) {
		t.Errorf("load = %v", got)
	}

	// The proxy's two addresses went into the settings.
	if len(loads) != 1 || loads[0][0] != "172.25.125.2" || !strings.HasPrefix(loads[0][1], "172.18.") {
		t.Errorf("LoadProxy got %v", loads)
	}
	if s.ProxyInside != "172.25.125.2" || s.First.String() != "172.25.125.1" || s.Subnet.String() != testSubnet {
		t.Errorf("session = %+v", s)
	}
	if !reflect.DeepEqual(s.ProxyReply.Warnings, []string{"a host is private"}) {
		t.Errorf("reply = %+v", s.ProxyReply)
	}
	if s.Gateway != "" || s.Holder != "" {
		t.Errorf("a gateway or holder was named: %+v", s)
	}
}

// The CA key is in the standard input of load, and nowhere else: not in an
// argument and not in the environment of any call.
func TestTheCAKeyIsOnlyOnStandardInput(t *testing.T) {
	f := newFakeDocker()
	if _, err := f.backend().StartNetwork(context.Background(), withGit(t, withHolder(t, netSpec(t, nil)))); err != nil {
		t.Fatal(err)
	}
	loads := 0
	for i, c := range f.calls {
		hasKey := strings.Contains(string(f.stdins[i]), "CAKEYCAKEY")
		isLoad := len(c.Args) > 0 && c.Args[0] == "exec" && strings.Contains(strings.Join(c.Args, " "), "ccodolo-proxy")
		if hasKey != isLoad {
			t.Errorf("call %d (%v): key on stdin = %v, want %v", i, c.Args, hasKey, isLoad)
		}
		if isLoad {
			loads++
		}
		for _, a := range c.Args {
			if strings.Contains(a, "CAKEY") || strings.Contains(a, "KEYKEY") || strings.Contains(a, testToken) {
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

func TestServerVersionCheck(t *testing.T) {
	for _, tc := range []struct {
		version string
		ok      bool
		want    string
	}{
		{"28.0.0", true, ""},
		{"28.0.1", true, ""},
		{"29.8.0", true, ""},
		{"29.10.1", true, ""},
		{"28.5.2-ce", true, ""},
		{"27.5.1", false, "27.5.1"},
		{"26.1.4", false, "26.1.4"},
		{"20.10.24", false, "20.10.24"},
		{"", false, "could not be read"},
		{"dev", false, "could not be read"},
		{"Podman 5.0", false, "could not be read"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			f := newFakeDocker()
			f.version = tc.version
			_, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
			if tc.ok != (err == nil) {
				t.Fatalf("err = %v", err)
			}
			if !tc.ok {
				if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "28.0") {
					t.Errorf("the error should name both versions: %v", err)
				}
				// Nothing was made.
				if len(f.calls) != 1 || len(f.left()) != 0 {
					t.Errorf("calls = %v, left = %v", f.argvs(), f.left())
				}
			}
		})
	}
}

func TestVersionCheckWhenTheServerCannotBeReached(t *testing.T) {
	b := Backend{Runtime: RuntimeDocker, Run: func(context.Context, Invocation) ([]byte, error) {
		return nil, &CLIError{What: "version", Err: errors.New("exit status 1"), Stderr: "Cannot connect to the Docker daemon"}
	}}
	if _, err := b.StartNetwork(context.Background(), netSpec(t, nil)); err == nil || !strings.Contains(err.Error(), "version") {
		t.Errorf("err = %v", err)
	}
}

// The network is read back, and a launch stops when it is not what was asked
// for, with everything removed. A plain internal network is never accepted.
func TestTheNetworkIsReadBack(t *testing.T) {
	for name, tc := range map[string]struct {
		alter func(n *fakeNet)
		want  string
	}{
		"not internal":                  {func(n *fakeNet) { n.internal = false }, "Internal is false"},
		"internal but not isolated":     {func(n *fakeNet) { delete(n.opts, optGatewayModeIPv4) }, "must be isolated"},
		"another gateway mode":          {func(n *fakeNet) { n.opts[optGatewayModeIPv4] = "nat" }, "must be isolated"},
		"IPv6 on and not isolated":      {func(n *fakeNet) { n.ipv6 = true; delete(n.opts, optGatewayModeIPv6) }, "EnableIPv6 is true"},
		"another driver":                {func(n *fakeNet) { n.driver = "overlay" }, "must be bridge"},
		"another subnet":                {func(n *fakeNet) { n.subnet = "10.9.9.0/24" }, "must be the one"},
		"only a plain internal network": {func(n *fakeNet) { n.opts = map[string]string{} }, "must be isolated"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeDocker()
			f.alter = tc.alter
			_, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if left := f.left(); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
			for _, a := range f.argvs() {
				if strings.HasPrefix(a, "run ") {
					t.Errorf("a container was started on a network that is not isolated: %s", a)
				}
			}
		})
	}
	// An IPv6 mode that is missing is fine when the network has no IPv6, and
	// the same network is accepted with it set.
	f := newFakeDocker()
	f.alter = func(n *fakeNet) { delete(n.opts, optGatewayModeIPv6) }
	if _, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil)); err != nil {
		t.Errorf("a network with no IPv6 and no IPv6 mode was refused: %v", err)
	}
}

func TestNothingMayHoldTheFirstAddress(t *testing.T) {
	f := newFakeDocker()
	f.putAtFirst = true
	_, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err == nil || !strings.Contains(err.Error(), "first address") {
		t.Fatalf("err = %v", err)
	}
	if left := f.left(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A failure at any call, and Ctrl+C at any call, removes every network, sidecar
// and holder made so far, in an order Docker accepts.
func TestEveryStepThatFailsCleansUp(t *testing.T) {
	for name, build := range map[string]func(*testing.T) NetSessionSpec{
		"network":         func(t *testing.T) NetSessionSpec { return netSpec(t, nil) },
		"network and git": func(t *testing.T) NetSessionSpec { return withGit(t, netSpec(t, nil)) },
		"network and tcp": func(t *testing.T) NetSessionSpec { return withHolder(t, netSpec(t, nil)) },
		"all three":       func(t *testing.T) NetSessionSpec { return withGit(t, withHolder(t, netSpec(t, nil))) },
	} {
		t.Run(name, func(t *testing.T) {
			clean := newFakeDocker()
			if _, err := clean.backend().StartNetwork(context.Background(), build(t)); err != nil {
				t.Fatal(err)
			}
			total := len(clean.calls)
			if total < 12 {
				t.Fatalf("only %d calls in a good launch", total)
			}
			for step := 1; step <= total; step++ {
				kind := clean.kind(clean.calls[step-1].Args)
				t.Run(kind+"#"+strconv.Itoa(step)+" fails", func(t *testing.T) {
					f := newFakeDocker()
					f.failFrom = step
					_, err := f.backend().StartNetwork(context.Background(), build(t))
					if err == nil {
						t.Fatal("the launch went on after a failure")
					}
					if left := f.left(); len(left) != 0 {
						t.Errorf("left behind after %q failed: %v", kind, left)
					}
				})
				t.Run(kind+"#"+strconv.Itoa(step)+" Ctrl+C", func(t *testing.T) {
					f := newFakeDocker()
					ctx, cancel := context.WithCancel(context.Background())
					f.cancel, f.cancelAt = cancel, step
					_, err := f.backend().StartNetwork(ctx, build(t))
					if err == nil {
						t.Fatal("the launch went on after Ctrl+C")
					}
					if !errors.Is(err, context.Canceled) {
						t.Errorf("err = %v", err)
					}
					if left := f.left(); len(left) != 0 {
						t.Errorf("left behind after Ctrl+C at %q: %v", kind, left)
					}
				})
			}
		})
	}
}
func TestStopIsIdempotentAndRemovesEverything(t *testing.T) {
	f := newFakeDocker()
	s, err := f.backend().StartNetwork(context.Background(), withGit(t, withHolder(t, netSpec(t, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.left()) != 7 { // two networks, proxy, gateway, holder... and the rest
		t.Logf("left after start: %v", f.left())
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	n := len(f.calls)
	if err := s.Stop(); err != nil || len(f.calls) != n {
		t.Errorf("a second Stop made %d calls and returned %v", len(f.calls)-n, err)
	}
	if left := f.left(); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// With [git] on as well, the gateway is on both networks, and the agent's lifeline
// list names both sidecars.
func TestBothSectionsPutTheGatewayOnBothNetworks(t *testing.T) {
	f := newFakeDocker()
	s, err := f.backend().StartNetwork(context.Background(), withGit(t, netSpec(t, nil)))
	if err != nil {
		t.Fatal(err)
	}
	gw := f.containers["ccodolosc-git-a1b2c3d4"]
	if gw == nil || gw.nets["ccodolosc-net-a1b2c3d4"] == "" || gw.nets["ccodolosc-net-a1b2c3d4-in"] == "" {
		t.Fatalf("the gateway is on %v", gw)
	}
	// It was started on the outside network, which is where the forge is.
	if flagValue(gw.args, "--network") != "ccodolosc-net-a1b2c3d4" {
		t.Errorf("gateway started on %q", flagValue(gw.args, "--network"))
	}
	x := s.RunExtras(testToken)
	var life string
	for _, e := range x.Env {
		if v, ok := strings.CutPrefix(e, "CCODOLO_LIFELINE="); ok {
			life = v
		}
	}
	if want := s.ProxyInside + ":7000 " + s.GatewayInside + ":7000"; life != want {
		t.Errorf("lifeline = %q, want %q", life, want)
	}
	if x.Network != s.Inside || x.DNS != s.ProxyInside || x.JoinContainer != "" || !x.NoPublish {
		t.Errorf("extras = %+v", x)
	}
	if len(x.Secrets) != 1 || x.Secrets[0].Name != GitSessionVar {
		t.Errorf("secrets = %+v", x.Secrets)
	}
	envText := strings.Join(x.Env, "\n")
	if !strings.Contains(envText, "CCODOLO_GIT_GATEWAY="+s.GatewayInside+":2222") || !strings.Contains(envText, "CCODOLO_GIT_HOST=ssh-ed25519 AAAAgatewayhostkey") || !strings.Contains(envText, "CCODOLO_NET_PROOF=172.25.125.1") {
		t.Errorf("env = %v", x.Env)
	}
	if strings.Contains(envText, testToken) {
		t.Error("the token is in the environment list")
	}
}

// With [network] alone the extras have one sidecar, no gateway variables, and
// no secret.
func TestNetworkAloneHasNoGitVariables(t *testing.T) {
	f := newFakeDocker()
	s, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	x := s.RunExtras(testToken)
	if len(x.Secrets) != 0 {
		t.Errorf("secrets = %+v", x.Secrets)
	}
	for _, e := range x.Env {
		if strings.HasPrefix(e, "CCODOLO_GIT_") {
			t.Errorf("git variable %q with no [git]", e)
		}
	}
}

func TestHolderOrderAndArgv(t *testing.T) {
	f := newFakeDocker()
	s, err := f.backend().StartNetwork(context.Background(), withHolder(t, netSpec(t, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range f.calls {
		k := f.kind(c.Args)
		if strings.HasPrefix(k, "run ") {
			order = append(order, k)
		}
	}
	want := []string{"run ccodolosc-proxy-a1b2c3d4", "run ccodolosc-hold-a1b2c3d4", "run ccodolosc-addr-a1b2c3d4"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	holder := f.containers["ccodolosc-hold-a1b2c3d4"]
	wantHolder := []string{
		"run", "-d", "--rm", "--name", "ccodolosc-hold-a1b2c3d4", "--network", "ccodolosc-net-a1b2c3d4-in", "--ip", "172.25.125.3",
		"--label", "ccodolo.role=holder", "--label", "ccodolo.session=a1b2c3d4",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "4096",
		"--memory", "64m", "--read-only", "--user", "65532:65532",
		"--sysctl", "net.ipv4.ip_unprivileged_port_start=0", "--dns", "172.25.125.2", "--entrypoint", "/ccodolo-agent",
		"docker.io/skwashd/ccodolo-proxy:v1",
		"forward", "--proxy", "172.25.125.2:7001", "--lifeline", "127.0.0.1:7000", "--wait", "30s",
		"127.0.1.1:5432=1", "10.20.0.15:5432=2",
	}
	if !reflect.DeepEqual(holder.args, wantHolder) {
		t.Errorf("holder argv:\n got %v\nwant %v", holder.args, wantHolder)
	}
	addr := f.containers["ccodolosc-addr-a1b2c3d4"]
	if addr != nil {
		t.Error("the container that adds addresses is still there")
	}
	var addrArgs []string
	for _, c := range f.calls {
		if f.kind(c.Args) == "run ccodolosc-addr-a1b2c3d4" {
			addrArgs = c.Args
		}
	}
	wantAddr := []string{
		"run", "--rm", "--name", "ccodolosc-addr-a1b2c3d4", "--network", "container:ccodolosc-hold-a1b2c3d4",
		"--label", "ccodolo.role=addr", "--label", "ccodolo.session=a1b2c3d4",
		"--user", "0:0", "--cap-drop", "ALL", "--cap-add", "NET_ADMIN", "--security-opt", "no-new-privileges",
		"--read-only", "--memory", "64m", "--pids-limit", "64",
		"--entrypoint", "/ccodolo-agent", "docker.io/skwashd/ccodolo-proxy:v1", "addr", "10.20.0.15",
	}
	if !reflect.DeepEqual(addrArgs, wantAddr) {
		t.Errorf("addr argv:\n got %v\nwant %v", addrArgs, wantAddr)
	}
	// NET_ADMIN is only ever on that one container.
	for _, c := range f.calls {
		if slices.Contains(c.Args, "NET_ADMIN") && f.kind(c.Args) != "run ccodolosc-addr-a1b2c3d4" {
			t.Errorf("NET_ADMIN on %v", c.Args)
		}
	}
	x := s.RunExtras(testToken)
	if x.JoinContainer != "ccodolosc-hold-a1b2c3d4" || x.Network != "" || x.DNS != "" || !x.NoPublish {
		t.Errorf("extras = %+v", x)
	}
	if !slices.Contains(x.Env, "CCODOLO_LIFELINE=172.25.125.2:7000 127.0.0.1:7000") {
		t.Errorf("env = %v", x.Env)
	}
}

// No address to add means no container to add them: names alone are on
// 127.0.1.0/24 already.
func TestNoIPEntryMeansNoAddressContainer(t *testing.T) {
	l, err := rawtcp.LayoutOf([]rawtcp.Entry{{Host: "primary.db.example.com", Port: 5432}})
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeDocker()
	spec := netSpec(t, nil)
	spec.Layout = l
	if _, err := f.backend().StartNetwork(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if strings.Contains(f.kind(c.Args), "addr") {
			t.Errorf("an address container was run: %v", c.Args)
		}
	}
	if f.containers["ccodolosc-hold-a1b2c3d4"] == nil {
		t.Error("no holder")
	}
}

// The restart policy: nothing restarts the proxy, and nothing moves the agent
// to another network. The session goes on with no web access.
func TestNothingRestartsOrReconnects(t *testing.T) {
	f := newFakeDocker()
	if _, err := f.backend().StartNetwork(context.Background(), withGit(t, withHolder(t, netSpec(t, nil)))); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		for _, a := range c.Args {
			if a == "--restart" || a == "restart" || a == "start" || a == "disconnect" {
				t.Errorf("%v could bring a sidecar back or move a container", c.Args)
			}
		}
	}
}

func TestStaleNetworksIncludeTheInsideNetwork(t *testing.T) {
	labels := map[string]string{LabelRole: RoleNetwork}
	nets := []netInfo{
		{Name: "ccodolosc-net-aaaa0001", Labels: labels, Created: cleanupNow.Add(-time.Hour)},
		{Name: "ccodolosc-net-aaaa0001-in", Labels: labels, Created: cleanupNow.Add(-time.Hour)},
		{Name: "ccodolosc-net-bbbb0002-in", Labels: labels, Created: cleanupNow.Add(-time.Hour), Containers: 1},
	}
	got := staleNetworks(nets, cleanupNow, StaleNetworkAge)
	if want := []string{"ccodolosc-net-aaaa0001", "ccodolosc-net-aaaa0001-in"}; !reflect.DeepEqual(got, want) {
		t.Errorf("stale = %v, want %v", got, want)
	}
}

// --- the findings of the review: a fake that is as strict as Docker ---

// A network made with no subnet takes one from Docker's default pools
// (https://docs.docker.com/engine/network/#subnet-allocation), which can be the
// one that was chosen for the agent. With the other pools full, the outside
// network is 172.25.0.0/16, and the agent's /24 must not be inside it.
func TestTheAgentsSubnetIsChosenAfterTheOutsideNetworkExists(t *testing.T) {
	f := newFakeDocker()
	f.others = []string{"172.17.0.0/16", "172.18.0.0/16", "172.19.0.0/16", "172.20.0.0/14", "172.24.0.0/16"}
	s, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	out := netip.MustParsePrefix(f.networks[s.Outside].subnet)
	if out.String() != "172.25.0.0/16" {
		t.Fatalf("the fake gave the outside network %s", out)
	}
	if out.Overlaps(s.Subnet) {
		t.Errorf("the agent's subnet %s is inside the outside network %s", s.Subnet, out)
	}
	// The outside network was made before the subnets were listed.
	kinds := []string{}
	for _, c := range f.calls {
		kinds = append(kinds, f.kind(c.Args))
	}
	if !slices.Equal(kinds[:3], []string{"version", "network create", "network ls"}) {
		t.Errorf("calls start %v", kinds[:3])
	}
}

// Another launch can take the chosen subnet in between: Docker refuses it, and the
// choice is made again, a bounded number of times.
func TestARefusedSubnetIsChosenAgain(t *testing.T) {
	f := newFakeDocker()
	f.raceOnce = true
	s, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	creates := 0
	for _, c := range f.calls {
		if f.kind(c.Args) == "network create" && slices.Contains(c.Args, "--internal") {
			creates++
		}
	}
	if creates != 2 || s.Subnet.String() == testSubnet {
		t.Errorf("creates = %d, subnet = %s", creates, s.Subnet)
	}

	g := newFakeDocker()
	g.raceAlways = true
	_, err = g.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err == nil || !strings.Contains(err.Error(), "Pool overlaps") {
		t.Fatalf("err = %v", err)
	}
	creates = 0
	for _, c := range g.calls {
		if slices.Contains(c.Args, "--internal") {
			creates++
		}
	}
	if creates != subnetAttempts {
		t.Errorf("tried %d times, want %d", creates, subnetAttempts)
	}
	if left := g.left(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	// An error that is not an overlap is not tried again.
	h := newFakeDocker()
	h.failFrom = 6 // the creation of the agent's network
	if _, err := h.backend().StartNetwork(context.Background(), netSpec(t, nil)); err == nil {
		t.Fatal("no error")
	}
	creates = 0
	for _, c := range h.calls {
		if slices.Contains(c.Args, "--internal") {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("a failure that is not an overlap was tried %d times", creates)
	}
}

// With a gateway, a holder and the proxy together, each has the address that
// ccodolo gave it, and the agent is given one too.
func TestEveryContainerOnTheInsideNetworkHasAFixedAddress(t *testing.T) {
	f := newFakeDocker()
	s, err := f.backend().StartNetwork(context.Background(), withGit(t, withHolder(t, netSpec(t, nil))))
	if err != nil {
		t.Fatal(err)
	}
	in := f.networks[s.Inside].members
	want := map[string]string{
		"ccodolosc-proxy-a1b2c3d4": "172.25.125.2", "ccodolosc-hold-a1b2c3d4": "172.25.125.3", "ccodolosc-git-a1b2c3d4": "172.25.125.4",
	}
	for name, ip := range want {
		if in[name] != ip {
			t.Errorf("%s has %q, want %s", name, in[name], ip)
		}
	}
	// And without a holder the agent has its own, which the extras carry.
	g := newFakeDocker()
	s2, err := g.backend().StartNetwork(context.Background(), withGit(t, netSpec(t, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if x := s2.RunExtras(testToken); x.IP != "172.25.125.5" {
		t.Errorf("agent ip = %q", x.IP)
	}
	for _, c := range g.calls {
		if f.kind(c.Args) == "network connect" && !slices.Contains(c.Args, "--ip") {
			t.Errorf("a connect with no fixed address: %v", c.Args)
		}
	}
}

// A listed tcp address that is also a public target of the proof is left out of
// the targets.
func TestProofTargetsAvoidTheListedAddresses(t *testing.T) {
	f := newFakeDocker()
	spec := netSpec(t, nil)
	spec.TCPIPs = []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8")}
	s, err := f.backend().StartNetwork(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.ProofTargets) < 2 || slices.Contains(s.ProofTargets, "1.1.1.1:443") || slices.Contains(s.ProofTargets, "8.8.8.8:443") {
		t.Errorf("targets = %v", s.ProofTargets)
	}
	env := strings.Join(s.RunExtras(testToken).Env, "\n")
	if !strings.Contains(env, "CCODOLO_NET_PROOF_TARGETS="+strings.Join(s.ProofTargets, " ")) {
		t.Errorf("env = %s", env)
	}
}

// `docker network inspect a b` exits non zero when one of them is gone, and
// another launch can end between the listing and the reading.
func TestANetworkThatVanishesWhileSubnetsAreListedIsSkipped(t *testing.T) {
	f := newFakeDocker()
	f.networks["ccodolosc-net-ffff0000"] = &fakeNet{name: "ccodolosc-net-ffff0000", driver: "bridge", subnet: "172.18.0.0/16", members: map[string]string{}, opts: map[string]string{}}
	f.dropAfterLs = "ccodolosc-net-ffff0000"
	if _, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil)); err != nil {
		t.Fatalf("a vanished network stopped the launch: %v", err)
	}
	// An error that is not "gone" is not swallowed.
	g := newFakeDocker()
	g.inspectErr = "Error response from daemon: permission denied"
	_, err := g.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("err = %v", err)
	}
	if left := g.left(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A server that turns IPv6 on for new bridge networks gets --ipv6=false and the
// launch goes on. One that turns it on whatever is asked stops the launch, with
// what was read.
func TestIPv6OnTheAgentsNetwork(t *testing.T) {
	f := newFakeDocker()
	f.ipv6 = "default"
	if _, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil)); err != nil {
		t.Fatalf("a server that defaults IPv6 on: %v", err)
	}
	if !slices.Contains(f.call(5), "--ipv6=false") {
		t.Errorf("the inside network was made with %v", f.call(5))
	}
	// Without the flag, the same server gives the network an IPv6 subnet, which the read back refuses.
	d := netDetail{Driver: "bridge", Internal: true, EnableIPv6: true,
		Options: map[string]string{optGatewayModeIPv4: "isolated", optGatewayModeIPv6: "isolated"},
		Subnets: []netip.Prefix{netip.MustParsePrefix(testSubnet), netip.MustParsePrefix("fd00:1::/64")}}
	if err := d.checkIsolated("n", netip.MustParsePrefix(testSubnet)); err == nil || !strings.Contains(err.Error(), "EnableIPv6 is true") {
		t.Errorf("err = %v", err)
	}

	g := newFakeDocker()
	g.ipv6 = "always"
	_, err := g.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err == nil || !strings.Contains(err.Error(), "EnableIPv6 is true although --ipv6=false was given") || !strings.Contains(err.Error(), "Docker made:") {
		t.Fatalf("err = %v", err)
	}
	if left := g.left(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A person who reads the failure on a real server needs what was read and what was
// expected, in one message.
func TestReadBackMessagesNameWhatWasReadAndWhatWasWanted(t *testing.T) {
	f := newFakeDocker()
	f.alter = func(n *fakeNet) { delete(n.opts, optGatewayModeIPv4) }
	_, err := f.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{"Asked for: driver bridge, internal, com.docker.network.bridge.gateway_mode_ipv4=isolated", "--ipv6=false",
		"Docker made: driver \"bridge\", internal true, EnableIPv6 false", "options map[", "The difference:"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("message lacks %q:\n%v", w, err)
		}
	}
	g := newFakeDocker()
	g.putAtFirst = true
	_, err = g.backend().StartNetwork(context.Background(), netSpec(t, nil))
	if err == nil || !strings.Contains(err.Error(), "intruder") || !strings.Contains(err.Error(), "Docker made:") {
		t.Errorf("err = %v", err)
	}
}

// The fake is as strict as Docker about it: a subnet inside a pool that Docker
// already gave to another network is refused, which is what the old order of
// steps (choose, then make the outside network) ran into.
func TestTheFakeRefusesASubnetInsideAnAllocatedPool(t *testing.T) {
	f := newFakeDocker()
	f.others = []string{"172.17.0.0/16", "172.18.0.0/16", "172.19.0.0/16", "172.20.0.0/14", "172.24.0.0/16"}
	ctx := context.Background()
	if _, err := f.run(ctx, Invocation{Args: networkCreateArgs(RuntimeDocker, "a1b2c3d4")}); err != nil {
		t.Fatal(err)
	}
	_, err := f.run(ctx, Invocation{Args: insideNetworkCreateArgs("a1b2c3d4", netip.MustParsePrefix(testSubnet))})
	if err == nil || !strings.Contains(err.Error(), "Pool overlaps with other one on this address space") {
		t.Errorf("err = %v", err)
	}
}

// The proxy's memory follows max_connections, and proxy_memory replaces the result, on
// both runtimes. With neither the argv is what it was (the tests above and in
// netapple_test.go hold the default of 4341m).
func TestProxyMemoryFollowsMaxConnectionsOnBothRuntimes(t *testing.T) {
	memory := func(argv []string) string {
		for _, a := range argv {
			if strings.HasPrefix(a, "run -d --rm --name ccodolosc-proxy-") || strings.HasPrefix(a, "run -d --name ccodolosc-proxy-") {
				fields := strings.Fields(a)
				if i := slices.Index(fields, "--memory"); i >= 0 {
					return fields[i+1]
				}
			}
		}
		return ""
	}
	for _, tc := range []struct {
		name        string
		conns       int
		proxyMemory string
		want        string
	}{
		{"neither", 0, "", "4341m"},
		{"16 connections", 16, "", "1461m"},
		{"32 connections", 32, "", "2421m"},
		{"the default written out", 64, "", "4341m"},
		{"proxy_memory replaces the formula", 16, "3g", "3g"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := netSpec(t, nil)
			spec.MaxConnections, spec.ProxyMemory = tc.conns, tc.proxyMemory
			f := newFakeDocker()
			if _, err := f.backend().StartNetwork(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			if got := memory(f.argvs()); got != tc.want {
				t.Errorf("docker: --memory %q, want %q", got, tc.want)
			}
			fa, _ := startApple(t, spec)
			if got := memory(fa.argvs()); got != tc.want {
				t.Errorf("apple: --memory %q, want %q", got, tc.want)
			}
		})
	}
}
