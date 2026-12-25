package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	os.Stderr = old
	_ = w.Close()
	return <-done
}

const (
	// Top-level keys must come before any table.
	mcpProject = projectClaude + "mcp = [\"remote\"]\n\n[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\nbearer_token_env = \"REMOTE_TOKEN\"\n"
)

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Every error from the new settings comes before the image build.
func TestExtensionErrorsComeBeforeBuild(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project string
		args    []string
		want    string
	}{
		{"undefined server", projectClaude + "mcp = [\"nope\"]\n", nil, `"nope"`},
		{"kiro cannot enforce plugins", "agent = \"kiro\"\nplugins = []\n", nil, "kiro cannot limit powers"},
		{"antigravity cannot enforce plugins", "agent = \"antigravity\"\nplugins = []\n", nil, "antigravity has no documented way"},
		{"antigravity server with a variable", "agent = \"antigravity\"\nmcp = [\"remote\"]\n\n[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\nbearer_token_env = \"REMOTE_TOKEN\"\n", nil, "REMOTE_TOKEN"},
		{"user --settings", projectClaude + "plugins = []\n", []string{"--settings", "x.json"}, "--settings"},
		{"unparsable agent file", projectClaude + "mcp = []\n", nil, "settings.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, projectPath := setupLaunch(t, "", tc.project)
			if tc.name == "unparsable agent file" {
				if err := os.MkdirAll(filepath.Join(projectPath, ".claude"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(projectPath, ".claude", "settings.json"), []byte("{nope"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := runRoot(rootCmd, tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if slices.Contains(rec.calls, "build") || slices.Contains(rec.calls, "run") {
				t.Errorf("calls = %v: the error must come before the build", rec.calls)
			}
		})
	}
}

// A failed image build leaves every config file as it was.
func TestFailedBuildLeavesFilesUntouched(t *testing.T) {
	rec, projectPath := setupLaunch(t, "", mcpProject)
	settings := filepath.Join(projectPath, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"model":"opus"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dockerBuild = func(docker.Runtime, *config.Config, string, string, bool) (string, error) {
		rec.calls = append(rec.calls, "build")
		return "", errors.New("build failed")
	}

	if err := runRoot(rootCmd, nil); err == nil {
		t.Fatal("want the build error")
	}
	if got, _ := os.ReadFile(settings); string(got) != `{"model":"opus"}` {
		t.Errorf("settings.json = %s", got)
	}
	if exists(filepath.Join(projectPath, ".claude", "ccodolo-mcp.json")) {
		t.Error("ccodolo-mcp.json was written before the build finished")
	}
	if len(backupsIn(t, projectPath)) != 0 {
		t.Error("a backup was made")
	}
}

func backupsIn(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), ".bak.") {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// Files change after the build and the secrets fetch, just before the run,
// and the launch arguments go in front of the user's.
func TestApplyRunsJustBeforeRunAndArgsGoFirst(t *testing.T) {
	rec, projectPath := setupLaunch(t, globalWithSecrets, mcpProject)
	mcpFile := filepath.Join(projectPath, ".claude", "ccodolo-mcp.json")
	var seen []bool
	dockerBuild = func(docker.Runtime, *config.Config, string, string, bool) (string, error) {
		rec.calls = append(rec.calls, "build")
		seen = append(seen, exists(mcpFile))
		return "ccodolo:test", nil
	}
	secretsResolveBefore := secretsResolve
	secretsResolve = func(c context.Context, s []secrets.Source) ([]secrets.Var, error) {
		seen = append(seen, exists(mcpFile))
		return secretsResolveBefore(c, s)
	}
	rec.onRun = func() { seen = append(seen, exists(mcpFile)) }

	if err := runRoot(rootCmd, []string{"-p", "hi"}); err != nil {
		t.Fatal(err)
	}
	if want := []bool{false, false, true}; !reflect.DeepEqual(seen, want) {
		t.Errorf("ccodolo-mcp.json existed at build, fetch, run = %v, want %v", seen, want)
	}
	want := []string{"--mcp-config=/home/coder/.claude/ccodolo-mcp.json", "--strict-mcp-config", "-p", "hi"}
	if !reflect.DeepEqual(rec.runArgs, want) {
		t.Errorf("run args = %v, want %v", rec.runArgs, want)
	}
}

// --exec and --build-only validate mcp and plugins, but plan nothing and
// change no file.
func TestExecAndBuildOnlyValidateButChangeNothing(t *testing.T) {
	for _, mode := range []string{"exec", "build-only"} {
		t.Run(mode, func(t *testing.T) {
			rec, projectPath := setupLaunch(t, "", mcpProject)
			flagExec, flagBuildOnly = mode == "exec", mode == "build-only"
			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			if exists(filepath.Join(projectPath, ".claude", "ccodolo-mcp.json")) || exists(filepath.Join(projectPath, ".claude", "settings.json")) {
				t.Error("a config file was written")
			}
			if rec.listed != 0 {
				t.Error("sessions were listed")
			}

			// An undefined server is still an error.
			_, projectPath = setupLaunch(t, "", projectClaude+"mcp = [\"nope\"]\n")
			_ = projectPath
			flagExec, flagBuildOnly = mode == "exec", mode == "build-only"
			if err := runRoot(rootCmd, nil); err == nil || !strings.Contains(err.Error(), `"nope"`) {
				t.Errorf("error = %v", err)
			}
			// Agents that cannot enforce the keys are not an error here:
			// the keys have no effect.
			setupLaunch(t, "", "agent = \"kiro\"\nplugins = []\n")
			flagExec, flagBuildOnly = mode == "exec", mode == "build-only"
			if err := runRoot(rootCmd, nil); err != nil {
				t.Errorf("error = %v", err)
			}
		})
	}
}

// The merged config is what is validated: a project may name a server that
// only the global file defines.
func TestLaunchValidatesMergedConfig(t *testing.T) {
	global := "[mcp_servers.shared]\nurl = \"https://mcp.example.com/mcp\"\n"
	rec, _ := setupLaunch(t, global, projectClaude+"mcp = [\"shared\"]\n")
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rec.calls, "run") {
		t.Errorf("calls = %v", rec.calls)
	}

	// --reconfigure checks the project file alone, as before.
	rec, _ = setupLaunch(t, global, projectClaude+"mcp = [\"shared\"]\n")
	flagReconfigure, flagAgent = true, "claude"
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatalf("reconfigure: %v", err)
	}
	if !slices.Contains(rec.calls, "run") {
		t.Errorf("calls = %v", rec.calls)
	}
}

func TestSavingNeverWritesLaunchAdditions(t *testing.T) {
	_, projectPath := setupLaunch(t, "", mcpProject)
	before, _ := os.ReadFile(config.ProjectConfigPath(projectPath))
	if err := runRoot(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(config.ProjectConfigPath(projectPath))
	if string(before) != string(after) {
		t.Errorf("ccodolo.toml changed:\n%s", after)
	}
}

func TestMissingServerVariableWarns(t *testing.T) {
	t.Setenv("REMOTE_TOKEN", "")
	rec, _ := setupLaunch(t, "", mcpProject)
	out := captureStderr(t, func() {
		if err := runRoot(rootCmd, nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "REMOTE_TOKEN") || !slices.Contains(rec.calls, "run") {
		t.Errorf("calls = %v, stderr = %s", rec.calls, out)
	}

	t.Setenv("REMOTE_TOKEN", "value-for-the-test")
	setupLaunch(t, "", strings.Replace(mcpProject, "mcp = [", "passthrough_vars = [\"REMOTE_TOKEN\"]\nmcp = [", 1))
	out = captureStderr(t, func() { _ = runRoot(rootCmd, nil) })
	if strings.Contains(out, "will not reach") || strings.Contains(out, "value-for-the-test") {
		t.Errorf("unexpected output: %s", out)
	}
}

func TestRunningSessionWarning(t *testing.T) {
	rec, _ := setupLaunch(t, "", projectClaude)
	rec.sessions = []docker.Session{{Project: "other", Running: true}, {Project: "demo", Running: false}}
	out := captureStderr(t, func() { _ = runRoot(rootCmd, nil) })
	if strings.Contains(out, "another session") {
		t.Errorf("warned without a running session of the project: %s", out)
	}

	rec, _ = setupLaunch(t, "", projectClaude)
	rec.sessions = []docker.Session{{Project: "demo", Running: true}}
	out = captureStderr(t, func() { _ = runRoot(rootCmd, nil) })
	if !strings.Contains(out, "another session") {
		t.Errorf("no warning: %s", out)
	}

	// A listing failure does not stop the launch.
	rec, _ = setupLaunch(t, "", projectClaude)
	rec.sessionsErr = errors.New("docker is not running")
	if err := runRoot(rootCmd, nil); err != nil || !slices.Contains(rec.calls, "run") {
		t.Errorf("err = %v, calls = %v", err, rec.calls)
	}

	// Nothing to change, nothing to warn about, and no listing.
	rec, _ = setupLaunch(t, "", projectClaude+"account_connectors = true\n")
	_ = runRoot(rootCmd, nil)
	if rec.listed != 0 {
		t.Errorf("listed %d times with no file to change", rec.listed)
	}
}

// Each error in the table of the spec's "Errors and edge cases" that can be
// raised before the build is raised before the build. (The ones that need the
// fetched secrets, or write a file, run after it: see
// TestFailedBuildLeavesFilesUntouched and TestSecretNameClashStopsAfterBuild.)
func TestEveryPlanErrorComesBeforeBuild(t *testing.T) {
	const remote = "\n[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\n"
	const local = "\n[mcp_servers.local]\ncommand = \"uvx\"\n"
	for _, tc := range []struct {
		name    string
		project string
		files   map[string]string // relative to the project directory ("p:") or the repository ("r:")
		want    string
	}{
		{"server with command and url", "mcp = [\"x\"]\n[mcp_servers.x]\ncommand = \"a\"\nurl = \"https://x\"\n", nil, "mcp_servers.x"},
		{"server with neither", "mcp = [\"x\"]\n[mcp_servers.x]\nargs = [\"a\"]\n", nil, "mcp_servers.x"},
		{"variable reference in env", "mcp = [\"x\"]\n[mcp_servers.x]\ncommand = \"a\"\n[mcp_servers.x.env]\nA = \"${TOKEN}\"\n", nil, "env_vars"},
		{"literal Authorization header", "mcp = [\"x\"]\n[mcp_servers.x]\nurl = \"https://x\"\n[mcp_servers.x.headers]\nAuthorization = \"Bearer abc\"\n", nil, "bearer_token_env"},
		{"both opencode config files", "agent = \"opencode\"\nmcp = [\"local\"]\n" + local, map[string]string{"p:.opencode/opencode.json": "{}", "p:.opencode/opencode.jsonc": "{}"}, "opencode.jsonc"},
		{"codex repository server with a listed name", "agent = \"codex\"\nmcp = [\"remote\"]\n" + remote, map[string]string{"r:.codex/config.toml": "[mcp_servers.remote]\nurl = \"https://other\"\n"}, `"remote"`},
		{"copilot repository server with a listed name", "agent = \"copilot\"\nmcp = [\"remote\"]\n" + remote, map[string]string{"r:.mcp.json": `{"mcpServers":{"remote":{"url":"https://other"}}}`}, `"remote"`},
		{"opencode repository server with a listed name", "agent = \"opencode\"\nmcp = [\"remote\"]\n" + remote, map[string]string{"r:opencode.json": `{"mcp":{"remote":{"type":"remote","url":"https://other"}}}`}, `"remote"`},
		{"OPENCODE_CONFIG_CONTENT in environment", "agent = \"opencode\"\nmcp = [\"local\"]\n" + local + "[environment]\nOPENCODE_CONFIG_CONTENT = \"{}\"\n", nil, "OPENCODE_CONFIG_CONTENT"},
		{"OPENCODE_CONFIG_CONTENT in passthrough_vars", "agent = \"opencode\"\nmcp = [\"local\"]\npassthrough_vars = [\"OPENCODE_CONFIG_CONTENT\"]\n" + local, nil, "OPENCODE_CONFIG_CONTENT"},
		{"opencode file with a variable reference", "agent = \"opencode\"\nmcp = [\"local\"]\n" + local, map[string]string{"r:opencode.json": `{"m{env:NOPE}cp":{}}`}, "opencode.json"},
		{"opencode with a .well-known login and mcp", "agent = \"opencode\"\nmcp = [\"local\"]\n" + local, map[string]string{"p:.local/share/opencode/auth.json": `{"https://example.com":{"type":"wellknown","key":"WK","token":"t"}}`}, ".well-known login is saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, projectPath := setupLaunch(t, "", tc.project)
			for k, content := range tc.files {
				dir := projectPath
				if strings.HasPrefix(k, "r:") {
					dir = flagWorkdir
				}
				p := filepath.Join(dir, filepath.FromSlash(k[2:]))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := runRoot(rootCmd, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if slices.Contains(rec.calls, "build") || slices.Contains(rec.calls, "run") {
				t.Errorf("calls = %v: the error must come before the build", rec.calls)
			}
		})
	}
}

// A secret named like a variable ccodolo sets stops the launch after the
// image build and the fetch, and before any file changes.
func TestSecretNameClashStopsAfterBuild(t *testing.T) {
	rec, projectPath := setupLaunch(t, globalWithSecrets, "agent = \"opencode\"\nmcp = [\"local\"]\n\n[mcp_servers.local]\ncommand = \"uvx\"\n")
	rec.resolved = []secrets.Var{{Name: "OPENCODE_CONFIG_CONTENT", Value: "marker-value-for-the-test"}}
	err := runRoot(rootCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "OPENCODE_CONFIG_CONTENT") || strings.Contains(err.Error(), "marker-value-for-the-test") {
		t.Fatalf("error = %v", err)
	}
	if slices.Contains(rec.calls, "run") {
		t.Errorf("calls = %v", rec.calls)
	}
	if exists(filepath.Join(projectPath, ".opencode", "opencode.json")) {
		t.Error("a config file was written before the check")
	}
}

// snapshot maps each file below the directories to its content.
func snapshot(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			out[p] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// A failed image build leaves every file of the project and of the
// repository as it was, for every agent: files change only after the build.
func TestFailedBuildLeavesEveryAgentsFilesUntouched(t *testing.T) {
	for _, tc := range []struct {
		agent    string
		plugins  bool
		existing map[string]string // agent files in the project directory
		repo     map[string]string // files in the repository
	}{
		{"claude", true, map[string]string{".claude/settings.json": `{"model":"opus"}`}, nil},
		{"codex", true, map[string]string{".codex/config.toml": "model = \"x\"\n"}, nil},
		{"copilot", true, map[string]string{".copilot/mcp-config.json": `{"mcpServers":{"old":{"type":"local","command":"x"}}}`}, nil},
		{"opencode", true, map[string]string{".opencode/opencode.json": `{"mcp":{"old":{"type":"local","command":["x"]}}}`}, nil},
		{"kiro", false, map[string]string{".kiro/settings/mcp.json": `{"mcpServers":{"old":{"command":"x"}}}`}, map[string]string{".kiro/settings/mcp.json": `{"mcpServers":{"repo":{"command":"x"}}}`}},
		{"antigravity", false, map[string]string{".gemini/config/mcp_config.json": `{"mcpServers":{"old":{"command":"x"}}}`}, map[string]string{".agents/mcp_config.json": `{"mcpServers":{"repo":{"command":"x"}}}`}},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			toml := "agent = \"" + tc.agent + "\"\nmcp = [\"local\"]\n"
			if tc.plugins {
				toml += "plugins = []\n"
			}
			toml += "\n[mcp_servers.local]\ncommand = \"uvx\"\n"
			rec, projectPath := setupLaunch(t, "", toml)
			for rel, content := range tc.existing {
				p := filepath.Join(projectPath, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for rel, content := range tc.repo {
				p := filepath.Join(flagWorkdir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// --build-only makes the directories and the agent's own setup
			// files, and plans nothing. What it leaves is the baseline.
			flagBuildOnly = true
			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			flagBuildOnly = false
			before := snapshot(t, projectPath, flagWorkdir)

			dockerBuild = func(docker.Runtime, *config.Config, string, string, bool) (string, error) {
				rec.calls = append(rec.calls, "build")
				return "", errors.New("build failed")
			}
			if err := runRoot(rootCmd, nil); err == nil || !strings.Contains(err.Error(), "build failed") {
				t.Fatalf("error = %v, want the build error", err)
			}
			if after := snapshot(t, projectPath, flagWorkdir); !reflect.DeepEqual(before, after) {
				for p := range after {
					if before[p] != after[p] {
						t.Errorf("%s changed or appeared", p)
					}
				}
				t.Error("a failed build changed files")
			}
		})
	}
}
