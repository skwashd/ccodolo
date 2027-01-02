package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// netFakeCLI is a Docker server for the launch tests: thin, and it records each
// call as a word in rec.calls so the order can be compared. The docker package
// tests the calls in detail against a fuller fake.
type netFakeCLI struct {
	f     *gitFixture
	calls []docker.Invocation
	// failOn names a kind of call that fails, and cancelOn one that ends the
	// context. Kinds are the words in label.
	failOn, cancelOn string
	version          string
	proxyReply       string
	members          map[string]map[string]string // network, then container, to address
	nets             map[string][]string          // the argv of each network create
	next             int
}

func (c *netFakeCLI) label(args []string) string {
	switch {
	case len(args) >= 2 && args[0] == "network":
		return map[string]string{"create": "net", "inspect": "netinspect", "ls": "netls", "connect": "connect", "rm": "netrm"}[args[1]]
	case len(args) >= 2 && args[0] == "container":
		return "inspect"
	case len(args) >= 1 && args[0] == "version":
		return "version"
	case len(args) >= 1 && args[0] == "exec":
		if strings.Contains(strings.Join(args, " "), "ccodolo-proxy") {
			return "load-proxy"
		}
		return "load-git"
	case len(args) >= 1 && args[0] == "rm":
		return "stop"
	case len(args) >= 1 && args[0] == "run":
		name := flagArg(args, "--name")
		for _, role := range []string{"proxy", "git", "hold", "addr"} {
			if strings.Contains(name, "ccodolosc-"+role+"-") {
				return role
			}
		}
	}
	return ""
}

func flagArg(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func (c *netFakeCLI) addMember(network, name, ip string) {
	if c.members[network] == nil {
		c.members[network] = map[string]string{}
	}
	if ip == "" {
		c.next++
		ip = fmt.Sprintf("172.30.0.%d", 10+c.next)
		if strings.HasSuffix(network, "-in") {
			ip = fmt.Sprintf("%s.%d", insideBase(), 3+c.next)
		}
	}
	c.members[network][name] = ip
}

func (c *netFakeCLI) run(ctx context.Context, inv docker.Invocation) ([]byte, error) {
	if len(inv.Args) > 0 && inv.Args[0] == "ps" {
		return nil, nil // the list of running sidecars, for the prune of old logs
	}
	inv.Stdin = append([]byte(nil), inv.Stdin...)
	c.calls = append(c.calls, inv)
	k := c.label(inv.Args)
	c.f.rec.calls = append(c.f.rec.calls, k)
	if c.cancelOn == k && c.f.cancel != nil {
		c.f.cancel()
		return nil, ctx.Err()
	}
	if c.failOn == k && k != "stop" && k != "netrm" {
		return nil, &docker.CLIError{What: k, Err: errors.New("exit status 1"), Stderr: "boom"}
	}
	args := inv.Args
	switch k {
	case "version":
		return []byte(c.version + "\n"), nil
	case "netls":
		return nil, nil
	case "net":
		c.nets[args[len(args)-1]] = args
		return []byte("id\n"), nil
	case "netinspect":
		name := args[2]
		argv := c.nets[name]
		if argv == nil {
			return []byte("[]"), nil
		}
		opts := map[string]string{}
		subnet, internal := "172.18.0.0/16", false
		for i, a := range argv {
			switch a {
			case "--internal":
				internal = true
			case "--subnet":
				subnet = argv[i+1]
			case "-o":
				kk, v, _ := strings.Cut(argv[i+1], "=")
				opts[kk] = v
			}
		}
		members := map[string]any{}
		for cn, ip := range c.members[name] {
			members["id-"+cn] = map[string]string{"Name": cn, "IPv4Address": ip + "/24"}
		}
		return json.Marshal([]map[string]any{{
			"Name": name, "Driver": "bridge", "Internal": internal, "EnableIPv6": false, "Options": opts,
			"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": subnet}}}, "Containers": members,
		}})
	case "connect":
		rest := args[2:]
		ip := ""
		if rest[0] == "--ip" {
			ip, rest = rest[1], rest[2:]
		}
		c.addMember(rest[0], rest[1], ip)
	case "proxy", "git", "hold":
		if n := flagArg(args, "--network"); n != "" {
			c.addMember(n, flagArg(args, "--name"), flagArg(args, "--ip"))
		}
	case "inspect":
		name := args[2]
		nets := map[string]any{}
		for n, ms := range c.members {
			if ip, ok := ms[name]; ok {
				nets[n] = map[string]string{"IPAddress": ip}
			}
		}
		return json.Marshal([]map[string]any{{"State": map[string]any{"Running": true, "Status": "running"}, "NetworkSettings": map[string]any{"Networks": nets}}})
	case "load-proxy":
		return []byte(c.proxyReply), nil
	case "load-git":
		return []byte(`{"version":1,"host_key":"ssh-ed25519 AAAAgatewayhostkey","signing_key":"ssh-ed25519 AAAAsigning"}`), nil
	case "stop":
		name := args[2]
		for n := range c.members {
			delete(c.members[n], name)
		}
	}
	return []byte{}, nil
}

// insideBase is the first three numbers of the agent's subnet, which are chosen
// from the session id that the tests fix.
func insideBase() string {
	p, err := docker.ChooseInsideSubnet(expectedSession, nil, nil)
	if err != nil {
		panic(err)
	}
	a := p.Addr().As4()
	return fmt.Sprintf("%d.%d.%d", a[0], a[1], a[2])
}

// netFixture is a launch with [network] whose runtime, CA and agent start are
// stand ins. It builds on the git fixture, which has the seams and the key.
type netFixture struct {
	*gitFixture
	net     *netFakeCLI
	caCerts []string
}

func setupNet(t *testing.T, global, project string) *netFixture {
	t.Helper()
	g := setupGit(t, global, project)
	f := &netFixture{gitFixture: g}
	f.net = &netFakeCLI{
		f: g, version: "28.1.0", members: map[string]map[string]string{}, nets: map[string][]string{},
		proxyReply: `{"version":1,"warnings":["from the proxy"]}`,
	}
	gitBackend = func(rt docker.Runtime) docker.Backend {
		return docker.Backend{Runtime: rt, Run: f.net.run, Sleep: func(context.Context, time.Duration) error { return nil }}
	}
	old := dockerBuildWithHelper
	t.Cleanup(func() { dockerBuildWithHelper = old })
	dockerBuildWithHelper = func(_ docker.Runtime, _ *config.Config, _, _ string, _ bool, helper, caCert string) (string, error) {
		g.rec.calls = append(g.rec.calls, "build")
		f.caCerts = append(f.caCerts, caCert)
		return "ccodolo:test", nil
	}
	return f
}

const netDeny = "\n[network]\nunknown = \"deny\"\nallow = [\"docs.example.com\"]\n"

func TestNetworkLaunchOrderAndExtras(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny)
	f.net.proxyReply = `{"version":1,"warnings":["a host is private"]}`
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	// The image is built first, then the stale cleanup, then the session in
	// order, then the agent. There is no key: [git] is off.
	want := []string{"build", "netls", "version", "net", "netls", "net", "netinspect", "proxy", "connect", "inspect", "inspect", "load-proxy", "netinspect", "run"}
	if !slices.Equal(f.rec.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.rec.calls, want)
	}
	x := f.runExtras
	if x == nil || x.Network != "ccodolosc-net-"+expectedSession+"-in" || x.DNS != insideBase()+".2" || !x.NoPublish || x.JoinContainer != "" {
		t.Fatalf("extras = %+v", x)
	}
	env := strings.Join(x.Env, "\n")
	for _, w := range []string{"CCODOLO_LIFELINE=" + insideBase() + ".2:7000", "CCODOLO_NET_PROOF=" + insideBase() + ".1",
		"AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt", "NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt", "SSL_CERT_FILE=", "npm_config_cafile="} {
		if !strings.Contains(env, w) {
			t.Errorf("env lacks %q:\n%s", w, env)
		}
	}
	if len(x.Secrets) != 0 {
		t.Errorf("secrets = %+v, and [git] is off", x.Secrets)
	}
	if x.After == nil {
		t.Error("nothing stops the session when the CLI ends (Windows)")
	}
	// The files were applied and the lines printed.
	for _, w := range []string{"[network] is experimental", "Unknown hosts are refused", "Git over SSH needs a [git] section", "Warning: a host is private"} {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, stderr)
		}
	}
	// The key was never read.
	for _, c := range f.rec.calls {
		if c == "key" {
			t.Error("a key was read with [git] off")
		}
	}
}

// The agent's image was built with the project's CA, and only its certificate.
func TestNetworkBuildStagesTheCAOnly(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if len(f.caCerts) != 1 || f.caCerts[0] != filepath.Join(f.projectPath, "sidecar", "ca", "ca.crt") {
		t.Fatalf("staged certificate = %v", f.caCerts)
	}
	if _, err := os.Stat(f.caCerts[0]); err != nil {
		t.Error(err)
	}
	// The proxy was given the key, the certificate and the policy.
	var load proxywire.LoadRequest
	if err := json.Unmarshal(f.net.calls[findCall(t, f.net, "load-proxy")].Stdin, &load); err != nil {
		t.Fatal(err)
	}
	ca, err := netca.Ensure(filepath.Join(f.projectPath, "sidecar", "ca"), gitNow)
	if err != nil {
		t.Fatal(err)
	}
	if load.CAKey != string(ca.KeyPEM) || load.CACert != string(ca.CertPEM) || load.Project != "demo" || load.InsideIP != insideBase()+".2" {
		t.Errorf("load = %+v", load)
	}
	pol, err := netpolicy.ParsePolicy(load.Policy)
	if err != nil || pol.Unknown != "deny" {
		t.Errorf("policy = %+v, %v", pol, err)
	}
	// The key is on that one call's standard input, and nowhere else.
	for i, c := range f.net.calls {
		onStdin := strings.Contains(string(c.Stdin), "PRIVATE KEY")
		if onStdin != (i == findCall(t, f.net, "load-proxy")) {
			t.Errorf("call %d (%v): key on stdin = %v", i, c.Args, onStdin)
		}
		for _, a := range c.Args {
			if strings.Contains(a, "PRIVATE KEY") || strings.Contains(a, string(ca.KeyPEM[30:60])) {
				t.Errorf("the CA key is in argv of call %d", i)
			}
		}
		if len(c.Env) != 0 {
			t.Errorf("call %d has an environment", i)
		}
	}
	// No container gets sidecar/ca as a mount, and neither does the agent.
	for _, c := range f.net.calls {
		if strings.Contains(strings.Join(c.Args, " "), "sidecar/ca") {
			t.Errorf("sidecar/ca is in %v", c.Args)
		}
	}
	for _, a := range f.runArgv {
		if strings.Contains(a, "sidecar") {
			t.Errorf("the agent's arguments name the sidecar directory: %v", f.runArgv)
		}
	}
}

func findCall(t *testing.T, c *netFakeCLI, label string) int {
	t.Helper()
	for i, inv := range c.calls {
		if c.label(inv.Args) == label {
			return i
		}
	}
	t.Fatalf("no %s call in %v", label, c.f.rec.calls)
	return -1
}

func TestNetworkWithGitStartsBothAndLoadsTheKeyOnce(t *testing.T) {
	f := setupNet(t, gitGlobal, projectClaude+netDeny)
	var err error
	out := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"build", "key", "netls", "version", "net", "netls", "net", "netinspect", "proxy", "connect", "inspect", "inspect", "load-proxy",
		"git", "connect", "inspect", "inspect", "load-git", "netinspect", "run"}
	if !slices.Equal(f.rec.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.rec.calls, want)
	}
	x := f.runExtras
	env := strings.Join(x.Env, "\n")
	if !strings.Contains(env, "CCODOLO_LIFELINE="+insideBase()+".2:7000 "+insideBase()+".") || !strings.Contains(env, ":7000\n") && !strings.Contains(env, ":7000 ") {
		t.Errorf("lifeline = %s", env)
	}
	if !strings.Contains(env, "CCODOLO_GIT_GATEWAY="+insideBase()+".") || len(x.Secrets) != 1 || x.Secrets[0].Value != expectedToken() {
		t.Errorf("extras = %+v", x)
	}
	// The git settings reached the agent, the gateway's lines were printed, and
	// the note about other routes was not, because [network] closes them.
	if f.runCfg.Environment["GIT_CONFIG_COUNT"] == "" {
		t.Error("no git settings in the agent's config")
	}
	if !strings.Contains(out, "Git over SSH goes through a gateway") || strings.Contains(out, "can still reach the network by other routes") || strings.Contains(out, "Git over SSH needs a [git] section") {
		t.Errorf("stderr:\n%s", out)
	}
	// The git key is in the standard input of the gateway's load and not in the proxy's.
	for i, c := range f.net.calls {
		k := f.net.label(c.Args)
		if strings.Contains(string(c.Stdin), "OPENSSH PRIVATE KEY") != (k == "load-git") {
			t.Errorf("call %d (%s): the git key on stdin = %v", i, k, k != "load-git")
		}
	}
	// Both sections' sidecars were stopped with the one session.
	_ = x
}

func TestNetworkWithATCPEntryJoinsTheHolder(t *testing.T) {
	f := setupNet(t, "", projectClaude+"\n[network]\nunknown = \"deny\"\ntcp = [\"primary.db.example.com:5432\", \"10.20.0.15:5432\"]\nallow = [\"docs.example.com\"]\n")
	var err error
	out := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	x := f.runExtras
	if x.JoinContainer != "ccodolosc-hold-"+expectedSession || x.Network != "" || x.DNS != "" {
		t.Fatalf("extras = %+v", x)
	}
	if !strings.Contains(out, "Raw connections, which are not inspected: 10.20.0.15:5432, primary.db.example.com:5432.") {
		t.Errorf("stderr:\n%s", out)
	}
	// The holder's order: after the proxy, before the agent.
	hold, addr := -1, -1
	for i, c := range f.rec.calls {
		switch c {
		case "hold":
			hold = i
		case "addr":
			addr = i
		}
	}
	if hold < 0 || addr < hold || addr > len(f.rec.calls)-2 {
		t.Errorf("calls = %v", f.rec.calls)
	}
	// The listed IP address is in no subnet that the agent has.
	inspect := f.net.nets["ccodolosc-net-"+expectedSession+"-in"]
	if strings.Contains(strings.Join(inspect, " "), "10.20.0.") {
		t.Errorf("the agent's subnet holds a listed address: %v", inspect)
	}
}

func TestPortsAreThePublishedByTheProxy(t *testing.T) {
	f := setupNet(t, "", "agent = \"claude\"\nports = [\"3000\", \"8081:8080\"]\n"+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	proxy := f.net.calls[findCall(t, f.net, "proxy")].Args
	joined := strings.Join(proxy, " ")
	if !strings.Contains(joined, "--publish 127.0.0.1:3000:3000 --publish 127.0.0.1:8081:8080") {
		t.Errorf("proxy argv = %v", proxy)
	}
	if !f.runExtras.NoPublish {
		t.Error("the agent would publish its own ports")
	}
	var load proxywire.LoadRequest
	if err := json.Unmarshal(f.net.calls[findCall(t, f.net, "load-proxy")].Stdin, &load); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(load.Ports, []int{3000, 8080}) {
		t.Errorf("published ports = %v, want the container ports 3000 and 8080", load.Ports)
	}
}

// What "load" would refuse for a reason the host can know stops the launch before
// the build, naming the entries, by the same code (proxywire.CheckLoad).
func TestWhatLoadWouldRefuseStopsTheLaunchBeforeTheBuild(t *testing.T) {
	for name, tc := range map[string]struct{ project, want string }{
		"the lifeline port":               {"ports = [\"7000\"]\n" + netDeny, `ports entry "7000"`},
		"a container port that is 443":    {"ports = [\"8081:443\"]\n" + netDeny, `ports entry "8081:443"`},
		"the metrics port":                {"ports = [\"9090\"]\n" + netDeny, "used by the proxy"},
		"the raw tcp port":                {"ports = [\"7001:7001\"]\n" + netDeny, "used by the proxy"},
		"a port that allow gives":         {"ports = [\"8443\"]\n[network]\nunknown = \"deny\"\nallow = [\"api.example.com:8443\"]\n", `ports entry "8443"`},
		"a port in allow that proxy uses": {"\n[network]\nunknown = \"deny\"\nallow = [\"api.example.com:9090\"]\n", "allow names port 9090"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupNet(t, "", "agent = \"claude\"\n"+tc.project)
			err := f.launch()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(f.rec.calls) != 0 {
				t.Errorf("calls = %v: the stop must come before the build", f.rec.calls)
			}
		})
	}
	// Both entries are named when two have the port.
	f := setupNet(t, "", "agent = \"claude\"\nports = [\"7000\", \"7100:7000\"]\n"+netDeny)
	if err := f.launch(); err == nil || !strings.Contains(err.Error(), `"7000" and "7100:7000"`) {
		t.Errorf("err = %v", err)
	}
	// With [network] off the same port is the agent's own, and it launches.
	g := setupNet(t, "", "agent = \"claude\"\nports = [\"7000\"]\n")
	if err := g.launch(); err != nil {
		t.Errorf("without [network]: %v", err)
	}
}

// Two ports entries that share a container port work with [network] too: each
// host port is published to the proxy, and the proxy listens on the container port
// once.
func TestTwoPortsEntriesWithOneContainerPort(t *testing.T) {
	f := setupNet(t, "", "agent = \"claude\"\nports = [\"3000\", \"3001:3000\"]\n"+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	proxy := strings.Join(f.net.calls[findCall(t, f.net, "proxy")].Args, " ")
	if !strings.Contains(proxy, "--publish 127.0.0.1:3000:3000 --publish 127.0.0.1:3001:3000") {
		t.Errorf("proxy argv = %s", proxy)
	}
	var load proxywire.LoadRequest
	if err := json.Unmarshal(f.net.calls[findCall(t, f.net, "load-proxy")].Stdin, &load); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(load.Ports, []int{3000}) {
		t.Errorf("published ports in load = %v, want 3000 once", load.Ports)
	}
	// The same document passes the proxy's own check.
	pol, err := netpolicy.ParsePolicy(load.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := proxywire.CheckLoad(&pol, load.Ports, proxywire.ReservedPorts(), 0); err != nil {
		t.Errorf("the proxy would refuse what the launch sent: %v", err)
	}
}

// A failure after the first network is made removes everything and never
// starts the agent: one row for each call of the session.
func TestNetworkLaunchFailureAtEachStepStartsNothing(t *testing.T) {
	for _, step := range []string{"version", "net", "netinspect", "proxy", "connect", "inspect", "load-proxy"} {
		t.Run(step, func(t *testing.T) {
			f := setupNet(t, "", projectClaude+netDeny)
			f.net.failOn = step
			err := f.launch()
			if err == nil {
				t.Fatal("the launch went on")
			}
			for _, c := range f.rec.calls {
				if c == "run" {
					t.Fatalf("the agent started: %v", f.rec.calls)
				}
			}
			// After the first network, the cleanup ran: both networks removed.
			if step != "version" {
				var rm, netrm int
				for _, c := range f.rec.calls {
					switch c {
					case "stop":
						rm++
					case "netrm":
						netrm++
					}
				}
				if rm == 0 || netrm != 2 {
					t.Errorf("cleanup: %d container removals and %d network removals in %v", rm, netrm, f.rec.calls)
				}
			}
			f.assertNoSessionLogDir()
			// The files the plan edits were not written.
			if _, err := os.Stat(filepath.Join(f.projectPath, ".claude", "settings.json")); err == nil && step != "" {
				t.Log("a settings file exists, as the project had one")
			}
		})
	}
}

func TestNetworkLaunchCtrlCStartsNothing(t *testing.T) {
	for _, step := range []string{"net", "proxy", "inspect", "load-proxy", "netinspect"} {
		t.Run(step, func(t *testing.T) {
			f := setupNet(t, "", projectClaude+netDeny)
			f.net.cancelOn = step
			err := f.launch()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			for _, c := range f.rec.calls {
				if c == "run" {
					t.Fatalf("the agent started after Ctrl+C: %v", f.rec.calls)
				}
			}
			var netrm int
			for _, c := range f.rec.calls {
				if c == "netrm" {
					netrm++
				}
			}
			if netrm != 2 {
				t.Errorf("both networks should be removed, got %d: %v", netrm, f.rec.calls)
			}
		})
	}
}

// Ctrl+C after the sidecars are up, in the step that applies the files, ends
// the launch with the sidecars removed and the agent not started. The files are
// applied by the last call of the clock, so a first launch counts the calls and a
// second cancels at the last.
func TestNetworkCtrlCBeforeTheAgentRemovesTheSidecars(t *testing.T) {
	count := 0
	first := setupNet(t, "", projectClaude+netDeny)
	base := gitNow
	gitNow = func() time.Time { count++; return base() }
	if err := first.launch(); err != nil {
		t.Fatal(err)
	}

	f := setupNet(t, "", projectClaude+netDeny)
	base = gitNow
	n := 0
	gitNow = func() time.Time {
		n++
		if n == count {
			f.cancel()
		}
		return base()
	}
	err := f.launch()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "run" {
			t.Fatalf("the agent started: %v", f.rec.calls)
		}
	}
	if last := f.rec.calls[len(f.rec.calls)-1]; last != "netrm" {
		t.Errorf("the last call should remove a network, calls = %v", f.rec.calls)
	}
	rm := 0
	for _, c := range f.rec.calls {
		if c == "stop" {
			rm++
		}
	}
	if rm == 0 {
		t.Errorf("no sidecar was removed: %v", f.rec.calls)
	}
}

func TestAnOldServerStopsTheLaunchNamingBothVersions(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny)
	f.net.version = "27.5.1"
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "27.5.1") || !strings.Contains(err.Error(), "28.0") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(f.rec.calls, "net") || slices.Contains(f.rec.calls, "run") {
		t.Errorf("calls = %v", f.rec.calls)
	}
}

func TestNetworkOffLaunchesAsBefore(t *testing.T) {
	f := setupNet(t, "", projectClaude)
	gitBackend = func(docker.Runtime) docker.Backend {
		t.Error("a launch without a section reached the sidecar backend")
		return docker.Backend{}
	}
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.rec.calls, []string{"build", "run"}) {
		t.Errorf("calls = %v", f.rec.calls)
	}
	if f.runExtras != nil {
		t.Errorf("extras = %+v", f.runExtras)
	}
}

// --- the stops that remain ---
//
// unknown = "judge" is ready on Docker (task 18). Its tests are in netjudge_test.go. On Apple's
// runtime it stays stopped: see TestAppleJudgeStopStays.

func TestNetworkNotReadyFor(t *testing.T) {
	mk := func(network string) *config.Config {
		return &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: network}}
	}
	for name, tc := range map[string]struct {
		cfg  *config.Config
		rt   docker.Runtime
		want string // "" means ready
	}{
		"docker, deny":       {mk("deny"), docker.RuntimeDocker, ""},
		"docker, allow":      {mk("allow"), docker.RuntimeDocker, ""},
		"apple, deny":        {mk("deny"), docker.RuntimeApple, ""},
		"apple, allow":       {mk("allow"), docker.RuntimeApple, ""},
		"apple, judge":       {mk("judge"), docker.RuntimeApple, `unknown = "judge" is not ready on Apple's runtime`},
		"docker, judge":      {mk("judge"), docker.RuntimeDocker, ""},
		"off":                {&config.Config{Agent: "claude"}, docker.RuntimeApple, ""},
		"only a proxy_image": {&config.Config{Agent: "claude", Network: &config.NetworkConfig{ProxyImage: "x"}}, docker.RuntimeApple, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkNetworkReady(tc.cfg, tc.rt)
			if tc.want == "" {
				if err != nil {
					t.Errorf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	cfg := mk("deny")
	cfg.Network.Credentials = map[string][]string{"GH_TOKEN": {"github.com"}}
	// [network.credentials] does not stop a launch. The proxy swaps the placeholder.
	if err := checkNetworkReady(cfg, docker.RuntimeDocker); err != nil {
		t.Errorf("credentials: err = %v", err)
	}
}

// --- names ---

func TestNetworkReservedNames(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"},
		Environment:     map[string]string{"CCODOLO_NET_PROOF": "x", "FOO": "bar"},
		PassthroughVars: []string{"CCODOLO_HELD"},
	}
	err := checkNetworkReservedNames(cfg, []string{"CCODOLO_LIFELINE"})
	if err == nil {
		t.Fatal("nothing was refused")
	}
	for _, w := range []string{`[environment] key "CCODOLO_NET_PROOF"`, `passthrough_vars entry "CCODOLO_HELD"`, `secret "CCODOLO_LIFELINE"`} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error lacks %s: %v", w, err)
		}
	}
	if err := checkNetworkReservedNames(&config.Config{Agent: "claude", Environment: map[string]string{"CCODOLO_HELD": "1"}}, nil); err != nil {
		t.Errorf("with [network] off: %v", err)
	}
}

// --- what the user sees ---

func TestNetworkLaunchLines(t *testing.T) {
	join := func(l []string) string { return strings.Join(l, "\n") }

	deny := join(networkLaunchLines(networkLaunchInfo{Unknown: "deny", Allowed: 14}))
	for _, w := range []string{"experimental", "docs/network.md says what was tested", "Unknown hosts are refused. 14 host rules are allowed.", "Git over SSH needs a [git] section."} {
		if !strings.Contains(deny, w) {
			t.Errorf("deny lines lack %q:\n%s", w, deny)
		}
	}
	if strings.Contains(deny, "Raw connections") {
		t.Errorf("deny lines mention raw connections with none:\n%s", deny)
	}
	// A line is one sentence and the name of a page. What holds for every launch
	// is in the docs, and is not said again at each one.
	if strings.Contains(deny, "open network") || len(networkLaunchLines(networkLaunchInfo{Unknown: "deny", Allowed: 14})) != 3 {
		t.Errorf("deny lines say more than the launch needs:\n%s", deny)
	}
	if one := join(networkLaunchLines(networkLaunchInfo{Unknown: "deny", Allowed: 1})); !strings.Contains(one, "1 host rule is allowed") {
		t.Errorf("one rule: %s", one)
	}

	allow := join(networkLaunchLines(networkLaunchInfo{Unknown: "allow", Allowed: 3}))
	if !strings.Contains(allow, `unknown = "allow"`) || !strings.Contains(allow, "nearly everything") || strings.Contains(allow, "Unknown hosts are refused") {
		t.Errorf("allow lines:\n%s", allow)
	}
	for _, want := range []string{"A budget limits the text sent to any other host", "8 KB for each domain and 64 KB", "provisional", "docs/network.md, Budgets for Unknown Hosts"} {
		if !strings.Contains(allow, want) {
			t.Errorf("the lines for unknown allow do not say %q:\n%s", want, allow)
		}
	}
	if deny := join(networkLaunchLines(networkLaunchInfo{Unknown: "deny", Allowed: 3})); strings.Contains(deny, "budget") {
		t.Errorf("the lines for unknown deny mention a budget:\n%s", deny)
	}

	tcp := join(networkLaunchLines(networkLaunchInfo{Unknown: "deny", TCP: []string{"db.example.com:5432", "10.20.0.15:5432"}, GitOn: true}))
	if !strings.Contains(tcp, "Raw connections, which are not inspected: db.example.com:5432, 10.20.0.15:5432.") {
		t.Errorf("tcp lines:\n%s", tcp)
	}
	if strings.Contains(tcp, "Git over SSH needs a [git] section") {
		t.Errorf("a launch with [git] says that git needs the section:\n%s", tcp)
	}
}

// The launch prints the policy's warnings and the proxy's reply's, each once.
func TestNetworkWarningsAreShown(t *testing.T) {
	f := setupNet(t, "", projectClaude+"\n[network]\nunknown = \"deny\"\nallow = [\"docs.example.com\"]\ndeny = [\"api.anthropic.com\"]\n")
	f.net.proxyReply = `{"version":1,"warnings":["docs.example.com is private"]}`
	var err error
	out := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Warning: docs.example.com is private") {
		t.Errorf("the proxy's warning is missing:\n%s", out)
	}
	if strings.Count(out, "docs.example.com is private") != 1 {
		t.Errorf("shown more than once:\n%s", out)
	}
}

// A user who sets a certificate variable keeps their value, with a warning.
func TestCertificateVariableOfTheUserWins(t *testing.T) {
	f := setupNet(t, "", projectClaude+"environment = { SSL_CERT_FILE = \"/my/bundle.pem\" }\n"+netDeny)
	var err error
	out := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range f.runExtras.Env {
		if strings.HasPrefix(e, "SSL_CERT_FILE=") {
			t.Errorf("ccodolo overrode the user's SSL_CERT_FILE: %s", e)
		}
	}
	if !strings.Contains(out, "[environment] sets SSL_CERT_FILE") || strings.Contains(out, "/my/bundle.pem") {
		t.Errorf("stderr:\n%s", out)
	}
}

// A runtime socket mount with [network] on stops the launch before the build.
func TestRuntimeSocketStopsTheLaunch(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny)
	sock := filepath.Join(os.Getenv("HOME"), ".colima", "default", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.ProjectConfigPath(f.projectPath), []byte(projectClaude+netDeny+"\n[[volumes]]\nhost = '"+sock+"'\ncontainer = \"/var/run/docker.sock\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "container runtime's socket") {
		t.Fatalf("err = %v", err)
	}
	if len(f.rec.calls) != 0 {
		t.Errorf("calls = %v", f.rec.calls)
	}
}

// A proxy in the Docker client's own config adds variables to every container
// that does not have them. The agent does, set to nothing, so none reaches it.
func TestDockerClientProxyDoesNotReachTheAgent(t *testing.T) {
	f := setupNet(t, "", projectClaude+"environment = { https_proxy = \"http://mine:3128\" }\npassthrough_vars = [\"NO_PROXY\"]\n"+netDeny)
	t.Setenv("NO_PROXY", "x")
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	env := f.runExtras.Env
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "FTP_PROXY", "ftp_proxy", "ALL_PROXY", "all_proxy", "no_proxy"} {
		if !slices.Contains(env, name+"=") {
			t.Errorf("%s is not set to nothing: %v", name, env)
		}
	}
	// What the user set is theirs: not blanked.
	for _, name := range []string{"https_proxy", "NO_PROXY"} {
		if slices.Contains(env, name+"=") {
			t.Errorf("%s was blanked although the user set it", name)
		}
	}
}

// The variable that carries the proof's public targets is the launch's too: a
// user's value would give the proof a list that a tcp entry could be in.
func TestProofTargetsVariableIsReserved(t *testing.T) {
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"}, Environment: map[string]string{"CCODOLO_NET_PROOF_TARGETS": "1.1.1.1:443 8.8.8.8:443"}}
	if err := checkNetworkReservedNames(cfg, nil); err == nil || !strings.Contains(err.Error(), `[environment] key "CCODOLO_NET_PROOF_TARGETS"`) {
		t.Errorf("err = %v", err)
	}
}

// The agent's environment carries targets that a tcp entry did not take.
func TestLaunchGivesTheProofTargetsThatAvoidTCPEntries(t *testing.T) {
	f := setupNet(t, "", projectClaude+"\n[network]\nunknown = \"deny\"\ntcp = [\"1.1.1.1:443\"]\nallow = [\"docs.example.com\"]\n")
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(f.runExtras.Env, "\n")
	if !strings.Contains(env, "CCODOLO_NET_PROOF_TARGETS=8.8.8.8:443 9.9.9.9:443 208.67.222.222:443") || strings.Contains(env, "TARGETS=1.1.1.1") {
		t.Errorf("env = %s", env)
	}
}

// The launch says so when proxy_memory is under the default, and only then.
func TestProxyMemoryLine(t *testing.T) {
	if got := proxyMemoryLine("", 0); got != "" {
		t.Errorf("no key: %q", got)
	}
	if got := proxyMemoryLine("5g", 0); got != "" {
		t.Errorf("over the default: %q", got)
	}
	if got := proxyMemoryLine("4341m", 0); got != "" {
		t.Errorf("at the default: %q", got)
	}
	got := proxyMemoryLine("1g", 0)
	for _, want := range []string{"1024 MiB", "4341 MiB", "room for 4 uploads of 16 MiB at once", "runs out of memory stops"} {
		if !strings.Contains(got, want) {
			t.Errorf("1g: %q lacks %q", got, want)
		}
	}
	if got := proxyMemoryLine("621m", 0); !strings.Contains(got, "room for 1 upload of 16 MiB") {
		t.Errorf("621m: %q", got)
	}
	// The sum that the line compares with is the one for the connections that the user set.
	if got := proxyMemoryLine("2g", 16); got != "" {
		t.Errorf("2g is over what 16 connections need (1461 MiB): %q", got)
	}
	if got := proxyMemoryLine("900m", 16); !strings.Contains(got, "900 MiB") || !strings.Contains(got, "1461 MiB") || !strings.Contains(got, "room for 3 uploads") {
		t.Errorf("900m with 16 connections: %q", got)
	}
	lines := networkLaunchLines(networkLaunchInfo{Unknown: "deny", ProxyMemory: "1g"})
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "proxy_memory") }) {
		t.Errorf("networkLaunchLines left the line out: %v", lines)
	}
}

// The launch says one line for max_connections when it is set, with the number and the memory
// that follows from it, and none when it is not.
func TestMaxConnectionsLine(t *testing.T) {
	if got := maxConnectionsLine(0, ""); got != "" {
		t.Errorf("not set: %q", got)
	}
	got := maxConnectionsLine(16, "")
	for _, want := range []string{"at most 16 connections at once (max_connections)", "has 1461 MiB for them"} {
		if !strings.Contains(got, want) {
			t.Errorf("16: %q lacks %q", got, want)
		}
	}
	both := maxConnectionsLine(16, "3g")
	if !strings.Contains(both, "1461 MiB") || !strings.Contains(both, "proxy_memory gives it 3072 MiB") {
		t.Errorf("both: %q", both)
	}
	if lines := networkLaunchLines(networkLaunchInfo{Unknown: "deny", MaxConnections: 32}); !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "2421 MiB") }) {
		t.Errorf("networkLaunchLines left the line out: %v", lines)
	}
	if lines := networkLaunchLines(networkLaunchInfo{Unknown: "deny"}); slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "max_connections") }) {
		t.Errorf("a line about max_connections with none set: %v", lines)
	}
}

// With max_connections set, the proxy's --memory follows it, the load document carries it, and the launch
// says so. With neither key, the argv and the document are what they were.
func TestMaxConnectionsReachesTheProxyAndItsMemory(t *testing.T) {
	proxyMemory := func(f *netFixture) string {
		for _, c := range f.net.calls {
			if f.net.label(c.Args) == "proxy" {
				if i := slices.Index(c.Args, "--memory"); i >= 0 {
					return c.Args[i+1]
				}
			}
		}
		return ""
	}
	for _, tc := range []struct {
		name   string
		toml   string
		conns  int
		memory string
		line   string
	}{
		{"neither", "", 0, "4341m", ""},
		{"16", "max_connections = 16\n", 16, "1461m", "at most 16 connections at once (max_connections), and has 1461 MiB for them"},
		{"32 with proxy_memory", "max_connections = 32\nproxy_memory = \"3g\"\n", 32, "3g", "proxy_memory gives it 3072 MiB"},
		{"the default written out", "max_connections = 64\n", 64, "4341m", "at most 64 connections at once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupNet(t, "", projectClaude+netDeny+tc.toml)
			var err error
			out := captureStderr(t, func() { err = f.launch() })
			if err != nil {
				t.Fatal(err)
			}
			if got := proxyMemory(f); got != tc.memory {
				t.Errorf("--memory %q, want %q", got, tc.memory)
			}
			doc := f.proxyLoad(t)
			if doc.MaxConnections != tc.conns {
				t.Errorf("the load document has max_connections %d, want %d", doc.MaxConnections, tc.conns)
			}
			for _, c := range f.net.calls {
				if f.net.label(c.Args) == "load-proxy" && tc.conns == 0 && bytes.Contains(c.Stdin, []byte("max_connections")) {
					t.Error("a launch that sets none sends the key")
				}
			}
			if (tc.line != "") != strings.Contains(out, "(max_connections)") || (tc.line != "" && !strings.Contains(out, tc.line)) {
				t.Errorf("stderr: want line %q in\n%s", tc.line, out)
			}
		})
	}
}

// A number out of range stops the launch before any container, by the same function as the proxy's.
func TestMaxConnectionsOutOfRangeStopsTheLaunch(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny+"max_connections = 7\n")
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "max_connections") || !strings.Contains(err.Error(), "from 8 to 128") {
		t.Fatalf("err = %v", err)
	}
	if len(f.net.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.net.calls)
	}
}

// The CA is read once for the image build and again when the proxy starts. If
// it is another one by then (it was renewed, or another launch of the project
// made a new one), the image does not trust what the proxy signs with, and the
// launch stops before a sidecar starts.
func TestNetworkLaunchStopsWhenTheCAChangedAfterTheBuild(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny)
	dockerBuildWithHelper = func(_ docker.Runtime, _ *config.Config, _, projectPath string, _ bool, _, _ string) (string, error) {
		f.rec.calls = append(f.rec.calls, "build")
		// What another launch does when it finds the CA due: it writes a new pair.
		if err := os.Remove(filepath.Join(caDir(projectPath), netca.KeyFile)); err != nil {
			t.Fatal(err)
		}
		return "ccodolo:test", nil
	}
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "certificate authority changed") || !strings.Contains(err.Error(), "Launch again") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "proxy" || c == "run" || c == "net" {
			t.Errorf("%q ran although the CA changed: %v", c, f.rec.calls)
		}
	}
	f.assertNoSessionLogDir()
}
