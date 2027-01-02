package gitgateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// These tests run real git, with the test binary as ssh (it speaks the SSH
// protocol in Go), and the built ccodolo-agent as the transport: the program
// that the image's ProxyCommand runs. So the token line and the joining of
// the streams are exercised by a real clone, fetch and push. The path through
// OpenSSH and its config file is not run here: this machine has no ssh.

var (
	agentOnce sync.Once
	agentErr  error
)

// agentBinary builds ccodolo-agent once and returns its path.
func agentBinary(t testing.TB) string {
	t.Helper()
	agentOnce.Do(func() {
		agentDir, agentErr = os.MkdirTemp("", "ccodolo-agent")
		if agentErr != nil {
			return
		}
		cmd := exec.Command("go", "build", "-o", filepath.Join(agentDir, "ccodolo-agent"), "github.com/skwashd/ccodolo/sidecar/agent-helper")
		if out, err := cmd.CombinedOutput(); err != nil {
			agentErr = &buildError{string(out)}
		}
	})
	if agentErr != nil {
		t.Fatalf("building ccodolo-agent: %v", agentErr)
	}
	return filepath.Join(agentDir, "ccodolo-agent")
}

func TestCloneFetchAndPushThroughAgentConnect(t *testing.T) {
	requireGit(t)
	agent := agentBinary(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, []string{"owner/lib"}, false)})
	seedStandard(r.forge, t)
	r.lifeline()
	via := []string{"CCODOLO_TEST_AGENT=" + agent}

	work := t.TempDir()
	if out, err := r.git(work, via, "clone", "git@forge.test:owner/app.git", "app"); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	app := filepath.Join(work, "app")
	if b, _ := os.ReadFile(filepath.Join(app, "README")); string(b) != "app\n" {
		t.Fatalf("README = %q", b)
	}
	if err := os.WriteFile(filepath.Join(app, "new.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitEnv(t, app, r, "add", ".")
	runGitEnv(t, app, r, "commit", "-m", "new")
	if out, err := r.git(app, via, "push", "origin", "main"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	bare := filepath.Join(r.forge.root, "owner", "app.git")
	if got := runGit(t, bare, "log", "--format=%s", "-1", "main"); got != "new" {
		t.Fatalf("forge main = %q, want the pushed commit", got)
	}
	runGit(t, bare, "update-ref", "refs/heads/main", "main")
	if out, err := r.git(app, via, "fetch", "origin"); err != nil {
		t.Fatalf("fetch: %v\n%s", err, out)
	}
	if out, err := r.git(work, via, "clone", "git@forge.test:owner/lib.git", "lib"); err != nil {
		t.Fatalf("clone fetch-only repository: %v\n%s", err, out)
	}

	// A push to a repository that is only in fetch is refused, over the same
	// transport.
	lib := filepath.Join(work, "lib")
	if err := os.WriteFile(filepath.Join(lib, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitEnv(t, lib, r, "add", ".")
	runGitEnv(t, lib, r, "commit", "-m", "x")
	if out, err := r.git(lib, via, "push", "origin", "main"); err == nil {
		t.Fatalf("push to a fetch-only repository worked:\n%s", out)
	}

	// The token is in no output that git printed.
	if out, _ := r.git(work, via, "clone", "git@forge.test:owner/nope.git", "nope"); strings.Contains(out, r.token) {
		t.Errorf("git printed the token:\n%s", out)
	}
	assertNoSecrets(t, r)
}

func TestAgentConnectToAStoppedGatewayHasNoOtherRoute(t *testing.T) {
	requireGit(t)
	agent := agentBinary(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	seedStandard(r.forge, t)
	r.gw.Close() // the gateway stops while the session goes on

	out, err := r.git(t.TempDir(), []string{"CCODOLO_TEST_AGENT=" + agent}, "clone", "git@forge.test:owner/app.git", "app")
	if err == nil {
		t.Fatalf("a clone worked with the gateway stopped:\n%s", out)
	}
	if !strings.Contains(out, "gateway") || !strings.Contains(out, "no other route") {
		t.Errorf("the message does not say that the gateway has stopped and there is no other route:\n%s", out)
	}
	if strings.Contains(out, r.token) {
		t.Errorf("the token is in the output:\n%s", out)
	}
}
