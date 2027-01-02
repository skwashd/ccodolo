package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/extensions"
	"github.com/skwashd/ccodolo/internal/gitkey"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// gitFixture is a launch with [git] on whose runtime, key prompt and agent
// start are stand ins. It records everything in rec.calls, in order, so a test
// can check the order of the steps.
type gitFixture struct {
	t           *testing.T
	rec         *launchRecorder
	projectPath string
	cli         *gitFakeCLI
	keys        []*gitkey.Key
	keyFile     string
	keyText     string

	runExtras *docker.RunExtras
	runVars   []secrets.Var
	runCfg    *config.Config
	runArgv   []string

	cancel    context.CancelFunc
	runErrVal error
}

// gitFakeCLI answers the runtime calls of a gateway session.
type gitFakeCLI struct {
	f       *gitFixture
	calls   []docker.Invocation
	network string
	running bool
	// failOn names a call that fails: "network create", "run", "inspect"
	// or "exec". cancelOn names one that ends the launch's context instead.
	failOn, cancelOn string
	hostKey          string
}

func (c *gitFakeCLI) kind(args []string) string {
	switch {
	case len(args) >= 2 && args[0] == "network":
		return "network " + args[1]
	case len(args) >= 2 && args[0] == "container":
		return "inspect"
	case len(args) > 0 && args[0] == "inspect":
		return "inspect"
	case len(args) > 0:
		return args[0]
	}
	return ""
}

func (c *gitFakeCLI) run(ctx context.Context, inv docker.Invocation) ([]byte, error) {
	// The launch lists the running sidecars before it prunes old logs. That is not
	// a step of the launch that these tests count.
	if len(inv.Args) > 0 && inv.Args[0] == "ps" {
		return nil, nil
	}
	// The document is cleared once load is sent, so keep a copy to read.
	inv.Stdin = bytes.Clone(inv.Stdin)
	c.calls = append(c.calls, inv)
	k := c.kind(inv.Args)
	label := map[string]string{
		"network create": "net", "run": "gateway", "inspect": "inspect", "exec": "load",
		"rm": "stop", "network rm": "netrm", "network ls": "netls", "network inspect": "netinspect",
	}[k]
	c.f.rec.calls = append(c.f.rec.calls, label)
	if c.cancelOn == k && c.f.cancel != nil {
		c.f.cancel()
		return nil, ctx.Err()
	}
	if c.failOn == k {
		if k == "exec" {
			c.running = false
		}
		return nil, &docker.CLIError{What: k, Err: errors.New("exit status 1"), Stderr: "boom"}
	}
	switch k {
	case "network create":
		c.network = inv.Args[len(inv.Args)-1]
		c.running = true
		return []byte("id\n"), nil
	case "inspect":
		return []byte(fmt.Sprintf(`[{"State":{"Running":%v},"NetworkSettings":{"Networks":{%q:{"IPAddress":"172.19.0.2"}}}}]`, c.running, c.network)), nil
	case "exec":
		return []byte(fmt.Sprintf(`{"version":1,"host_key":%q,"signing_key":"ssh-ed25519 AAAAsigning"}`, c.hostKey)), nil
	case "network ls":
		return nil, nil
	}
	return []byte{}, nil
}

// sequence is a reader of 0, 1, 2 ... so the session id and the token are
// known to the test.
type sequence struct{ n byte }

func (s *sequence) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = s.n
		s.n++
	}
	return len(p), nil
}

func expectedToken() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

const expectedSession = "20212223"

func setupGit(t *testing.T, global, project string) *gitFixture {
	t.Helper()
	rec, projectPath := setupLaunch(t, global, project)
	f := &gitFixture{t: t, rec: rec, projectPath: projectPath}
	f.cli = &gitFakeCLI{f: f, hostKey: "ssh-ed25519 AAAAgatewayhostkey"}

	// A real key on disk, where gitGlobal says it is.
	home := os.Getenv("HOME")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = pub
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	f.keyText = string(pem.EncodeToMemory(block))
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.keyFile = filepath.Join(home, ".ssh", "id_ed25519")
	if err := os.WriteFile(f.keyFile, []byte(f.keyText), 0o600); err != nil {
		t.Fatal(err)
	}

	oldB, oldK, oldR, oldN, oldRand, oldCtx := gitBackend, gitKeyLoad, dockerRunWith, gitNow, gitRandom, gitContext
	t.Cleanup(func() {
		gitBackend, gitKeyLoad, dockerRunWith, gitNow, gitRandom, gitContext = oldB, oldK, oldR, oldN, oldRand, oldCtx
	})
	gitBackend = func(rt docker.Runtime) docker.Backend {
		return docker.Backend{Runtime: rt, Run: f.cli.run, Sleep: func(context.Context, time.Duration) error { return nil }}
	}
	gitKeyLoad = func(ctx context.Context, ref string, prompt gitkey.Prompt) (*gitkey.Key, error) {
		f.rec.calls = append(f.rec.calls, "key")
		if f.cancel != nil && f.cli.cancelOn == "key" {
			f.cancel()
			return nil, ctx.Err()
		}
		k, err := gitkey.Load(ctx, ref, prompt)
		if err == nil {
			f.keys = append(f.keys, k)
		}
		return k, err
	}
	dockerRunWith = func(_ docker.Runtime, c *config.Config, _, _, _ string, a []string, vars []secrets.Var, extras *docker.RunExtras) error {
		f.rec.calls = append(f.rec.calls, "run")
		f.runCfg, f.runArgv, f.runVars, f.runExtras = c, a, vars, extras
		return f.runErrVal
	}
	gitRandom = &sequence{}
	gitNow = func() time.Time {
		if f.cli.cancelOn == "apply" && f.cancel != nil {
			f.cancel()
		}
		return time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	}
	gitContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		f.cancel = cancel
		return ctx, cancel
	}
	return f
}

func (f *gitFixture) launch() error { return runRoot(rootCmd, nil) }

// assertNoSessionLogDir fails when logs/ holds a directory: a launch that did
// not start its sidecars leaves no empty log directory behind, which net log
// would take for the newest session.
func (f *gitFixture) assertNoSessionLogDir() {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.projectPath, "sidecar", "logs"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range entries {
		f.t.Errorf("the failed launch left %s in logs", e.Name())
	}
}

// allCalls returns every call that went to the runtime.
func (f *gitFixture) sawStopAndNetworkRemoval() (stopped, removed bool) {
	for _, c := range f.cli.calls {
		w := strings.Join(c.Args, " ")
		if strings.HasPrefix(w, "rm --force ccodolosc-git-"+expectedSession) {
			stopped = true
		}
		if strings.HasPrefix(w, "network rm ccodolosc-net-"+expectedSession) {
			removed = true
		}
	}
	return stopped, removed
}

const gitLaunchGlobal = gitGlobal

func TestGitLaunchStartsTheGatewayBeforeTheAgent(t *testing.T) {
	f := setupGit(t, gitLaunchGlobal, projectClaude)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	// The image is built first, then the key is loaded, then the session is
	// made in order, then the agent starts. netls is the stale cleanup.
	want := []string{"build", "key", "netls", "net", "gateway", "inspect", "load", "run"}
	if !slices.Equal(f.rec.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.rec.calls, want)
	}
	if f.runExtras == nil || f.runExtras.Network != "ccodolosc-net-"+expectedSession {
		t.Fatalf("extras = %+v", f.runExtras)
	}
	wantEnv := []string{"CCODOLO_LIFELINE=172.19.0.2:7000", "CCODOLO_GIT_GATEWAY=172.19.0.2:2222", "CCODOLO_GIT_HOST=" + f.cli.hostKey}
	if !slices.Equal(f.runExtras.Env, wantEnv) {
		t.Errorf("env = %v", f.runExtras.Env)
	}
	// The git settings are in the config the agent was started with.
	env := f.runCfg.Environment
	if env["GIT_CONFIG_COUNT"] == "" || !hasValue(env, "user.email") || !hasValue(env, "dave@example.com") || !hasValue(env, "key::ssh-ed25519 AAAAsigning") {
		t.Errorf("environment = %v", env)
	}
	if f.cli.calls[len(f.cli.calls)-1].Args[0] != "exec" {
		t.Errorf("the last runtime call before the agent should be load, got %v", f.cli.calls[len(f.cli.calls)-1].Args)
	}
	// The gateway got the hosts the config lists, and the session token.
	var doc gitwire.LoadRequest
	load := f.cli.calls[len(f.cli.calls)-1]
	if err := jsonUnmarshalLoad(load.Stdin, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Token != expectedToken() || !doc.Sign || doc.Email != "dave@example.com" ||
		!reflect.DeepEqual(doc.Hosts, []gitwire.Host{{Host: "github.com", Push: []string{"acme/tools"}}}) {
		t.Errorf("load document = %+v", doc)
	}
	if !strings.HasPrefix(doc.PrivateKey, "-----BEGIN OPENSSH PRIVATE KEY-----") {
		t.Error("the key was not sent")
	}
}

func hasValue(env map[string]string, want string) bool {
	for _, v := range env {
		if v == want {
			return true
		}
	}
	return false
}

// The default is untouched: no section means no runtime call of ours and the
// plain run.
func TestNoGitSectionTouchesNoSidecarCode(t *testing.T) {
	f := setupGit(t, "", projectClaude)
	gitBackend = func(docker.Runtime) docker.Backend {
		t.Error("a launch without [git] reached the sidecar backend")
		return docker.Backend{}
	}
	gitKeyLoad = func(context.Context, string, gitkey.Prompt) (*gitkey.Key, error) {
		t.Error("a launch without [git] loaded a key")
		return nil, errors.New("no")
	}
	dockerRunWith = func(docker.Runtime, *config.Config, string, string, string, []string, []secrets.Var, *docker.RunExtras) error {
		t.Error("a launch without [git] used the sidecar run")
		return nil
	}
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.rec.calls, []string{"build", "run"}) {
		t.Errorf("calls = %v", f.rec.calls)
	}
	if _, err := os.Stat(filepath.Join(f.projectPath, "sidecar")); err == nil {
		t.Error("a launch without [git] made a sidecar directory")
	}
}

// Fetching secrets comes before the key, so the two approval prompts sit
// together.
func TestGitKeyIsLoadedAfterTheSecrets(t *testing.T) {
	f := setupGit(t, gitLaunchGlobal+"\n[secrets]\n1password = \"acct/env\"\n", projectClaude)
	f.rec.resolved = []secrets.Var{{Name: "API_TOKEN", Value: "s3cret"}}
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	i := slices.Index(f.rec.calls, "resolve")
	j := slices.Index(f.rec.calls, "key")
	k := slices.Index(f.rec.calls, "net")
	if i < 0 || j < 0 || k < 0 || i >= j || j >= k {
		t.Errorf("order = %v, want resolve, key, net", f.rec.calls)
	}
	// The user's secret and the session token both reach the agent as values
	// for execCLI, and neither is in argv.
	names := secrets.Names(append(slices.Clone(f.runVars), f.runExtras.Secrets...))
	if !slices.Contains(names, "API_TOKEN") || !slices.Contains(names, docker.GitSessionVar) {
		t.Errorf("secret names = %v", names)
	}
}

// Each failure after the network exists stops the gateway and removes the
// network, and the agent never starts.
func TestGitLaunchFailureCleansUp(t *testing.T) {
	for name, tc := range map[string]struct {
		failOn      string
		gatewayMade bool
	}{
		"the gateway does not start": {"run", true},
		"inspect fails":              {"inspect", true},
		"load is refused":            {"exec", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupGit(t, gitLaunchGlobal, projectClaude)
			f.cli.failOn = tc.failOn
			err := f.launch()
			if err == nil {
				t.Fatal("the launch succeeded")
			}
			if slices.Contains(f.rec.calls, "run") {
				t.Errorf("the agent started: %v", f.rec.calls)
			}
			stopped, removed := f.sawStopAndNetworkRemoval()
			if !stopped || !removed {
				t.Errorf("stopped %v, network removed %v: %v", stopped, removed, f.rec.calls)
			}
			f.assertKeysZeroed()
			f.assertNoSecretsInCalls()
			f.assertNoSessionLogDir()
		})
	}
	t.Run("the network cannot be made", func(t *testing.T) {
		f := setupGit(t, gitLaunchGlobal, projectClaude)
		f.cli.failOn = "network create"
		if err := f.launch(); err == nil {
			t.Fatal("the launch succeeded")
		}
		if slices.Contains(f.rec.calls, "gateway") || slices.Contains(f.rec.calls, "run") {
			t.Errorf("calls = %v", f.rec.calls)
		}
		f.assertKeysZeroed()
	})
	t.Run("the agent cannot be started", func(t *testing.T) {
		f := setupGit(t, gitLaunchGlobal, projectClaude)
		f.runErrVal = errors.New("finding docker executable: not found")
		err := f.launch()
		if err == nil || !strings.Contains(err.Error(), "finding docker") {
			t.Fatalf("err = %v", err)
		}
		stopped, removed := f.sawStopAndNetworkRemoval()
		if !stopped || !removed {
			t.Errorf("stopped %v, network removed %v", stopped, removed)
		}
	})
	t.Run("a variable that clashes with the git settings, found once they are known", func(t *testing.T) {
		f := setupGit(t, gitLaunchGlobal, projectClaude+"passthrough_vars = [\"GIT_CONFIG_KEY_0\"]\n")
		t.Setenv("GIT_CONFIG_KEY_0", "x")
		err := f.launch()
		if err == nil || !strings.Contains(err.Error(), "GIT_CONFIG_KEY_0") {
			t.Fatalf("err = %v", err)
		}
		if slices.Contains(f.rec.calls, "run") {
			t.Error("the agent started")
		}
		stopped, removed := f.sawStopAndNetworkRemoval()
		if !stopped || !removed {
			t.Errorf("stopped %v, network removed %v", stopped, removed)
		}
	})
}

// Ctrl+C at each point does the same.
func TestGitLaunchCtrlCCleansUp(t *testing.T) {
	for _, point := range []string{"key", "network create", "run", "inspect", "exec", "apply"} {
		t.Run(point, func(t *testing.T) {
			f := setupGit(t, gitLaunchGlobal, projectClaude)
			f.cli.cancelOn = point
			err := f.launch()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want the cancel", err)
			}
			if slices.Contains(f.rec.calls, "run") {
				t.Errorf("the agent started: %v", f.rec.calls)
			}
			stopped, removed := f.sawStopAndNetworkRemoval()
			switch point {
			case "key":
				if slices.Contains(f.rec.calls, "net") {
					t.Error("a network was made after Ctrl+C at the key")
				}
			case "network create":
				if !removed {
					t.Error("a network that may have been made was not removed")
				}
			default:
				if !stopped || !removed {
					t.Errorf("stopped %v, network removed %v: %v", stopped, removed, f.rec.calls)
				}
			}
			f.assertKeysZeroed()
		})
	}
}

// The token and the key are in no argv, no environment name and no error,
// and are in the standard input of load and, for the token, in the value that
// execCLI is given.
func TestGitSecretsOnlyWhereTheyBelong(t *testing.T) {
	f := setupGit(t, gitLaunchGlobal, projectClaude)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	f.assertNoSecretsInCalls()

	token := expectedToken()
	if f.runExtras == nil {
		t.Fatal("no extras")
	}
	for _, e := range f.runExtras.Env {
		if strings.Contains(e, token) {
			t.Errorf("the token is in an -e entry: %q", e)
		}
	}
	for k, v := range f.runCfg.Environment {
		if strings.Contains(k+v, token) || strings.Contains(k+v, "BEGIN OPENSSH") {
			t.Errorf("a secret is in [environment]: %s", k)
		}
	}
	for _, a := range f.runArgv {
		if strings.Contains(a, token) {
			t.Errorf("the token is in the arguments: %q", a)
		}
	}
	var gotToken bool
	for _, v := range f.runVars {
		if v.Name == docker.GitSessionVar {
			gotToken = v.Value == token
		}
	}
	// The token is in extras.Secrets, which RunWith turns into execCLI's
	// environment.
	for _, v := range f.runExtras.Secrets {
		if v.Name == docker.GitSessionVar && v.Value == token {
			gotToken = true
		}
	}
	if !gotToken {
		t.Error("the token does not reach execCLI's environment")
	}
	// This process's own environment never held it.
	for _, e := range os.Environ() {
		if strings.Contains(e, token) || strings.Contains(e, "BEGIN OPENSSH") {
			t.Errorf("the environment of ccodolo holds a secret: %.20s", e)
		}
	}
	f.assertKeysZeroed()
	// And not in a file under the project.
	_ = filepath.WalkDir(f.projectPath, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte("BEGIN OPENSSH")) {
				t.Errorf("a secret is in %s", p)
			}
		}
		return nil
	})
}

// assertNoSecretsInCalls checks every call the runtime got.
func (f *gitFixture) assertNoSecretsInCalls() {
	f.t.Helper()
	token := expectedToken()
	body := keyBody(f.keyText)
	for _, c := range f.cli.calls {
		for _, s := range []string{token, body, "BEGIN OPENSSH"} {
			if strings.Contains(strings.Join(c.Args, "\x00"), s) {
				f.t.Errorf("a secret is in argv: %v", c.Args)
			}
			if strings.Contains(strings.Join(c.Env, "\x00"), s) {
				f.t.Errorf("a secret is in the environment of %v", c.Args)
			}
		}
		if len(c.Env) != 0 {
			f.t.Errorf("a runtime call has an environment: %v", c.Args)
		}
		if len(c.Stdin) > 0 && c.Args[0] != "exec" {
			f.t.Errorf("standard input on %v", c.Args)
		}
	}
}

func keyBody(pemText string) string {
	var lines []string
	for _, l := range strings.Split(pemText, "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			lines = append(lines, l)
		}
	}
	if len(lines) < 2 {
		return "no-body"
	}
	return lines[1]
}

// Key.Zero is called once load has been sent, on every path.
func (f *gitFixture) assertKeysZeroed() {
	f.t.Helper()
	for _, k := range f.keys {
		for _, b := range k.PrivatePEM() {
			if b != 0 {
				f.t.Error("the key was not cleared")
				return
			}
		}
	}
}

func TestGitHostKeyCheckComesBeforeAnythingStarts(t *testing.T) {
	const unknown = "\n[[git.hosts]]\nhost = \"git.example.com\"\nport = 2222\npush = [\"a/b\"]\n"
	f := setupGit(t, gitLaunchGlobal+unknown, projectClaude)
	err := f.launch()
	if err == nil {
		t.Fatal("a host with no host key launched")
	}
	for _, want := range []string{"git.example.com:2222", "ssh-keyscan -t ed25519 -p 2222 git.example.com", "documentation", "never trusts a host key on first use"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q: %v", want, err)
		}
	}
	if len(f.rec.calls) != 0 || len(f.cli.calls) != 0 {
		t.Errorf("something started: %v", f.rec.calls)
	}
	// Port 22 gets the short command.
	f = setupGit(t, gitLaunchGlobal+"\n[[git.hosts]]\nhost = \"git.example.com\"\npush = [\"a/b\"]\n", projectClaude)
	if err := f.launch(); err == nil || !strings.Contains(err.Error(), "`ssh-keyscan -t ed25519 git.example.com`") {
		t.Errorf("err = %v", err)
	}
	// With a host key, and for a known forge, there is no stop.
	f = setupGit(t, gitLaunchGlobal+"\n[[git.hosts]]\nhost = \"git.example.com\"\nhost_key = \"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleE\"\npush = [\"a/b\"]\n", projectClaude)
	if err := f.launch(); err != nil {
		t.Errorf("a host with a host key stopped the launch: %v", err)
	}
}

func TestGitKeyBuildCheckComesBeforeTheBuild(t *testing.T) {
	// A default build cannot read op://.
	f := setupGit(t, "", projectClaude+"\n[git]\nkey = \"op://Private/GitHub/private key\"\nname = \"N\"\nemail = \"e@example.com\"\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/b\"]\n")
	if err := gitkey.CheckBuild("op://x/y/z"); err == nil {
		t.Skip("this build can read 1Password")
	}
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "1password") {
		t.Fatalf("err = %v", err)
	}
	if len(f.rec.calls) != 0 {
		t.Errorf("something ran before the check: %v", f.rec.calls)
	}
}

func TestGitReservedNamesStopTheLaunch(t *testing.T) {
	for name, project := range map[string]string{
		"environment":      projectClaude + "[environment]\nCCODOLO_GIT_GATEWAY = \"x\"\n",
		"passthrough":      projectClaude + "passthrough_vars = [\"CCODOLO_LIFELINE\"]\n",
		"session variable": projectClaude + "passthrough_vars = [\"CCODOLO_GIT_SESSION\"]\n",
		// With it set, the startup runner would skip ccodolo-agent hold.
		"held": projectClaude + "[environment]\nCCODOLO_HELD = \"1\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := setupGit(t, gitLaunchGlobal, project)
			err := f.launch()
			if err == nil || !strings.Contains(err.Error(), "CCODOLO_GIT_") {
				t.Fatalf("err = %v", err)
			}
			if len(f.rec.calls) != 0 {
				t.Errorf("calls = %v", f.rec.calls)
			}
		})
	}
	// A fetched secret with such a name is found once it is fetched.
	f := setupGit(t, gitLaunchGlobal+"\n[secrets]\n1password = \"acct/env\"\n", projectClaude)
	f.rec.resolved = []secrets.Var{{Name: "CCODOLO_GIT_SESSION", Value: "x"}}
	if err := f.launch(); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v", err)
	}
	if slices.Contains(f.rec.calls, "key") {
		t.Error("the key was loaded after a clash")
	}
}

// With both sections on, [network]'s stop is the one the user sees.
func TestGitNeverStartsWithoutTheSidecarDirectoryClosed(t *testing.T) {
	f := setupGit(t, gitLaunchGlobal, projectClaude)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(f.projectPath, "sidecar"))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o700) {
		t.Errorf("sidecar directory: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(f.projectPath, "sidecar", "logs")); err != nil {
		t.Error(err)
	}
}

// The first launch with a key says how to add it to the forge, once.
func TestFirstLaunchNoteIsShownOncePerKey(t *testing.T) {
	f := setupGit(t, gitLaunchGlobal, projectClaude)
	out := captureStderr(t, func() {
		if err := f.launch(); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"First launch with this key", "ssh-ed25519 AAAA", "Signing Key", "verified address", "Unverified"} {
		if !strings.Contains(out, want) {
			t.Errorf("first launch output lacks %q:\n%s", want, out)
		}
	}
	// A second launch with the same key does not say it again.
	f2 := setupGitAgain(t, f)
	out = captureStderr(t, func() {
		if err := f2.launch(); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "First launch with this key") {
		t.Errorf("the note came again:\n%s", out)
	}
	if !strings.Contains(out, "Git over SSH goes through a gateway") {
		t.Errorf("the launch line is missing:\n%s", out)
	}
	// The marker holds the fingerprint, which is public, and is outside the
	// repository.
	b, err := os.ReadFile(gitNotedFile(f.projectPath))
	if err != nil || !strings.HasPrefix(string(b), "SHA256:") {
		t.Errorf("marker = %q, %v", b, err)
	}
	if strings.Contains(string(b), "BEGIN") {
		t.Error("the marker holds key material")
	}
}

// setupGitAgain re-arms the fakes of f for another launch of the same project.
func setupGitAgain(t *testing.T, f *gitFixture) *gitFixture {
	t.Helper()
	f.rec.calls = nil
	f.cli.calls = nil
	f.keys = nil
	gitRandom = &sequence{}
	return f
}

// startGit with Apple's runtime goes through the same steps with its own argv.
func TestStartGitOnTheAppleRuntime(t *testing.T) {
	f := setupGit(t, gitLaunchGlobal, projectClaude)
	f.cli.hostKey = "ssh-ed25519 AAAAgatewayhostkey"
	appleCLI := func(ctx context.Context, inv docker.Invocation) ([]byte, error) {
		f.cli.calls = append(f.cli.calls, inv)
		switch inv.Args[0] {
		case "inspect":
			return []byte(`[{"configuration":{"id":"x"},"status":{"state":"running","networks":[{"network":"ccodolosc-net-` + expectedSession + `","ipv4Address":"192.168.64.3/24"}]}}]`), nil
		case "exec":
			return []byte(`{"version":1,"host_key":"ssh-ed25519 AAAAapple","signing_key":"ssh-ed25519 AAAAsign"}`), nil
		case "network":
			if inv.Args[1] == "list" {
				return []byte("[]"), nil
			}
		}
		return []byte{}, nil
	}
	gitBackend = func(rt docker.Runtime) docker.Backend {
		return docker.Backend{Runtime: rt, Run: appleCLI, Sleep: func(context.Context, time.Duration) error { return nil }}
	}
	cfg, err := config.Load(f.projectPath)
	if err != nil {
		t.Fatal(err)
	}
	gl, err := startGit(context.Background(), docker.RuntimeApple, cfg, f.projectPath, "ccodolo-git-gateway:dev")
	if err != nil {
		t.Fatal(err)
	}
	if gl.session.Address != "192.168.64.3" {
		t.Errorf("address = %q", gl.session.Address)
	}
	for _, c := range f.cli.calls {
		if c.Binary != "container" {
			t.Errorf("call to %q, want Apple's container", c.Binary)
		}
	}
	got := gl.session.RunExtras(gl.token).Env
	if !slices.Contains(got, "CCODOLO_GIT_GATEWAY=192.168.64.3:2222") || !slices.Contains(got, "CCODOLO_GIT_HOST=ssh-ed25519 AAAAapple") {
		t.Errorf("env = %v", got)
	}
}

// --- the lines ---

func mergedGit(t *testing.T, global, project string) *config.Config {
	t.Helper()
	var g, p config.Config
	if _, err := toml.Decode(global, &g); err != nil {
		t.Fatal(err)
	}
	if _, err := toml.Decode(project, &p); err != nil {
		t.Fatal(err)
	}
	return config.Merge(&g, &p)
}

func jsonUnmarshalLoad(b []byte, v *gitwire.LoadRequest) error { return json.Unmarshal(b, v) }

func TestGitLaunchLines(t *testing.T) {
	cfg := mergedGit(t, `
[git]
key = "~/.ssh/id"
name = "Dave"
email = "dave@example.com"
[[git.hosts]]
host = "github.com"
push = ["acme/tools", "acme/web"]
fetch = ["acme/lib"]
[[git.hosts]]
host = "git.corp.example.com"
port = 2222
host_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleE"
fetch = ["a/b"]
`, `
[git]
[[git.hosts]]
host = "github.com"
push = ["acme/web"]
[[git.hosts]]
host = "gitlab.com"
fetch = ["grp/sub/repo"]
public = true
`)
	lines := gitLaunchLines(cfg, gitLaunchInfo{AuthKey: "ssh-ed25519 AAAAkey", SigningKey: "ssh-ed25519 AAAAkey"})
	first := lines[0]
	for _, want := range []string{
		"github.com (push acme/web; fetch acme/lib) from your global config, so every project gets it, where this project's push replaces the global one",
		"git.corp.example.com:2222 (fetch a/b) from your global config, so every project gets it",
		"gitlab.com (fetch grp/sub/repo)",
		"Commits and tags are signed with your key.",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("first line lacks %q:\n%s", want, first)
		}
	}
	// gitlab.com is the project's own host, so it is not marked as global.
	if strings.Contains(first, "gitlab.com (fetch grp/sub/repo) from") {
		t.Errorf("a project host is marked as global:\n%s", first)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"Note: the lists limit what your key can do. The agent can still reach the network by other routes",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("lines lack %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "First launch") {
		t.Error("the first launch note is shown when it is not the first launch")
	}

	// With [network] on, the warning about other routes is not shown.
	lines = gitLaunchLines(cfg, gitLaunchInfo{NetworkOn: true})
	if strings.Contains(strings.Join(lines, "\n"), "other routes") {
		t.Error("the warning is shown with [network] on")
	}
	// With signing off the line says so.
	off := mergedGit(t, "", "[git]\nkey = \"~/.ssh/id\"\nname = \"D\"\nemail = \"d@example.com\"\nsign = false\n[[git.hosts]]\nhost = \"github.com\"\nfetch = [\"a/b\"]\n")
	if l := gitLaunchLines(off, gitLaunchInfo{})[0]; !strings.Contains(l, "not signed (sign = false)") {
		t.Errorf("line = %s", l)
	}
	// Long lists are counted, and a host with no lists says so.
	many := mergedGit(t, "", "[git]\nkey = \"~/.ssh/id\"\nname = \"D\"\nemail = \"d@example.com\"\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/1\",\"a/2\",\"a/3\",\"a/4\",\"a/5\",\"a/6\"]\n[[git.hosts]]\nhost = \"gitlab.com\"\npush = []\n")
	if l := gitLaunchLines(many, gitLaunchInfo{})[0]; !strings.Contains(l, "push a/1, a/2, a/3, a/4 and 2 more") || !strings.Contains(l, "gitlab.com (no repositories)") {
		t.Errorf("line = %s", l)
	}
}

func TestFirstLaunchLines(t *testing.T) {
	cfg := mergedGit(t, "", "[git]\nkey = \"~/.ssh/id\"\nname = \"D\"\nemail = \"dave@example.com\"\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/b\"]\n")
	lines := gitLaunchLines(cfg, gitLaunchInfo{FirstLaunch: true, AuthKey: "ssh-ed25519 AAAAauth", SigningKey: "ssh-ed25519 AAAAauth"})
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"ssh-ed25519 AAAAauth", "a second time as a Signing Key", "dave@example.com is a verified address", "Unverified"} {
		if !strings.Contains(joined, want) {
			t.Errorf("lacks %q:\n%s", want, joined)
		}
	}
	// A separate signing key is shown too.
	cfg = mergedGit(t, "", "[git]\nkey = \"~/.ssh/id\"\nsigning_key = \"~/.ssh/sign\"\nname = \"D\"\nemail = \"dave@example.com\"\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/b\"]\n")
	lines = gitLaunchLines(cfg, gitLaunchInfo{FirstLaunch: true, AuthKey: "ssh-ed25519 AAAAauth", SigningKey: "ssh-ed25519 AAAAsign"})
	if joined = strings.Join(lines, "\n"); !strings.Contains(joined, "AAAAsign") || !strings.Contains(joined, "signing_key") {
		t.Errorf("a second key is missing:\n%s", joined)
	}
	// With signing off there is nothing about signing keys or verified addresses.
	off := mergedGit(t, "", "[git]\nkey = \"~/.ssh/id\"\nname = \"D\"\nemail = \"dave@example.com\"\nsign = false\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/b\"]\n")
	if joined = strings.Join(gitLaunchLines(off, gitLaunchInfo{FirstLaunch: true, AuthKey: "k"}), "\n"); strings.Contains(joined, "Signing Key") || strings.Contains(joined, "verified") {
		t.Errorf("signing is off, but:\n%s", joined)
	}
}

func TestFirstGitLaunchMarker(t *testing.T) {
	p := t.TempDir()
	if !firstGitLaunch(p, "SHA256:aaa") {
		t.Error("a project with no marker is on its first launch")
	}
	markGitKeyNoted(p, "SHA256:aaa")
	if firstGitLaunch(p, "SHA256:aaa") {
		t.Error("the marker was not kept")
	}
	if !firstGitLaunch(p, "SHA256:bbb") {
		t.Error("another key is a first launch again")
	}
	info, err := os.Stat(gitNotedFile(p))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("marker file: %v, %v", info, err)
	}
}

func TestSidecarDirectoryIsNotMountable(t *testing.T) {
	// The check of the mount is in internal/docker; here the launch passes
	// the project's sidecar directory to it through CheckMounts.
	f := setupGit(t, gitLaunchGlobal, projectClaude+"\n[[volumes]]\nhost = \"~/\"\ncontainer = \"/mnt/home\"\n")
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "sidecar directory") {
		t.Fatalf("err = %v", err)
	}
	if len(f.rec.calls) != 0 {
		t.Errorf("something ran: %v", f.rec.calls)
	}
}

// compile time use of extensions, so the import stays honest when a test is
// cut.
var _ = extensions.Launch{}
