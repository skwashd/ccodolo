package cmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/secrets"
)

func gitCfg(sign *bool, env map[string]string, passthrough ...string) *config.Config {
	return &config.Config{
		Git:             &config.GitConfig{Key: "~/.ssh/id_ed25519", Name: "Dave Example", Email: "dave@example.com", Sign: sign},
		Environment:     env,
		PassthroughVars: passthrough,
	}
}

func boolPtr(b bool) *bool { return &b }

func TestGitIdentityEnvironmentCheck(t *testing.T) {
	for _, name := range []string{"GIT_COMMITTER_EMAIL"} {
		err := checkGitIdentityEnvironment(gitCfg(nil, map[string]string{name: "someone@else.example"}))
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "someone@else.example") {
			t.Errorf("%s: err = %v", name, err)
		}
		if err := checkGitIdentityEnvironment(gitCfg(nil, map[string]string{name: "dave@example.com"})); err != nil {
			t.Errorf("%s with the same address: %v", name, err)
		}
		// With signing off, nothing is refused, so nothing is checked.
		if err := checkGitIdentityEnvironment(gitCfg(boolPtr(false), map[string]string{name: "someone@else.example"})); err != nil {
			t.Errorf("%s with sign = false: %v", name, err)
		}
		// With [git] off, the section has no say.
		off := gitCfg(nil, map[string]string{name: "someone@else.example"})
		off.Git.Key = ""
		if err := checkGitIdentityEnvironment(off); err != nil {
			t.Errorf("%s with [git] off: %v", name, err)
		}
	}
	// EMAIL does nothing when user.email is set, so it is not a conflict.
	if err := checkGitIdentityEnvironment(gitCfg(nil, map[string]string{"EMAIL": "someone@else.example"})); err != nil {
		t.Errorf("EMAIL: %v", err)
	}
	if err := checkGitIdentityEnvironment(&config.Config{}); err != nil {
		t.Errorf("no section: %v", err)
	}
	// The author may differ.
	if err := checkGitIdentityEnvironment(gitCfg(nil, map[string]string{"GIT_AUTHOR_EMAIL": "a@b.example"})); err != nil {
		t.Error(err)
	}
}

func TestGitIdentityVarsCheck(t *testing.T) {
	host := map[string]string{"GIT_COMMITTER_EMAIL": "someone@else.example", "EMAIL": "dave@example.com"}
	hostValue := func(n string) string { return host[n] }

	// passthrough_vars: only a value that is set and different counts.
	err := checkGitIdentityVars(gitCfg(nil, nil, "GIT_COMMITTER_EMAIL"), nil, hostValue)
	if err == nil || !strings.Contains(err.Error(), "passthrough_vars sets GIT_COMMITTER_EMAIL") || strings.Contains(err.Error(), "someone@else") {
		t.Errorf("err = %v", err)
	}
	if err := checkGitIdentityVars(gitCfg(nil, nil, "EMAIL"), nil, hostValue); err != nil {
		t.Errorf("the same address: %v", err)
	}
	if err := checkGitIdentityVars(gitCfg(nil, nil, "GIT_COMMITTER_EMAIL"), nil, func(string) string { return "" }); err != nil {
		t.Errorf("the host has no value: %v", err)
	}

	// Secrets, by name, compared by value.
	other := []secrets.Var{{Name: "GIT_COMMITTER_EMAIL", Value: "SECRET-someone@else.example"}, {Name: "TOKEN", Value: "x"}}
	err = checkGitIdentityVars(gitCfg(nil, nil), other, hostValue)
	if err == nil || !strings.Contains(err.Error(), "a secret sets GIT_COMMITTER_EMAIL") || strings.Contains(err.Error(), "SECRET-someone") {
		t.Errorf("err = %v", err)
	}
	same := []secrets.Var{{Name: "GIT_COMMITTER_EMAIL", Value: "dave@example.com"}}
	if err := checkGitIdentityVars(gitCfg(nil, nil), same, hostValue); err != nil {
		t.Errorf("a secret with the same address: %v", err)
	}
	if err := checkGitIdentityVars(gitCfg(boolPtr(false), nil, "GIT_COMMITTER_EMAIL"), other, hostValue); err != nil {
		t.Errorf("sign = false: %v", err)
	}
	if err := checkGitIdentityVars(&config.Config{PassthroughVars: []string{"EMAIL"}}, other, hostValue); err != nil {
		t.Errorf("no section: %v", err)
	}
	// With [network] on, a secret reaches the container as a replacement token, so
	// the same address is refused too, and so is a name in [network.credentials].
	held := gitCfg(nil, nil)
	held.Network = &config.NetworkConfig{Unknown: "deny"}
	err = checkGitIdentityVars(held, same, hostValue)
	if err == nil || !strings.Contains(err.Error(), "replacement token") || strings.Contains(err.Error(), "dave@example.com") {
		t.Errorf("a held secret: %v", err)
	}
	held.Network.Credentials = map[string][]string{"GIT_COMMITTER_EMAIL": {"example.com"}}
	if err := checkGitIdentityVars(held, nil, hostValue); err == nil || !strings.Contains(err.Error(), "[network.credentials]") {
		t.Errorf("a credential: %v", err)
	}
	// Signing off: nothing is refused for the address, so nothing stops here.
	unsigned := gitCfg(boolPtr(false), nil)
	unsigned.Network = &config.NetworkConfig{Unknown: "deny"}
	if err := checkGitIdentityVars(unsigned, same, hostValue); err != nil {
		t.Errorf("signing off: %v", err)
	}
}

// With [git] off, a launch is what it was: the same environment and the same
// arguments as a launch with no section, whatever else the section holds.
func TestLaunchWithGitOffHasTheSameEnvironmentAndArguments(t *testing.T) {
	const withEnv = projectClaude + "\n[environment]\nGIT_COMMITTER_EMAIL = \"someone@else.example\"\nEMAIL = \"someone@else.example\"\n"
	launch := func(global, project string) (map[string]string, []string) {
		rec, _ := setupLaunch(t, global, project)
		if err := runRoot(rootCmd, nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rec.calls, []string{"build", "run"}) {
			t.Fatalf("calls = %v", rec.calls)
		}
		return rec.runCfg.Environment, rec.runArgs
	}
	baseEnv, baseArgs := launch("", withEnv)
	for name, tc := range map[string]struct{ global, project string }{
		"only gateway_image":   {"", withEnv + "\n[git]\ngateway_image = \"mirror.example.com/gateway\"\n"},
		"project turns it off": {gitGlobal, withEnv + "\n[git]\nenabled = false\n"},
	} {
		t.Run(name, func(t *testing.T) {
			env, args := launch(tc.global, tc.project)
			if len(env) != len(baseEnv) || !slices.Equal(args, baseArgs) {
				t.Errorf("env = %v, args = %v\nwant %v, %v", env, args, baseEnv, baseArgs)
			}
			for k, v := range baseEnv {
				if env[k] != v {
					t.Errorf("%s = %q, want %q", k, env[k], v)
				}
			}
			for k := range env {
				if strings.HasPrefix(k, "GIT_CONFIG_") || strings.HasPrefix(k, "CCODOLO_GIT_") {
					t.Errorf("the launch sets %s", k)
				}
			}
		})
	}
}

// The environment check runs in the launch, before the image build: an address
// that the gateway would refuse stops it with nothing built or started.
func TestGitIdentityEnvironmentStopsTheLaunchBeforeTheBuild(t *testing.T) {
	f := setupGit(t, gitGlobal, projectClaude+"\n[environment]\nGIT_COMMITTER_EMAIL = \"someone@else.example\"\n")
	err := runRoot(rootCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "GIT_COMMITTER_EMAIL") {
		t.Fatalf("err = %v", err)
	}
	if len(f.rec.calls) != 0 || len(f.cli.calls) != 0 {
		t.Errorf("calls = %v", f.rec.calls)
	}
}
