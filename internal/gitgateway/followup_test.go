package gitgateway

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A client that goes away part way through a clone must not leave the slot or
// the connection to the forge behind.
func TestInterruptedFetchReleasesTheSlotAndTheForgeConnection(t *testing.T) {
	requireGit(t)
	if testing.Short() {
		t.Skip("NOT RUN: -short skips the large fetch")
	}
	r := startRig(t, rigOptions{hosts: forgeHosts(nil, []string{"owner/big"}, false)})
	r.forge.seedRepo(t, "owner/big", map[string]string{"a": "a"})
	bare := filepath.Join(r.forge.root, "owner", "big.git")
	runGit(t, bare, "config", "pack.compression", "0")
	work := t.TempDir()
	runGit(t, work, "clone", bare, "w")
	w := filepath.Join(work, "w")
	writeRandom(t, filepath.Join(w, "big.bin"), 64<<20)
	runGit(t, w, "-c", "core.compression=0", "add", "big.bin")
	runGit(t, w, "commit", "-m", "big")
	runGit(t, w, "push", "origin", "main")
	sha := runGit(t, bare, "rev-parse", "main")
	r.lifeline()

	c, err := r.dial("forge.test", 22)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stdin, _ := sess.StdinPipe()
	stdout, _ := sess.StdoutPipe()
	if err := sess.Start("git-upload-pack 'owner/big.git'"); err != nil {
		t.Fatal(err)
	}
	// Read the advertisement, ask for the pack, then take a little of it.
	buf := make([]byte, 4096)
	if _, err := stdout.Read(buf); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("want %s\n", sha)
	if _, err := fmt.Fprintf(stdin, "%04x%s0000%04x%s", len(want)+4, want, 9, "done\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(stdout, make([]byte, 1<<20)); err != nil {
		t.Fatalf("no pack data: %v", err)
	}
	if r.forge.active.Load() != 1 || len(r.gw.slots) != 1 {
		t.Fatalf("active %d, slots %d, want 1 and 1 during the transfer", r.forge.active.Load(), len(r.gw.slots))
	}
	_ = c.Close() // the agent's side dies

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (r.forge.active.Load() != 0 || len(r.gw.slots) != 0) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(r.gw.slots); n != 0 {
		t.Errorf("%d slots still taken after the client left", n)
	}
	if n := r.forge.active.Load(); n != 0 {
		t.Errorf("%d connections to the forge still open after the client left", n)
	}
}

func TestRunReturnsWhenTheContextIsAlreadyDone(t *testing.T) {
	for i := 0; i < 200; i++ {
		dir, err := os.MkdirTemp("", "gw")
		if err != nil {
			t.Fatal(err)
		}
		ln, err := ctlListen(filepath.Join(dir, "c.sock"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		g := New(Options{})
		done := make(chan error, 1)
		go func() { done <- g.Run(ctx, ln) }()
		select {
		case err := <-done:
			_ = err
		case <-time.After(2 * time.Second):
			t.Fatalf("Run hung on a cancelled context (run %d)", i)
		}
		_ = os.RemoveAll(dir)
	}
}

// What git sends for each form of URL, for a host with a port. A change in
// git shows up here. The form that works on a host that is not a known forge
// is the one with no leading slash.
func TestWhatGitSendsForEachURLForm(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "rec.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '[%s]' \"$a\" >&2; done\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ url, want string }{
		{"ssh://git@host:2222/team/app.git", "[-p][2222][git@host][git-upload-pack '/team/app.git']"},
		{"ssh://git@host:2222/~/team/app.git", "[-p][2222][git@host][git-upload-pack '~/team/app.git']"},
		{"[git@host:2222]:team/app.git", "[-p][2222][git@host][git-upload-pack 'team/app.git']"},
		{"git@host:team/app.git", "[git@host][git-upload-pack 'team/app.git']"},
		{"ssh://git@host/team/app.git", "[git@host][git-upload-pack '/team/app.git']"},
	} {
		cmd := execGit(t, dir, "ls-remote", tt.url)
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND="+filepath.ToSlash(script), "GIT_SSH_VARIANT=ssh")
		out, _ := cmd.CombinedOutput()
		got := strings.ReplaceAll(strings.SplitN(string(out), "\n", 2)[0], "[-o][SendEnv=GIT_PROTOCOL]", "")
		if !strings.Contains(got, tt.want) {
			t.Errorf("%s: git sent %q, want it to hold %q", tt.url, got, tt.want)
		}
	}
}

// The message for a leading slash on a host that is not a known forge says
// which form to use.
func TestLeadingSlashMessageNamesTheForm(t *testing.T) {
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.lifeline()
	_, errOut, status := r.exec("forge.test", `git-upload-pack '/owner/app.git'`)
	if status != 1 || !strings.Contains(errOut, "git@forge.test:owner/repository") || !strings.Contains(errOut, "[git@forge.test:PORT]:owner/repository") {
		t.Fatalf("status %d, stderr %q", status, errOut)
	}
}
