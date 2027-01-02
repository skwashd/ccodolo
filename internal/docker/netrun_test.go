package docker

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// agentArgv builds the agent's argv for cfg with extras the way a launch does,
// and replaces the two temporary directories, so that the result can be a
// literal.
func agentArgv(t *testing.T, cfg *config.Config, extras *RunExtras) string {
	t.Helper()
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "")
	t.Setenv("WT_SESSION", "")
	projectPath, workdir := t.TempDir(), t.TempDir()
	// Resolve links (macOS temp directories are links), so the replacement is exact.
	projectPath, _ = filepath.EvalSymlinks(projectPath)
	workdir, _ = filepath.EvalSymlinks(workdir)
	var names []string
	if extras != nil {
		names = secrets.Names(extras.Secrets)
	}
	args, err := runArgs(RuntimeDocker, cfg, claudeMeta(t), "p", projectPath, workdir, "ccodolo-p-wd-202612271200", "/workspace/p/wd", "img", 2, names, nil, extras)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(args, " ")
	s = strings.ReplaceAll(s, projectPath, "$P")
	return goldenPaths(strings.ReplaceAll(s, workdir, "$W"))
}

// goldenPaths writes the host paths of an argv the way the golden lines have them, which
// is with a slash. On Windows they are made with a backslash.
func goldenPaths(s string) string {
	if filepath.Separator == '/' {
		return s
	}
	return strings.ReplaceAll(s, string(filepath.Separator), "/")
}

const goldenHead = "run --rm -it --detach-keys ctrl-] --cpus 2 --cap-drop ALL --security-opt no-new-privileges --pids-limit 4096"

const goldenTail = " --name ccodolo-p-wd-202612271200 --label ccodolo.project=p --label ccodolo.workdir=$W --label ccodolo.agent=claude --label ccodolo.tmux=1"

// goldenTailSession is the tail of a session with sidecars, which the dashboard finds the sidecars' log by.
const goldenTailSession = goldenTail + " --label ccodolo.session=a1b2c3d4"

const goldenMounts = " -w /workspace/p/wd" +
	" --mount type=bind,source=$W,target=/workspace/p/wd" +
	" --mount type=bind,source=$P/commandhistory,target=/commandhistory" +
	" --mount type=bind,source=$P/common,target=/home/coder/project" +
	" --mount type=bind,source=$P/.claude,target=/home/coder/.claude"

// The argv of each section on its own and together. These are literals: a change
// to what the agent is given has to change them.
func TestAgentArgvGolden(t *testing.T) {
	cfgWithPorts := &config.Config{Agent: "claude", Ports: []string{"3000", "8081:8080"}}
	netOnly := func(t *testing.T, spec NetSessionSpec) *NetSession {
		t.Helper()
		f := newFakeDocker()
		s, err := f.backend().StartNetwork(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// The certificate variables are the launch's to add, so one stands in for them here.
	add := func(x *RunExtras) *RunExtras {
		x.Env = append(x.Env, "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt")
		return x
	}

	t.Run("neither section", func(t *testing.T) {
		want := goldenHead + " --publish 127.0.0.1:3000:3000 --publish 127.0.0.1:8081:8080" + goldenTail + goldenMounts +
			" -e TERM=xterm-256color img"
		if got := agentArgv(t, cfgWithPorts, nil); got != want {
			t.Errorf("\n got %s\nwant %s", got, want)
		}
	})

	t.Run("git alone", func(t *testing.T) {
		f := newFakeCLI(RuntimeDocker)
		s, err := f.backend().StartGit(context.Background(), gitSpec(t))
		if err != nil {
			t.Fatal(err)
		}
		want := goldenHead + " --publish 127.0.0.1:3000:3000 --publish 127.0.0.1:8081:8080" + goldenTailSession +
			" --network ccodolosc-net-a1b2c3d4" + goldenMounts +
			" -e CCODOLO_LIFELINE=172.19.0.2:7000 -e CCODOLO_GIT_GATEWAY=172.19.0.2:2222 -e CCODOLO_GIT_HOST=ssh-ed25519 AAAAgatewayhostkey" +
			" -e CCODOLO_GIT_SESSION -e TERM=xterm-256color img"
		if got := agentArgv(t, cfgWithPorts, s.RunExtras(testToken)); got != want {
			t.Errorf("\n got %s\nwant %s", got, want)
		}
	})

	t.Run("network alone", func(t *testing.T) {
		s := netOnly(t, netSpec(t, nil))
		want := goldenHead + goldenTailSession + " --network ccodolosc-net-a1b2c3d4-in --ip 172.25.125.5 --dns 172.25.125.2" + goldenMounts +
			" -e CCODOLO_LIFELINE=172.25.125.2:7000 -e CCODOLO_NET_PROOF=172.25.125.1 -e CCODOLO_NET_PROOF_TARGETS=1.1.1.1:443 8.8.8.8:443 9.9.9.9:443 -e SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt" +
			" -e TERM=xterm-256color img"
		// Ports are in the config, and the agent publishes none of them.
		got := agentArgv(t, cfgWithPorts, add(s.RunExtras(testToken)))
		if got != want {
			t.Errorf("\n got %s\nwant %s", got, want)
		}
		if strings.Contains(got, "--publish") {
			t.Error("the agent publishes a port, which an internal network cannot do")
		}
	})

	t.Run("both sections", func(t *testing.T) {
		s := netOnly(t, withGit(t, netSpec(t, nil)))
		gw := s.GatewayInside
		want := goldenHead + goldenTailSession + " --network ccodolosc-net-a1b2c3d4-in --ip 172.25.125.5 --dns 172.25.125.2" + goldenMounts +
			" -e CCODOLO_LIFELINE=172.25.125.2:7000 " + gw + ":7000 -e CCODOLO_NET_PROOF=172.25.125.1 -e CCODOLO_NET_PROOF_TARGETS=1.1.1.1:443 8.8.8.8:443 9.9.9.9:443" +
			" -e CCODOLO_GIT_GATEWAY=" + gw + ":2222 -e CCODOLO_GIT_HOST=ssh-ed25519 AAAAgatewayhostkey" +
			" -e SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt -e CCODOLO_GIT_SESSION -e TERM=xterm-256color img"
		if got := agentArgv(t, cfgWithPorts, add(s.RunExtras(testToken))); got != want {
			t.Errorf("\n got %s\nwant %s", got, want)
		}
	})

	t.Run("network with a tcp entry", func(t *testing.T) {
		s := netOnly(t, withHolder(t, netSpec(t, nil)))
		want := goldenHead + goldenTailSession + " --network container:ccodolosc-hold-a1b2c3d4" + goldenMounts +
			" -e CCODOLO_LIFELINE=172.25.125.2:7000 127.0.0.1:7000 -e CCODOLO_NET_PROOF=172.25.125.1 -e CCODOLO_NET_PROOF_TARGETS=1.1.1.1:443 8.8.8.8:443 9.9.9.9:443" +
			" -e SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt -e TERM=xterm-256color img"
		got := agentArgv(t, cfgWithPorts, add(s.RunExtras(testToken)))
		if got != want {
			t.Errorf("\n got %s\nwant %s", got, want)
		}
		// Docker refuses these with --network container:<name>.
		for _, bad := range []string{"--dns", "--publish", "--hostname", "--add-host", "--mac-address", "--expose"} {
			if strings.Contains(got, bad) {
				t.Errorf("argv has %s, which --network container: does not take", bad)
			}
		}
		if strings.Count(got, "--network") != 1 {
			t.Errorf("the agent has more than one --network: %s", got)
		}
	})
}

// lookupArgs, which runs the project image to list connectors, stays on the open
// network with [network] on, and image builds do too. The docs say so.
func TestLookupArgsStayOnTheOpenNetworkWithNetworkOn(t *testing.T) {
	base := t.TempDir()
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"}}
	got, err := lookupArgs(RuntimeDocker, cfg, claudeMeta(t), base, "ccodolo-p-lookup-202612271200", "img", 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := lookupArgs(RuntimeDocker, &config.Config{Agent: "claude"}, claudeMeta(t), base, "ccodolo-p-lookup-202612271200", "img", 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != strings.Join(plain, " ") {
		t.Errorf("[network] changed the lookup argv:\n got %v\nwant %v", got, plain)
	}
	for _, bad := range []string{"--network", "--dns", "CCODOLO_NET_PROOF", "CCODOLO_LIFELINE", "ccodolosc"} {
		if strings.Contains(strings.Join(got, " "), bad) {
			t.Errorf("the lookup argv has %q", bad)
		}
	}
	// The image build has no network flag either.
	if b := strings.Join(buildArgs(RuntimeDocker, "claude", "tag"), " "); strings.Contains(b, "network") {
		t.Errorf("build argv = %s", b)
	}
}

// The dashboard, --exec and the event watcher find the agent and not the
// holder, the proxy or the one shot container, on a recorded listing that has
// all of them.
func TestSessionDiscoveryIgnoresTheProxyAndTheHolder(t *testing.T) {
	listing := "ccodolosc-proxy-a1b2c3d4:p1\nccodolosc-hold-a1b2c3d4:h1\nccodolosc-addr-a1b2c3d4:a1\nccodolosc-git-a1b2c3d4:g1\nccodolo-demo-src-202612270900:c1\n"
	entries := parseDockerContainerList([]byte(listing))
	m, err := matchContainer(entries, containerNamespace("demo", "/home/u/src"))
	if err != nil || m.ID != "c1" {
		t.Errorf("--exec matched %+v, %v", m, err)
	}
	for _, role := range []string{RoleProxy, RoleHolder, RoleAddr, RoleGitGateway, RoleNetwork} {
		name := SidecarName(role, "a1b2c3d4")
		if isSessionName(name) || strings.Contains(name, "ccodolo-") || !IsSidecarName(name) {
			t.Errorf("%s: %q is taken for a session", role, name)
		}
	}
	if n := SidecarName(RoleNetwork, "a1b2c3d4") + "-in"; strings.Contains(n, "ccodolo-") {
		t.Errorf("%q would be listed", n)
	}
}
