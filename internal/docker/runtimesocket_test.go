package docker

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

func writeFileAt(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func netOn() *config.Config {
	return &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"}}
}

func TestRuntimeSocketMatch(t *testing.T) {
	home := t.TempDir()
	e := sockEnv{GOOS: "linux", Home: home, UID: 1000}
	colima := writeFileAt(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	orb := writeFileAt(t, filepath.Join(home, ".orbstack", "run", "docker.sock"))
	rd := writeFileAt(t, filepath.Join(home, ".rd", "docker.sock"))
	desktop := writeFileAt(t, filepath.Join(home, ".docker", "run", "docker.sock"))
	unrelated := writeFileAt(t, filepath.Join(home, "data", "app.sock"))

	link := filepath.Join(t.TempDir(), "innocent")
	if err := os.Symlink(colima, link); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(t.TempDir(), "innocent-dir")
	if err := os.Symlink(filepath.Dir(orb), dirLink); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		source string
		want   bool
	}{
		"colima, the real path":            {colima, true},
		"orbstack":                         {orb, true},
		"rancher desktop":                  {rd, true},
		"docker desktop":                   {desktop, true},
		"through a symbolic link":          {link, true},
		"a directory that holds one":       {filepath.Dir(colima), true},
		"a link to a directory that holds": {dirLink, true},
		"the home directory":               {home, true},
		"an unrelated socket":              {unrelated, false},
		"an unrelated directory":           {filepath.Dir(unrelated), false},
		"a path that does not exist":       {filepath.Join(home, "nothing"), false},
	} {
		t.Run(name, func(t *testing.T) {
			sock, got := runtimeSocketMatch(e, tc.source)
			if got != tc.want {
				t.Errorf("runtimeSocketMatch(%q) = %q, %v; want %v", tc.source, sock, got, tc.want)
			}
		})
	}
}

func TestRuntimeSocketMatchTheSystemPathsAndTheEnvironment(t *testing.T) {
	custom := writeFileAt(t, filepath.Join(t.TempDir(), "mine", "engine.sock"))
	ctx := writeFileAt(t, filepath.Join(t.TempDir(), "ctx", "engine.sock"))
	e := sockEnv{GOOS: "linux", Home: t.TempDir(), UID: 1000, DockerHost: "unix://" + custom, ContextHost: "unix://" + ctx}
	for name, source := range map[string]string{
		"/var/run/docker.sock":      "/var/run/docker.sock",
		"/var/run is the directory": "/var/run",
		"DOCKER_HOST":               custom,
		"the current context":       ctx,
		"podman":                    "/run/podman/podman.sock",
		"containerd":                "/run/containerd/containerd.sock",
		"rootless docker":           "/run/user/1000/docker.sock",
	} {
		if sock, ok := runtimeSocketMatch(e, source); !ok {
			t.Errorf("%s: %q was not found (matched %q)", name, source, sock)
		}
	}
	if _, ok := runtimeSocketMatch(e, "/etc"); ok {
		t.Error("/etc holds no runtime socket")
	}
}

func TestRuntimeSocketMatchTheWindowsPipe(t *testing.T) {
	e := sockEnv{GOOS: "windows", Home: `C:\Users\me`}
	for _, p := range []string{`\\.\pipe\docker_engine`, `//./pipe/docker_engine`, `\\.\PIPE\Docker_Engine`, `npipe:////./pipe/docker_engine`, `\\.\pipe\podman-machine-default`} {
		if _, ok := runtimeSocketMatch(e, p); !ok {
			t.Errorf("%q was not found", p)
		}
	}
	if _, ok := runtimeSocketMatch(e, `\\.\pipe\some_other_service`); ok {
		t.Error("an unrelated pipe was refused")
	}
}

// When the current context cannot be read, a socket under an unknown name is
// refused, because it cannot be told from the runtime's. With the context read,
// it is left alone.
func TestRuntimeSocketMatchFailsClosedWhenTheContextCannotBeRead(t *testing.T) {
	dir, err := os.MkdirTemp("", "sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "x.s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	e := sockEnv{GOOS: "linux", Home: t.TempDir()}
	if _, ok := runtimeSocketMatch(e, path); ok {
		t.Error("an unknown socket was refused although the context was read")
	}
	e.ContextErr = errors.New("no docker")
	if _, ok := runtimeSocketMatch(e, path); !ok {
		t.Error("an unknown socket was allowed although the context could not be read")
	}
	if _, ok := runtimeSocketMatch(e, dir); !ok {
		t.Error("a directory that holds an unknown socket was allowed although the context could not be read")
	}
	if _, ok := runtimeSocketMatch(e, t.TempDir()); ok {
		t.Error("an empty directory was refused")
	}
}

func withSockEnv(t *testing.T, e sockEnv) {
	t.Helper()
	old := runtimeSocketEnv
	runtimeSocketEnv = func(Runtime) sockEnv { return e }
	t.Cleanup(func() { runtimeSocketEnv = old })
}

func TestCheckMountsRefusesTheRuntimeSocket(t *testing.T) {
	home := t.TempDir()
	sock := writeFileAt(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	other := writeFileAt(t, filepath.Join(home, "data", "app.sock"))
	link := filepath.Join(t.TempDir(), "a-link")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	withSockEnv(t, sockEnv{GOOS: "linux", Home: home})
	workdir, projectPath := t.TempDir(), t.TempDir()

	for name, vol := range map[string]config.Volume{
		"the real path":               {Host: sock, Container: "/var/run/docker.sock"},
		"a renamed target":            {Host: sock, Container: "/opt/anything/else"},
		"through a link":              {Host: link, Container: "/x"},
		"the directory that holds it": {Host: filepath.Dir(sock), Container: "/y"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := netOn()
			cfg.Volumes = []config.Volume{vol}
			err := CheckMounts(RuntimeDocker, cfg, workdir, projectPath)
			if err == nil || !strings.Contains(err.Error(), "container runtime's socket") || !strings.Contains(err.Error(), "allow_runtime_socket") {
				t.Fatalf("error = %v", err)
			}
		})
	}

	t.Run("an unrelated socket", func(t *testing.T) {
		cfg := netOn()
		cfg.Volumes = []config.Volume{{Host: other, Container: "/app.sock"}}
		if err := CheckMounts(RuntimeDocker, cfg, workdir, projectPath); err != nil {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("the working directory that holds it", func(t *testing.T) {
		if err := CheckMounts(RuntimeDocker, netOn(), home, projectPath); err == nil {
			t.Error("a working directory that holds the socket was allowed")
		}
	})
	t.Run("with [network] off nothing changes", func(t *testing.T) {
		cfg := &config.Config{Agent: "claude", Volumes: []config.Volume{{Host: sock, Container: "/var/run/docker.sock"}}}
		if err := CheckMounts(RuntimeDocker, cfg, workdir, projectPath); err != nil {
			t.Errorf("error = %v", err)
		}
		if w := RuntimeSocketWarning(RuntimeDocker, cfg, workdir); w != "" {
			t.Errorf("warning = %q", w)
		}
	})
	t.Run("allow_runtime_socket permits it and warns every launch", func(t *testing.T) {
		cfg := netOn()
		yes := true
		cfg.Network.AllowRuntimeSocket = &yes
		cfg.Volumes = []config.Volume{{Host: sock, Container: "/var/run/docker.sock"}}
		if err := CheckMounts(RuntimeDocker, cfg, workdir, projectPath); err != nil {
			t.Fatalf("error = %v", err)
		}
		if w := RuntimeSocketWarning(RuntimeDocker, cfg, workdir); w != "The container runtime's socket is mounted. The agent can get round every network limit." {
			t.Errorf("warning = %q", w)
		}
		// With no socket mounted, the key says nothing.
		cfg.Volumes = nil
		if w := RuntimeSocketWarning(RuntimeDocker, cfg, workdir); w != "" {
			t.Errorf("warning with no socket = %q", w)
		}
	})
}
