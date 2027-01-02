package extensions

import (
	"strconv"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/gitenv"
)

const testPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLEEXAMPLEEXAMPLEEXAMPLEEXAMPLEEXAMPLEEXAMP"

func signingSettings(sign bool) gitenv.Settings {
	return gitenv.Settings{Name: "Dave Example", Email: "dave@example.com", Sign: sign, PublicKey: testPublicKey}
}

// entriesOf reads the GIT_CONFIG_* variables back as the ordered list git
// sees, and fails when the count and the keys do not agree.
func entriesOf(t *testing.T, env map[string]string, from int) []gitenv.Entry {
	t.Helper()
	count, err := strconv.Atoi(env["GIT_CONFIG_COUNT"])
	if err != nil {
		t.Fatalf("GIT_CONFIG_COUNT = %q", env["GIT_CONFIG_COUNT"])
	}
	var out []gitenv.Entry
	for i := from; i < count; i++ {
		k, ok1 := env["GIT_CONFIG_KEY_"+strconv.Itoa(i)]
		v, ok2 := env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)]
		if !ok1 || !ok2 {
			t.Fatalf("entry %d of %d is missing: %v", i, count, env)
		}
		out = append(out, gitenv.Entry{k, v})
	}
	// Nothing beyond the count, and every variable is one of ours.
	for k := range env {
		if !strings.HasPrefix(k, "GIT_CONFIG_") {
			t.Errorf("unexpected variable %s", k)
		}
		if n, ok := strings.CutPrefix(k, "GIT_CONFIG_KEY_"); ok {
			if i, _ := strconv.Atoi(n); i < from || i >= count {
				t.Errorf("%s is outside %d to %d", k, from, count)
			}
		}
	}
	return out
}

func keysOf(es []gitenv.Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e[0])
	}
	return out
}

// Kiro with a covered file and signing has both sets of entries, under one
// count.
func TestKiroCoveredFileAndSigningShareOneList(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
	cfg := kiroCfg([]string{})
	l := f.plan(t, agent.Kiro, cfg)
	cover := entriesOf(t, l.Env, 0)
	if len(cover) != 4 {
		t.Fatalf("the cover has %d entries", len(cover))
	}
	if err := l.SetGitSettings(cfg.Environment, signingSettings(true)); err != nil {
		t.Fatal(err)
	}
	all := entriesOf(t, l.Env, 0)
	want := append(keysOf(cover), "user.name", "user.email", "gpg.format", "gpg.ssh.program", "user.signingkey", "commit.gpgsign", "tag.gpgsign")
	if got := keysOf(all); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v\nwant   %v", got, want)
	}
	for i, e := range cover {
		if all[i] != e {
			t.Errorf("the cover entry %d changed: %v", i, all[i])
		}
	}
	got := map[string]string{}
	for _, e := range all {
		got[e[0]] = e[1]
	}
	if got["gpg.ssh.program"] != gitenv.SignProgram || got["user.signingkey"] != "key::"+testPublicKey || got["commit.gpgsign"] != "true" || got["tag.gpgsign"] != "true" || got["gpg.format"] != "ssh" {
		t.Errorf("signing entries = %v", got)
	}
	if l.Env["GIT_CONFIG_COUNT"] != "11" {
		t.Errorf("count = %s", l.Env["GIT_CONFIG_COUNT"])
	}

	// Doing it twice does not add the entries twice.
	if err := l.SetGitSettings(cfg.Environment, signingSettings(true)); err != nil {
		t.Fatal(err)
	}
	if again := entriesOf(t, l.Env, 0); len(again) != 11 {
		t.Errorf("a second call left %d entries", len(again))
	}

	// A secret or passthrough_vars entry cannot take one of these names, and
	// the user's own count is not a clash.
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_10", "GIT_CONFIG_VALUE_0"} {
		if _, err := l.CheckVars(&config.Config{}, []string{name}, func(string) bool { return true }); err == nil {
			t.Errorf("a secret named %s was accepted", name)
		}
	}
	if _, err := l.CheckVars(&config.Config{Environment: map[string]string{"GIT_CONFIG_COUNT": "0"}}, nil, func(string) bool { return true }); err != nil {
		t.Errorf("[environment] count: %v", err)
	}
}

// [environment] with its own GIT_CONFIG_COUNT is continued, for the cover and
// for signing, and its own entries are not in the launch's variables.
func TestGitSettingsContinueTheEnvironmentCount(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
	cfg := kiroCfg([]string{})
	cfg.Environment = map[string]string{"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "a.b", "GIT_CONFIG_VALUE_0": "1", "GIT_CONFIG_KEY_1": "c.d", "GIT_CONFIG_VALUE_1": "2"}
	l := f.plan(t, agent.Kiro, cfg)
	if err := l.SetGitSettings(cfg.Environment, signingSettings(true)); err != nil {
		t.Fatal(err)
	}
	all := entriesOf(t, l.Env, 2)
	if len(all) != 11 || l.Env["GIT_CONFIG_COUNT"] != "13" || all[0][0] != "core.attributesFile" || all[4][0] != "user.name" {
		t.Errorf("count %s, entries %v", l.Env["GIT_CONFIG_COUNT"], keysOf(all))
	}
	if _, set := l.Env["GIT_CONFIG_KEY_0"]; set {
		t.Error("the user's entry was replaced")
	}
	// Merged into the container's environment, the user's entries and ours
	// make one list of 13.
	merged := l.Configure(cfg).Environment
	if n := entriesOf(t, merged, 0); len(n) != 13 || n[0][0] != "a.b" || n[1][0] != "c.d" {
		t.Errorf("merged keys = %v", keysOf(n))
	}

	// A count that is not a number stops it, as it does for the cover.
	for _, bad := range []string{"x", "-1", ""} {
		var l2 Launch
		if err := l2.SetGitSettings(map[string]string{"GIT_CONFIG_COUNT": bad}, signingSettings(true)); err == nil {
			t.Errorf("count %q was accepted", bad)
		}
	}
}

// With sign = false only the name and the address are set, with or without a
// covered file.
func TestGitSettingsWithSigningOff(t *testing.T) {
	var l Launch
	if err := l.SetGitSettings(nil, signingSettings(false)); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(entriesOf(t, l.Env, 0)); strings.Join(got, ",") != "user.name,user.email" {
		t.Errorf("keys = %v", got)
	}
	if l.Env["GIT_CONFIG_VALUE_1"] != "dave@example.com" {
		t.Errorf("env = %v", l.Env)
	}

	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
	k := f.plan(t, agent.Kiro, kiroCfg([]string{}))
	if err := k.SetGitSettings(nil, signingSettings(false)); err != nil {
		t.Fatal(err)
	}
	if got := entriesOf(t, k.Env, 0); len(got) != 6 {
		t.Errorf("keys = %v", keysOf(got))
	}
}

// An agent with no covered file gets the settings alone.
func TestGitSettingsForAgentsWithNoCover(t *testing.T) {
	for _, a := range []agent.Agent{agent.Claude, agent.Codex, agent.Copilot, agent.OpenCode} {
		f := newFixture(t)
		l := f.plan(t, a, &config.Config{Agent: string(a)})
		if len(l.Env) != 0 {
			t.Fatalf("%s: a launch with nothing to cover sets %v", a, l.Env)
		}
		if err := l.SetGitSettings(nil, signingSettings(true)); err != nil {
			t.Fatal(err)
		}
		if n := entriesOf(t, l.Env, 0); len(n) != 7 {
			t.Errorf("%s: %d entries", a, len(n))
		}
	}
}

func TestGitSettingsNeedAPublicKeyToSign(t *testing.T) {
	var l Launch
	s := signingSettings(true)
	s.PublicKey = ""
	if err := l.SetGitSettings(nil, s); err == nil {
		t.Error("signing with no key was accepted")
	}
	s.PublicKey = testPublicKey + "\nGIT_CONFIG_COUNT=0"
	if err := l.SetGitSettings(nil, s); err == nil {
		t.Error("a key with a newline was accepted")
	}
	if l.Env != nil {
		t.Errorf("a failed call changed the launch: %v", l.Env)
	}
}

// Real git reads the list the launch builds. The covered file's filter and the
// signing settings are both there, and .git/config does not win.
func TestRealGitReadsOneListWithCoverAndSigning(t *testing.T) {
	f := newFixture(t)
	initRepo(t, f.workdir)
	f.write(t, "repo", ".kiro/settings/mcp.json", `{}`)
	cfg := kiroCfg([]string{})
	l := f.plan(t, agent.Kiro, cfg)
	if err := l.SetGitSettings(cfg.Environment, signingSettings(true)); err != nil {
		t.Fatal(err)
	}
	// .git/config names a program, a key and an address of its own.
	runGit(t, f.workdir, "config", "--local", "gpg.ssh.program", "/nonexistent/op-ssh-sign")
	runGit(t, f.workdir, "config", "--local", "user.email", "repo@example.org")
	runGit(t, f.workdir, "config", "--local", "commit.gpgsign", "false")
	var env []string
	for k, v := range l.Env {
		env = append(env, k+"="+v)
	}
	for key, want := range map[string]string{
		"gpg.ssh.program":                   gitenv.SignProgram,
		"user.email":                        "dave@example.com",
		"commit.gpgsign":                    "true",
		"user.signingkey":                   "key::" + testPublicKey,
		"filter." + coverFilter + ".clean":  l.Env["GIT_CONFIG_VALUE_1"],
		"filter." + coverFilter + ".smudge": "cat",
		"core.attributesFile":               coverAttributes,
	} {
		out, err := runGitEnv(t, f.workdir, env, "config", "--get", key)
		if err != nil || strings.TrimSpace(out) != want {
			t.Errorf("git config --get %s = %q, %v; want %q", key, out, err, want)
		}
	}
	// Without the variables, the repository's own values are what git sees.
	if out, _ := runGitEnv(t, f.workdir, nil, "config", "--get", "gpg.ssh.program"); strings.TrimSpace(out) != "/nonexistent/op-ssh-sign" {
		t.Errorf("setup: %q", out)
	}
}
