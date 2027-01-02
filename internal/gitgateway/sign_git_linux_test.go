package gitgateway

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/gitenv"
	"github.com/skwashd/ccodolo/internal/gitwire"
)

// These tests run real git with the settings the launch builds (gitenv), the
// real ccodolo-ssh-sign program, the gateway, and the test binary as the ssh
// that carries the text. The path through OpenSSH itself is not run here:
// this machine has no ssh. The verifier is verifySSHSig.

var (
	helperOnce sync.Once
	helperErr  error
)

// signHelper builds ccodolo-ssh-sign once, with the ccodolotest tag that lets
// CCODOLO_TEST_SSH name the ssh to run, and returns its path.
func signHelper(t testing.TB) string {
	t.Helper()
	helperOnce.Do(func() {
		helperDir, helperErr = os.MkdirTemp("", "ccodolo-ssh-sign")
		if helperErr != nil {
			return
		}
		cmd := exec.Command("go", "build", "-tags", "ccodolotest", "-o", filepath.Join(helperDir, "ccodolo-ssh-sign"), "github.com/skwashd/ccodolo/sidecar/agent-helper")
		if out, err := cmd.CombinedOutput(); err != nil {
			helperErr = &buildError{string(out)}
		}
	})
	if helperErr != nil {
		t.Fatalf("building ccodolo-ssh-sign: %v", helperErr)
	}
	return filepath.Join(helperDir, "ccodolo-ssh-sign")
}

type buildError struct{ out string }

func (e *buildError) Error() string { return e.out }

// signEnv is the environment of git in the container: the launch's settings
// from gitenv, the ssh stand in, and nothing from the host.
func signEnv(t testing.TB, r *rig, s gitenv.Settings, program string) []string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.Program = program
	vars, err := gitenv.Env(nil, nil, &s)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"CCODOLO_TEST_SSH=" + self, "CCODOLO_TEST_SSH_HELPER=1", "CCODOLO_TEST_GW=" + r.gwAddr,
		"CCODOLO_TEST_TOKEN=" + r.token, "CCODOLO_TEST_HOSTKEY=" + r.hostPub,
	}
	for k, v := range vars {
		env = append(env, k+"="+v)
	}
	return env
}

func settingsFor(r *rig, sign bool) gitenv.Settings {
	return gitenv.Settings{Name: "Dave Example", Email: testEmail, Sign: sign, PublicKey: r.reply.SigningKey}
}

func gitIn(t testing.TB, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func mustGit(t testing.TB, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := gitIn(t, dir, env, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// checkSigned verifies the commit or tag at rev with the Go verifier and checks
// that the key inside is wantPub.
func checkSigned(t testing.TB, dir string, env []string, kind, rev string, wantPub ssh.PublicKey) {
	t.Helper()
	// Read the object untrimmed: the payload ends with the newline git wrote.
	cmd := exec.Command("git", "cat-file", kind, rev)
	cmd.Dir, cmd.Env = dir, env
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	payload, sig, err := splitSignedObject(kind, raw)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := verifySSHSig(sig, payload)
	if err != nil {
		t.Fatalf("%s %s does not verify: %v", kind, rev, err)
	}
	if !bytes.Equal(pub.Marshal(), wantPub.Marshal()) {
		t.Errorf("%s %s is signed by %s, not by the user's key", kind, rev, ssh.FingerprintSHA256(pub))
	}
}

func TestGitSignsEverythingItWrites(t *testing.T) {
	requireGit(t)
	for _, kind := range []string{"ed25519", "ecdsa", "rsa"} {
		t.Run(kind, func(t *testing.T) {
			user, userPEM := keyOfKind(t, kind)
			r := signRig(t, func(req *gitwire.LoadRequest) { req.PrivateKey = userPEM }, nil)
			env := signEnv(t, r, settingsFor(r, true), signHelper(t))
			dir := t.TempDir()
			// Another author's own commits are made unsigned, by git with no
			// ccodolo settings, and each changes a file so a cherry-pick has a change.
			authored := func(name, email, file string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				e := append(plainGitEnv(t), "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
				mustGit(t, dir, e, "add", file)
				mustGit(t, dir, e, "commit", "-m", file)
			}
			git := func(args ...string) string { t.Helper(); return mustGit(t, dir, env, args...) }
			signed := func(rev string) { checkSigned(t, dir, env, "commit", rev, user.PublicKey()) }

			git("init", "-b", "main")
			// A commit.
			git("commit", "--allow-empty", "-m", "first commit")
			signed("HEAD")
			// An amend.
			first := git("rev-parse", "HEAD")
			git("commit", "--amend", "--allow-empty", "-m", "first commit, amended")
			if git("rev-parse", "HEAD") == first {
				t.Fatal("the amend made no new commit")
			}
			signed("HEAD")
			// A merge.
			git("switch", "-c", "side")
			git("commit", "--allow-empty", "-m", "on the side")
			git("switch", "main")
			git("commit", "--allow-empty", "-m", "on main")
			git("merge", "--no-ff", "-m", "merge side", "side")
			signed("HEAD")
			if n := len(strings.Fields(git("rev-list", "--parents", "-1", "HEAD"))); n != 3 {
				t.Fatalf("HEAD is not a merge: %d fields", n)
			}
			// A rebase of three commits by another author, which the rebase
			// rewrites with this user as the committer.
			git("switch", "-c", "feature", "main")
			for _, m := range []string{"f1", "f2", "f3"} {
				authored("Other Author", "other@example.org", m)
			}
			git("switch", "main")
			git("commit", "--allow-empty", "-m", "main moved on")
			git("switch", "feature")
			git("rebase", "main")
			for _, rev := range strings.Fields(git("rev-list", "main..feature")) {
				signed(rev)
				if got := git("log", "-1", "--format=%an <%ae>|%ce", rev); got != "Other Author <other@example.org>|"+testEmail {
					t.Errorf("rebased commit %s: author and committer %q", rev, got)
				}
			}
			if n := len(strings.Fields(git("rev-list", "main..feature"))); n != 3 {
				t.Fatalf("the rebase left %d commits", n)
			}
			// A cherry-pick of another author's commit.
			git("switch", "main")
			git("switch", "-c", "elsewhere", "HEAD~1")
			authored("Else Where", "else@example.net", "elsewhere")
			pick := git("rev-parse", "HEAD")
			git("switch", "main")
			git("cherry-pick", pick)
			signed("HEAD")
			if got := git("log", "-1", "--format=%ae|%ce"); got != "else@example.net|"+testEmail {
				t.Errorf("cherry-picked commit: %q", got)
			}
			// An annotated tag.
			git("tag", "-a", "-m", "release one", "v1")
			checkSigned(t, dir, env, "tag", "v1", user.PublicKey())
			// With tag.gpgsign, even a plain "git tag name" makes a signed annotated
			// tag, which needs a message. That is git's behaviour, and the docs say it.
			if out, err := gitIn(t, dir, env, "tag", "light"); err == nil || !strings.Contains(out, "supply the message") {
				t.Errorf("a lightweight tag: %v\n%s", err, out)
			}

			if !strings.Contains(r.logs.String(), `"action":"sign","decision":"allowed"`) {
				t.Errorf("no signature in the log:\n%s", r.logs.String())
			}
		})
	}
}

// A commit by another committer is refused, no commit is made, and git shows
// the gateway's reason.
func TestGitCommitByAnotherCommitterIsRefused(t *testing.T) {
	requireGit(t)
	r := signRig(t, nil, nil)
	env := signEnv(t, r, settingsFor(r, true), signHelper(t))
	dir := t.TempDir()
	mustGit(t, dir, env, "init", "-b", "main")
	bad := append(append([]string(nil), env...), "GIT_COMMITTER_EMAIL=mallory@example.com")
	out, err := gitIn(t, dir, bad, "commit", "--allow-empty", "-m", "x")
	if err == nil {
		t.Fatal("the commit was made")
	}
	if !strings.Contains(out, "not the address this session may sign for") {
		t.Errorf("git did not show the reason:\n%s", out)
	}
	if _, err := gitIn(t, dir, env, "rev-parse", "--verify", "HEAD"); err == nil {
		t.Error("a commit exists")
	}
	// The author can differ.
	good := append(append([]string(nil), env...), "GIT_AUTHOR_EMAIL=someone@example.net")
	if out, err := gitIn(t, dir, good, "commit", "--allow-empty", "-m", "x"); err != nil {
		t.Errorf("another author was refused: %v\n%s", err, out)
	}
}

// With sign = false, the environment holds the name and the address, and git
// writes plain commits.
func TestGitWithSigningOff(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{
		hosts: func(*forge) []gitwire.Host { return nil },
		edit:  func(req *gitwire.LoadRequest) { req.Sign, req.Email = false, testEmail },
	})
	r.lifeline()
	env := signEnv(t, r, settingsFor(r, false), signHelper(t))
	dir := t.TempDir()
	mustGit(t, dir, env, "init", "-b", "main")
	mustGit(t, dir, env, "commit", "--allow-empty", "-m", "plain")
	if got := mustGit(t, dir, env, "log", "-1", "--format=%an <%ae>|%ce"); got != "Dave Example <"+testEmail+">|"+testEmail {
		t.Errorf("identity = %q", got)
	}
	if out := mustGit(t, dir, env, "cat-file", "commit", "HEAD"); strings.Contains(out, "gpgsig") {
		t.Error("the commit is signed")
	}
	for _, key := range []string{"commit.gpgsign", "gpg.format", "gpg.ssh.program"} {
		if out, err := gitIn(t, dir, env, "config", "--get", key); err == nil {
			t.Errorf("%s is set to %q with sign = false", key, out)
		}
	}
	// Asked directly, the gateway signs nothing either.
	if _, errOut, status := r.signRaw(commitPayload(t, "x", testEmail, testEmail)); status != 1 || !strings.Contains(errOut, "turned off") {
		t.Errorf("status %d: %s", status, errOut)
	}
}

// The environment entries win over .git/config, so a program named there that
// the container does not have, and a key or address set there, change nothing.
func TestGitEnvironmentOverridesRepositoryConfig(t *testing.T) {
	requireGit(t)
	user, userPEM := newKey(t)
	r := signRig(t, func(req *gitwire.LoadRequest) { req.PrivateKey = userPEM }, nil)
	helper := signHelper(t)
	env := signEnv(t, r, settingsFor(r, true), helper)
	dir := t.TempDir()
	plain := plainGitEnv(t)
	mustGit(t, dir, plain, "init", "-b", "main")
	for _, kv := range [][2]string{
		{"gpg.ssh.program", "/nonexistent/op-ssh-sign"},
		{"gpg.format", "openpgp"},
		{"user.signingkey", "key::ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJJ"},
		{"commit.gpgsign", "false"},
		{"user.email", "repo@example.org"},
		{"user.name", "Repo Config"},
	} {
		mustGit(t, dir, plain, "config", "--local", kv[0], kv[1])
	}
	if got := mustGit(t, dir, plain, "config", "--get", "gpg.ssh.program"); got != "/nonexistent/op-ssh-sign" {
		t.Fatalf("setup: %q", got)
	}
	if got := mustGit(t, dir, env, "config", "--get", "gpg.ssh.program"); got != helper {
		t.Errorf("gpg.ssh.program = %q, want the helper", got)
	}
	mustGit(t, dir, env, "commit", "--allow-empty", "-m", "x")
	checkSigned(t, dir, env, "commit", "HEAD", user.PublicKey())
	if got := mustGit(t, dir, env, "log", "-1", "--format=%an <%ae>"); got != "Dave Example <"+testEmail+">" {
		t.Errorf("identity = %q", got)
	}
}

// What git 2.x passes to gpg.ssh.program is what the helper's argument parser
// expects. This records the real argv of the git on this machine and pins it.
func TestGitArgvForSigning(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	rec := filepath.Join(dir, "argv")
	prog := filepath.Join(dir, "record")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + rec + "\nexit 1\n"
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	version := runGit(t, dir, "--version")
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	env := append(plainGitEnv(t),
		"GIT_CONFIG_COUNT=3",
		"GIT_CONFIG_KEY_0=gpg.format", "GIT_CONFIG_VALUE_0=ssh",
		"GIT_CONFIG_KEY_1=gpg.ssh.program", "GIT_CONFIG_VALUE_1="+prog,
		"GIT_CONFIG_KEY_2=user.signingkey", "GIT_CONFIG_VALUE_2=key::ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLE")
	for name, args := range map[string][]string{
		"commit": {"commit", "--allow-empty", "-S", "-m", "x"},
		"tag":    {"tag", "-s", "-m", "x", "v1"},
	} {
		if name == "tag" {
			runGit(t, repo, "commit", "--allow-empty", "-m", "base")
		}
		_ = os.Remove(rec)
		_, _ = gitIn(t, repo, env, args...) // fails on purpose: the program exits 1
		b, err := os.ReadFile(rec)
		if err != nil {
			t.Fatalf("%s: the program was not run", name)
		}
		got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		if len(got) != 8 || strings.Join(got[:5], " ") != "-Y sign -n git -f" || got[6] != "-U" {
			t.Fatalf("%s with %s: argv = %q", name, version, got)
		}
		if !strings.Contains(filepath.Base(got[5]), "signing_key") || !strings.Contains(filepath.Base(got[7]), "signing_buffer") {
			t.Errorf("%s with %s: the key and buffer files are %q and %q", name, version, got[5], got[7])
		}
		t.Logf("%s: %s passes %q", name, version, got)
	}
}

// Anything that is not signing goes to ssh-keygen: git's own verification
// calls reach the helper with -Y find-principals, check-novalidate or verify.
func TestGitVerificationCallsAreNotSigning(t *testing.T) {
	requireGit(t)
	user, userPEM := newKey(t)
	r := signRig(t, func(req *gitwire.LoadRequest) { req.PrivateKey = userPEM }, nil)
	env := signEnv(t, r, settingsFor(r, true), signHelper(t))
	dir := t.TempDir()
	mustGit(t, dir, env, "init", "-b", "main")
	mustGit(t, dir, env, "commit", "--allow-empty", "-m", "x")
	checkSigned(t, dir, env, "commit", "HEAD", user.PublicKey())

	// Put a program that records its argv in place of the helper, and ask git
	// to verify.
	rec := filepath.Join(t.TempDir(), "argv")
	prog := filepath.Join(filepath.Dir(rec), "record")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > "+rec+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	signers := filepath.Join(filepath.Dir(rec), "allowed")
	_ = os.WriteFile(signers, []byte(testEmail+" namespaces=\"git\" "+authorizedLine(user.PublicKey())+"\n"), 0o600)
	env2 := signEnv(t, r, settingsFor(r, true), prog)
	env2 = append(env2, "GIT_CONFIG_COUNT=8", "GIT_CONFIG_KEY_7=gpg.ssh.allowedSignersFile", "GIT_CONFIG_VALUE_7="+signers)
	// The signing entries use keys 0 to 6, so key 7 is the next.
	_, _ = gitIn(t, dir, env2, "verify-commit", "HEAD")
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Skip("NOT RUN: git did not call the program to verify: " + err.Error())
	}
	first := strings.Split(string(b), "\n")
	if len(first) < 2 || first[0] != "-Y" || (first[1] != "find-principals" && first[1] != "verify" && first[1] != "check-novalidate") {
		t.Errorf("verification argv = %q", first)
	}
	t.Logf("git verify-commit calls the program with %q", first)
}

// NOT RUN where ssh-keygen is missing. With it, real git and real OpenSSH
// verify what the gateway signed, as they would for any other signature.
func TestRealGitVerifiesWithSSHKeygen(t *testing.T) {
	requireGit(t)
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("NOT RUN: ssh-keygen is not installed, so git verify-commit and ssh-keygen -Y verify cannot run")
	}
	for _, kind := range []string{"ed25519", "ecdsa", "rsa"} {
		t.Run(kind, func(t *testing.T) {
			user, userPEM := keyOfKind(t, kind)
			r := signRig(t, func(req *gitwire.LoadRequest) { req.PrivateKey = userPEM }, nil)
			env := signEnv(t, r, settingsFor(r, true), signHelper(t))
			dir := t.TempDir()
			signers := filepath.Join(t.TempDir(), "allowed_signers")
			if err := os.WriteFile(signers, []byte(testEmail+" namespaces=\"git\" "+authorizedLine(user.PublicKey())+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			env = append(env, "GIT_CONFIG_COUNT=8", "GIT_CONFIG_KEY_7=gpg.ssh.allowedSignersFile", "GIT_CONFIG_VALUE_7="+signers)
			mustGit(t, dir, env, "init", "-b", "main")
			mustGit(t, dir, env, "commit", "--allow-empty", "-m", "x")
			mustGit(t, dir, env, "tag", "-a", "-m", "x", "v1")
			// Verify with the real program: git's gpg.ssh.program is the helper,
			// which hands -Y verify to ssh-keygen.
			if out, err := gitIn(t, dir, env, "verify-commit", "HEAD"); err != nil {
				t.Errorf("git verify-commit: %v\n%s", err, out)
			}
			if out, err := gitIn(t, dir, env, "verify-tag", "v1"); err != nil {
				t.Errorf("git verify-tag: %v\n%s", err, out)
			}
			// And ssh-keygen directly, over the same bytes.
			obj, _ := exec.Command("git", "-C", dir, "cat-file", "commit", "HEAD").Output()
			payload, sig, err := splitSignedObject("commit", obj)
			if err != nil {
				t.Fatal(err)
			}
			sigFile := filepath.Join(t.TempDir(), "sig")
			_ = os.WriteFile(sigFile, sig, 0o600)
			cmd := exec.Command("ssh-keygen", "-Y", "verify", "-f", signers, "-I", testEmail, "-n", "git", "-s", sigFile)
			cmd.Stdin = bytes.NewReader(payload)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("ssh-keygen -Y verify: %v\n%s", err, out)
			}
		})
	}
}

// splitSignedObject takes the bytes `git cat-file` prints for a signed commit
// or tag and returns the payload that was signed and the armoured signature.
//
// A commit holds the signature in a gpgsig header, each continuation line
// starting with a space. The payload is the commit without that header. A tag
// has the signature after the message. The payload is everything before it.
func splitSignedObject(kind string, obj []byte) (payload, sig []byte, err error) {
	switch kind {
	case "commit":
		head, body, ok := bytes.Cut(obj, []byte("\n\n"))
		if !ok {
			return nil, nil, errors.New("no blank line")
		}
		var keep, sigLines []string
		in := false
		for _, l := range strings.Split(string(head), "\n") {
			switch {
			case strings.HasPrefix(l, "gpgsig "):
				in = true
				sigLines = append(sigLines, strings.TrimPrefix(l, "gpgsig "))
			case in && strings.HasPrefix(l, " "):
				sigLines = append(sigLines, l[1:])
			default:
				in = false
				keep = append(keep, l)
			}
		}
		if len(sigLines) == 0 {
			return nil, nil, errors.New("no gpgsig header")
		}
		payload = []byte(strings.Join(keep, "\n") + "\n\n" + string(body))
		return payload, []byte(strings.Join(sigLines, "\n") + "\n"), nil
	case "tag":
		i := bytes.Index(obj, []byte("-----BEGIN SSH SIGNATURE-----"))
		if i < 0 {
			return nil, nil, errors.New("no signature in the tag")
		}
		return obj[:i], obj[i:], nil
	}
	return nil, nil, fmt.Errorf("kind %q", kind)
}
