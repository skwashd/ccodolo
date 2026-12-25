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
