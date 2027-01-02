package docker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// defaultAppleMemory is the VM memory size for apple-runtime containers
// when the config does not set one.
const defaultAppleMemory = "4g"

// RunExtras is what a session with sidecars adds to the agent container's run
// command. A nil *RunExtras adds nothing, and the argv is then what it was
// before sidecars. It is a plain struct: the code that starts the sidecars
// fills it in, and runArgs only reads it.
type RunExtras struct {
	// Network is the network the agent joins, with the sidecars.
	Network string
	// Env are NAME=value entries for -e. They are never secret: they go in
	// argv, where ps shows them.
	Env []string
	// Secrets reach the container as a bare -e NAME each, with the value in
	// the environment of the CLI, exactly as the user's [secrets] do.
	Secrets []secrets.Var
	// IP is the agent's fixed address on Network. Empty means the runtime picks one.
	IP string
	// DNS is the DNS server of the agent. Docker takes it with Network and not
	// with JoinContainer.
	DNS string
	// JoinContainer, when it is not empty, puts the agent in that container's
	// network (--network container:NAME). Network and DNS are then not used,
	// because Docker refuses --dns, --publish and a network of its own in that
	// mode.
	JoinContainer string
	// NoPublish leaves out the --publish flags of ports: a sidecar publishes
	// them, because a container on an internal network cannot.
	NoPublish bool
	// Lock is set on Apple's runtime with [network] on: the container then starts
	// as root with the route lock as its entrypoint (net_apple.go). Nil on Docker.
	Lock *LockSpec
	// Session is the id of the sidecar session, which the agent container is
	// labelled with (ccodolo.session) so that the dashboard can find the session's
	// log. Empty adds no label.
	Session string
	// After is called when the CLI has ended, on a platform where ccodolo
	// stays alive to wait for it (Windows). On Unix the CLI replaces ccodolo,
	// so it never runs, and the sidecars stop through their lifeline instead.
	After func()
}

// Run launches a new container. secretVars are added to the environment
// handed to the runtime CLI and reach the container through a bare
// -e NAME each, so their values are never written to disk or put in argv.
// The caller has already checked them with secrets.CheckConflicts.
func Run(rt Runtime, cfg *config.Config, project, workdir, imageTag string, extraArgs []string, secretVars []secrets.Var) error {
	return RunWith(rt, cfg, project, workdir, imageTag, extraArgs, secretVars, nil)
}

// RunWith is Run for a session with sidecars. extras is nil for none, and then
// it is Run. Its secrets are handled as secretVars are, so they are never in
// argv, a file or this process's environment. On Unix it does not return once
// it has started the CLI, so the caller must have everything ready first. It
// returns an error only when the CLI could not be started.
func RunWith(rt Runtime, cfg *config.Config, project, workdir, imageTag string, extraArgs []string, secretVars []secrets.Var, extras *RunExtras) error {
	if extras != nil {
		secretVars = append(slices.Clone(secretVars), extras.Secrets...)
	}
	a, err := agent.Parse(cfg.Agent)
	if err != nil {
		return err
	}
	meta, err := agent.Get(a)
	if err != nil {
		return err
	}

	projectPath, err := config.ProjectPath(project)
	if err != nil {
		return fmt.Errorf("getting home directory: %w", err)
	}
	containerWorkspace := WorkspacePath(project, workdir)
	name := containerName(project, workdir, time.Now())

	args, err := runArgs(rt, cfg, meta, project, projectPath, workdir, name, containerWorkspace, imageTag, CPULimit(rt, cfg, os.Stderr), secrets.Names(secretVars), extraArgs, extras)
	if err != nil {
		return err
	}
	guard, err := gitGuardMounts(cfg, workdir, containerWorkspace)
	if err != nil {
		return err
	}
	if err := ensureGitHooksDir(guard); err != nil {
		return err
	}

	// Warn about any selected tool whose startup hook will be skipped
	// because a required variable won't reach the container. This is
	// informational only — it does not add -e flags itself. The user is
	// still responsible for getting the variable in via [environment],
	// passthrough_vars or a secrets source. A resolve failure here is not fatal — config and
	// the image build have already succeeded — so just skip the warning.
	if resolved, resolveErr := resolveTools(cfg, meta); resolveErr == nil {
		available := make(map[string]bool)
		for k, v := range cfg.Environment {
			if v != "" {
				available[k] = true
			}
		}
		for _, name := range cfg.PassthroughVars {
			if v := os.Getenv(name); v != "" {
				available[name] = true
			}
		}
		for _, v := range secretVars {
			if v.Value != "" {
				available[v.Name] = true
			}
		}
		warnMissingHookVars(missingHookVars(resolved, available))
	}

	// Docker Desktop on Windows shares host files as mode 0777, which
	// OpenSSH and GnuPG refuse. Only Windows hosts have this problem.
	if runtime.GOOS == "windows" {
		for _, w := range credentialMountWarnings(cfg.Volumes) {
			fmt.Fprintln(os.Stderr, w)
		}
	}

	setTerminalTitle(project)
	var after func()
	if extras != nil {
		after = extras.After
	}
	return execCLIAfter(rt, args, secretEnv(secretVars), after)
}

// secretEnv formats secret vars as NAME=value entries for the environment
// handed to the runtime CLI.
func secretEnv(vars []secrets.Var) []string {
	if len(vars) == 0 {
		return nil
	}
	env := make([]string, len(vars))
	for i, v := range vars {
		env[i] = v.Name + "=" + v.Value
	}
	return env
}

// mergeEnv returns base with each extra NAME=value entry applied. An entry
// whose name is already in base replaces it rather than being appended:
// with duplicates, which one wins is up to the callee. Neither input is
// modified.
func mergeEnv(base, extra []string) []string {
	return mergeEnvFold(base, extra, runtime.GOOS == "windows")
}

// mergeEnvFold is mergeEnv with the host's case rule passed in: environment
// variable names are case-insensitive on Windows.
func mergeEnvFold(base, extra []string, foldCase bool) []string {
	name := func(entry string) string {
		// Search from the second byte: Windows keeps per-drive working
		// directories in entries such as `=C:=C:\dir`, whose name starts
		// with "=".
		n := entry
		if len(entry) > 0 {
			if i := strings.IndexByte(entry[1:], '='); i >= 0 {
				n = entry[:i+1]
			}
		}
		if foldCase {
			n = strings.ToUpper(n)
		}
		return n
	}

	// The last extra entry for a name wins.
	replacement := make(map[string]string, len(extra))
	for _, entry := range extra {
		replacement[name(entry)] = entry
	}

	merged := make([]string, 0, len(base)+len(extra))
	placed := make(map[string]bool, len(extra))
	for _, entry := range base {
		n := name(entry)
		repl, ok := replacement[n]
		if !ok {
			merged = append(merged, entry)
			continue
		}
		// Replace the first occurrence in place and drop any later ones.
		if !placed[n] {
			merged = append(merged, repl)
			placed[n] = true
		}
	}
	for _, entry := range extra {
		n := name(entry)
		if !placed[n] {
			merged = append(merged, replacement[n])
			placed[n] = true
		}
	}
	return merged
}

// credentialMountWarnings returns one warning per config volume that mounts
// an SSH or GnuPG directory. Bind mounts from a Windows host arrive as mode
// 0777, which OpenSSH and GnuPG refuse; Docker Desktop documents this as
// not configurable, so a warning is all ccodolo can offer.
func credentialMountWarnings(vols []config.Volume) []string {
	var warnings []string
	for _, v := range vols {
		if isCredentialPath(v.Host) || isCredentialPath(v.Container) {
			warnings = append(warnings, fmt.Sprintf(
				"Warning: %s is bind-mounted from Windows; Docker Desktop shares files as mode 0777, which OpenSSH and GnuPG reject. For git, turn on [git] (docs/git-keys.md) or use HTTPS with a credential helper instead.",
				v.Container))
		}
	}
	return warnings
}

// isCredentialPath reports whether any segment of p is an SSH or GnuPG
// directory. Checking segments rather than the basename, on both sides of
// the mount, catches a single key (~/.ssh/id_ed25519) and a renamed target
// (~/.ssh mounted at /home/coder/keys). Both separators are split on
// because a Windows host path may use either.
func isCredentialPath(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".ssh" || seg == ".gnupg" {
			return true
		}
	}
	return false
}

// mountArg formats one bind mount as the flag and value for the runtime
// CLI. Docker gets --mount: its named fields avoid the colon ambiguity of
// a Windows drive-letter path (C:\proj:/workspace), at the cost that the
// CSV value cannot carry a comma or a bare double quote. A Windows profile
// directory can legally contain a comma, so the error names the path.
// Apple's container CLI keeps -v: it is macOS-only, so there is no drive
// letter to disambiguate, and its --mount parser rejects "=" in a path.
func mountArg(rt Runtime, src, dst string, readOnly bool) ([]string, error) {
	if rt == RuntimeApple {
		v := src + ":" + dst
		if readOnly {
			v += ":ro"
		}
		return []string{"-v", v}, nil
	}
	for _, p := range []string{src, dst} {
		if err := checkMountPath(rt, p); err != nil {
			return nil, err
		}
	}
	arg := fmt.Sprintf("type=bind,source=%s,target=%s", src, dst)
	if readOnly {
		arg += ",readonly"
	}
	return []string{"--mount", arg}, nil
}

// checkMountPath rejects the characters a docker --mount value cannot
// carry. The Apple runtime uses -v, which has no such limit.
func checkMountPath(rt Runtime, p string) error {
	if rt != RuntimeApple && strings.ContainsAny(p, `,"`) {
		return fmt.Errorf("mount path %q contains a comma or double quote, which the --mount syntax cannot express", p)
	}
	return nil
}

// CheckMounts validates the bind-mount sources Run will use, so a config
// that cannot launch fails before the image build with the offending entry
// named. Unlike -v, --mount does not create a missing host directory.
func CheckMounts(rt Runtime, cfg *config.Config, workdir, projectPath string) error {
	if err := checkMountPath(rt, workdir); err != nil {
		return fmt.Errorf("workdir: %w", err)
	}
	if err := checkMountPath(rt, projectPath); err != nil {
		return fmt.Errorf("project directory: %w", err)
	}
	guard, err := gitGuardMounts(cfg, workdir, "/")
	if err != nil {
		return err
	}
	// The working directory is bound writable, and so is each guard mount's
	// source, which can be elsewhere for a linked worktree. A launch from a
	// parent of the project's sidecar directory would give the agent its log.
	if sidecarsInUse(cfg, projectPath) {
		if err := CheckSidecarMount(projectPath, workdir, "the working directory"); err != nil {
			return err
		}
		for _, m := range guard {
			if err := CheckSidecarMount(projectPath, m.src, "the git directory "+m.src); err != nil {
				return err
			}
		}
	}
	if err := checkRuntimeSockets(rt, cfg, workdir); err != nil {
		return err
	}
	for _, v := range cfg.Volumes {
		hostPath, err := config.ExpandHome(v.Host)
		if err != nil {
			return fmt.Errorf("expanding volume host path %q: %w", v.Host, err)
		}
		if _, err := os.Stat(hostPath); err != nil {
			return fmt.Errorf("volume host path %q does not exist: %w", v.Host, err)
		}
		if err := checkMountPath(rt, hostPath); err != nil {
			return fmt.Errorf("volume host path %q: %w", v.Host, err)
		}
		if sidecarsInUse(cfg, projectPath) {
			if err := CheckSidecarMount(projectPath, hostPath, fmt.Sprintf("volume host path %q", v.Host)); err != nil {
				return err
			}
		}
		if err := checkMountPath(rt, v.Container); err != nil {
			return fmt.Errorf("volume container path %q: %w", v.Container, err)
		}
	}
	return nil
}

// bindMount is one bind mount of a container.
type bindMount struct {
	src, dst string
	readOnly bool
}

// agentMounts returns the mounts of the agent's own state in the project:
// its config directory, and the extra files and directories that exist.
func agentMounts(projectPath string, meta agent.Meta) []bindMount {
	mounts := []bindMount{
		{src: filepath.Join(projectPath, meta.ConfigDir), dst: "/home/coder/" + meta.ConfigDir},
	}
	for _, f := range meta.ExtraFiles {
		filePath := filepath.Join(projectPath, f)
		if _, err := os.Stat(filePath); err == nil {
			mounts = append(mounts, bindMount{src: filePath, dst: "/home/coder/" + f})
		}
	}
	for _, d := range meta.ExtraDirs {
		dirPath := filepath.Join(projectPath, d)
		if info, err := os.Stat(dirPath); err == nil && info.IsDir() {
			mounts = append(mounts, bindMount{src: dirPath, dst: "/home/coder/" + d})
		}
	}
	return mounts
}

// memoryArgs returns the --memory flag: the configured size, or the
// default for the apple runtime, and nothing for docker when unset.
func memoryArgs(rt Runtime, cfg *config.Config) []string {
	memory := cfg.Memory
	if memory == "" && rt == RuntimeApple {
		memory = defaultAppleMemory
	}
	if memory == "" {
		return nil
	}
	return []string{"--memory", memory}
}

// environmentArgs returns a -e flag for each [environment] entry.
func environmentArgs(cfg *config.Config) []string {
	var args []string
	for k, v := range cfg.Environment {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}
	return args
}

// passthroughArgs returns a bare -e NAME for each passthrough_vars entry
// that is set on the host, and warns about the others.
func passthroughArgs(cfg *config.Config) []string {
	var args []string
	for _, name := range cfg.PassthroughVars {
		if _, ok := os.LookupEnv(name); !ok {
			fmt.Fprintf(os.Stderr, "Warning: passthrough_vars entry %q is not set on host; skipping\n", name)
			continue
		}
		args = append(args, "-e", name)
	}
	return args
}

// runArgs assembles the argv after the binary name for launching a
// container. containerName and containerWorkspace are precomputed by Run so
// this stays deterministic under test (the timestamped name is the only
// nondeterministic input). It still consults the filesystem for agent extra
// file/dir mounts and the host environment for passthrough vars. secretNames
// are names only: runArgs never sees a secret value, so it cannot put one
// in argv. extras is nil for a launch with no sidecar, which is the argv that
// every launch had before sidecars.
func runArgs(
	rt Runtime,
	cfg *config.Config,
	meta agent.Meta,
	project, projectPath, workdir, containerName, containerWorkspace, imageTag string,
	cpus int,
	secretNames []string,
	extraArgs []string,
	extras *RunExtras,
) ([]string, error) {
	args := []string{"run", "--rm", "-it"}

	// Ctrl+] detaches the launch terminal and leaves the session running.
	// Docker intercepts it before it reaches the container; on the apple
	// runtime the same key reaches tmux, whose binding detaches instead.
	if rt == RuntimeDocker && cfg.TmuxEnabled() {
		args = append(args, "--detach-keys", "ctrl-]")
	}

	// Memory. Docker containers share host memory unless capped, so no flag
	// is emitted when memory is unset; the apple runtime boots each container
	// in its own VM that defaults to 1GB — too small for an agent plus its
	// toolchain — so that backend always gets an explicit size.
	args = append(args, memoryArgs(rt, cfg)...)
	args = append(args, cpuArgs(cpus)...)
	args = append(args, hardeningArgs(rt)...)
	lock := extras != nil && extras.Lock != nil
	if lock {
		// With [network] on Apple's runtime the container starts as root, with
		// four capabilities and the route lock as its entrypoint, and the lock
		// makes it coder. Nothing that could change what runs as root gets in.
		if rt != RuntimeApple {
			return nil, errors.New("the route lock is for Apple's runtime")
		}
		if extras.IP != "" || extras.JoinContainer != "" {
			return nil, errors.New("there is no fixed address and no shared network on Apple's runtime: --ip and --network container: do not exist there")
		}
		if err := checkLockEnvironment(lockEnvironmentNames(cfg, secretNames, extras)); err != nil {
			return nil, err
		}
		args = append(args, lockContainerArgs(extras.Lock.lowPorts())...)
	}

	ports, err := portArgs(cfg)
	if err != nil {
		return nil, err
	}
	if extras == nil || !extras.NoPublish {
		args = append(args, ports...)
	}

	// Container name.
	args = append(args, "--name", containerName)

	// Labels identify the session to the dashboard (see sessions.go).
	args = append(args, sessionLabelArgs(project, workdir, cfg.Agent, cfg.TmuxEnabled())...)
	if lock {
		// Every exec into this container goes through the lock's as-coder entry point, in
		// the workspace: --exec and the dashboard read this label (ExecTarget).
		args = append(args, "--label", LabelLock+"="+containerWorkspace)
	}
	if extras != nil && extras.Session != "" {
		args = append(args, "--label", LabelSession+"="+extras.Session)
	}

	// A session with sidecars joins their network, or the holder's.
	switch {
	case extras != nil && extras.JoinContainer != "":
		args = append(args, "--network", "container:"+extras.JoinContainer)
	case extras != nil && extras.Network != "":
		args = append(args, "--network", extras.Network)
		if extras.IP != "" {
			args = append(args, "--ip", extras.IP)
		}
		if extras.DNS != "" {
			args = append(args, "--dns", extras.DNS)
		}
	}

	// Working directory. The lock starts in /, because root without its other
	// capabilities cannot open the project or the home directory, and it changes to
	// the project as coder.
	if lock {
		args = append(args, "-w", "/")
	} else {
		args = append(args, "-w", containerWorkspace)
	}

	// Host paths go through filepath.Join so they are native on every
	// platform; container paths are always Linux paths.
	guard, err := gitGuardMounts(cfg, workdir, containerWorkspace)
	if err != nil {
		return nil, err
	}
	mounts := []bindMount{{src: workdir, dst: containerWorkspace}}
	mounts = append(mounts, guard...)
	mounts = append(mounts, []bindMount{
		{src: filepath.Join(projectPath, "commandhistory"), dst: "/commandhistory"},
		{src: filepath.Join(projectPath, "common"), dst: "/home/coder/project"},
	}...)
	mounts = append(mounts, agentMounts(projectPath, meta)...)
	for _, v := range cfg.Volumes {
		hostPath, err := config.ExpandHome(v.Host)
		if err != nil {
			return nil, fmt.Errorf("expanding volume host path %q: %w", v.Host, err)
		}
		mounts = append(mounts, bindMount{src: hostPath, dst: v.Container, readOnly: v.ReadOnly})
	}
	for _, m := range mounts {
		pair, err := mountArg(rt, m.src, m.dst, m.readOnly)
		if err != nil {
			return nil, err
		}
		args = append(args, pair...)
	}

	// Config-defined environment variables.
	args = append(args, environmentArgs(cfg)...)
	if extras != nil {
		for _, e := range extras.Env {
			args = append(args, "-e", e)
		}
	}

	// tmux = false: session.sh execs the agent directly, as before tmux.
	if !cfg.TmuxEnabled() {
		args = append(args, "-e", "CCODOLO_TMUX=0")
	}

	// Passthrough env vars from the host shell. Both runtimes read the value
	// of a bare `-e NAME` from their own environment, which execCLI hands
	// them on every platform. Apple documents this under `container run`:
	// https://github.com/apple/container/blob/main/docs/command-reference.md
	// A bare name keeps the value out of argv, where any local user could
	// read it with ps.
	args = append(args, passthroughArgs(cfg)...)

	// Secrets. Run puts each value in the environment handed to the runtime
	// CLI, which resolves a bare name from there on both runtimes.
	for _, name := range secretNames {
		args = append(args, "-e", name)
	}

	// Forward TERM and COLORTERM from the host shell so the container's
	// interactive shell gets a matching terminal capability set. Config
	// [environment], passthrough_vars and secrets take precedence — skip a
	// var the user already specified there. Unlike passthrough_vars, a
	// var that's unset on the host is skipped silently: this is a
	// convenience default, not an explicit user request.
	//
	// hostTermVar fills in Windows Terminal, which sets neither.
	for _, name := range []string{"TERM", "COLORTERM"} {
		if _, ok := cfg.Environment[name]; ok {
			continue
		}
		if slices.Contains(cfg.PassthroughVars, name) || slices.Contains(secretNames, name) {
			continue
		}
		if v := hostTermVar(name); v != "" {
			args = append(args, "-e", fmt.Sprintf("%s=%s", name, v))
		}
	}

	// Image tag.
	args = append(args, imageTag)

	if lock {
		// What the image's ENTRYPOINT would have run, which --entrypoint replaced:
		// the startup runner, the agent and the user's own arguments.
		command := append([]string{startupRunnerPath}, meta.Entrypoint...)
		command = append(command, extraArgs...)
		return append(args, extras.Lock.args(containerWorkspace, command)...), nil
	}

	// Extra args (passed after --).
	args = append(args, extraArgs...)

	return args, nil
}

// containerEntry is one row from the backend's container listing.
type containerEntry struct {
	Name string
	ID   string
}

// listContainers returns all containers (including stopped) known to the backend.
func listContainers(rt Runtime) ([]containerEntry, error) {
	if rt == RuntimeApple {
		out, err := exec.Command("container", "ls", "-a", "--format", "json").Output()
		if err != nil {
			return nil, fmt.Errorf("listing containers: %w", err)
		}
		return parseAppleContainerList(out)
	}

	out, err := exec.Command("docker", "container", "ls", "-a", "--format", "{{.Names}}:{{.ID}}").Output()
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	return parseDockerContainerList(out), nil
}

// parseDockerContainerList parses `name:id` lines from docker's Go-template
// --format output.
func parseDockerContainerList(out []byte) []containerEntry {
	var entries []containerEntry
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		entry := containerEntry{Name: parts[0]}
		if len(parts) == 2 {
			entry.ID = parts[1]
		}
		entries = append(entries, entry)
	}
	return entries
}

// parseAppleContainerList parses `container ls --format json`. In Apple's
// container CLI the user-supplied --name is the container's identifier,
// surfaced as configuration.id in the JSON.
func parseAppleContainerList(out []byte) ([]containerEntry, error) {
	var raw []struct {
		Configuration struct {
			ID string `json:"id"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parsing container list: %w", err)
	}
	entries := make([]containerEntry, 0, len(raw))
	for _, c := range raw {
		entries = append(entries, containerEntry{Name: c.Configuration.ID, ID: c.Configuration.ID})
	}
	return entries, nil
}

// matchContainer finds exactly one entry whose name has the namespace
// prefix; zero or multiple matches is an error.
func matchContainer(entries []containerEntry, namespace string) (containerEntry, error) {
	var matches []containerEntry
	for _, e := range entries {
		if strings.HasPrefix(e.Name, namespace) {
			matches = append(matches, e)
		}
	}

	if len(matches) == 0 {
		return containerEntry{}, fmt.Errorf("no containers found for namespace: %s", namespace)
	}
	if len(matches) > 1 {
		fmt.Fprintf(os.Stderr, "Multiple containers found for namespace: %s\n", namespace)
		for _, m := range matches {
			fmt.Fprintf(os.Stderr, "  %s:%s\n", m.Name, m.ID)
		}
		return containerEntry{}, fmt.Errorf("multiple containers found for namespace: %s", namespace)
	}
	if matches[0].ID == "" {
		return containerEntry{}, fmt.Errorf("unable to determine container ID for namespace: %s", namespace)
	}
	return matches[0], nil
}

// maxContainerNameLen is the Apple runtime's container name limit (the DNS
// label maximum); a longer name fails with "is not a valid container ID".
// Docker has no limit, but both get the same names so --exec matches them
// the same way.
const maxContainerNameLen = 63

// containerTimestamp suffixes every container name.
const containerTimestamp = "200601021504"

// containerNamespace is the name prefix of every container for a project and
// workdir: ccodolo-<project>-<dir>, shortened so a name built from it fits
// maxContainerNameLen with its timestamp. --exec matches on it, so Run and
// Exec must both use it.
func containerNamespace(project, workdir string) string {
	ns := fmt.Sprintf("ccodolo-%s-%s", project, filepath.Base(workdir))
	if limit := maxContainerNameLen - len("-"+containerTimestamp); len(ns) > limit {
		ns = ns[:limit]
	}
	return ns
}

// containerName names a new container started at t.
func containerName(project, workdir string, t time.Time) string {
	return containerNamespace(project, workdir) + "-" + t.Format(containerTimestamp)
}

// Exec attaches to an existing container by namespace prefix.
func Exec(rt Runtime, project, workdir string) error {
	namespace := containerNamespace(project, workdir)

	entries, err := listContainers(rt)
	if err != nil {
		return err
	}
	match, err := matchContainer(entries, namespace)
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "Attaching to container: %s\n", match.ID)
	setTerminalTitle(project)
	target := ExecTarget{Runtime: rt}
	if rt == RuntimeApple {
		var err error
		if target, err = appleExecTarget(match.ID); err != nil {
			return err
		}
	}
	return execCLI(rt, execArgs(target, []string{"-it"}, match.ID, "/bin/zsh"), nil)
}

// WorkspacePath is where Run mounts the working directory in the container.
// The covers for Kiro and Antigravity (internal/extensions) mount over files
// below it.
func WorkspacePath(project, workdir string) string {
	return fmt.Sprintf("/workspace/%s/%s", project, filepath.Base(workdir))
}
