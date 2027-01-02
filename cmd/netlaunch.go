package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/extensions"
	"github.com/skwashd/ccodolo/internal/gitenv"
	"github.com/skwashd/ccodolo/internal/judge"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/netcred"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/netproof"
	"github.com/skwashd/ccodolo/internal/proxymem"
	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/rawtcp"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// The launch with [network] on Docker. It follows the launch with [git] (see
// gitlaunch.go): the sidecars come up before anything is written, the agent
// starts only if they did, and a failure or Ctrl+C on the way removes them.
//
//	launchWithNetwork  checks the mounts, builds the session, starts the agent
//	startNetwork       the policy, the ports, the CA, the git key, the load documents,
//	                   and docker.Backend.StartNetwork
//	runWithNetwork     the files, the launch lines, and startAgent
//	networkLaunchLines what the person is told
//
// With [git] on as well, one session holds both: the gateway is on both
// networks (docker.NetSession).

// netReservedNames are the names that ccodolo sets in the agent container for a
// session with [network], and that the agent's configuration therefore cannot.
// CCODOLO_HELD would skip the lifeline, and the proof with it.
var netReservedNames = []string{gitLifelineVar, gitHeldVar, netproof.EnvVar, netproof.TargetsEnvVar}

// checkNetworkReservedNames stops a launch with [network] on when
// [environment], passthrough_vars or a secret has a name that ccodolo sets. The
// certificate variables are not here: the user's value wins for those, with a
// warning.
func checkNetworkReservedNames(cfg *config.Config, secretNames []string) error {
	if !cfg.NetworkEnabled() {
		return nil
	}
	var problems []string
	for _, name := range slices.Sorted(mapKeys(cfg.Environment)) {
		if slices.Contains(netReservedNames, name) {
			problems = append(problems, fmt.Sprintf("[environment] key %q", name))
		}
	}
	for _, name := range cfg.PassthroughVars {
		if slices.Contains(netReservedNames, name) {
			problems = append(problems, fmt.Sprintf("passthrough_vars entry %q", name))
		}
	}
	for _, name := range secretNames {
		if slices.Contains(netReservedNames, name) {
			problems = append(problems, fmt.Sprintf("secret %q", name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("ccodolo sets %s itself when [network] is on, so these would clash: %s", strings.Join(netReservedNames, ", "), strings.Join(problems, ", "))
}

// netcredSource is where the placeholders' randomness comes from. A test fixes it.
var netcredSource netcred.Source = netcred.DefaultSource

// checkNetworkCredentialValues stops a launch when a name in [network.credentials]
// has no value, in the secrets that were fetched or in the environment of the
// shell. It names variables and never shows a value.
func checkNetworkCredentialValues(cfg *config.Config, vars []secrets.Var, getenv func(string) string) error {
	if !cfg.NetworkEnabled() {
		return nil
	}
	return config.CheckCredentialValues(cfg.Network.CredentialNames(), func(name string) bool {
		for _, v := range vars {
			if v.Name == name && v.Value != "" {
				return true
			}
		}
		return getenv(name) != ""
	})
}

// netLaunch is a launch's session with [network]: the sidecars, and what the
// launch lines need.
type netLaunch struct {
	session *docker.NetSession
	token   string
	// git is set when [git] is on too.
	git     *gitLaunch
	policy  netpolicy.Policy
	certEnv []string
	// warnings are the policy's, the proxy's and the certificate variables'.
	warnings []string
	// agentVars are the secrets that the agent container gets: the ones that were
	// fetched, with the placeholder in place of the value of each credential, and a
	// variable for each credential that came from the host's environment. Without
	// credentials it is the list that was fetched.
	agentVars []secrets.Var
	// credInfo is what the launch lines about credentials need.
	credInfo netcred.LaunchInfo
	// lists is the bad site and repository lists, or nil.
	lists *blockLaunch
	// judge is set when unknown = "judge", for the launch lines.
	judge *judgeLaunchInfo
}

// netPlan is what the launch works out from the config before it builds or starts
// anything: the policy, the ports as the agent has them, and the container ports
// that the proxy publishes.
type netPlan struct {
	policy netpolicy.Policy
	ports  []docker.PortMap
	// published are the container ports, each once: two entries of `ports` may give
	// different host ports to one container port, and the proxy listens on that
	// port once.
	published []int
}

// planNetwork builds the policy and the ports, and runs the refusals that the
// proxy's "load" would make for a reason that is known now (proxywire.CheckLoad,
// the same function), so that they stop the launch before the build and not
// after the sidecars are up. A port that the proxy uses names the `ports` entries
// that have it.
//
// Two entries that share a container port (host 3000 and 3001, both to container
// 3000) are fine: Docker publishes each host port to the proxy's one listener,
// which passes both to the agent's port. That works without [network] too.
func planNetwork(cfg *config.Config) (*netPlan, error) {
	in, err := cfg.NetworkInput()
	if err != nil {
		return nil, err
	}
	policy, err := netpolicy.Build(in)
	if err != nil {
		return nil, fmt.Errorf("[network] %w", err)
	}
	p := &netPlan{policy: policy}
	for _, entry := range cfg.Ports {
		port, err := config.ParsePort(entry)
		if err != nil {
			return nil, err
		}
		p.ports = append(p.ports, docker.PortMap{Host: port.Host, Container: port.Container})
		if !slices.Contains(p.published, port.Container) {
			p.published = append(p.published, port.Container)
		}
	}
	if err := proxywire.CheckLoad(&p.policy, p.published, proxywire.ReservedPorts(), cfg.Network.Connections()); err != nil {
		var pe *proxywire.PortError
		if errors.As(err, &pe) {
			var names []string
			for _, entry := range cfg.Ports {
				if port, perr := config.ParsePort(entry); perr == nil && port.Container == pe.Port {
					names = append(names, strconv.Quote(entry))
				}
			}
			if len(names) > 0 {
				return nil, fmt.Errorf("ports entry %s: %w. With [network] on, the proxy sidecar publishes ports for the agent. Change the container port, which is the number after the colon: the host port can stay", strings.Join(names, " and "), err)
			}
		}
		return nil, fmt.Errorf("[network] %w", err)
	}
	return p, nil
}

// checkNetworkLoad is planNetwork, and the check of the judge's address, for the early checks of
// a launch. The address check can look a name up, so it is here and in startNetwork, which only a
// launch runs, and not in planNetwork: `ccodolo net allow`, `net deny` and `net log` build
// policies with planNetwork, and building a policy must not touch the network.
func checkNetworkLoad(cfg *config.Config) error {
	if !cfg.NetworkEnabled() {
		return nil
	}
	if _, err := planNetwork(cfg); err != nil {
		return err
	}
	_, err := checkJudgeAddress(context.Background(), cfg)
	return err
}

// certVars returns the NAME=value entries of the certificate variables, sorted,
// and the warnings for the ones that the user set themselves.
func certVars(cfg *config.Config) ([]string, []string) {
	vars, warnings := netca.CertEnv(cfg.Environment)
	out := make([]string, 0, len(vars))
	for _, name := range slices.Sorted(mapKeys(vars)) {
		out = append(out, name+"="+vars[name])
	}
	return out, warnings
}

// proxyAddHosts is the --add-host of the proxy for a judge on the host, as host.docker.internal.
// Only the proxy is given the name: the agent is on an isolated network with no route to the
// host. Apple's runtime has no --add-host: there the name is a rule that the user makes once.
func proxyAddHosts(reach judge.Reach, rt docker.Runtime) []string {
	if reach.HostGateway && rt == docker.RuntimeDocker {
		return []string{docker.HostGatewayAddHost}
	}
	return nil
}

// appleJudgeNameHint goes with a failed start on Apple's runtime when the judge is at
// host.docker.internal: the name is not the runtime's own, and a rule that the user makes gives it.
const appleJudgeNameHint = "On Apple's runtime the name host.docker.internal exists only after `sudo container system dns create host.docker.internal --localhost 203.0.113.113`, which scripts/run-judge.sh runs. If the name is there, ask the judge a question and launch again, because a cold model can be slower than the test question allows. If it still fails, delete the name with `sudo container system dns delete host.docker.internal` and make it again. docs/network.md, Reaching a Judge on the Host, has what that rule opens"

// startNetwork does the steps before the agent: the policy, the ports, the CA, the
// git key when [git] is on, the settings of each sidecar, and then the session.
// When it returns an error nothing it made is left running. The CA key, the git
// key and both documents are cleared before it returns, on every path.
//
// imageCA is the certificate that the project image was built to trust. The CA
// is read again here, after the build and the secrets, and it can be another
// one by then: it is renewed 30 days before it expires, and another launch of
// the project can make a new one. A proxy that signs with a CA the image does
// not trust would fail every HTTPS request of the session, so the launch stops.
func startNetwork(ctx context.Context, rt docker.Runtime, cfg *config.Config, project, projectPath string, imgs sidecarSet, imageCA []byte, vars []secrets.Var) (*netLaunch, error) {
	plan, err := planNetwork(cfg)
	if err != nil {
		return nil, err
	}
	policy, ports := plan.policy, plan.ports
	reach, err := checkJudgeAddress(ctx, cfg)
	if err != nil {
		return nil, err
	}

	// The judge's key goes to the proxy only, in the load document. The agent never gets it,
	// even when [secrets] holds it, so it is taken out of the secrets that the rest of the
	// launch sees.
	judgeKey, vars := takeJudgeKey(cfg, vars, os.Getenv)
	defer clear(judgeKey)

	// The real values of [network.credentials], and of every other secret that
	// [secrets] fetched. They go to the proxy in its load document and nowhere else,
	// and the agent gets a placeholder for each. The values of passthrough_vars are
	// not here: the agent holds the real ones, as it does without [network].
	creds := map[string][]string{}
	for _, c := range policy.Credentials {
		creds[c.Name] = c.Hosts
	}
	bundle, err := netcred.Collect(creds, cfg.PassthroughVars, vars, os.Getenv, netcredSource)
	if err != nil {
		return nil, err
	}
	defer bundle.Wipe()
	secretWire := make([]proxywire.SecretValue, len(bundle.Secrets))
	for i, s := range bundle.Secrets {
		secretWire[i] = proxywire.SecretValue{Name: s.Name, Credential: s.Credential, Value: s.Value, Placeholder: s.Placeholder}
	}
	if err := proxywire.CheckSecrets(&policy, secretWire); err != nil {
		return nil, fmt.Errorf("[network] %w", err)
	}
	// The set that the proxy will search with, built here by the same code, before any
	// container: a long value is searched by a window of it, more than
	// netpolicy.MaxSecrets secrets are refused by name, and a set that is too big is
	// refused. Names only. A secret with no host list of its own is swapped at the agent's own hosts and at the
	// user's own entries of allow, which the proxy works out from the same policy.
	swapPatterns, unswappable := netpolicy.SwapPatterns(&policy)
	userSwap, agentSwap, _ := netpolicy.SwapPatternsBySource(&policy)
	signingPatterns := netpolicy.SigningPatterns(&policy)
	var setInputs []netpolicy.SecretInput
	for _, s := range bundle.Secrets {
		setInputs = append(setInputs, netpolicy.SecretInput{Name: s.Name, Value: s.Value, Credential: s.Credential, Placeholder: s.Placeholder, Hosts: s.Hosts})
	}
	checkSet, err := netpolicy.NewSecretSet(setInputs, netpolicy.WithSwapPatterns(swapPatterns), netpolicy.WithSigningPatterns(signingPatterns))
	if err != nil {
		return nil, fmt.Errorf("[network] %w", err)
	}
	shortened := checkSet.Shortened()
	policyJSON, err := policy.Marshal()
	if err != nil {
		return nil, fmt.Errorf("making the proxy's policy: %w", err)
	}
	entries := proxywire.TCPEntries(&policy)
	layout, err := rawtcp.LayoutOf(entries)
	if err != nil {
		return nil, fmt.Errorf("[network] tcp: %w", err)
	}
	var tcpIPs []netip.Addr
	for _, e := range policy.TCP {
		if e.IP {
			if a, err := netip.ParseAddr(e.Host); err == nil {
				tcpIPs = append(tcpIPs, a)
			}
		}
	}
	// The lists are fetched first: a first fetch that fails, with no copy, stops the launch
	// before anything is made.
	lists, err := prepareBlocklists(ctx, cfg, projectPath)
	if err != nil {
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	id, err := docker.NewSessionID(gitRandom)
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

	ca, err := ensureCA(projectPath)
	if err != nil {
		return nil, err
	}
	defer ca.Wipe()
	if !bytes.Equal(ca.CertPEM, imageCA) {
		return nil, errors.New("the proxy's certificate authority changed after the project image was built, so the image does not trust it. " +
			"It is renewed before it expires, and another launch of this project can renew it at the same time. Launch again: the image is rebuilt with the new one")
	}

	spec := docker.NetSessionSpec{
		ID: id, Project: project, ProxyImage: imgs.proxy, GatewayImage: imgs.gateway, LogDir: logDir, CacheDir: lists.cacheDirOrEmpty(),
		TCPIPs: tcpIPs, Layout: layout, Ports: ports,
		ProxyMemory: cfg.Network.ProxyMemory, MaxConnections: cfg.Network.Connections(),
	}
	spec.ProxyAddHosts = proxyAddHosts(reach, rt)
	var info gitLaunchInfo
	var keys gitKeys
	if cfg.GitEnabled() {
		doc, k, err := prepareGit(ctx, cfg, token, lists.listsRef())
		if err != nil {
			return nil, err
		}
		keys = k
		defer keys.zero()
		defer clear(doc)
		spec.GitDoc = doc
	}
	pubPorts := plan.published
	spec.LoadProxy = func(inside, outside string) ([]byte, error) {
		return proxywire.EncodeLoadSecrets(proxywire.LoadRequest{
			Project: project, Policy: policyJSON, InsideIP: inside, OutsideIP: outside,
			Ports: pubPorts, CACert: string(ca.CertPEM), Lists: lists.listsRef(), JudgeKey: judgeKey,
			MaxConnections: cfg.Network.Connections(),
		}, ca.KeyPEM, secretWire)
	}

	b := gitBackend(rt)
	// Networks that an earlier launch left behind. A failure here is not worth
	// stopping for.
	if _, err := b.CleanStaleNetworks(ctx, gitNow()); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "Note:", err)
	}
	s, err := b.StartNetwork(ctx, spec)
	if err != nil {
		if reach.HostGateway && rt == docker.RuntimeApple {
			return nil, fmt.Errorf("%w. %s", err, appleJudgeNameHint)
		}
		return nil, err
	}
	nl := &netLaunch{session: s, token: token, policy: policy, lists: lists}
	if judgeOn(cfg) {
		nl.judge = &judgeLaunchInfo{URL: cfg.Network.Judge.URL, Threshold: cfg.Network.JudgeThreshold(), Remote: reach.Remote}
		nl.judge.Focus, nl.judge.Source = cfg.Network.EffectiveFocus()
	}
	nl.certEnv, nl.warnings = certVars(cfg)
	nl.agentVars = bundle.AgentVars(vars)
	nl.credInfo = netcred.LaunchInfo{
		Credentials: bundle.Credentials(), AgentHosts: agentHosts(&policy), Classic: bundle.Classic,
		Held: bundle.HeldNames(), Signing: bundle.SigningNames(), SigningHosts: swapHostStrings(signingPatterns), SwapHosts: swapHostStrings(userSwap), AgentSwapHosts: swapHostStrings(agentSwap), Unswappable: unswappable,
		Passthrough: passthroughSet(cfg.PassthroughVars, os.Getenv),
		Shortened:   shortened,
	}
	nl.warnings = append(slices.Clone(policy.Warnings), nl.warnings...)
	nl.warnings = append(nl.warnings, s.ProxyReply.Warnings...)
	if cfg.GitEnabled() {
		info = gitLaunchInfo{
			NetworkOn:   true,
			AuthKey:     keys.auth.AuthorizedKey(),
			Fingerprint: keys.auth.Fingerprint(),
		}
		info.FirstLaunch = firstGitLaunch(projectPath, info.Fingerprint)
		if cfg.Git.SignOn() {
			info.SigningKey = s.GitReply.SigningKey
		}
		nl.git = &gitLaunch{token: token, info: info}
	}
	started = true
	return nl, nil
}

// swapHostStrings writes the patterns that a held secret is swapped at as host:port,
// with a wildcard as *.host:port.
func swapHostStrings(patterns []netpolicy.Pattern) []string {
	out := make([]string, len(patterns))
	for i, p := range patterns {
		out[i] = p.String()
	}
	return out
}

// passthroughSet is the names in passthrough_vars that have a value in the host's
// environment: the real value goes into the container for each. Names only.
func passthroughSet(names []string, getenv func(string) string) []string {
	var out []string
	for _, n := range names {
		if getenv(n) != "" {
			out = append(out, n)
		}
	}
	return out
}

// sidecarSet is the resolved images of a launch.
type sidecarSet struct{ proxy, gateway string }

// networkImages returns the resolved images. The pull and the checks were done
// by the image build.
func networkImages(cfg *config.Config) (sidecarSet, error) {
	imgs, _, err := sidecarImages(cfg)
	if err != nil {
		return sidecarSet{}, err
	}
	if imgs.Proxy == nil {
		return sidecarSet{}, errors.New("[network] is on, but there is no proxy image")
	}
	set := sidecarSet{proxy: imgs.Proxy.Image}
	if cfg.GitEnabled() {
		if imgs.Gateway == nil {
			return sidecarSet{}, errors.New("[git] is on, but there is no gateway image")
		}
		set.gateway = imgs.Gateway.Image
	}
	return set, nil
}

// runWithNetwork is the end of a launch with [network] on: it adds the git
// settings when [git] is on, applies the planned files, says what the launch
// does, and starts the agent. It owns the session until the agent has started.
// Any failure, and Ctrl+C, before that removes everything.
func runWithNetwork(ctx context.Context, stop context.CancelFunc, rt docker.Runtime, cfg *config.Config, ext extensions.Launch,
	nl *netLaunch, project, projectPath, workdir, imageTag string, runArgs []string, secretVars []secrets.Var,
) error {
	fail := func(err error) error {
		if serr := nl.session.Stop(); serr != nil {
			fmt.Fprintf(os.Stderr, "Warning: removing the session network failed: %v\n", serr)
		}
		return err
	}
	if nl.git != nil {
		if err := ext.SetGitSettings(cfg.Environment, gitenv.Settings{
			Name: cfg.Git.Name, Email: cfg.Git.Email, Sign: cfg.Git.SignOn(), PublicKey: nl.session.GitReply.SigningKey,
		}); err != nil {
			return fail(err)
		}
	}
	// The variables ccodolo sets are known now, so the names are compared once more.
	if _, err := ext.CheckVars(cfg, secrets.Names(nl.agentVars), func(name string) bool { return os.Getenv(name) != "" }); err != nil {
		return fail(fmt.Errorf("mcp, plugins, account_connectors, git or network: %w", err))
	}
	if err := ext.Apply(gitNow()); err != nil {
		return fail(err)
	}

	for _, line := range networkLaunchLines(networkLaunchInfo{
		Unknown: nl.policy.Unknown, Allowed: len(nl.policy.Allow), TCP: tcpEntryStrings(&nl.policy), GitOn: nl.git != nil,
		Apple: rt == docker.RuntimeApple, Judge: nl.judge, ProxyMemory: cfg.Network.ProxyMemory, MaxConnections: cfg.Network.Connections(),
	}) {
		fmt.Fprintln(os.Stderr, line)
	}
	for _, line := range netcred.LaunchLines(nl.credInfo) {
		fmt.Fprintln(os.Stderr, line)
	}
	for _, line := range nl.lists.lines(cfg) {
		fmt.Fprintln(os.Stderr, line)
	}
	if nl.lists != nil && nl.lists.stale != "" {
		fmt.Fprintln(os.Stderr, "Warning:", nl.lists.stale)
	}
	for _, w := range nl.warnings {
		fmt.Fprintln(os.Stderr, "Warning:", w)
	}
	if nl.git != nil {
		for _, line := range gitLaunchLines(cfg, nl.git.info) {
			fmt.Fprintln(os.Stderr, line)
		}
		if nl.git.info.FirstLaunch {
			markGitKeyNoted(projectPath, nl.git.info.Fingerprint)
		}
	}

	extras := nl.session.RunExtras(nl.token)
	extras.Env = append(extras.Env, nl.certEnv...)
	extras.Env = append(extras.Env, blankProxyVars(cfg, secrets.Names(nl.agentVars))...)
	extras.After = func() { _ = nl.session.Stop() }
	return startAgent(ctx, stop, rt, cfg, ext, project, workdir, imageTag, runArgs, nl.agentVars, extras, fail)
}

// launchWithNetwork is the end of a launch with [network] on Docker, after the
// secrets are fetched and checked: the policy, the CA, the sidecars, then the
// agent. The files that the plan edits are written only once the sidecars are
// up, because a launch that cannot start them must leave them as they were.
func launchWithNetwork(rt docker.Runtime, cfg *config.Config, ext extensions.Launch,
	project, projectPath, workdir, imageTag string, imageCA []byte, runArgs []string, secretVars []secrets.Var,
) error {
	imgs, err := networkImages(cfg)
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
	nl, err := startNetwork(ctx, rt, cfg, project, projectPath, imgs, imageCA, secretVars)
	if err != nil {
		return err
	}
	return runWithNetwork(ctx, stop, rt, cfg, ext, nl, project, projectPath, workdir, imageTag, runArgs, secretVars)
}

// --- what the user sees ---

// networkLaunchInfo is what the launch lines need.
type networkLaunchInfo struct {
	// ProxyMemory is [network] proxy_memory, or empty. MaxConnections is [network]
	// max_connections, or 0 when it is not set.
	ProxyMemory    string
	MaxConnections int
	// Unknown is "deny" or "allow".
	Unknown string
	// Allowed is how many rules the policy's allow has: the entries, the members
	// of presets, the agent's own hosts and the hosts of the MCP servers.
	Allowed int
	// TCP are the raw entries, as host:port.
	TCP []string
	// GitOn is true when [git] is on, which is what carries git over SSH.
	GitOn bool
	// Apple is true on Apple's runtime, where a route lock inside the agent's own
	// VM does what Docker's isolated network does.
	Apple bool
	// Judge is set when unknown is "judge".
	Judge *judgeLaunchInfo
}

func tcpEntryStrings(p *netpolicy.Policy) []string {
	out := make([]string, len(p.TCP))
	for i, t := range p.TCP {
		out[i] = fmt.Sprintf("%s:%d", t.Host, t.Port)
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// networkLaunchLines returns the lines to print for a launch with [network] on.
// It is pure. The first line says that the section is experimental, and where
// to read what was tested. A line states what is in effect for this launch and
// names the page that explains it: the explanation is not repeated at every
// launch. What holds for every launch, such as an image build that uses the
// open network, is in docs/network.md and not here.
func networkLaunchLines(info networkLaunchInfo) []string {
	lines := []string{"[network] is experimental. docs/network.md says what was tested."}
	if info.Apple {
		lines = append(lines, "On Apple's runtime the limit is weaker than Docker's. docs/SECURITY.md says how.")
	}
	hosts := fmt.Sprintf("%d %s allowed", info.Allowed, plural(info.Allowed, "host rule is", "host rules are"))
	budgetLine := fmt.Sprintf("%d KB for each domain and %d KB for all of them together, provisional", netpolicy.DomainBudget>>10, netpolicy.TotalBudget>>10)
	switch info.Unknown {
	case "allow":
		lines = append(lines, `unknown = "allow": nearly everything on the web is allowed. Only the hosts in deny, and ports other than 80 and 443, are refused. `+hosts+" by name. A budget limits the text sent to any other host: "+budgetLine+". docs/network.md, Budgets for Unknown Hosts, says what it counts.")
	case "judge":
		lines = append(lines, hosts+".")
		if info.Judge != nil {
			lines = append(lines, judgeLaunchLines(*info.Judge, budgetLine)...)
		}
	default:
		lines = append(lines, "Unknown hosts are refused. "+hosts+".")
	}
	if len(info.TCP) > 0 {
		lines = append(lines, "Raw connections, which are not inspected: "+strings.Join(info.TCP, ", ")+".")
	}
	if line := maxConnectionsLine(info.MaxConnections, info.ProxyMemory); line != "" {
		lines = append(lines, line)
	}
	if line := proxyMemoryLine(info.ProxyMemory, info.MaxConnections); line != "" {
		lines = append(lines, line)
	}
	if !info.GitOn {
		lines = append(lines, "Git over SSH needs a [git] section.")
	}
	return lines
}

// dockerProxyVars are the variables that the Docker client's own config can
// add to a container (the `proxies` block of config.json).
var dockerProxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "FTP_PROXY", "ALL_PROXY"}

// blankProxyVars returns -e entries that set each proxy variable to nothing, so
// that a proxy in the Docker client's config does not reach the agent. The
// client adds a proxy variable to a container only when the container's own
// environment has no entry of that name, whatever its value (ParseProxyConfig in
// docker/cli, cli/config/configfile/file.go). The proxy of the user's company is
// not reachable from the agent's network, and the agent needs none: DNS leads it
// to ccodolo's proxy. A name that the user set themselves, in [environment],
// passthrough_vars or a secret, is left alone.
// https://docs.docker.com/engine/cli/proxy/
func blankProxyVars(cfg *config.Config, secretNames []string) []string {
	var out []string
	for _, base := range dockerProxyVars {
		for _, name := range []string{base, strings.ToLower(base)} {
			if _, set := cfg.Environment[name]; set || slices.Contains(cfg.PassthroughVars, name) || slices.Contains(secretNames, name) {
				continue
			}
			out = append(out, name+"=")
		}
	}
	return out
}

// agentHosts are the hosts of the agent's own provider in the policy, as the
// credential hosts are written, so the launch can say whether they are pinned.
func agentHosts(p *netpolicy.Policy) []string {
	var out []string
	for _, r := range p.Allow {
		if slices.Contains(r.Reasons, netpolicy.ReasonAgent) && !r.Wildcard && r.Host != "" {
			out = append(out, r.Host)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(out)))
}

// maxConnectionsLine is the line for a max_connections that is set, or "" for one
// that is not. It gives the number and the memory that follows from it. With a
// proxy_memory too, it says that the memory is the one that proxy_memory sets.
func maxConnectionsLine(conns int, proxyMemory string) string {
	if conns == 0 {
		return ""
	}
	_, formula := docker.ProxyMemory("", conns)
	if proxyMemory != "" {
		_, set := docker.ProxyMemory(proxyMemory, conns)
		return fmt.Sprintf("The proxy accepts at most %d connections at once (max_connections). proxy_memory gives it %d MiB, and not the %d MiB that follows from that.", conns, set, formula)
	}
	return fmt.Sprintf("The proxy accepts at most %d connections at once (max_connections), and has %d MiB for them.", conns, formula)
}

// proxyMemoryLine is the line for a proxy_memory under what the formula gives for
// the limit on connections (conns, or the default when it is 0), or "" for a proxy
// with that much or more. It says how many uploads of the full size fit at once, so
// that the choice is seen.
func proxyMemoryLine(configured string, conns int) string {
	if configured == "" {
		return ""
	}
	_, mib := docker.ProxyMemory(configured, conns)
	_, def := docker.ProxyMemory("", conns)
	if mib >= def {
		return ""
	}
	room := proxymem.RoomForBodies(mib)
	return fmt.Sprintf("The proxy has %d MiB (proxy_memory), under the %d MiB that its limits call for: room for %d %s of %d MiB at once. A proxy that runs out of memory stops. docs/network.md, The Proxy's Memory.",
		mib, def, room, plural(int(room), "upload", "uploads"), netpolicy.DefaultBodyLimit>>20)
}
