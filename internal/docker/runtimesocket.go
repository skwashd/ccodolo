package docker

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/config"
)

// RuntimeSocketNotice is printed on every launch that mounts a runtime socket
// with allow_runtime_socket = true.
const RuntimeSocketNotice = "The container runtime's socket is mounted. The agent can get round every network limit."

// sockEnv is what the check needs to know about the machine. Tests pass their
// own, and production reads the process (runtimeSocketEnv).
type sockEnv struct {
	GOOS string
	Home string
	// UID is the current user's id, for the per user socket directory.
	UID int
	// XDGRuntimeDir, DockerHost and the endpoint of the current context are
	// the places a user's own setup can name a socket.
	XDGRuntimeDir string
	DockerHost    string
	// ContextHost is the endpoint of the current Docker context, such as
	// unix:///Users/me/.orbstack/run/docker.sock.
	ContextHost string
	// ContextErr is set when the context could not be read.
	ContextErr error
}

// knownSocketPatterns returns the paths where a container runtime listens, for
// the machine described by e. A pattern may have a * for one path element
// (a Colima profile). Each entry is a published default, and each URL below
// is where it was confirmed. Where the documentation does not state a path,
// the entry says so.
//
//   - Docker Engine: /var/run/docker.sock, and on Windows the named pipe
//     docker_engine. https://docs.docker.com/reference/cli/dockerd/ (the default
//     sockets are unix:///var/run/docker.sock on macOS and Linux and
//     npipe:////./pipe/docker_engine on Windows).
//   - Docker Engine in rootless mode: $XDG_RUNTIME_DIR/docker.sock.
//     https://docs.docker.com/engine/security/rootless/ (DOCKER_HOST is
//     unix:///run/user/1000/docker.sock).
//   - Docker Desktop for Mac: ~/.docker/run/docker.sock, with a symlink at
//     /var/run/docker.sock. https://docs.docker.com/desktop/setup/install/mac-permission-requirements/
//   - Docker Desktop for Linux: ~/.docker/desktop/docker.sock.
//     https://docs.docker.com/desktop/troubleshoot-and-support/faqs/general/
//   - OrbStack: a symlink at /var/run/docker.sock (https://docs.orbstack.dev/docker/),
//     and ~/.orbstack/run/docker.sock, which is the path of its own context. That
//     page names the context and the symlink and not this path, so the context
//     endpoint (below) is what confirms it on a machine that has OrbStack.
//   - Colima: ~/.colima/<profile>/docker.sock, and containerd.sock beside it.
//     https://github.com/abiosoft/colima/blob/main/docs/FAQ.md
//   - Rancher Desktop: ~/.rd/docker.sock. https://docs.rancherdesktop.io/faq/
//   - Podman: /run/podman/podman.sock and $XDG_RUNTIME_DIR/podman/podman.sock.
//     https://docs.podman.io/en/latest/markdown/podman-system-service.1.html
//     (source: docs/source/markdown/podman-system-service.1.md in containers/podman).
//   - containerd: /run/containerd/containerd.sock (and its alias under /var/run).
//     https://github.com/containerd/containerd/blob/main/docs/man/containerd-config.toml.5.md
//
// The Windows named pipes are matched by name in pipeNamed, because a pipe is
// not a path on the host's file system.
func knownSocketPatterns(e sockEnv) []string {
	home := e.Home
	var out []string
	add := func(p ...string) { out = append(out, p...) }
	add("/var/run/docker.sock", "/run/docker.sock",
		"/var/run/podman/podman.sock", "/run/podman/podman.sock",
		"/var/run/containerd/containerd.sock", "/run/containerd/containerd.sock")
	if e.XDGRuntimeDir != "" {
		add(filepath.Join(e.XDGRuntimeDir, "docker.sock"), filepath.Join(e.XDGRuntimeDir, "podman", "podman.sock"))
	}
	if e.UID > 0 {
		run := fmt.Sprintf("/run/user/%d", e.UID)
		add(run+"/docker.sock", run+"/podman/podman.sock")
	}
	if home != "" {
		add(filepath.Join(home, ".docker", "run", "docker.sock"),
			filepath.Join(home, ".docker", "desktop", "docker.sock"),
			filepath.Join(home, ".orbstack", "run", "docker.sock"),
			filepath.Join(home, ".colima", "docker.sock"),
			filepath.Join(home, ".colima", "*", "docker.sock"),
			filepath.Join(home, ".colima", "*", "containerd.sock"),
			filepath.Join(home, ".rd", "docker.sock"),
			filepath.Join(home, ".local", "share", "containers", "podman", "machine", "podman.sock"),
			filepath.Join(home, ".local", "share", "containers", "podman", "machine", "*", "podman.sock"))
	}
	if h := unixPath(e.DockerHost); h != "" {
		add(h)
	}
	if h := unixPath(e.ContextHost); h != "" {
		add(h)
	}
	return out
}

// unixPath returns the path of a unix:// endpoint, and "" for anything else.
func unixPath(endpoint string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(endpoint), "unix://")
	if !ok || rest == "" {
		return ""
	}
	return rest
}

// pipeName returns the name of a Windows pipe, lower case, from a host path in
// either slash form or an npipe endpoint, and false for anything else.
func pipeName(s string) (string, bool) {
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), `\`, "/"))
	for _, p := range []string{"npipe:////./pipe/", "npipe://./pipe/", "//./pipe/", "//?/pipe/"} {
		if name, ok := strings.CutPrefix(s, p); ok {
			return name, true
		}
	}
	return "", false
}

// pipeNamed reports whether s is a Windows pipe of a container runtime:
// docker_engine and the other pipes that Docker Desktop and Podman make.
func pipeNamed(s string) bool {
	name, ok := pipeName(s)
	return ok && (strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "podman") || strings.HasPrefix(name, "containerd"))
}

// isPipePath reports whether a host path is a Windows pipe path at all.
func isPipePath(s string) bool {
	_, ok := pipeName(s)
	return ok
}

// runtimeSocketMatch reports whether source, a host path, is a known runtime
// socket or a directory that holds one, and names the socket. Symbolic links
// are followed on the source and on each socket, so a link and a renamed
// target both lead to the same place. The source is what is checked: where
// the container path is does not matter.
//
// It is pure apart from reading the file system under source.
func runtimeSocketMatch(e sockEnv, source string) (string, bool) {
	if isPipePath(source) {
		if pipeNamed(source) {
			return source, true
		}
		return "", false
	}
	src := resolveExisting(source)
	for _, pat := range knownSocketPatterns(e) {
		candidates := []string{pat}
		if strings.Contains(pat, "*") {
			matches, err := filepath.Glob(pat)
			if err != nil {
				continue
			}
			candidates = matches
		}
		for _, c := range candidates {
			sock := resolveExisting(c)
			if pathWithin(src, sock, e.GOOS == "darwin" || e.GOOS == "windows") {
				return c, true
			}
		}
	}
	if e.ContextErr != nil {
		// The current context could not be read, so a socket under a name
		// that is not in the list cannot be told apart from the runtime's.
		// Fail closed for what can be seen: a source that is a socket, or
		// that holds a file ending in .sock directly.
		if name, ok := socketIn(src); ok {
			return name, true
		}
	}
	return "", false
}

// socketIn reports a socket file at p, or directly in the directory p.
func socketIn(p string) (string, bool) {
	fi, err := os.Lstat(p)
	if err != nil {
		return "", false
	}
	if fi.Mode()&os.ModeSocket != 0 {
		return p, true
	}
	if !fi.IsDir() {
		return "", false
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return "", false
	}
	for _, de := range entries {
		if de.Type()&fs.ModeSocket != 0 || strings.HasSuffix(de.Name(), ".sock") {
			return filepath.Join(p, de.Name()), true
		}
	}
	return "", false
}

// contextReadTimeout bounds the two calls that read the current context.
const contextReadTimeout = 10 * time.Second

// readContextHost returns the endpoint of the current Docker context, through
// the CLI. `docker context show` prints the name of the current context, and
// `docker context inspect` its endpoint:
// https://docs.docker.com/reference/cli/docker/context/inspect/
var readContextHost = func(rt Runtime) (string, error) {
	if rt != RuntimeDocker {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), contextReadTimeout)
	defer cancel()
	name, err := exec.CommandContext(ctx, rt.Binary(), "context", "show").Output()
	if err != nil {
		return "", fmt.Errorf("reading the current Docker context: %w", err)
	}
	out, err := exec.CommandContext(ctx, rt.Binary(), "context", "inspect",
		"--format", "{{.Endpoints.docker.Host}}", strings.TrimSpace(string(name))).Output()
	if err != nil {
		return "", fmt.Errorf("reading the current Docker context: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// runtimeSocketEnv reads the machine. It is a variable so a test can give
// another.
var runtimeSocketEnv = func(rt Runtime) sockEnv {
	home, _ := os.UserHomeDir()
	e := sockEnv{
		GOOS: runtime.GOOS, Home: home, UID: os.Getuid(),
		XDGRuntimeDir: os.Getenv("XDG_RUNTIME_DIR"), DockerHost: os.Getenv("DOCKER_HOST"),
	}
	e.ContextHost, e.ContextErr = readContextHost(rt)
	return e
}

// runtimeSocketMounts returns, for each source that cfg mounts (the working
// directory and the volumes, with ~ expanded), the socket it is or holds.
// It reads the Docker context only when there is something to check.
func runtimeSocketMounts(rt Runtime, cfg *config.Config, workdir string) (map[string]string, error) {
	sources := []string{workdir}
	for _, v := range cfg.Volumes {
		p, err := config.ExpandHome(v.Host)
		if err != nil {
			return nil, fmt.Errorf("expanding volume host path %q: %w", v.Host, err)
		}
		sources = append(sources, p)
	}
	e := runtimeSocketEnv(rt)
	found := map[string]string{}
	for _, s := range sources {
		if sock, ok := runtimeSocketMatch(e, s); ok {
			found[s] = sock
		}
	}
	return found, nil
}

// checkRuntimeSockets refuses a mount of a container runtime's socket, or of a
// directory that holds one, when [network] is on and allow_runtime_socket is
// not true. Anything that can use the socket can start a container with no
// limits. The key only permits a volume that the user already configured:
// ccodolo never adds one.
func checkRuntimeSockets(rt Runtime, cfg *config.Config, workdir string) error {
	if !cfg.NetworkEnabled() || cfg.Network.RuntimeSocketAllowed() {
		return nil
	}
	found, err := runtimeSocketMounts(rt, cfg, workdir)
	if err != nil {
		return err
	}
	for _, src := range slices.Sorted(maps.Keys(found)) {
		sock := found[src]
		return fmt.Errorf("%s is, or holds, the container runtime's socket (%s). An agent that can use it can start a container with no network limits, so [network] refuses it. "+
			"Remove the volume, or set allow_runtime_socket = true in [network] if you accept that the limits can be got round. "+
			"A socket under a name that ccodolo does not know is not found", src, sock)
	}
	return nil
}

// RuntimeSocketWarning returns RuntimeSocketNotice when [network] is on,
// allow_runtime_socket is true and a mount is a runtime socket, and "" when
// there is nothing to say. A failure to read the mounts says nothing here:
// CheckMounts reported it.
func RuntimeSocketWarning(rt Runtime, cfg *config.Config, workdir string) string {
	if !cfg.NetworkEnabled() || !cfg.Network.RuntimeSocketAllowed() {
		return ""
	}
	found, err := runtimeSocketMounts(rt, cfg, workdir)
	if err != nil || len(found) == 0 {
		return ""
	}
	return RuntimeSocketNotice
}
