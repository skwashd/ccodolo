package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/sidecar"
)

// sidecarFakes replaces the build and the runtime. It records the calls.
type sidecarFakes struct {
	plainBuilds  int
	helperBuilds []string
	runtimeCalls [][]string
	pullErr      error
	present      map[string]bool
}

// fakeSidecars fakes the runtime and both builds.
func fakeSidecars(t *testing.T) *sidecarFakes {
	t.Helper()
	f := fakeSidecarRuntime(t)
	oldB, oldH := dockerBuild, dockerBuildWithHelper
	t.Cleanup(func() { dockerBuild, dockerBuildWithHelper = oldB, oldH })
	dockerBuild = func(docker.Runtime, *config.Config, string, string, bool) (string, error) {
		f.plainBuilds++
		return "plain", nil
	}
	dockerBuildWithHelper = func(_ docker.Runtime, _ *config.Config, _, _ string, _ bool, helper, _ string) (string, error) {
		f.helperBuilds = append(f.helperBuilds, helper)
		return "with-helper", nil
	}
	return f
}

// fakeSidecarRuntime fakes the runtime that the sidecar images are read
// through, and the cache directory. The development image is present.
func fakeSidecarRuntime(t *testing.T) *sidecarFakes {
	t.Helper()
	f := &sidecarFakes{present: map[string]bool{"ccodolo-git-gateway:dev": true, "ccodolo-proxy:dev": true}}
	oldE, oldC := sidecarEngine, sidecarCacheDir
	t.Cleanup(func() { sidecarEngine, sidecarCacheDir = oldE, oldC })
	dir := t.TempDir()
	sidecarCacheDir = func() (string, error) { return dir, nil }
	sidecarEngine = func(rt docker.Runtime) sidecar.Engine {
		return sidecar.Engine{Binary: rt.Binary(), Exec: func(bin string, args []string, stdout, _ io.Writer) error {
			f.runtimeCalls = append(f.runtimeCalls, append([]string{bin}, args...))
			image := args[len(args)-1]
			switch {
			case args[1] == "inspect":
				if !f.present[image] {
					return errors.New("missing")
				}
				_, _ = io.WriteString(stdout, `[{"Id":"sha256:1","Config":{"Labels":{"ccodolo.interface":"1"}}}]`)
			case args[1] == "pull":
				if f.pullErr != nil {
					return f.pullErr
				}
				f.present[image] = true
			case args[0] == "run":
				_, _ = io.WriteString(stdout, "\x7fELF")
			}
			return nil
		}}
	}
	return f
}

func gitOn(image string) *config.Config {
	return &config.Config{Agent: "claude", Git: &config.GitConfig{Key: "~/.ssh/id_ed25519", GatewayImage: image}}
}

func TestDefaultBuildTouchesNoSidecar(t *testing.T) {
	f := fakeSidecars(t)
	for name, cfg := range map[string]*config.Config{
		"no section":         {Agent: "claude"},
		"only gateway_image": {Agent: "claude", Git: &config.GitConfig{GatewayImage: "example.com/gw"}},
		"turned off": {Agent: "claude", Git: func() *config.GitConfig {
			off := false
			return &config.GitConfig{Key: "~/k", Enabled: &off}
		}()},
	} {
		got, err := buildProjectImage(docker.RuntimeDocker, cfg, "p", t.TempDir(), false)
		if err != nil || got != "plain" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if len(f.runtimeCalls) != 0 || len(f.helperBuilds) != 0 {
		t.Errorf("the default must not reach the runtime or stage a helper: %v", f.runtimeCalls)
	}
}

func TestGitOnBuildsWithTheHelper(t *testing.T) {
	f := fakeSidecars(t)
	got, err := buildProjectImage(docker.RuntimeDocker, gitOn(""), "p", t.TempDir(), false)
	if err != nil || got != "with-helper" {
		t.Fatalf("%q, %v", got, err)
	}
	if len(f.helperBuilds) != 1 || f.helperBuilds[0] == "" || f.plainBuilds != 0 {
		t.Errorf("helper builds %v, plain %d", f.helperBuilds, f.plainBuilds)
	}
}

func TestUnreachableGatewayImageStopsWithoutFallback(t *testing.T) {
	f := fakeSidecars(t)
	f.pullErr = errors.New("exit status 1")
	const ref = "registry.invalid/ccodolo-git-gateway:9"
	_, err := buildProjectImage(docker.RuntimeDocker, gitOn(ref), "p", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("want an error naming %s, got %v", ref, err)
	}
	for _, c := range f.runtimeCalls {
		if !strings.HasSuffix(strings.Join(c, " "), ref) {
			t.Errorf("the runtime was asked about something else: %v", c)
		}
	}
	if len(f.helperBuilds) != 0 || f.plainBuilds != 0 {
		t.Error("no build may follow a failed pull")
	}
}

func TestAppleRuntimeUsesItsOwnBinary(t *testing.T) {
	f := fakeSidecars(t)
	if _, err := buildProjectImage(docker.RuntimeApple, gitOn(""), "p", t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.runtimeCalls {
		if c[0] != "container" {
			t.Errorf("call %v should use Apple's container", c)
		}
	}
}

// Each session has a directory of its own in logs/, which the sidecars of that
// session can write and nothing else. The launch removes all but the newest
// thirty sessions, and nothing that is not a session.
func TestEnsureSidecarDirsMakesASessionDirectoryAndPrunes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := filepath.Join(home, ".ccodolo", "projects", "p")
	logs := filepath.Join(docker.SidecarDir(project), "logs")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 33 {
		d := filepath.Join(logs, fmt.Sprintf("%08x", i+1))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(d, mt, mt)
	}
	if err := os.WriteFile(filepath.Join(logs, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := ensureSidecarDirs(project, "0a1b2c3d", map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(logs, "0a1b2c3d") {
		t.Errorf("dir = %s", dir)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(dir)
		if fi.Mode().Perm() != 0o777 {
			t.Errorf("the session directory is %v: the sidecar's user could not write to it", fi.Mode().Perm())
		}
		fi, _ = os.Stat(docker.SidecarDir(project))
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("sidecar/ is %v: it must stay closed to other users", fi.Mode().Perm())
		}
	}
	ss, _ := logline.Sessions(logs)
	if len(ss) != logline.KeepSessions {
		t.Errorf("%d sessions are kept, want %d", len(ss), logline.KeepSessions)
	}
	if _, err := os.Stat(filepath.Join(logs, "notes.txt")); err != nil {
		t.Error("a file that is not a session was removed")
	}
	if _, err := os.Stat(filepath.Join(logs, "00000001")); err == nil {
		t.Error("the oldest session was kept")
	}
}

// The launch asks which sidecars run, and gives the ids to the prune: the oldest of
// 31 sessions keeps its directory when its sidecar is running.
func TestLaunchKeepsTheLogOfARunningSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := filepath.Join(home, ".ccodolo", "projects", "p")
	logs := filepath.Join(docker.SidecarDir(project), "logs")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 31 {
		d := filepath.Join(logs, fmt.Sprintf("%08x", i+1))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(d, mt, mt)
	}
	old := gitBackend
	t.Cleanup(func() { gitBackend = old })
	gitBackend = func(rt docker.Runtime) docker.Backend {
		return docker.Backend{Runtime: rt, Run: func(_ context.Context, inv docker.Invocation) ([]byte, error) {
			if strings.Contains(strings.Join(inv.Args, " "), "role=proxy") {
				return []byte("ccodolosc-proxy-00000001\tp\n"), nil
			}
			return nil, nil
		}}
	}
	running := runningSessionIDs(context.Background(), docker.RuntimeDocker)
	if !running["00000001"] {
		t.Fatalf("running = %v", running)
	}
	if _, err := ensureSidecarDirs(project, "0a1b2c3d", running); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(logs, "00000001")); err != nil {
		t.Error("the directory of a running session was removed")
	}
	if _, err := os.Stat(filepath.Join(logs, "00000002")); err == nil {
		t.Error("the next oldest, which does not run, was kept")
	}
	// When the runtime cannot be asked nothing is removed.
	gitBackend = func(rt docker.Runtime) docker.Backend {
		return docker.Backend{Runtime: rt, Run: func(context.Context, docker.Invocation) ([]byte, error) { return nil, errors.New("down") }}
	}
	if r := runningSessionIDs(context.Background(), docker.RuntimeDocker); r != nil {
		t.Fatalf("running = %v", r)
	}
	if _, err := ensureSidecarDirs(project, "0b1b2c3d", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(logs, "00000003")); err != nil {
		t.Error("a directory was removed with nobody to ask")
	}
}

// A running proxy with the project label and no directory is the project's, and is
// reloaded. A proxy of another project that has a directory in this one's logs is
// not. A proxy with no label falls back to the directory.
func TestNetFindsSessionsByLabelWithTheDirectoryAsFallback(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	f.session("0a0a0a0a", true) // no label: found by its directory
	f.session("1b1b1b1b", true)
	f.running["1b1b1b1b"].project = "triage"
	if err := os.RemoveAll(filepath.Join(docker.SidecarDir(f.projectPath), "logs", "1b1b1b1b")); err != nil { // labelled, no directory
		t.Fatal(err)
	}
	f.session("2c2c2c2c", true) // labelled for another project, with a directory here
	f.running["2c2c2c2c"].project = "elsewhere"
	out, err := change(f, "api.example.com", false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.reloads["0a0a0a0a"]) != 1 || len(f.reloads["1b1b1b1b"]) != 1 || len(f.reloads["2c2c2c2c"]) != 0 {
		t.Errorf("reloads: %v", f.reloads)
	}
}
