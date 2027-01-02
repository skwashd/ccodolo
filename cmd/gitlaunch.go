package cmd

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/extensions"
	"github.com/skwashd/ccodolo/internal/gitenv"
	"github.com/skwashd/ccodolo/internal/gitkey"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// The seams of the git launch, so a test needs no container runtime, no
// terminal and no key on disk. Each is the real thing by default.
var (
	gitBackend    = func(rt docker.Runtime) docker.Backend { return docker.NewBackend(rt) }
	gitKeyLoad    = gitkey.Load
	dockerRunWith = docker.RunWith
	gitNow        = time.Now
	// gitRandom is where the session id and the token come from.
	gitRandom io.Reader = rand.Reader
)

// gitSessionVars are the names that ccodolo sets in the agent container for the
// git gateway. A user's variable of the same name would stand in the way of
// the session token or point git at another gateway.
const gitLifelineVar = "CCODOLO_LIFELINE"

// gitHeldVar is what the startup runner sets once ccodolo-agent hold has the
// lifeline. Set by a user, the runner would skip the hold: the gateway would
// get no lifeline and stop after its wait, and with [network] the proof would
// not run.
const gitHeldVar = "CCODOLO_HELD"

// errGitReserved is the start of the message for a variable that ccodolo owns.
func gitReservedName(name string) bool {
	return name == gitLifelineVar || name == gitHeldVar || strings.HasPrefix(name, "CCODOLO_GIT_")
}

// checkGitReservedNames stops a launch with [git] on when [environment],
// passthrough_vars or a secret has a name that ccodolo sets for the gateway.
// secretNames is nil before the secrets are fetched. It compares names only.
func checkGitReservedNames(cfg *config.Config, secretNames []string) error {
	if !cfg.GitEnabled() {
		return nil
	}
	var problems []string
	for _, name := range slices.Sorted(mapKeys(cfg.Environment)) {
		if gitReservedName(name) {
			problems = append(problems, fmt.Sprintf("[environment] key %q", name))
		}
	}
	for _, name := range cfg.PassthroughVars {
		if gitReservedName(name) {
			problems = append(problems, fmt.Sprintf("passthrough_vars entry %q", name))
		}
	}
	for _, name := range secretNames {
		if gitReservedName(name) {
			problems = append(problems, fmt.Sprintf("secret %q", name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("ccodolo sets CCODOLO_LIFELINE, CCODOLO_HELD and every CCODOLO_GIT_ variable itself when [git] is on, so these would clash: %s", strings.Join(problems, ", "))
}

func mapKeys(m map[string]string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// checkGitHostKeys stops a launch when a [[git.hosts]] entry is not a known
// forge and has no host_key. The gateway never trusts a key on first use, so
// it would refuse the settings, and this says why before anything starts. The
// message shows the command that gets the key, and says to check what it
// prints against the forge's own documentation.
func checkGitHostKeys(cfg *config.Config) error {
	if !cfg.GitEnabled() {
		return nil
	}
	for _, h := range cfg.Git.Hosts {
		if h.HostKey != "" || config.KnownForge(h.Address()) {
			continue
		}
		scan := "ssh-keyscan -t ed25519 " + h.Host
		if h.EffectivePort() != config.DefaultGitPort {
			scan = "ssh-keyscan -t ed25519 -p " + strconv.Itoa(h.EffectivePort()) + " " + h.Host
		}
		return fmt.Errorf("[git] host %q is not one of the forges whose host key ships with ccodolo, so it needs a host_key in its [[git.hosts]] entry. "+
			"Get the key with `%s` and check what it prints against the forge's documentation, because ccodolo never trusts a host key on first use. "+
			"Then set host_key = \"ssh-ed25519 AAAA...\"", h.Address(), scan)
	}
	return nil
}

// checkGitKeyBuild stops a launch early when the key is an op:// reference and
// this build has no 1Password support, which the image build must not wait for.
func checkGitKeyBuild(cfg *config.Config) error {
	if !cfg.GitEnabled() {
		return nil
	}
	if err := gitkey.CheckBuild(cfg.Git.Key); err != nil {
		return fmt.Errorf("[git] key: %w", err)
	}
	if cfg.Git.SignOn() && cfg.Git.SigningKey != "" {
		if err := gitkey.CheckBuild(cfg.Git.SigningKey); err != nil {
			return fmt.Errorf("[git] signing_key: %w", err)
		}
	}
	return nil
}

// gitHosts turns the merged [[git.hosts]] into what the gateway is sent.
func gitHosts(g *config.GitConfig) []gitwire.Host {
	hosts := make([]gitwire.Host, 0, len(g.Hosts))
	for _, h := range g.Hosts {
		hosts = append(hosts, gitwire.Host{
			Host:    h.Host,
			Port:    h.Port,
			HostKey: h.HostKey,
			Push:    slices.Clone(h.Push),
			Fetch:   slices.Clone(h.Fetch),
			Public:  h.Public != nil && *h.Public,
		})
	}
	return hosts
}

// --- what the user sees ---

// gitLaunchInfo is what the launch lines need besides the config.
type gitLaunchInfo struct {
	// NetworkOn is true when [network] is on, which limits the agent's routes.
	NetworkOn bool
	// FirstLaunch is true when this key has not been introduced yet.
	FirstLaunch bool
	// AuthKey and SigningKey are public keys, as authorized_keys lines.
	// SigningKey is empty when signing is off. Fingerprint is the key's, and
	// says whether the project has been told about it.
	AuthKey, SigningKey, Fingerprint string
}

// maxListed is how many repositories a launch line names before it counts.
const maxListed = 4

func listRepos(repos []string) string {
	if len(repos) <= maxListed {
		return strings.Join(repos, ", ")
	}
	return strings.Join(repos[:maxListed], ", ") + fmt.Sprintf(" and %d more", len(repos)-maxListed)
}

// gitHostLine describes one host: what can be fetched and pushed, and where
// the host came from.
func gitHostLine(cfg *config.Config, i int) string {
	h := cfg.Git.Hosts[i]
	var parts []string
	if len(h.Push) > 0 {
		parts = append(parts, "push "+listRepos(h.Push))
	}
	if len(h.Fetch) > 0 {
		parts = append(parts, "fetch "+listRepos(h.Fetch))
	}
	what := "no repositories"
	if len(parts) > 0 {
		what = strings.Join(parts, "; ")
	}
	line := h.Address() + " (" + what + ")"
	if cfg.GitHostOrigin(i, "host") == config.OriginGlobal {
		line += " from your global config, so every project gets it"
	}
	var replaced []string
	for _, key := range []string{"push", "fetch", "public"} {
		if cfg.GitHostReplaced(i, key) {
			replaced = append(replaced, key)
		}
	}
	if len(replaced) > 0 {
		line += ", where this project's " + strings.Join(replaced, " and ") + " replaces the global one"
	}
	return line
}

// gitLaunchLines returns the lines to print for a launch with [git] on, from
// the merged config and where each value came from. It is pure.
func gitLaunchLines(cfg *config.Config, info gitLaunchInfo) []string {
	g := cfg.Git
	signing := "Commits and tags are signed with your key."
	if !g.SignOn() {
		signing = "Commits and tags are not signed (sign = false)."
	}
	hosts := make([]string, len(g.Hosts))
	for i := range g.Hosts {
		hosts[i] = gitHostLine(cfg, i)
	}
	list := "no hosts"
	if len(hosts) > 0 {
		list = strings.Join(hosts, "; ")
	}
	lines := []string{"Git over SSH goes through a gateway that holds your key: " + list + ". " + signing}

	if !info.NetworkOn {
		lines = append(lines, "Note: the lists limit what your key can do. The agent can still reach the network by other routes, so a key that someone gives it is not limited by them.")
	}
	if info.FirstLaunch {
		lines = append(lines, gitFirstLaunchLines(cfg, info)...)
	}
	return lines
}

// gitFirstLaunchLines says how to introduce the key to the forge.
func gitFirstLaunchLines(cfg *config.Config, info gitLaunchInfo) []string {
	g := cfg.Git
	lines := []string{"First launch with this key. Add its public key to your forge so that pushes work:", "  " + info.AuthKey}
	if !g.SignOn() {
		return lines
	}
	if info.SigningKey != "" && g.SigningKey != "" && g.SigningKey != g.Key {
		lines = append(lines, "Commits are signed with a second key (signing_key). Add this one as a signing key:", "  "+info.SigningKey)
	}
	lines = append(lines,
		"On GitHub, add the public key a second time as a Signing Key, and make sure "+g.Email+" is a verified address on your account. "+
			"Without both, the push works and the commit shows as Unverified. GitLab and Bitbucket are in docs/git-keys.md.")
	return lines
}

// --- the first launch of a key ---

// gitNotedFile is the marker that a project has been told how to add a key to
// the forge. It holds the key's fingerprint, which is public, so a new key
// brings the note back. It is under the project's sidecar directory, never in
// the repository.
func gitNotedFile(projectPath string) string {
	return filepath.Join(docker.SidecarDir(projectPath), "git-key-noted")
}

// firstGitLaunch reports whether the project has not been told about the key
// with this fingerprint.
func firstGitLaunch(projectPath, fingerprint string) bool {
	b, err := os.ReadFile(gitNotedFile(projectPath))
	return err != nil || strings.TrimSpace(string(b)) != fingerprint
}

// markGitKeyNoted remembers the fingerprint. A failure only means the note is
// shown again.
func markGitKeyNoted(projectPath, fingerprint string) {
	if err := os.MkdirAll(docker.SidecarDir(projectPath), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(gitNotedFile(projectPath), []byte(fingerprint+"\n"), 0o600)
}

// runningSessionIDs are the ids of the sessions that have a sidecar running, from
// the labels on the sidecars. It is nil when the runtime cannot be asked.
func runningSessionIDs(ctx context.Context, rt docker.Runtime) map[string]bool {
	b := gitBackend(rt)
	out := map[string]bool{}
	for _, role := range []string{docker.RoleProxy, docker.RoleGitGateway} {
		refs, err := b.RunningSidecars(ctx, role)
		if err != nil {
			return nil
		}
		for _, r := range refs {
			out[r.ID] = true
		}
	}
	return out
}

// ensureSidecarDirs makes the project's sidecar directory, closed to others,
// and a directory for session id in its logs directory, which is what the
// sidecars of that session are given to write to. The sidecars run as a user
// that is not the person's, so that directory has to be writable by it. It is
// world writable and below a directory that only the person can open. A sidecar
// has no other part of logs/ and so cannot read, change or delete the log of
// another session.
//
// The logs of all but the newest logline.KeepSessions sessions are removed
// first. Only the launch deletes them, so a sidecar needs no right to.
func ensureSidecarDirs(projectPath, id string, running map[string]bool) (logDir string, err error) {
	dir := docker.SidecarDir(projectPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("making %s: %w", dir, err)
	}
	logs := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", logs, err)
	}
	// A failure to clear old logs is not worth stopping a launch for. When the
	// running sessions could not be listed (running is nil) nothing is removed,
	// because the log of a session that is running must never go.
	if running != nil {
		if _, err := logline.Prune(logs, logline.KeepSessions-1, running); err != nil {
			fmt.Fprintln(os.Stderr, "Note: removing old logs:", err)
		}
	}
	logDir = filepath.Join(logs, id)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", logDir, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(logDir, 0o777); err != nil { //nolint:gosec // see above: only the person can reach it
			return "", fmt.Errorf("opening %s to the sidecars: %w", logDir, err)
		}
	}
	return logDir, nil
}

// dropEmptyLogDir removes the log directory of a session whose sidecars did not
// start, when nothing was written to it. Left behind, it is the newest session
// to `ccodolo net log`, which would say that nothing was refused, and it takes
// the place of a real session among the ones that are kept. A directory that a
// sidecar wrote to before the launch failed stays: os.Remove takes only an
// empty one, and that log says what went wrong.
func dropEmptyLogDir(logDir string) { _ = os.Remove(logDir) }

// --- the launch ---

// gitLaunch is a launch's git session: the gateway, and what the agent needs.
type gitLaunch struct {
	session *docker.GitSession
	token   string
	info    gitLaunchInfo
	// lists is the bad site and repository lists, or nil.
	lists *blockLaunch
}

// newToken returns a session token: 43 characters of URL safe base64, which is
// printable ASCII with no space.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(gitRandom, b); err != nil {
		return "", fmt.Errorf("making a session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// startGit does steps 4 and 5 of the launch: it loads the key, then creates
// the network, starts the gateway and sends it its settings. When it returns
// an error nothing it made is left running. The key and the document are
// cleared before it returns, on every path.
//
// The caller has fetched the secrets, so the key's approval prompt comes right
// after theirs.
func startGit(ctx context.Context, rt docker.Runtime, cfg *config.Config, projectPath, image string) (*gitLaunch, error) {
	g := cfg.Git
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	id, err := docker.NewSessionID(gitRandom)
	if err != nil {
		return nil, err
	}
	lists, err := prepareBlocklists(ctx, cfg, projectPath)
	if err != nil {
		return nil, err
	}
	logDir, err := ensureSidecarDirs(projectPath, id, runningSessionIDs(ctx, rt))
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			dropEmptyLogDir(logDir)
		}
	}()

	doc, keys, err := prepareGit(ctx, cfg, token, lists.listsRef())
	if err != nil {
		return nil, err
	}
	defer keys.zero()
	defer clear(doc)

	b := gitBackend(rt)
	// Networks that an earlier launch left behind. A failure here is not worth
	// stopping for.
	if _, err := b.CleanStaleNetworks(ctx, gitNow()); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "Note:", err)
	}
	s, err := b.StartGit(ctx, docker.GitSessionSpec{ID: id, Project: filepath.Base(projectPath), Image: image, LogDir: logDir, CacheDir: lists.cacheDirOrEmpty(), Doc: doc})
	if err != nil {
		return nil, err
	}
	info := gitLaunchInfo{
		NetworkOn:   cfg.NetworkEnabled(),
		AuthKey:     keys.auth.AuthorizedKey(),
		Fingerprint: keys.auth.Fingerprint(),
	}
	info.FirstLaunch = firstGitLaunch(projectPath, info.Fingerprint)
	// The gateway runs: from here the log directory is the session's.
	started = true
	if g.SignOn() {
		info.SigningKey = s.Reply.SigningKey
	}
	return &gitLaunch{session: s, token: token, info: info, lists: lists}, nil
}

// prepareGit loads the key and makes the document that the gateway's load reads.
// The caller clears the document and zeroes the keys, on every path.
func prepareGit(ctx context.Context, cfg *config.Config, token string, lists *blocklist.Ref) ([]byte, gitKeys, error) {
	g := cfg.Git
	keys, err := loadGitKeys(ctx, cfg)
	if err != nil {
		return nil, gitKeys{}, err
	}
	var signPEM []byte
	if keys.signing != nil {
		signPEM = keys.signing.PrivatePEM()
	}
	doc, err := gitwire.EncodeLoad(gitwire.LoadRequest{
		Version: gitwire.Version,
		Token:   token,
		Sign:    g.SignOn(),
		Email:   g.Email,
		Hosts:   gitHosts(g),
		Lists:   lists,
	}, keys.auth.PrivatePEM(), signPEM)
	if err != nil {
		keys.zero()
		return nil, gitKeys{}, fmt.Errorf("making the gateway's settings: %w", err)
	}
	return doc, keys, nil
}

// gitKeys are the keys a launch holds in memory for the length of the load.
type gitKeys struct {
	auth, signing *gitkey.Key
}

func (k gitKeys) zero() {
	k.auth.Zero()
	k.signing.Zero()
}

// loadGitKeys reads the key, and the signing key when there is a separate one.
// Ctrl+C and the timeout end the wait, even at a passphrase prompt.
func loadGitKeys(ctx context.Context, cfg *config.Config) (gitKeys, error) {
	g := cfg.Git
	ctx, cancel := context.WithTimeout(ctx, secretsFetchTimeout)
	defer cancel()

	var k gitKeys
	var err error
	k.auth, err = gitKeyLoad(ctx, g.Key, gitkey.TerminalPrompt(ctx, os.Stdin, os.Stderr, g.Key))
	if err != nil {
		return gitKeys{}, fmt.Errorf("[git] key: %w", err)
	}
	if g.SignOn() && g.SigningKey != "" && g.SigningKey != g.Key {
		k.signing, err = gitKeyLoad(ctx, g.SigningKey, gitkey.TerminalPrompt(ctx, os.Stdin, os.Stderr, g.SigningKey))
		if err != nil {
			k.auth.Zero()
			return gitKeys{}, fmt.Errorf("[git] signing_key: %w", err)
		}
	}
	return k, nil
}

// gitSidecarImage returns the gateway image that the launch resolved. The pull
// and the checks were done by the image build.
func gitSidecarImage(cfg *config.Config) (string, error) {
	imgs, _, err := sidecarImages(cfg)
	if err != nil {
		return "", err
	}
	if imgs.Gateway == nil {
		return "", errors.New("[git] is on, but there is no gateway image")
	}
	return imgs.Gateway.Image, nil
}

// runWithGit is the end of a launch with [git] on: it adds the git settings,
// applies the planned files and starts the agent. It owns the session until
// the agent has started. Any failure, and Ctrl+C, before that stops the
// gateway and removes the network.
func runWithGit(ctx context.Context, stop context.CancelFunc, rt docker.Runtime, cfg *config.Config, ext extensions.Launch,
	gl *gitLaunch, project, projectPath, workdir, imageTag string, runArgs []string, secretVars []secrets.Var,
) error {
	fail := func(err error) error {
		if serr := gl.session.Stop(); serr != nil {
			fmt.Fprintf(os.Stderr, "Warning: removing the session network failed: %v\n", serr)
		}
		return err
	}
	if err := ext.SetGitSettings(cfg.Environment, gitenv.Settings{
		Name: cfg.Git.Name, Email: cfg.Git.Email, Sign: cfg.Git.SignOn(), PublicKey: gl.session.Reply.SigningKey,
	}); err != nil {
		return fail(err)
	}
	// The git variables are known now, so the names are compared once more.
	if _, err := ext.CheckVars(cfg, secrets.Names(secretVars), func(name string) bool { return os.Getenv(name) != "" }); err != nil {
		return fail(fmt.Errorf("mcp, plugins, account_connectors or git: %w", err))
	}
	if err := ext.Apply(gitNow()); err != nil {
		return fail(err)
	}

	for _, line := range gitLaunchLines(cfg, gl.info) {
		fmt.Fprintln(os.Stderr, line)
	}
	for _, line := range gl.lists.lines(cfg) {
		fmt.Fprintln(os.Stderr, line)
	}
	if gl.lists != nil && gl.lists.stale != "" {
		fmt.Fprintln(os.Stderr, "Warning:", gl.lists.stale)
	}
	if gl.info.FirstLaunch {
		markGitKeyNoted(projectPath, gl.info.Fingerprint)
	}

	extras := gl.session.RunExtras(gl.token)
	extras.After = func() { _ = gl.session.Stop() }
	return startAgent(ctx, stop, rt, cfg, ext, project, workdir, imageTag, runArgs, secretVars, extras, fail)
}

// startAgent is the last step of a launch with a sidecar session: it hands the
// terminal to the runtime's CLI, which starts the agent. fail stops the session,
// and is called on any failure before the agent has started.
func startAgent(ctx context.Context, stop context.CancelFunc, rt docker.Runtime, cfg *config.Config, ext extensions.Launch,
	project, workdir, imageTag string, runArgs []string, secretVars []secrets.Var, extras *docker.RunExtras, fail func(error) error,
) error {
	// From here Ctrl+C belongs to the container's CLI, as it does without
	// [git]. The context is checked first, and then the handler is removed,
	// because stop also ends the context. A Ctrl+C in the instant between the
	// two is lost, and the person presses it again.
	cancelled := ctx.Err()
	stop()
	if cancelled != nil {
		return fail(cancelled)
	}
	if err := dockerRunWith(rt, ext.Configure(cfg), project, workdir, imageTag, runArgs, secretVars, extras); err != nil {
		return fail(err)
	}
	return nil
}

// gitContext is the context for the steps that follow the secrets fetch: it
// ends on Ctrl+C. It is a variable so a test can end it at a chosen point.
var gitContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

// launchWithGit is the end of a launch with [git] on, after the secrets are
// fetched and checked: the key, the network, the gateway, then the agent. The
// files that the plan edits are written only once the gateway is up, because a
// launch that cannot start it must leave them as they were.
func launchWithGit(rt docker.Runtime, cfg *config.Config, ext extensions.Launch,
	project, projectPath, workdir, imageTag string, runArgs []string, secretVars []secrets.Var,
) error {
	image, err := gitSidecarImage(cfg)
	if err != nil {
		return err
	}
	// The mounts that the plan adds (a covered repository file) are known now.
	for _, v := range ext.Mounts {
		if err := docker.CheckSidecarMount(projectPath, v.Host, fmt.Sprintf("mount host path %q", v.Host)); err != nil {
			return err
		}
	}
	ctx, stop := gitContext()
	defer stop()
	gl, err := startGit(ctx, rt, cfg, projectPath, image)
	if err != nil {
		return err
	}
	return runWithGit(ctx, stop, rt, cfg, ext, gl, project, projectPath, workdir, imageTag, runArgs, secretVars)
}
