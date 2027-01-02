package extensions

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// These tests run real git against the exact GIT_CONFIG_* values Plan emits,
// with the container paths mapped to files in a temporary directory, and the
// covered file replaced by the empty server list, as the mount does.

const (
	originalMCP = "{\n  \"mcpServers\": {\n    \"repo\": {\"command\": \"x\"}\n  }\n}\n"
	otherMCP    = "{\n  \"mcpServers\": {\n    \"other\": {\"command\": \"y\"}\n  }\n}\n"
	coveredRel  = ".kiro/settings/mcp.json"
)

// runGitEnv runs git in dir with the host's global and system config left
// out, a fixed identity and extra variables, and returns the combined output.
func runGitEnv(t *testing.T, dir string, extra []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_AUTHOR_DATE=2026-12-24T00:00:00Z", "GIT_COMMITTER_DATE=2026-12-24T00:00:00Z",
	)
	cmd.Env = append(cmd.Env, extra...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGitEnv(t, dir, nil, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// coverSim is a launch with a covered file, set up the way the container
// sees it.
type coverSim struct {
	f    fixture
	env  []string
	path string
	// side is the directory the container sees at coverOriginalDir: the host
	// directory of the covered file, with the file as it is on the host.
	side string
}

// newCoverSim makes the repository, plans a Kiro launch, and returns the
// environment to run git with. tracked says whether the original file is
// committed before the cover goes on. The file is replaced by the empty
// list.
func newCoverSim(t *testing.T, tracked bool, withVars bool) coverSim {
	t.Helper()
	return newCoverSimIn(t, newFixture(t), tracked, withVars)
}

func newCoverSimIn(t *testing.T, f fixture, tracked bool, withVars bool) coverSim {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the filter command is run by sh, with Linux paths")
	}
	initRepo(t, f.workdir)
	path := f.write(t, "repo", coveredRel, originalMCP)
	f.write(t, "repo", "README", "one\n")
	if tracked {
		runGit(t, f.workdir, "add", "-A")
		runGit(t, f.workdir, "commit", "-q", "-m", "first")
		runGit(t, f.workdir, "branch", "-M", "main")
	}
	l := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	apply(t, l)

	// The mount of the file's directory shows the original at a second path:
	// a copy of the directory stands in for it.
	side := t.TempDir()
	if err := os.WriteFile(filepath.Join(side, "mcp.json"), []byte(originalMCP), 0o644); err != nil {
		t.Fatal(err)
	}
	realWorkdir, err := filepath.EvalSymlinks(f.workdir)
	if err != nil {
		t.Fatal(err)
	}
	// The container paths in the filter command become the host paths, built
	// by the same function, so the quoting of a path with odd characters in
	// its name is exercised too. Plan's own value is checked separately.
	hostClean := coverCleanCommand(realWorkdir, filepath.Join(side, "mcp.json"))
	var attr string
	for _, m := range l.Mounts {
		if m.Container == coverAttributes {
			attr = m.Host
		}
	}
	var env []string
	if withVars {
		for k, v := range l.Env {
			if strings.HasPrefix(k, "GIT_CONFIG_VALUE_") && l.Env["GIT_CONFIG_KEY_"+strings.TrimPrefix(k, "GIT_CONFIG_VALUE_")] == "filter."+coverFilter+".clean" {
				v = hostClean
			}
			v = strings.NewReplacer(coverAttributes, attr).Replace(v)
			env = append(env, k+"="+v)
		}
	}
	if err := os.WriteFile(path, coverEmpty, 0o644); err != nil {
		t.Fatal(err)
	}
	return coverSim{f: f, env: env, path: path, side: side}
}

func (s coverSim) git(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runGitEnv(t, s.f.workdir, s.env, args...)
}

func (s coverSim) mustGit(t *testing.T, args ...string) string {
	t.Helper()
	out, err := s.git(t, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// commitAll commits everything and returns the committed content of the file.
func (s coverSim) commitAll(t *testing.T) string {
	t.Helper()
	s.mustGit(t, "add", "-A")
	s.mustGit(t, "commit", "-q", "-m", "second", "--allow-empty")
	return s.mustGit(t, "show", "HEAD:"+coveredRel)
}

func TestCoverCommitKeepsOriginalContent(t *testing.T) {
	requireGit(t)
	for _, tracked := range []bool{true, false} {
		name := map[bool]string{true: "tracked", false: "untracked"}[tracked]
		t.Run(name, func(t *testing.T) {
			s := newCoverSim(t, tracked, true)
			s.f.write(t, "repo", "README", "two\n")
			if got := s.commitAll(t); got != originalMCP {
				t.Errorf("committed %q, want the original", got)
			}
			// The working file is still the empty list.
			if got, _ := os.ReadFile(s.path); string(got) != string(coverEmpty) {
				t.Errorf("working file = %q", got)
			}
			if status := s.mustGit(t, "status", "--porcelain"); status != "" {
				t.Errorf("git status after the commit: %q", status)
			}
		})
	}
}

// The proof that the filter is what keeps the content: without the
// variables, the empty list is committed.
func TestCoverWithoutVariablesCommitsTheEmptyFile(t *testing.T) {
	requireGit(t)
	for _, tracked := range []bool{true, false} {
		s := newCoverSim(t, tracked, false)
		if got := s.commitAll(t); got != string(coverEmpty) {
			t.Errorf("tracked=%v: committed %q, want the empty list", tracked, got)
		}
	}
}

// A real edit to another file is staged and committed as usual, and git
// stash leaves the covered file alone.
func TestCoverStash(t *testing.T) {
	requireGit(t)
	s := newCoverSim(t, true, true)
	s.f.write(t, "repo", "README", "two\n")
	s.mustGit(t, "stash")
	if got, _ := os.ReadFile(filepath.Join(s.f.workdir, "README")); string(got) != "one\n" {
		t.Errorf("README = %q after stash", got)
	}
	s.mustGit(t, "stash", "pop")
	if got, _ := os.ReadFile(filepath.Join(s.f.workdir, "README")); string(got) != "two\n" {
		t.Errorf("README = %q after pop", got)
	}
	if got := s.mustGit(t, "status", "--porcelain"); strings.Contains(got, "mcp.json") {
		t.Errorf("status = %q", got)
	}
}

// Switching to a branch where the covered file differs never replaces the file
// when it cannot be replaced, as with a read-only bind mount, and git says so.
// Most versions of git refuse the switch. Some go ahead and leave the file.
func TestCoverBranchSwitchThatChangesTheFileFails(t *testing.T) {
	requireGit(t)
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("directory permissions stand in for the read-only mount, and root ignores them")
	}
	s := newCoverSim(t, true, true)
	// A branch where the file differs, made without the cover.
	bare := coverSim{f: s.f}
	bare.mustGit(t, "branch", "other")
	if err := os.WriteFile(s.path, []byte(otherMCP), 0o644); err != nil {
		t.Fatal(err)
	}
	bare.mustGit(t, "checkout", "-q", "other")
	bare.mustGit(t, "add", "-A")
	bare.mustGit(t, "commit", "-q", "-m", "other")
	bare.mustGit(t, "checkout", "-q", "main")
	if err := os.WriteFile(s.path, coverEmpty, 0o644); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Dir(s.path)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	out, err := s.git(t, "switch", "other")
	if err == nil {
		// Some versions of git run the filter before they decide that the file is
		// modified, find it clean, and go ahead as they do after git add, below.
		// Seen with the git of a Mac. The file must still be the cover, and git
		// must still say that it could not replace it.
		t.Logf("git switch went ahead: %s", strings.TrimSpace(out))
		if !strings.Contains(out, "unable to unlink old") {
			t.Fatalf("git switch succeeded without a word:\n%s", out)
		}
		if got := s.mustGit(t, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(got) != "other" {
			t.Errorf("HEAD = %q", got)
		}
		if got := s.commitAll(t); got != originalMCP {
			t.Errorf("the next commit recorded %q", got)
		}
		return
	}
	t.Logf("git switch: %s", strings.TrimSpace(out))
	if got := s.mustGit(t, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(got) != "main" {
		t.Errorf("HEAD = %q after the failed switch", got)
	}
	// A branch where the file is the same switches without trouble.
	s.mustGit(t, "branch", "same")
	s.mustGit(t, "switch", "same")
	s.mustGit(t, "switch", "main")

	// After git add the status is clean, and git goes ahead: it cannot replace
	// the file, prints an error, and still moves the branch. The covered file
	// stays as it was, so the next commit records the host's copy of the
	// file, not the branch's.
	s.mustGit(t, "add", coveredRel)
	out, _ = s.git(t, "switch", "other")
	t.Logf("git switch after git add: %s", strings.TrimSpace(out))
	if !strings.Contains(out, "unable to unlink old") {
		t.Errorf("git switch after git add printed %q", out)
	}
	if got := s.mustGit(t, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(got) != "other" {
		t.Errorf("HEAD = %q", got)
	}
	if got := s.commitAll(t); got != originalMCP {
		t.Errorf("the next commit recorded %q", got)
	}
}

func TestCoverRefusedWhenTheRepositorySetsAFilter(t *testing.T) {
	requireGit(t)
	for _, tc := range []struct {
		name, file, content string
	}{
		{"filter=x in .gitattributes", ".gitattributes", coveredRel + " filter=x\n"},
		{"-filter in .gitattributes", ".gitattributes", coveredRel + " -filter\n"},
		{"bare filter in .gitattributes", ".gitattributes", coveredRel + " filter\n"},
		{"glob in .gitattributes", ".gitattributes", "*.json filter=lfs\n"},
		{"-filter in .git/info/attributes", ".git/info/attributes", coveredRel + " -filter\n"},
		{"filter=x in .git/info/attributes", ".git/info/attributes", coveredRel + " filter=x\n"},
		{"-filter in a subdirectory", ".kiro/.gitattributes", "mcp.json -filter\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			initRepo(t, f.workdir)
			f.write(t, "repo", coveredRel, originalMCP)
			f.write(t, "repo", tc.file, tc.content)
			_, err := Plan(agent.Kiro, kiroCfg([]string{}), f.project, f.workdir)
			if err == nil || !strings.Contains(err.Error(), coveredRel) || !strings.Contains(err.Error(), "filter") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// The host user's own attributes, global config and system files are left
// out: the container does not have them.
func TestCoverIgnoresTheHostUsersGitFiles(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "git", "attributes"), []byte("* filter=mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\tattributesFile = "+filepath.ToSlash(filepath.Join(home, ".config", "git", "attributes"))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", coveredRel, originalMCP)
	if _, err := Plan(agent.Kiro, kiroCfg([]string{}), f.project, f.workdir); err != nil {
		t.Errorf("err = %v", err)
	}
}

// A repository's own core.attributesFile is replaced by ccodolo's in the
// container, so a filter set there does not count.
func TestCoverIgnoresTheRepositorysAttributesFileSetting(t *testing.T) {
	requireGit(t)
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", coveredRel, originalMCP)
	attr := f.write(t, "repo", "my-attributes", "* filter=theirs\n")
	runGit(t, f.workdir, "config", "core.attributesFile", attr)
	if _, err := Plan(agent.Kiro, kiroCfg([]string{}), f.project, f.workdir); err != nil {
		t.Errorf("err = %v", err)
	}
}

// Not a git repository: nothing to filter, the cover alone is set.
func TestCoverNeedsNoGitOutsideARepository(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", coveredRel, originalMCP)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	if len(l.Mounts) != 1 || len(l.Env) != 0 {
		t.Errorf("launch = %+v", l)
	}
}

func TestCoverFilterEnvIsWhatPlanDocuments(t *testing.T) {
	requireGit(t)
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", coveredRel, originalMCP)
	l := f.plan(t, agent.Kiro, &config.Config{Agent: "kiro", MCP: []string{}})
	want := map[string]string{
		"GIT_CONFIG_COUNT": "4",
		"GIT_CONFIG_KEY_0": "core.attributesFile", "GIT_CONFIG_VALUE_0": "/etc/ccodolo/covers/attributes",
		"GIT_CONFIG_KEY_1": "filter.ccodolo-cover.clean", "GIT_CONFIG_VALUE_1": coverCleanCommand("/workspace/"+filepath.Base(f.project)+"/"+filepath.Base(f.workdir), "/etc/ccodolo/covers/original/mcp.json"),
		"GIT_CONFIG_KEY_2": "filter.ccodolo-cover.smudge", "GIT_CONFIG_VALUE_2": "cat",
		"GIT_CONFIG_KEY_3": "filter.ccodolo-cover.required", "GIT_CONFIG_VALUE_3": "true",
	}
	for k, v := range want {
		if l.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, l.Env[k], v)
		}
	}
	if len(l.Env) != len(want) {
		t.Errorf("env = %v", l.Env)
	}
}

// The attributes file is read by every repository in the container, and the
// clean filter must print the real file only for the covered working tree.
// Everywhere else it passes the content through, so a commit there records
// what the user changed.
func TestCoverFilterLeavesOtherRepositoriesAlone(t *testing.T) {
	requireGit(t)
	s := newCoverSim(t, true, true)
	const changed = "{\"mcpServers\":{\"changed\":{\"command\":\"z\"}}}\n"

	t.Run("linked worktree", func(t *testing.T) {
		wt := filepath.Join(s.f.workdir, ".worktrees", "feature")
		s.mustGit(t, "worktree", "add", "-q", "-b", "feature", wt)
		mcp := filepath.Join(wt, filepath.FromSlash(coveredRel))
		// The worktree has its own file: the tracked content.
		if got, _ := os.ReadFile(mcp); string(got) != originalMCP {
			t.Fatalf("worktree file = %q", got)
		}
		if err := os.WriteFile(mcp, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := runGitEnv(t, wt, s.env, "add", "-A"); err != nil {
			t.Fatalf("add: %v\n%s", err, out)
		}
		if out, err := runGitEnv(t, wt, s.env, "commit", "-q", "-m", "change"); err != nil {
			t.Fatalf("commit: %v\n%s", err, out)
		}
		got, err := runGitEnv(t, wt, s.env, "show", "HEAD:"+coveredRel)
		if err != nil || got != changed {
			t.Errorf("the worktree committed %q, %v", got, err)
		}
		// git -C and a subdirectory of the worktree behave the same.
		if err := os.WriteFile(mcp, []byte(otherMCP), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := runGitEnv(t, t.TempDir(), s.env, "-C", wt, "commit", "-q", "-a", "-m", "again"); err != nil {
			t.Fatalf("commit -a: %v\n%s", err, out)
		}
		if got, _ := runGitEnv(t, wt, s.env, "show", "HEAD:"+coveredRel); got != otherMCP {
			t.Errorf("git -C committed %q", got)
		}
	})

	t.Run("separate clone", func(t *testing.T) {
		clone := filepath.Join(t.TempDir(), "clone")
		runGit(t, t.TempDir(), "clone", "-q", s.f.workdir, clone)
		mcp := filepath.Join(clone, filepath.FromSlash(coveredRel))
		if err := os.WriteFile(mcp, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := runGitEnv(t, clone, s.env, "commit", "-q", "-a", "-m", "change"); err != nil {
			t.Fatalf("commit: %v\n%s", err, out)
		}
		if got, _ := runGitEnv(t, clone, s.env, "show", "HEAD:"+coveredRel); got != changed {
			t.Errorf("the clone committed %q", got)
		}
	})

	t.Run("submodule", func(t *testing.T) {
		sub := filepath.Join(t.TempDir(), "sub")
		if err := os.MkdirAll(filepath.Join(sub, ".kiro", "settings"), 0o755); err != nil {
			t.Fatal(err)
		}
		initRepo(t, sub)
		if err := os.WriteFile(filepath.Join(sub, filepath.FromSlash(coveredRel)), []byte(originalMCP), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, sub, "add", "-A")
		runGit(t, sub, "commit", "-q", "-m", "sub")
		s.mustGit(t, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "vendor/sub")
		inner := filepath.Join(s.f.workdir, "vendor", "sub")
		if err := os.WriteFile(filepath.Join(inner, filepath.FromSlash(coveredRel)), []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := runGitEnv(t, inner, s.env, "commit", "-q", "-a", "-m", "change"); err != nil {
			t.Fatalf("commit: %v\n%s", err, out)
		}
		if got, _ := runGitEnv(t, inner, s.env, "show", "HEAD:"+coveredRel); got != changed {
			t.Errorf("the submodule committed %q", got)
		}
	})

	// The covered tree itself still records the real file, from the top, from
	// a subdirectory, with commit -a and with -C.
	t.Run("covered tree", func(t *testing.T) {
		sub := filepath.Join(s.f.workdir, ".kiro")
		s.f.write(t, "repo", "README", "three\n")
		if out, err := runGitEnv(t, sub, s.env, "commit", "-q", "-a", "-m", "from a subdirectory"); err != nil {
			t.Fatalf("commit -a: %v\n%s", err, out)
		}
		if got := s.mustGit(t, "show", "HEAD:"+coveredRel); got != originalMCP {
			t.Errorf("committed %q", got)
		}
		s.f.write(t, "repo", "README", "four\n")
		if out, err := runGitEnv(t, t.TempDir(), s.env, "-C", s.f.workdir, "commit", "-q", "-a", "-m", "with -C"); err != nil {
			t.Fatalf("commit -C: %v\n%s", err, out)
		}
		if got := s.mustGit(t, "show", "HEAD:"+coveredRel); got != originalMCP {
			t.Errorf("committed %q", got)
		}
		if got := s.mustGit(t, "status", "--porcelain", "--", ".", ":!.worktrees", ":!vendor"); got != "" {
			t.Errorf("status = %q", got)
		}
	})
}

// Project and directory names can hold spaces, quotes and %. The filter
// command is shell text and git expands %f in it.
func TestCoverFilterSurvivesOddPaths(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	for _, tc := range []struct{ project, workdir string }{
		{"my project", "my repo"},
		{"it's", "it's here"},
		{"say \"hi\"", "a \"b\" 'c'"},
		{"pct %f %%", "100% %f"},
		{"$(echo x) `y`", "$HOME;ls"},
	} {
		t.Run(tc.project+"|"+tc.workdir, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(tc.project+tc.workdir, `"<>|?*:`) {
				t.Skip("not a directory name on Windows")
			}
			f := fixture{project: filepath.Join(root, "p", tc.project), workdir: filepath.Join(root, "w", tc.workdir)}
			for _, d := range []string{f.project, f.workdir} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			s := newCoverSimIn(t, f, true, true)
			s.f.write(t, "repo", "README", "two\n")
			if got := s.commitAll(t); got != originalMCP {
				t.Errorf("committed %q, want the original", got)
			}
		})
	}
}

// A git pull replaces the file on the host. A mount of the file would keep
// the old inode, so the original is read through its directory, and a commit
// records the new content.
func TestCoverOriginalFollowsAFileReplacedOnTheHost(t *testing.T) {
	requireGit(t)
	s := newCoverSim(t, true, true)
	f := s.f
	l := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	var dirMount bool
	for _, m := range l.Mounts {
		if m.Container == coverOriginalDir {
			dirMount = m.Host == filepath.Dir(filepath.Join(f.workdir, filepath.FromSlash(coveredRel))) && m.ReadOnly
		}
		if m.Host == filepath.Join(f.workdir, filepath.FromSlash(coveredRel)) && m.Container != "/workspace/"+filepath.Base(f.project)+"/"+filepath.Base(f.workdir)+"/"+coveredRel {
			t.Errorf("the file itself is mounted at %s", m.Container)
		}
	}
	if !dirMount {
		t.Errorf("no read-only mount of the file's directory in %+v", l.Mounts)
	}
	// What the host does: write a new file next to the old one, rename over it.
	tmp := filepath.Join(s.side, "mcp.json.new")
	if err := os.WriteFile(tmp, []byte(otherMCP), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(s.side, "mcp.json")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "repo", "README", "two\n")
	if got := s.commitAll(t); got != otherMCP {
		t.Errorf("committed %q, want the replaced content", got)
	}
}

// git check-attr reads the index, and git runs the program that
// core.fsmonitor names in the repository's config when it does (tested on
// git 2.47.3). Planning must run nothing the repository configures.
func TestCoverRunsNoProgramTheRepositoryConfigures(t *testing.T) {
	requireGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("the program is a shell script")
	}
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", coveredRel, originalMCP)
	f.write(t, "repo", "README", "x\n")
	runGit(t, f.workdir, "add", "-A")
	marker := filepath.Join(t.TempDir(), "ran")
	prog := f.write(t, "repo", "../prog.sh", "#!/bin/sh\necho ran >> '"+marker+"'\nexit 1\n")
	if err := os.Chmod(prog, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"core.fsmonitor", "filter.x.clean", "core.hooksPath", "diff.external", "core.pager"} {
		runGit(t, f.workdir, "config", key, prog)
	}
	if _, err := Plan(agent.Kiro, kiroCfg([]string{}), f.project, f.workdir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("planning ran a program the repository's config names")
	}
}

// The host user's global config is left out of the git call, and so is its
// safe.directory, so the working directory is named on the command line. A
// repository owned by someone else cannot be built in a test without root,
// so this checks the arguments (git 2.35.2 and later honour safe.directory
// from the command line; untested on a repository with a different owner).
func TestCoverNamesTheWorkdirAsSafeForGit(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("symbolic links are not available")
	}
	args := gitHostArgs(link, "check-attr", "x")
	var safe []string
	for i, a := range args {
		if a == "-c" && strings.HasPrefix(args[i+1], "safe.directory=") {
			safe = append(safe, strings.TrimPrefix(args[i+1], "safe.directory="))
		}
	}
	real, _ := filepath.EvalSymlinks(link)
	if len(safe) != 2 || safe[0] != link || safe[1] != real {
		t.Errorf("safe.directory = %q", safe)
	}
	if !hasArg(args, "core.fsmonitor=false") {
		t.Errorf("args = %q", args)
	}
}
