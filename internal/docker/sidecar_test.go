package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/secrets"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "sidecar", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// --- names and labels ---

func TestSidecarNamesNeverContainTheSessionPrefix(t *testing.T) {
	id, err := NewSessionID(nil)
	if err != nil || len(id) != 8 {
		t.Fatalf("id = %q, %v", id, err)
	}
	for _, role := range []string{RoleGitGateway, RoleProxy, RoleHolder, RoleNetwork} {
		name := SidecarName(role, id)
		if strings.Contains(name, "ccodolo-") {
			t.Errorf("%s: %q contains ccodolo-, so docker ps --filter name=ccodolo- would list it", role, name)
		}
		if !IsSidecarName(name) || isSessionName(name) {
			t.Errorf("%s: %q is not told apart from a session", role, name)
		}
	}
	want := map[string]string{
		RoleGitGateway: "ccodolosc-git-a1b2c3d4", RoleProxy: "ccodolosc-proxy-a1b2c3d4",
		RoleHolder: "ccodolosc-hold-a1b2c3d4", RoleNetwork: "ccodolosc-net-a1b2c3d4",
	}
	for role, w := range want {
		if got := SidecarName(role, "a1b2c3d4"); got != w {
			t.Errorf("SidecarName(%s) = %q, want %q", role, got, w)
		}
	}
	// A name fits Apple's limit, and an id is hex.
	if len(SidecarName(RoleProxy, "a1b2c3d4")) > maxContainerNameLen {
		t.Error("a sidecar name is too long for the apple runtime")
	}
	if a, b := mustID(t), mustID(t); a == b {
		t.Errorf("two launches got the same id %q", a)
	}
}

func mustID(t *testing.T) string {
	t.Helper()
	id, err := NewSessionID(nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSessionIDFromAReader(t *testing.T) {
	id, err := NewSessionID(strings.NewReader("\x01\x02\x03\x04"))
	if err != nil || id != "01020304" {
		t.Errorf("id = %q, %v", id, err)
	}
	if _, err := NewSessionID(strings.NewReader("ab")); err == nil {
		t.Error("a short read must fail")
	}
}

func TestSidecarLabels(t *testing.T) {
	want := []string{"--label", "ccodolo.role=git-gateway", "--label", "ccodolo.session=a1b2c3d4"}
	if got := sidecarLabels(RoleGitGateway, "a1b2c3d4"); !reflect.DeepEqual(got, want) {
		t.Errorf("labels = %v", got)
	}
}

// The dashboard's lister, --exec and the event watcher do not pick up a
// sidecar, tested on recorded listings that contain one.
func TestSessionDiscoveryIgnoresSidecars(t *testing.T) {
	// Docker: the inspect output of a sidecar alone gives no session, and a
	// listing with both gives only the agent.
	sessions, err := parseDockerInspect(readTestdata(t, "docker-container-inspect.json"))
	if err != nil || len(sessions) != 0 {
		t.Errorf("sidecar listed as a session: %+v, %v", sessions, err)
	}
	// Apple: the listing has a sidecar and an agent.
	apple, err := parseAppleSessions(readTestdata(t, "apple-containers.json"))
	if err != nil || len(apple) != 1 || apple[0].Name != "ccodolo-demo-src-202612270900" || apple[0].Project != "demo" {
		t.Errorf("apple sessions = %+v, %v", apple, err)
	}
	// --exec: a listing of every container, matched on the namespace prefix.
	entries := parseDockerContainerList([]byte("ccodolosc-git-a1b2c3d4:aaa\nccodolosc-net-a1b2c3d4:bbb\nccodolo-demo-src-202612270900:ccc\n"))
	got, err := matchContainer(entries, containerNamespace("demo", "/home/u/src"))
	if err != nil || got.ID != "ccc" {
		t.Errorf("matchContainer = %+v, %v", got, err)
	}
	appleEntries, err := parseAppleContainerList(readTestdata(t, "apple-containers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m, err := matchContainer(appleEntries, "ccodolo-"); err != nil || m.Name != "ccodolo-demo-src-202612270900" {
		t.Errorf("apple matchContainer = %+v, %v", m, err)
	}
	// Events: the watcher's filter.
	for name, want := range map[string]bool{
		"ccodolo-demo-src-202612270900": true, "ccodolosc-git-a1b2c3d4": false, "ccodolosc-net-a1b2c3d4": false, "": false,
	} {
		if isSessionName(name) != want {
			t.Errorf("isSessionName(%q) = %v", name, !want)
		}
	}
}

// --- argv ---

func TestNetworkArgs(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		want := []string{"network", "create", "--label", "ccodolo.role=network", "--label", "ccodolo.session=a1b2c3d4", "ccodolosc-net-a1b2c3d4"}
		if got := networkCreateArgs(rt, "a1b2c3d4"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s create = %v", rt, got)
		}
	}
	if got := networkRemoveArgs(RuntimeDocker, "n"); !reflect.DeepEqual(got, []string{"network", "rm", "n"}) {
		t.Errorf("docker rm = %v", got)
	}
	if got := networkRemoveArgs(RuntimeApple, "n"); !reflect.DeepEqual(got, []string{"network", "delete", "n"}) {
		t.Errorf("apple delete = %v", got)
	}
}

func gatewaySpec() SidecarSpec {
	return SidecarSpec{
		Role: RoleGitGateway, ID: "a1b2c3d4", Image: "docker.io/skwashd/ccodolo-git-gateway:v1", Network: "ccodolosc-net-a1b2c3d4",
		Args:   []string{"-log-dir", "/var/log/ccodolo"},
		Mounts: []SidecarMount{{Host: "/home/u/.ccodolo/projects/p/sidecar/logs", Container: "/var/log/ccodolo"}},
		Tmpfs:  []SidecarTmpfs{{Path: "/run/ccodolo", UID: 65532, GID: 65532, Mode: "0700"}},
	}
}

func TestGatewayRunArgsDocker(t *testing.T) {
	got, err := sidecarRunArgs(RuntimeDocker, gatewaySpec())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"run", "-d", "--rm", "--name", "ccodolosc-git-a1b2c3d4", "--network", "ccodolosc-net-a1b2c3d4",
		"--label", "ccodolo.role=git-gateway", "--label", "ccodolo.session=a1b2c3d4",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "4096",
		"--memory", "128m", "--read-only",
		"--tmpfs", "/run/ccodolo:rw,noexec,nosuid,size=1m,uid=65532,gid=65532,mode=0700",
		"--mount", "type=bind,source=/home/u/.ccodolo/projects/p/sidecar/logs,target=/var/log/ccodolo",
		"docker.io/skwashd/ccodolo-git-gateway:v1", "-log-dir", "/var/log/ccodolo",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("docker gateway argv:\n got %v\nwant %v", got, want)
	}
}

func TestGatewayRunArgsApple(t *testing.T) {
	got, err := sidecarRunArgs(RuntimeApple, gatewaySpec())
	if err != nil {
		t.Fatal(err)
	}
	// No --read-only, --tmpfs, --memory or Docker only security flags: see
	// sidecarRunArgs for why.
	want := []string{
		"run", "-d", "--rm", "--name", "ccodolosc-git-a1b2c3d4", "--network", "ccodolosc-net-a1b2c3d4",
		"--label", "ccodolo.role=git-gateway", "--label", "ccodolo.session=a1b2c3d4",
		"--cap-drop", "ALL",
		"-v", "/home/u/.ccodolo/projects/p/sidecar/logs:/var/log/ccodolo",
		"docker.io/skwashd/ccodolo-git-gateway:v1", "-log-dir", "/var/log/ccodolo",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("apple gateway argv:\n got %v\nwant %v", got, want)
	}
}

// Nothing is published, and the only mount is the one the spec lists.
func TestGatewayPublishesNothingAndMountsOnlyTheLog(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		args, err := sidecarRunArgs(rt, gatewaySpec())
		if err != nil {
			t.Fatal(err)
		}
		mounts := 0
		for i, a := range args {
			switch a {
			case "--publish", "-p", "--publish-socket", "--privileged", "--cap-add":
				t.Errorf("%s: %s in the gateway argv", rt, a)
			case "--mount", "-v":
				mounts++
				if !strings.Contains(args[i+1], "/var/log/ccodolo") {
					t.Errorf("%s: unexpected mount %s", rt, args[i+1])
				}
			}
		}
		if mounts != 1 {
			t.Errorf("%s: %d mounts, want 1", rt, mounts)
		}
	}
}

func TestOtherSidecarArgs(t *testing.T) {
	if got := containerInspectArgs(RuntimeDocker, "n"); !reflect.DeepEqual(got, []string{"container", "inspect", "n"}) {
		t.Errorf("docker inspect = %v", got)
	}
	if got := containerInspectArgs(RuntimeApple, "n"); !reflect.DeepEqual(got, []string{"inspect", "n"}) {
		t.Errorf("apple inspect = %v", got)
	}
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		if got := loadExecArgs(rt, "n", "/usr/local/bin/ccodolo-git-gateway"); !reflect.DeepEqual(got, []string{"exec", "-i", "n", "/usr/local/bin/ccodolo-git-gateway", "load"}) {
			t.Errorf("%s load = %v", rt, got)
		}
	}
	if got := removeSidecarArgs(RuntimeDocker, "n"); !reflect.DeepEqual(got, [][]string{{"rm", "--force", "n"}}) {
		t.Errorf("docker remove = %v", got)
	}
	if got := removeSidecarArgs(RuntimeApple, "n"); !reflect.DeepEqual(got, [][]string{{"stop", "n"}, {"delete", "--force", "n"}}) {
		t.Errorf("apple remove = %v", got)
	}
	if got := listSidecarNetworksArgs(RuntimeDocker); !reflect.DeepEqual(got, []string{"network", "ls", "--filter", "label=ccodolo.role=network", "--format", "{{.ID}}"}) {
		t.Errorf("docker list = %v", got)
	}
	if got := listSidecarNetworksArgs(RuntimeApple); !reflect.DeepEqual(got, []string{"network", "list", "--format", "json"}) {
		t.Errorf("apple list = %v", got)
	}
	if got := inspectNetworksArgs([]string{"a", "b"}); !reflect.DeepEqual(got, []string{"network", "inspect", "a", "b"}) {
		t.Errorf("network inspect = %v", got)
	}
}

// --- parsing ---

func TestParseContainerInspect(t *testing.T) {
	for name, tc := range map[string]struct {
		rt      Runtime
		file    string
		running bool
		addr    string
	}{
		"docker running": {RuntimeDocker, "docker-container-inspect.json", true, "172.19.0.2"},
		"docker stopped": {RuntimeDocker, "docker-container-inspect-stopped.json", false, ""},
		"apple running":  {RuntimeApple, "apple-container-inspect.json", true, "192.168.64.3"},
	} {
		t.Run(name, func(t *testing.T) {
			st, err := parseContainerInspect(tc.rt, readTestdata(t, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if st.Running != tc.running || st.Addresses["ccodolosc-net-a1b2c3d4"] != tc.addr {
				t.Errorf("state = %+v", st)
			}
		})
	}
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		if _, err := parseContainerInspect(rt, []byte("not json")); err == nil {
			t.Errorf("%s: bad JSON was accepted", rt)
		}
		if _, err := parseContainerInspect(rt, []byte("[]")); err == nil {
			t.Errorf("%s: an empty list was accepted", rt)
		}
	}
}

// Apple's older shapes still give an address: a bare string status, a top
// level networks array and the old address field.
func TestParseAppleInspectOlderShapes(t *testing.T) {
	for name, doc := range map[string]string{
		"string status":      `[{"configuration":{"id":"x"},"status":"running","networks":[{"network":"n","address":"10.1.2.3/24"}]}]`,
		"top level networks": `[{"configuration":{"id":"x"},"status":{"state":"running"},"networks":[{"network":"n","ipv4Address":"10.1.2.3/24"}]}]`,
		"no prefix":          `[{"configuration":{"id":"x"},"status":{"state":"running","networks":[{"network":"n","ipv4Address":"10.1.2.3"}]}}]`,
	} {
		st, err := parseAppleContainerInspect([]byte(doc))
		if err != nil || !st.Running || st.Addresses["n"] != "10.1.2.3" {
			t.Errorf("%s: %+v, %v", name, st, err)
		}
	}
}

var cleanupNow = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

func TestStaleNetworksFromRecordedListings(t *testing.T) {
	dockerNets, err := parseDockerNetworks(readTestdata(t, "docker-networks.json"))
	if err != nil {
		t.Fatal(err)
	}
	appleNets, err := parseAppleNetworks(readTestdata(t, "apple-networks.json"), readTestdata(t, "apple-containers.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, nets := range map[string][]netInfo{"docker": dockerNets, "apple": appleNets} {
		t.Run(name, func(t *testing.T) {
			// aaaa0001 is old and empty: removed. bbbb0002 is five minutes
			// old: kept. cccc0003 has a container: kept. myapp, default and
			// eeee0005 do not carry our label: never touched, however old.
			got := staleNetworks(nets, cleanupNow, StaleNetworkAge)
			if want := []string{"ccodolosc-net-aaaa0001"}; !reflect.DeepEqual(got, want) {
				t.Errorf("stale = %v, want %v", got, want)
			}
			// The clock decides: later, the five minute one goes too.
			later := staleNetworks(nets, cleanupNow.Add(6*time.Minute), StaleNetworkAge)
			if want := []string{"ccodolosc-net-aaaa0001", "ccodolosc-net-bbbb0002"}; !reflect.DeepEqual(later, want) {
				t.Errorf("later = %v, want %v", later, want)
			}
			// Exactly ten minutes is not more than ten minutes.
			edge := []netInfo{{Name: "ccodolosc-net-ffff0006", Labels: map[string]string{LabelRole: RoleNetwork}, Created: cleanupNow.Add(-StaleNetworkAge)}}
			if got := staleNetworks(edge, cleanupNow, StaleNetworkAge); len(got) != 0 {
				t.Errorf("a network of exactly the age was removed: %v", got)
			}
			// An unknown age is never removed.
			unknown := []netInfo{{Name: "ccodolosc-net-ffff0006", Labels: map[string]string{LabelRole: RoleNetwork}}}
			if got := staleNetworks(unknown, cleanupNow, StaleNetworkAge); len(got) != 0 {
				t.Errorf("a network of unknown age was removed: %v", got)
			}
			// The label alone is not enough: the name has to be ours too.
			foreign := []netInfo{{Name: "someone-elses", Labels: map[string]string{LabelRole: RoleNetwork}, Created: cleanupNow.Add(-time.Hour)}}
			if got := staleNetworks(foreign, cleanupNow, StaleNetworkAge); len(got) != 0 {
				t.Errorf("a network with another name was removed: %v", got)
			}
		})
	}
}

// --- the seam ---

// fakeCLI records every invocation and answers from a script.
type fakeCLI struct {
	rt       Runtime
	calls    []Invocation
	respond  func(f *fakeCLI, inv Invocation) ([]byte, error)
	running  bool // what inspect says; set false once the gateway is removed
	slept    int
	hostKey  string
	id       string
	loadFail int // the first n loads fail with "not ready"
	// states, when set, is what each inspect says, one per call; the last one
	// repeats.
	states []string
}

func newFakeCLI(rt Runtime) *fakeCLI {
	return &fakeCLI{rt: rt, running: true, hostKey: "ssh-ed25519 AAAAgatewayhostkey", id: "a1b2c3d4"}
}

func (f *fakeCLI) backend() Backend {
	return Backend{Runtime: f.rt, Run: f.run, Sleep: func(context.Context, time.Duration) error { f.slept++; return nil }}
}

func (f *fakeCLI) run(_ context.Context, inv Invocation) ([]byte, error) {
	f.calls = append(f.calls, inv)
	if f.respond != nil {
		if out, err := f.respond(f, inv); out != nil || err != nil {
			return out, err
		}
	}
	return f.defaultAnswer(inv)
}

func (f *fakeCLI) defaultAnswer(inv Invocation) ([]byte, error) {
	switch what(inv.Args) {
	case "network create", "run":
		return []byte("id\n"), nil
	case "inspect", "container inspect":
		return f.inspectJSON(), nil
	case "exec":
		if f.loadFail > 0 {
			f.loadFail--
			return nil, &CLIError{What: "exec", Err: errors.New("exit status 1"), Stderr: "dial unix /run/ccodolo/gateway.sock: connect: no such file or directory"}
		}
		return []byte(fmt.Sprintf(`{"version":1,"host_key":%q,"signing_key":"ssh-ed25519 AAAAsigning"}`, f.hostKey)), nil
	}
	return []byte{}, nil
}

func (f *fakeCLI) inspectJSON() []byte {
	netName, name := SidecarName(RoleNetwork, f.id), SidecarName(RoleGitGateway, f.id)
	if len(f.states) > 0 {
		state := f.states[0]
		if len(f.states) > 1 {
			f.states = f.states[1:]
		}
		if f.rt == RuntimeApple {
			return []byte(fmt.Sprintf(`[{"id":%q,"configuration":{"id":%q},"status":{"state":%q,"networks":[{"network":%q,"ipv4Address":"192.168.64.3/24"}]}}]`, name, name, state, netName))
		}
		return []byte(fmt.Sprintf(`[{"State":{"Status":%q,"Running":%v},"NetworkSettings":{"Networks":{%q:{"IPAddress":"172.19.0.2"}}}}]`, state, state == "running", netName))
	}
	if f.rt == RuntimeApple {
		state := "running"
		if !f.running {
			state = "stopped"
		}
		return []byte(fmt.Sprintf(`[{"id":%q,"configuration":{"id":%q},"status":{"state":%q,"networks":[{"network":%q,"ipv4Address":"192.168.64.3/24"}]}}]`, name, name, state, netName))
	}
	return []byte(fmt.Sprintf(`[{"State":{"Running":%v},"NetworkSettings":{"Networks":{%q:{"IPAddress":"172.19.0.2"}}}}]`, f.running, netName))
}

// words returns the first two non flag words of each call, for order checks.
func (f *fakeCLI) words() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, what(c.Args))
	}
	return out
}

const (
	testToken = "TOKENTOKENTOKENTOKENTOKENTOKENTOKEN-abc"
	testKey   = "-----BEGIN OPENSSH PRIVATE KEY-----\nKEYKEYKEYKEYKEYKEYKEY\n-----END OPENSSH PRIVATE KEY-----\n"
)

func testDoc(t *testing.T) []byte {
	t.Helper()
	doc, err := gitwire.EncodeLoad(gitwire.LoadRequest{Version: gitwire.Version, Token: testToken, Sign: true, Email: "e@example.com", Hosts: []gitwire.Host{{Host: "github.com", Push: []string{"a/b"}}}}, []byte(testKey), nil)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func gitSpec(t *testing.T) GitSessionSpec {
	return GitSessionSpec{ID: "a1b2c3d4", Image: "docker.io/skwashd/ccodolo-git-gateway:v1", LogDir: "/home/u/.ccodolo/projects/p/sidecar/logs", Doc: testDoc(t)}
}

func TestStartGitOrderAndResult(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		t.Run(string(rt), func(t *testing.T) {
			f := newFakeCLI(rt)
			s, err := f.backend().StartGit(context.Background(), gitSpec(t))
			if err != nil {
				t.Fatal(err)
			}
			inspect := "container inspect"
			if rt == RuntimeApple {
				inspect = "inspect"
			}
			if want := []string{"network create", "run", inspect, "exec"}; !reflect.DeepEqual(f.words(), want) {
				t.Errorf("calls = %v, want %v", f.words(), want)
			}
			for _, c := range f.calls {
				if c.Binary != rt.Binary() {
					t.Errorf("call to %s, want %s", c.Binary, rt.Binary())
				}
			}
			wantAddr := map[Runtime]string{RuntimeDocker: "172.19.0.2", RuntimeApple: "192.168.64.3"}[rt]
			if s.Address != wantAddr || s.Reply.HostKey != f.hostKey || s.Reply.SigningKey == "" {
				t.Errorf("session = %+v", s)
			}
			// The gateway is started on the session's network, and the load
			// goes to the gateway's binary.
			run := strings.Join(f.calls[1].Args, " ")
			if !strings.Contains(run, "--network ccodolosc-net-a1b2c3d4") || !strings.Contains(run, "--name ccodolosc-git-a1b2c3d4") {
				t.Errorf("run = %s", run)
			}
			if got := f.calls[3].Args; !reflect.DeepEqual(got, []string{"exec", "-i", "ccodolosc-git-a1b2c3d4", gitwire.BinaryPath, "load"}) {
				t.Errorf("load argv = %v", got)
			}
			ex := s.RunExtras(testToken)
			if ex.Network != s.Network || ex.Secrets[0].Name != GitSessionVar || ex.Secrets[0].Value != testToken {
				t.Errorf("extras = %+v", ex)
			}
			wantEnv := []string{
				"CCODOLO_LIFELINE=" + wantAddr + ":7000", "CCODOLO_GIT_GATEWAY=" + wantAddr + ":2222", "CCODOLO_GIT_HOST=" + f.hostKey,
			}
			if !reflect.DeepEqual(ex.Env, wantEnv) {
				t.Errorf("env = %v, want %v", ex.Env, wantEnv)
			}
		})
	}
}

// The token and the key are in the standard input of load, and nowhere else.
func TestSecretsAreOnlyInTheStandardInputOfLoad(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		t.Run(string(rt), func(t *testing.T) {
			f := newFakeCLI(rt)
			if _, err := f.backend().StartGit(context.Background(), gitSpec(t)); err != nil {
				t.Fatal(err)
			}
			scanCalls(t, f)
		})
	}
}

// scanCalls checks every recorded invocation: the token and the key bytes are
// in no argv and in no environment, name or value, and are in the standard
// input of the load call only.
func scanCalls(t *testing.T, f *fakeCLI) {
	t.Helper()
	secretsText := []string{testToken, "KEYKEYKEY", "BEGIN OPENSSH"}
	loads := 0
	for _, c := range f.calls {
		for _, s := range secretsText {
			if strings.Contains(strings.Join(c.Args, "\x00"), s) {
				t.Errorf("a secret is in argv: %v", c.Args)
			}
			if strings.Contains(strings.Join(c.Env, "\x00"), s) {
				t.Errorf("a secret is in the environment of %v", c.Args)
			}
		}
		if len(c.Env) != 0 {
			t.Errorf("a sidecar call carries an environment: %v", c.Args)
		}
		isLoad := what(c.Args) == "exec"
		if len(c.Stdin) > 0 && !isLoad {
			t.Errorf("standard input on a call that is not load: %v", c.Args)
		}
		if isLoad {
			loads++
			if !strings.Contains(string(c.Stdin), testToken) || !strings.Contains(string(c.Stdin), "KEYKEYKEY") {
				t.Errorf("load did not get the token and the key on standard input")
			}
		}
	}
	if loads == 0 {
		t.Error("no load call")
	}
}

func TestLoadIsTriedAgainWhileTheGatewayStarts(t *testing.T) {
	f := newFakeCLI(RuntimeDocker)
	f.loadFail = 2
	if _, err := f.backend().StartGit(context.Background(), gitSpec(t)); err != nil {
		t.Fatal(err)
	}
	loads := 0
	for _, c := range f.calls {
		if what(c.Args) == "exec" {
			loads++
		}
	}
	if loads != 3 || f.slept != 2 {
		t.Errorf("%d loads and %d waits, want 3 and 2", loads, f.slept)
	}
	scanCalls(t, f)
}

// A refused load stops the gateway: its message is returned, and not a later
// "connection refused" from another try.
func TestRefusedLoadReturnsTheFirstMessage(t *testing.T) {
	f := newFakeCLI(RuntimeDocker)
	f.respond = func(f *fakeCLI, inv Invocation) ([]byte, error) {
		if what(inv.Args) == "exec" {
			f.running = false // the gateway exits on a refused document
			return nil, &CLIError{What: "exec", Err: errors.New("exit status 1"), Stderr: "settings refused: a host has no host_key"}
		}
		return nil, nil
	}
	_, err := f.backend().StartGit(context.Background(), gitSpec(t))
	if err == nil || !strings.Contains(err.Error(), "settings refused: a host has no host_key") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "KEYKEYKEY") {
		t.Errorf("the error holds a secret: %v", err)
	}
}

// --- cleanup ---

// cleanedUp checks that the calls after the failure stop the gateway and
// remove the network, in that order, on the right runtime.
func cleanedUp(t *testing.T, f *fakeCLI, gatewayMade bool) {
	t.Helper()
	var stop, netRm = -1, -1
	for i, c := range f.calls {
		w := strings.Join(c.Args, " ")
		switch {
		case strings.HasPrefix(w, "rm --force ccodolosc-git-") || strings.HasPrefix(w, "stop ccodolosc-git-"):
			if stop < 0 {
				stop = i
			}
		case strings.HasPrefix(w, "network rm ccodolosc-net-") || strings.HasPrefix(w, "network delete ccodolosc-net-"):
			netRm = i
		}
	}
	if netRm < 0 {
		t.Errorf("the network was not removed: %v", f.words())
	}
	if gatewayMade && (stop < 0 || stop > netRm) {
		t.Errorf("the gateway was not stopped before the network was removed: %v", f.words())
	}
}

func TestEveryFailureAfterTheNetworkStopsTheGatewayAndRemovesIt(t *testing.T) {
	steps := []string{"run", "inspect", "exec"}
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		for _, step := range steps {
			t.Run(string(rt)+"/"+step+" fails", func(t *testing.T) {
				f := newFakeCLI(rt)
				f.respond = func(f *fakeCLI, inv Invocation) ([]byte, error) {
					w := what(inv.Args)
					if w == "container inspect" {
						w = "inspect"
					}
					if w == step {
						f.running = false
						return nil, &CLIError{What: w, Err: errors.New("exit status 1"), Stderr: "boom"}
					}
					return nil, nil
				}
				s, err := f.backend().StartGit(context.Background(), gitSpec(t))
				if err == nil || s != nil {
					t.Fatalf("session = %v, err = %v", s, err)
				}
				cleanedUp(t, f, true)
				scanCalls2(t, f)
			})
		}
		t.Run(string(rt)+"/network create fails", func(t *testing.T) {
			f := newFakeCLI(rt)
			f.respond = func(_ *fakeCLI, inv Invocation) ([]byte, error) {
				if what(inv.Args) == "network create" {
					return nil, &CLIError{What: "network create", Err: errors.New("exit status 1")}
				}
				return nil, nil
			}
			if _, err := f.backend().StartGit(context.Background(), gitSpec(t)); err == nil {
				t.Fatal("no error")
			}
			if got := f.words(); len(got) != 1 {
				t.Errorf("calls after a failed network create: %v", got)
			}
		})
		t.Run(string(rt)+"/the reply cannot be read", func(t *testing.T) {
			f := newFakeCLI(rt)
			f.respond = func(_ *fakeCLI, inv Invocation) ([]byte, error) {
				if what(inv.Args) == "exec" {
					return []byte("not json"), nil
				}
				return nil, nil
			}
			if _, err := f.backend().StartGit(context.Background(), gitSpec(t)); err == nil {
				t.Fatal("no error")
			}
			cleanedUp(t, f, true)
		})
		t.Run(string(rt)+"/the reply has no host key", func(t *testing.T) {
			f := newFakeCLI(rt)
			f.hostKey = ""
			if _, err := f.backend().StartGit(context.Background(), gitSpec(t)); err == nil {
				t.Fatal("no error")
			}
			cleanedUp(t, f, true)
		})
		t.Run(string(rt)+"/the interface version differs", func(t *testing.T) {
			f := newFakeCLI(rt)
			f.respond = func(_ *fakeCLI, inv Invocation) ([]byte, error) {
				if what(inv.Args) == "exec" {
					return []byte(`{"version":2,"host_key":"ssh-ed25519 AAAA"}`), nil
				}
				return nil, nil
			}
			_, err := f.backend().StartGit(context.Background(), gitSpec(t))
			if err == nil || !strings.Contains(err.Error(), "interface version") {
				t.Fatalf("err = %v", err)
			}
			cleanedUp(t, f, true)
		})
	}
}

// scanCalls2 is scanCalls for a run that may have stopped before load.
func scanCalls2(t *testing.T, f *fakeCLI) {
	t.Helper()
	for _, c := range f.calls {
		for _, s := range []string{testToken, "KEYKEYKEY"} {
			if strings.Contains(strings.Join(c.Args, "\x00"), s) || strings.Contains(strings.Join(c.Env, "\x00"), s) {
				t.Errorf("a secret is in a call: %v", c.Args)
			}
		}
	}
}

// Ctrl+C at each point does the same: the context ends, the gateway stops and
// the network goes.
func TestCancelAtEachPointCleansUp(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		for after := 1; after <= 4; after++ {
			t.Run(fmt.Sprintf("%s/cancel during call %d", rt, after), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f := newFakeCLI(rt)
				n := 0
				f.respond = func(f *fakeCLI, inv Invocation) ([]byte, error) {
					// Cleanup calls run on a context of their own.
					if strings.HasPrefix(strings.Join(inv.Args, " "), "rm ") || strings.HasPrefix(strings.Join(inv.Args, " "), "stop ") ||
						strings.HasPrefix(strings.Join(inv.Args, " "), "delete ") || strings.HasPrefix(strings.Join(inv.Args, " "), "network rm") ||
						strings.HasPrefix(strings.Join(inv.Args, " "), "network delete") {
						return nil, nil
					}
					n++
					if n == after {
						cancel()
						return nil, ctx.Err()
					}
					return nil, nil
				}
				s, err := f.backend().StartGit(ctx, gitSpec(t))
				if err == nil || s != nil {
					t.Fatalf("session = %v, err = %v", s, err)
				}
				if !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want the cancel", err)
				}
				cleanedUp(t, f, after > 1)
			})
		}
		// Cancel after the last step, before the caller starts the agent.
		t.Run(string(rt)+"/cancel after load", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			f := newFakeCLI(rt)
			f.respond = func(f *fakeCLI, inv Invocation) ([]byte, error) {
				if what(inv.Args) == "exec" {
					cancel()
					return []byte(fmt.Sprintf(`{"version":1,"host_key":%q}`, f.hostKey)), nil
				}
				return nil, nil
			}
			if s, err := f.backend().StartGit(ctx, gitSpec(t)); err == nil || s != nil {
				t.Fatalf("session = %v, err = %v", s, err)
			}
			cleanedUp(t, f, true)
		})
	}
}

func TestStopIsIdempotent(t *testing.T) {
	f := newFakeCLI(RuntimeDocker)
	s, err := f.backend().StartGit(context.Background(), gitSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.calls)
	_ = s.Stop()
	_ = s.Stop()
	if got := len(f.calls) - before; got != 2 { // rm --force, network rm
		t.Errorf("%d calls for two stops, want 2: %v", got, f.words())
	}
}

// --- the stale cleanup through the seam ---

func TestCleanStaleNetworksThroughTheSeam(t *testing.T) {
	t.Run("docker", func(t *testing.T) {
		f := newFakeCLI(RuntimeDocker)
		f.respond = func(_ *fakeCLI, inv Invocation) ([]byte, error) {
			switch what(inv.Args) {
			case "network ls":
				return []byte("n1\nn2\nn3\nn5\n"), nil
			case "network inspect":
				return readTestdata(t, "docker-networks.json"), nil
			}
			return nil, nil
		}
		removed, err := f.backend().CleanStaleNetworks(context.Background(), cleanupNow)
		if err != nil || !reflect.DeepEqual(removed, []string{"ccodolosc-net-aaaa0001"}) {
			t.Fatalf("removed %v, %v", removed, err)
		}
		last := f.calls[len(f.calls)-1].Args
		if !reflect.DeepEqual(last, []string{"network", "rm", "ccodolosc-net-aaaa0001"}) {
			t.Errorf("last call = %v", last)
		}
	})
	t.Run("docker with none of ours", func(t *testing.T) {
		f := newFakeCLI(RuntimeDocker)
		f.respond = func(_ *fakeCLI, inv Invocation) ([]byte, error) {
			if what(inv.Args) == "network ls" {
				return []byte("\n"), nil
			}
			return nil, nil
		}
		removed, err := f.backend().CleanStaleNetworks(context.Background(), cleanupNow)
		if err != nil || len(removed) != 0 || len(f.calls) != 1 {
			t.Errorf("removed %v, %v, calls %v", removed, err, f.words())
		}
	})
	t.Run("apple", func(t *testing.T) {
		f := newFakeCLI(RuntimeApple)
		f.respond = func(_ *fakeCLI, inv Invocation) ([]byte, error) {
			switch what(inv.Args) {
			case "network list":
				return readTestdata(t, "apple-networks.json"), nil
			case "ls":
				return readTestdata(t, "apple-containers.json"), nil
			}
			return nil, nil
		}
		removed, err := f.backend().CleanStaleNetworks(context.Background(), cleanupNow)
		if err != nil || !reflect.DeepEqual(removed, []string{"ccodolosc-net-aaaa0001"}) {
			t.Fatalf("removed %v, %v", removed, err)
		}
		last := f.calls[len(f.calls)-1].Args
		if !reflect.DeepEqual(last, []string{"network", "delete", "ccodolosc-net-aaaa0001"}) {
			t.Errorf("last call = %v", last)
		}
	})
	t.Run("a listing that fails", func(t *testing.T) {
		f := newFakeCLI(RuntimeDocker)
		f.respond = func(_ *fakeCLI, _ Invocation) ([]byte, error) {
			return nil, &CLIError{What: "network ls", Err: errors.New("exit status 1")}
		}
		if _, err := f.backend().CleanStaleNetworks(context.Background(), cleanupNow); err == nil {
			t.Error("no error")
		}
	})
}

// --- runArgs with extras ---

func claudeMeta(t *testing.T) agent.Meta {
	t.Helper()
	a, err := agent.Parse("claude")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := agent.Get(a)
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

// With no extras, the argv is the one that every launch had. The existing
// fixture holds the literal expectation for both runtimes: an empty struct
// adds nothing either.
func TestRunArgsWithNoExtrasIsTodaysArgv(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		t.Run(string(rt), func(t *testing.T) {
			memory := ""
			if rt == RuntimeApple {
				memory = defaultAppleMemory
			}
			args, projectPath, workdir := runArgsFixture(t, rt, memory)
			want := expectedRunArgs(rt, projectPath, workdir, "CCODOLO_TEST_SET", memory)
			if !reflect.DeepEqual(args, want) {
				t.Errorf("nil extras changed the argv:\n got %v\nwant %v", args, want)
			}
			meta := claudeMeta(t)
			cfg := &config.Config{Agent: "claude"}
			base := t.TempDir()
			plain, err := runArgs(rt, cfg, meta, "p", base, base, "n", "/workspace/p/wd", "img", 2, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			empty, err := runArgs(rt, cfg, meta, "p", base, base, "n", "/workspace/p/wd", "img", 2, nil, nil, &RunExtras{})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(plain, empty) {
				t.Errorf("an empty RunExtras changed the argv:\n%v\n%v", plain, empty)
			}
		})
	}
}

func TestRunArgsWithExtras(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		t.Run(string(rt), func(t *testing.T) {
			f := newFakeCLI(rt)
			s, err := f.backend().StartGit(context.Background(), gitSpec(t))
			if err != nil {
				t.Fatal(err)
			}
			extras := s.RunExtras(testToken)
			base := t.TempDir()
			cfg := &config.Config{Agent: "claude"}
			plain, _ := runArgs(rt, cfg, claudeMeta(t), "p", base, base, "n", "/workspace/p/wd", "img", 2, nil, nil, nil)
			got, err := runArgs(rt, cfg, claudeMeta(t), "p", base, base, "n", "/workspace/p/wd", "img", 2, secrets.Names(extras.Secrets), nil, extras)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(got, "\x00")
			if strings.Contains(joined, testToken) {
				t.Fatalf("the token is in argv: %v", got)
			}
			for _, want := range []string{
				"--network\x00ccodolosc-net-a1b2c3d4",
				"-e\x00CCODOLO_LIFELINE=", "-e\x00CCODOLO_GIT_GATEWAY=", "-e\x00CCODOLO_GIT_HOST=ssh-ed25519 AAAAgatewayhostkey",
				"-e\x00CCODOLO_GIT_SESSION\x00", // a bare name
			} {
				if !strings.Contains(joined, want) {
					t.Errorf("argv lacks %q: %v", want, got)
				}
			}
			// Removing what the extras added gives the plain argv back.
			var stripped []string
			for i := 0; i < len(got); i++ {
				a := got[i]
				if a == "--label" && got[i+1] == "ccodolo.session=a1b2c3d4" {
					i++
					continue
				}
				if a == "--network" || (a == "-e" && (strings.HasPrefix(got[i+1], "CCODOLO_LIFELINE=") || strings.HasPrefix(got[i+1], "CCODOLO_GIT_"))) {
					i++
					continue
				}
				stripped = append(stripped, a)
			}
			if !reflect.DeepEqual(stripped, plain) {
				t.Errorf("the extras changed more than they should:\n got %v\nwant %v", stripped, plain)
			}
			// The value is in the environment for the CLI, which is where
			// execCLI takes it from, and only the token.
			env := secretEnv(extras.Secrets)
			if !reflect.DeepEqual(env, []string{GitSessionVar + "=" + testToken}) {
				t.Errorf("env = %v", env)
			}
		})
	}
}

// lookupArgs is unchanged: a lookup never joins a session network and never
// carries a sidecar variable.
func TestLookupArgsIsUnchangedBySidecars(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		base := t.TempDir()
		got, err := lookupArgs(rt, &config.Config{Agent: "claude"}, claudeMeta(t), base, "ccodolo-p-lookup-202612271200", "img", 2, []string{"--x"})
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(got, " ")
		for _, bad := range []string{"--network", "CCODOLO_GIT", "CCODOLO_LIFELINE", "ccodolosc"} {
			if strings.Contains(joined, bad) {
				t.Errorf("%s: lookup argv has %q: %v", rt, bad, got)
			}
		}
		want := []string{"run", "--rm", "-i"}
		if rt == RuntimeApple {
			want = append(want, "--memory", "4g")
		}
		want = append(want, "--cpus", "2", "--cap-drop", "ALL")
		if rt == RuntimeDocker {
			want = append(want, "--security-opt", "no-new-privileges", "--pids-limit", "4096")
		}
		want = append(want, "--name", "ccodolo-p-lookup-202612271200", "-w", "/tmp")
		for _, m := range agentMounts(base, claudeMeta(t)) {
			pair, _ := mountArg(rt, m.src, m.dst, m.readOnly)
			want = append(want, pair...)
		}
		want = append(want, "-e", "CCODOLO_TMUX=0", "img", "--x")
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s lookup argv changed:\n got %v\nwant %v", rt, got, want)
		}
	}
}

// --- CheckMounts and the sidecar directory ---

func TestCheckMountsRefusesTheSidecarDirectory(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	projectPath := filepath.Join(home, ".ccodolo", "projects", "p")
	sidecar := filepath.Join(projectPath, "sidecar")
	logs := filepath.Join(sidecar, "logs")
	for _, d := range []string{logs, filepath.Join(root, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(sidecar, filepath.Join(root, "link-to-sidecar")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := os.Symlink(projectPath, filepath.Join(root, "link-to-project")); err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()

	for name, tc := range map[string]struct {
		host string
		bad  bool
	}{
		"the directory itself":     {sidecar, true},
		"a parent":                 {projectPath, true},
		"a distant parent":         {home, true},
		"a child":                  {logs, true},
		"a symlink to it":          {filepath.Join(root, "link-to-sidecar"), true},
		"a symlink to its parent":  {filepath.Join(root, "link-to-project"), true},
		"a path through a symlink": {filepath.Join(root, "link-to-project", "sidecar", "logs"), true},
		"an unrelated path":        {filepath.Join(root, "other"), false},
		"the project directory's sibling": {func() string {
			p := filepath.Join(home, ".ccodolo", "projects", "p2")
			_ = os.MkdirAll(p, 0o755)
			return p
		}(), false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{Agent: "claude", Volumes: []config.Volume{{Host: tc.host, Container: "/mnt/x"}}}
			err := CheckMounts(RuntimeDocker, cfg, workdir, projectPath)
			if tc.bad && (err == nil || !strings.Contains(err.Error(), "sidecar directory")) {
				t.Errorf("err = %v, want a refusal", err)
			}
			if !tc.bad && err != nil {
				t.Errorf("err = %v, want none", err)
			}
		})
	}

	t.Run("a sidecar directory that does not exist yet, with [git] on", func(t *testing.T) {
		fresh := filepath.Join(home, ".ccodolo", "projects", "fresh")
		if err := os.MkdirAll(fresh, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{Agent: "claude", Git: &config.GitConfig{Key: "~/k"}, Volumes: []config.Volume{{Host: fresh, Container: "/mnt/x"}}}
		if err := CheckMounts(RuntimeDocker, cfg, workdir, fresh); err == nil {
			t.Error("a volume that contains the future sidecar directory was accepted")
		}
	})
	t.Run("a launch that never used a sidecar is not changed", func(t *testing.T) {
		fresh := filepath.Join(home, ".ccodolo", "projects", "plain")
		if err := os.MkdirAll(fresh, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{Agent: "claude", Volumes: []config.Volume{{Host: fresh, Container: "/mnt/x"}}}
		if err := CheckMounts(RuntimeDocker, cfg, workdir, fresh); err != nil {
			t.Errorf("a default launch was stopped: %v", err)
		}
	})
}

func TestPathWithin(t *testing.T) {
	sep := string(filepath.Separator)
	for _, tc := range []struct {
		parent, child string
		fold, want    bool
	}{
		{sep + "a", sep + "a", false, true},
		{sep + "a", sep + "a" + sep + "b", false, true},
		{sep + "a" + sep + "b", sep + "a", false, false},
		{sep + "a", sep + "ab", false, false},
		{sep + "A", sep + "a" + sep + "b", false, runtime.GOOS == "windows"}, // Windows paths have no case
		{sep + "A", sep + "a" + sep + "b", true, true},
	} {
		if got := pathWithin(tc.parent, tc.child, tc.fold); got != tc.want {
			t.Errorf("pathWithin(%q, %q, %v) = %v", tc.parent, tc.child, tc.fold, got)
		}
	}
}

func TestCLIErrorNamesTheCallAndNotTheArguments(t *testing.T) {
	if got := what([]string{"exec", "-i", "name", "/bin/x", "load"}); got != "exec" {
		t.Errorf("what = %q", got)
	}
	e := &CLIError{What: "network create", Err: errors.New("exit status 1"), Stderr: " boom \n"}
	if e.Error() != "network create failed: exit status 1: boom" {
		t.Errorf("error = %q", e.Error())
	}
	if !errors.Is(e, e.Err) {
		t.Error("the error does not unwrap")
	}
}

// The working directory is bound writable, so it gets the same check as a
// volume: a parent of the sidecar directory, the directory itself, a child, a
// symbolic link to it, and an unrelated directory.
func TestCheckMountsRefusesAWorkingDirectoryThatHoldsTheSidecarDirectory(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	projectPath := filepath.Join(home, ".ccodolo", "projects", "p")
	sidecar := filepath.Join(projectPath, "sidecar")
	logs := filepath.Join(sidecar, "logs")
	for _, d := range []string{logs, filepath.Join(root, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(sidecar, filepath.Join(root, "link")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	for name, tc := range map[string]struct {
		workdir string
		bad     bool
	}{
		"a parent (the home directory)": {home, true},
		"the project directory":         {projectPath, true},
		"the directory itself":          {sidecar, true},
		"a child":                       {logs, true},
		"a symlink to it":               {filepath.Join(root, "link"), true},
		"an unrelated directory":        {filepath.Join(root, "other"), false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{Agent: "claude", Git: &config.GitConfig{Key: "~/k"}}
			err := CheckMounts(RuntimeDocker, cfg, tc.workdir, projectPath)
			if tc.bad && (err == nil || !strings.Contains(err.Error(), "sidecar directory")) {
				t.Errorf("err = %v, want a refusal", err)
			}
			if !tc.bad && err != nil {
				t.Errorf("err = %v", err)
			}
		})
	}
	// With no sidecar in use, the launch is as it was.
	cfg := &config.Config{Agent: "claude"}
	other := filepath.Join(root, "home2")
	_ = os.MkdirAll(filepath.Join(other, ".ccodolo", "projects", "q"), 0o755)
	if err := CheckMounts(RuntimeDocker, cfg, other, filepath.Join(other, ".ccodolo", "projects", "q")); err != nil {
		t.Errorf("a launch with no sidecar was stopped: %v", err)
	}
}

// The states a container can report. Docker: created, running, paused,
// restarting, removing, exited, dead (State.Status). Apple: unknown, stopped,
// running, stopping (RuntimeStatus in ContainerResource/Container/
// RuntimeStatus.swift, the same at tags 1.2.0 and 1.8.0). A state that leads
// to running is waited through, and one that does not stops the launch at once.
func TestSidecarAddressWaitsThroughStatesThatMayStart(t *testing.T) {
	waits := map[Runtime][]string{
		RuntimeDocker: {"created", "restarting", "paused"},
		RuntimeApple:  {"unknown"},
	}
	for rt, states := range waits {
		for _, st := range states {
			t.Run(string(rt)+"/"+st+" then running", func(t *testing.T) {
				f := newFakeCLI(rt)
				f.states = []string{st, st, "running"}
				addr, err := f.backend().SidecarAddress(context.Background(), "ccodolosc-git-a1b2c3d4", "ccodolosc-net-a1b2c3d4")
				if err != nil || addr == "" || f.slept != 2 {
					t.Errorf("addr %q, err %v, waits %d", addr, err, f.slept)
				}
			})
			t.Run(string(rt)+"/"+st+" for ever", func(t *testing.T) {
				f := newFakeCLI(rt)
				f.states = []string{st}
				_, err := f.backend().SidecarAddress(context.Background(), "ccodolosc-git-a1b2c3d4", "ccodolosc-net-a1b2c3d4")
				if err == nil || !strings.Contains(err.Error(), `last state "`+st+`"`) {
					t.Errorf("err = %v, want the last state named", err)
				}
			})
		}
	}
}

func TestSidecarAddressFailsAtOnceOnAStateThatMeansStopped(t *testing.T) {
	finals := map[Runtime][]string{
		RuntimeDocker: {"exited", "dead", "removing"},
		RuntimeApple:  {"stopped", "stopping"},
	}
	for rt, states := range finals {
		for _, st := range states {
			t.Run(string(rt)+"/"+st, func(t *testing.T) {
				f := newFakeCLI(rt)
				f.states = []string{st}
				_, err := f.backend().SidecarAddress(context.Background(), "ccodolosc-git-a1b2c3d4", "ccodolosc-net-a1b2c3d4")
				if err == nil || !strings.Contains(err.Error(), "stopped right after it started") || !strings.Contains(err.Error(), st) {
					t.Errorf("err = %v", err)
				}
				if f.slept != 0 || len(f.calls) != 1 {
					t.Errorf("it waited: %d waits, %d calls", f.slept, len(f.calls))
				}
			})
		}
	}
}

// Load's check that the gateway is still there follows the same rule.
func TestLoadRetriesWhileTheGatewayIsInAStateThatMayStart(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		f := newFakeCLI(rt)
		f.loadFail = 1
		f.states = []string{map[Runtime]string{RuntimeDocker: "created", RuntimeApple: "unknown"}[rt], "running"}
		if _, err := f.backend().Load(context.Background(), "ccodolosc-git-a1b2c3d4", gitwire.BinaryPath, []byte("{}")); err != nil {
			t.Errorf("%s: %v", rt, err)
		}
	}
}
