package extensions

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

func kiroCfg(mcp []string) *config.Config {
	return &config.Config{Agent: "kiro", MCP: mcp, MCPServers: servers()}
}

// mcpFile is the file the agent's launch edits in the project directory.
var mcpFile = map[agent.Agent]string{
	agent.Kiro:        ".kiro/settings/mcp.json",
	agent.Antigravity: ".gemini/config/mcp_config.json",
}

// checkMCPFile checks one cell of the combination table for Kiro and
// Antigravity: no arguments, no mount (the repository has no file to cover),
// and the project's file holds the selected servers when mcp lists some.
func checkMCPFile(t *testing.T, a agent.Agent, l Launch, c combo) {
	t.Helper()
	if len(l.Args) != 0 || len(l.Mounts) != 0 || len(l.Env) != 0 {
		t.Errorf("%s: args, mounts or env set: %+v", a, l)
	}
	want := len(c.mcp) > 0
	if got := len(l.Changes) == 1; got != want {
		t.Fatalf("%s: file changes = %d, mcp = %v", a, len(l.Changes), c.mcp)
	}
	if want {
		if !strings.HasSuffix(filepath.ToSlash(l.Changes[0].Path), mcpFile[a]) || !strings.Contains(string(l.Changes[0].Data), `"local"`) {
			t.Errorf("%s: change = %s\n%s", a, l.Changes[0].Path, l.Changes[0].Data)
		}
	}
}

// requireGit skips a test that needs real git.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

// initRepo makes workdir a git repository.
func initRepo(t *testing.T, dir string) {
	t.Helper()
	requireGit(t)
	runGit(t, dir, "init", "-q")
}

func TestKiroMCP(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".kiro/settings/mcp.json", `{"mcpServers":{"hand-added":{"command":"y"}},"other":1}`)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{"mcpServers":{"repo-a":{"command":"x"}}}`)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{"local", "remote"}))
	golden(t, "kiro-mcp", f, l)
	if len(l.Changes) != 1 || len(l.Changes[0].Removed) != 1 || l.Changes[0].Removed[0] != "hand-added" {
		t.Errorf("changes = %+v", l.Changes)
	}
	if len(l.Env) != 0 || len(l.ReservedPrefixes) != 0 {
		t.Errorf("not a git repository, so no filter: %+v", l)
	}
}

func TestKiroMCPEmptyWithNothingToCover(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	golden(t, "kiro-mcp-empty", f, l)
	if len(l.Changes) != 0 || len(l.Mounts) != 0 {
		t.Errorf("launch = %+v", l)
	}
}

func TestKiroMCPInGitRepository(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{"mcpServers":{"repo-a":{"command":"x"}}}`)
	f.write(t, "repo", ".kiro/agents/mine.json", `{}`)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{"local"}))
	golden(t, "kiro-mcp-git", f, l)
}

// An existing GIT_CONFIG_COUNT is built on: ccodolo's entries come after.
func TestKiroGitConfigCountAppends(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
	cfg := kiroCfg([]string{})
	cfg.Environment = map[string]string{"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "a.b", "GIT_CONFIG_VALUE_0": "1", "GIT_CONFIG_KEY_1": "c.d", "GIT_CONFIG_VALUE_1": "2"}
	l := f.plan(t, agent.Kiro, cfg)
	if l.Env["GIT_CONFIG_COUNT"] != "6" || l.Env["GIT_CONFIG_KEY_2"] != "core.attributesFile" || l.Env["GIT_CONFIG_KEY_5"] != "filter.ccodolo-cover.required" {
		t.Errorf("env = %v", l.Env)
	}
	if _, set := l.Env["GIT_CONFIG_KEY_0"]; set {
		t.Errorf("an existing entry was replaced: %v", l.Env)
	}
	// The user's own [environment] entries are not a clash; a secret is.
	if _, err := l.CheckVars(cfg, nil, func(string) bool { return true }); err != nil {
		t.Errorf("CheckVars: %v", err)
	}
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_9", "GIT_CONFIG_GLOBAL"} {
		if _, err := l.CheckVars(&config.Config{}, []string{name}, func(string) bool { return true }); err == nil {
			t.Errorf("a secret named %s was accepted", name)
		}
		if _, err := l.CheckVars(&config.Config{PassthroughVars: []string{name}}, nil, func(string) bool { return true }); err == nil {
			t.Errorf("a passthrough_vars entry %s was accepted", name)
		}
	}

	for _, bad := range []string{"x", "-1", ""} {
		cfg.Environment = map[string]string{"GIT_CONFIG_COUNT": bad}
		if _, err := Plan(agent.Kiro, cfg, f.project, f.workdir); err == nil || !strings.Contains(err.Error(), "GIT_CONFIG_COUNT") {
			t.Errorf("count %q: err = %v", bad, err)
		}
	}
}

// Without a file to cover, ccodolo sets no git variable and reserves none.
func TestNoGitVariablesWithoutCover(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	if len(l.Env) != 0 || len(l.ReservedPrefixes) != 0 {
		t.Errorf("launch = %+v", l)
	}
	if _, err := l.CheckVars(&config.Config{}, []string{"GIT_CONFIG_COUNT"}, func(string) bool { return true }); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestKiroPlansNothingOnDisk(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
	f.plan(t, agent.Kiro, kiroCfg([]string{"local"}))
	if _, err := os.Stat(filepath.Join(f.project, "covers")); err == nil {
		t.Error("Plan wrote covers/")
	}
}

// Apply writes the cover's support files, and a second Apply rewrites nothing.
func TestApplyWritesCoverFiles(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{"mcpServers":{"x":{}}}`)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	apply(t, l)
	if got := f.read(t, "covers/kiro/empty.json"); got != "{\n  \"mcpServers\": {}\n}\n" {
		t.Errorf("empty.json = %q", got)
	}
	if got := f.read(t, "covers/kiro/attributes"); got != ".kiro/settings/mcp.json filter=ccodolo-cover\n" {
		t.Errorf("attributes = %q", got)
	}
	info1, _ := os.Stat(filepath.Join(f.project, "covers", "kiro", "empty.json"))
	apply(t, f.plan(t, agent.Kiro, kiroCfg([]string{})))
	info2, _ := os.Stat(filepath.Join(f.project, "covers", "kiro", "empty.json"))
	if !info1.ModTime().Equal(info2.ModTime()) {
		t.Error("an unchanged cover file was rewritten")
	}
	if b := backups(t, f.project); len(b) != 0 {
		t.Errorf("backups = %v", b)
	}
	// The repository's file is never edited.
	if got, _ := os.ReadFile(filepath.Join(f.workdir, ".kiro", "settings", "mcp.json")); string(got) != `{"mcpServers":{"x":{}}}` {
		t.Errorf("repository file = %s", got)
	}
}

func TestKiroCoverRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f fixture)
		want  string
	}{
		{"file is a symlink", func(t *testing.T, f fixture) {
			f.write(t, "repo", "real.json", `{}`)
			symlink(t, filepath.Join(f.workdir, "real.json"), filepath.Join(f.workdir, ".kiro", "settings", "mcp.json"), f)
		}, "symbolic link"},
		{"directory on the way is a symlink", func(t *testing.T, f fixture) {
			f.write(t, "repo", "elsewhere/settings/mcp.json", `{}`)
			symlink(t, filepath.Join(f.workdir, "elsewhere"), filepath.Join(f.workdir, ".kiro"), f)
		}, "symbolic link"},
		{"broken symlink", func(t *testing.T, f fixture) {
			symlink(t, filepath.Join(f.workdir, "missing.json"), filepath.Join(f.workdir, ".kiro", "settings", "mcp.json"), f)
		}, "symbolic link"},
		{"not a regular file", func(t *testing.T, f fixture) {
			if err := os.MkdirAll(filepath.Join(f.workdir, ".kiro", "settings", "mcp.json"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		{"git cannot run", func(t *testing.T, f fixture) {
			requireGit(t)
			f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
			f.write(t, "repo", ".git", "gitdir: /nonexistent\n")
		}, "git check-attr"},
		{"repository chooses the default agent", func(t *testing.T, f fixture) {
			f.write(t, "repo", ".kiro/settings/cli.json", `{"chat.defaultAgent":"theirs"}`)
		}, "chat.defaultAgent"},
		{"project chooses the default agent", func(t *testing.T, f fixture) {
			f.write(t, "project", ".kiro/settings/cli.json", `{"chat.defaultAgent":"mine"}`)
		}, "chat.defaultAgent"},
		{"unreadable project settings", func(t *testing.T, f fixture) {
			f.write(t, "project", ".kiro/settings/cli.json", `{nope`)
		}, "cli.json"},
		{"legacy .amazonq servers", func(t *testing.T, f fixture) {
			f.write(t, "repo", ".amazonq/mcp.json", `{"mcpServers":{"old":{"command":"x"}}}`)
		}, ".amazonq"},
		{"unreadable repository settings", func(t *testing.T, f fixture) {
			f.write(t, "repo", ".kiro/settings/cli.json", `{nope`)
		}, "cli.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(t, f)
			_, err := Plan(agent.Kiro, kiroCfg([]string{}), f.project, f.workdir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// The repository's settings do not stop a launch that sets no mcp.
func TestKiroRepoChecksNeedMCP(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".kiro/settings/cli.json", `{"chat.defaultAgent":"theirs"}`)
	f.write(t, "project", ".kiro/settings/cli.json", `{"chat.defaultAgent":"mine"}`)
	f.write(t, "repo", ".amazonq/mcp.json", `{"mcpServers":{"old":{"command":"x"}}}`)
	if _, err := Plan(agent.Kiro, &config.Config{}, f.project, f.workdir); err != nil {
		t.Error(err)
	}
}

func TestKiroNoticesForVariablesAndAgents(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", ".kiro/agents/mine.json", `{}`)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{"remote"}))
	joined := strings.Join(l.Notices, "\n")
	if !strings.Contains(joined, "Approved Env Vars") || !strings.Contains(joined, ".kiro/agents") {
		t.Errorf("notices = %v", l.Notices)
	}
}

func TestKiroMCPCredentialsAreReferences(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.Kiro, kiroCfg([]string{"local", "remote"}))
	data := string(l.Changes[0].Data)
	for _, want := range []string{`"AWS_PROFILE": "${AWS_PROFILE}"`, `"Authorization": "Bearer ${GITHUB_TOKEN}"`, `"X-Api-Key": "${API_KEY}"`} {
		if !strings.Contains(data, want) {
			t.Errorf("missing %s:\n%s", want, data)
		}
	}
	if strings.Contains(data, `"type"`) {
		t.Errorf("a type field was written:\n%s", data)
	}
}

// symlink makes link point to target, or skips the test where symbolic links
// cannot be made.
func symlink(t *testing.T, target, link string, f fixture) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot make a symbolic link here: %v", err)
	}
}

func TestKiroAndAntigravityNamesGiveOneNotice(t *testing.T) {
	for _, a := range []agent.Agent{agent.Kiro, agent.Antigravity} {
		f := newFixture(t)
		cfg := &config.Config{Agent: string(a), AccountConnectors: config.ConnectorsList("HubSpot")}
		l := f.plan(t, a, cfg)
		if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "not applied") || !strings.Contains(l.Notices[0], string(a)) {
			t.Errorf("%s: notices = %q", a, l.Notices)
		}
		if len(l.Args)+len(l.Mounts)+len(l.Env)+len(l.Changes)+len(l.Warnings) != 0 {
			t.Errorf("%s: more than a notice: %+v", a, l)
		}
		for _, conn := range []*config.AccountConnectors{nil, connp(false), connp(true), config.ConnectorsList()} {
			cfg.AccountConnectors = conn
			if l := f.plan(t, a, cfg); len(l.Notices) != 0 {
				t.Errorf("%s, connectors %+v: notices = %q", a, conn, l.Notices)
			}
		}
	}
}
