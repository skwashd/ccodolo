package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// `ccodolo net` shows what the proxy refused and changes what it allows, while a
// session runs. The file stays the truth: allow and deny edit the project's
// ccodolo.toml, and then send the new rules to each running proxy of the project.
//
//	net.go     the commands, and the change to the file and to each proxy
//	netlog.go  net log and net status, which read the log files

var (
	flagNetProject string
	flagNetAll     bool
	flagNetFollow  bool
)

var netCmd = &cobra.Command{
	Use:   "net",
	Short: "Show what the proxy refused, and allow or deny a host while a session runs",
	Long: "With [network] on, a proxy sidecar decides which hosts the agent can reach.\n" +
		"  net log     what it refused (--all: every request, from every kept session)\n" +
		"  net allow   add a host to allow in the project's ccodolo.toml, and reload each running proxy\n" +
		"  net deny    add a host to deny, the same way\n" +
		"  net status  the saved rules, and what each running session has loaded\n" +
		"allow and deny change inspected web access only. A tcp entry needs an edit of the file and a new session.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var netLogCmd = &cobra.Command{
	Use:   "log",
	Short: "Show what the proxy refused, newest last",
	Long: "Shows the refusals of the project's running sessions, or of its latest session when none runs.\n" +
		"A refusal that repeated within a minute is one line with a count. A likely leak of a secret starts with LEAK.\n" +
		"--all shows every request, allowed ones too, with the lines of the sidecars, from every kept session.\n" +
		"--follow goes on showing new lines until Ctrl+C, across every running session of the project.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
		defer stop()
		return runNetLog(ctx, cmd.OutOrStdout(), flagNetProject, flagNetAll, flagNetFollow)
	},
}

var netAllowCmd = &cobra.Command{
	Use:   "allow <host>",
	Short: "Add a host to allow, and reload each running proxy of the project",
	Long: "Adds an entry to allow in the project's ccodolo.toml and sends the new rules to each running proxy of the project.\n" +
		"It takes what allow takes: a host, host:port, *.host or @preset. Raw connections (tcp) need an edit of the file and a new session.",
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: cobra.NoFileCompletions,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runNetChange(cmd.Context(), cmd.OutOrStdout(), flagNetProject, args[0], false)
	},
}

var netDenyCmd = &cobra.Command{
	Use:   "deny <host>",
	Short: "Add a host to deny, and reload each running proxy of the project",
	Long: "Adds an entry to deny in the project's ccodolo.toml and sends the new rules to each running proxy of the project.\n" +
		"New requests are refused at once. A connection that is already open to the host is closed where the proxy can,\n" +
		"and the command says what it could not close.",
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: cobra.NoFileCompletions,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runNetChange(cmd.Context(), cmd.OutOrStdout(), flagNetProject, args[0], true)
	},
}

var netStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the saved rules and what each running session has loaded",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runNetStatus(cmd.Context(), cmd.OutOrStdout(), flagNetProject)
	},
}

func init() {
	for _, c := range []*cobra.Command{netLogCmd, netAllowCmd, netDenyCmd, netStatusCmd} {
		c.Flags().StringVar(&flagNetProject, "project", "", "Project name (required)")
		_ = c.MarkFlagRequired("project")
		_ = c.RegisterFlagCompletionFunc("project", completeProjects)
		netCmd.AddCommand(c)
	}
	netLogCmd.Flags().BoolVar(&flagNetAll, "all", false, "Show every request and the lines of the sidecars, from every kept session")
	netLogCmd.Flags().BoolVar(&flagNetFollow, "follow", false, "Go on showing new lines until Ctrl+C")
	rootCmd.AddCommand(netCmd)
}

// netProject is a project as `net` sees it: both files, and the merge.
type netProject struct {
	name, path string
	global     *config.Config
	file       *config.ProjectFile
	merged     *config.Config
	rt         docker.Runtime
}

// openNetProject reads the project's two files, as a launch does, and stops when
// [network] is not on. It migrates and changes nothing.
func openNetProject(name string) (*netProject, error) {
	path, err := config.ProjectPath(name)
	if err != nil {
		return nil, fmt.Errorf("getting home directory: %w", err)
	}
	if !dirExists(path) {
		return nil, fmt.Errorf("project %q does not exist", name)
	}
	if !fileExists(config.ProjectConfigPath(path)) && fileExists(filepath.Join(path, "ccodolo.config")) {
		return nil, fmt.Errorf("project %q still has the old ccodolo.config; run `ccodolo --project %s` once to migrate it to ccodolo.toml", name, name)
	}
	global, err := config.LoadGlobalOnly()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	file, err := config.ReadProjectFile(path)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	p := &netProject{name: name, path: path, global: global, file: file}
	if err := p.remerge(); err != nil {
		return nil, err
	}
	return p, nil
}

// remerge makes merged from the two files as they are in memory, and checks it
// the way a launch does.
func (p *netProject) remerge() error {
	if err := config.ValidateNetworkFiles(p.global, p.file.Config); err != nil {
		return err
	}
	if err := config.ValidateGitFiles(p.global, p.file.Config); err != nil {
		return err
	}
	p.merged = config.Merge(p.global, p.file.Config)
	if p.merged.Agent == "" {
		p.merged.Agent = "claude"
	}
	if err := config.ValidateMerged(p.merged); err != nil {
		return err
	}
	rt, err := docker.ParseRuntime(p.merged.Runtime)
	if err != nil {
		return err
	}
	p.rt = rt
	return nil
}

func (p *netProject) requireNetwork() error {
	if !p.merged.NetworkEnabled() {
		return fmt.Errorf("[network] is not on for project %q, so there are no network rules to show or change. Set unknown in [network]: see docs/network.md", p.name)
	}
	return nil
}

func (p *netProject) logsDir() string { return filepath.Join(docker.SidecarDir(p.path), "logs") }

// policyFor is the policy that a launch of this project makes for agent. A
// session that was started with --agent has another agent than the file names,
// and its proxy says which.
func (p *netProject) policyFor(agent, focus string) (netpolicy.Policy, error) {
	c := *p.merged
	if agent != "" {
		c.Agent = agent
	}
	if focus != "" && c.Network != nil {
		// The session was started with --focus. The files do not hold that focus, and a
		// reload must not put the focus of the files in its place.
		n := *c.Network
		n.SessionFocus = focus
		c.Network = &n
	}
	plan, err := planNetwork(&c)
	if err != nil {
		return netpolicy.Policy{}, err
	}
	return plan.policy, nil
}

// proxySession is a running proxy of the project.
type proxySession struct {
	ID, Name string
}

// runningProxies lists the running proxies that belong to the project. The
// runtime lists them by their label (ccodolo.role=proxy), and they are the
// project's when their session has a directory in its logs: the launch makes
// that directory, and a sidecar has no label for the project.
func (p *netProject) runningProxies(ctx context.Context) ([]proxySession, error) {
	b := gitBackend(p.rt)
	refs, err := b.RunningSidecars(ctx, docker.RoleProxy)
	if err != nil {
		return nil, err
	}
	ours, err := logline.Sessions(p.logsDir())
	if err != nil {
		return nil, err
	}
	var out []proxySession
	for _, r := range refs {
		// The label says whose it is. A sidecar with none was started before the
		// label, and then the directory in the project's logs does.
		mine := r.Project == p.name
		if r.Project == "" {
			mine = slices.ContainsFunc(ours, func(s logline.Session) bool { return s.ID == r.ID })
		}
		if mine {
			out = append(out, proxySession{ID: r.ID, Name: r.Name})
		}
	}
	slices.SortFunc(out, func(a, b proxySession) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// isStarting reports whether an error is a proxy that has not been given its
// settings yet: a session that is still starting.
func isStarting(err error) bool {
	return err != nil && strings.Contains(err.Error(), proxywire.NotLoadedMessage)
}

// proxyStatus asks a proxy what it has loaded.
func proxyStatus(ctx context.Context, rt docker.Runtime, s proxySession) (proxywire.StatusReply, error) {
	var r proxywire.StatusReply
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := gitBackend(rt).SidecarStatus(ctx, s.Name, proxywire.BinaryPath)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return r, errors.New("the proxy's answer could not be read")
	}
	if r.Version != proxywire.Version {
		return r, fmt.Errorf("this proxy speaks interface version %d, and this ccodolo speaks %d", r.Version, proxywire.Version)
	}
	return r, nil
}

// proxyReload sends a proxy a policy to load. The policy goes on standard input.
func proxyReload(ctx context.Context, rt docker.Runtime, s proxySession, pol netpolicy.Policy) (proxywire.ReloadReply, error) {
	var reply proxywire.ReloadReply
	raw, err := pol.Marshal()
	if err != nil {
		return reply, err
	}
	doc, err := json.Marshal(proxywire.ReloadRequest{Kind: proxywire.KindReload, Version: proxywire.Version, Policy: raw})
	if err != nil {
		return reply, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := gitBackend(rt).Reload(ctx, s.Name, proxywire.BinaryPath, doc)
	if err != nil {
		return reply, err
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return reply, errors.New("the proxy's answer could not be read")
	}
	if reply.Version != proxywire.Version {
		return reply, fmt.Errorf("this proxy speaks interface version %d, and this ccodolo speaks %d", reply.Version, proxywire.Version)
	}
	return reply, nil
}

// --- allow and deny ---

// tcpMessage is what a tcp entry is told: net changes inspected web access only.
const tcpMessage = "ccodolo net changes inspected web access only (allow and deny). %s is a raw connection (tcp). " +
	"To change tcp, edit the tcp list in %s and start a new session: a running proxy keeps its listeners"

// allowCovers reports whether an entry of allow that is a wildcard or a preset
// names host. An exact entry is compared by the caller, which has its own message.
func allowCovers(e netpolicy.Entry, host string) bool {
	if e.Preset != "" {
		return slices.Contains(netpolicy.PresetHosts(e.Preset), host)
	}
	if !e.Pattern.Wildcard {
		return false
	}
	port := e.Pattern.Port
	if port == 0 {
		port = 443
	}
	return e.Pattern.Matches(host, port)
}

// netChangeVerdict is what the rules say about an entry before anything is written.
type netChangeVerdict struct {
	// Present is true when the list already has the entry. Nothing is written,
	// and a session that has not got it yet is reloaded.
	Present bool
}

// checkNetEntry applies the rules of the task to an entry of allow or deny, in
// the order they are said: the entry is valid; it is not a tcp entry; it is not in
// the other list; and a deny that would still win is not in the way.
func (p *netProject) checkNetEntry(entry string, deny bool) (canonical string, v netChangeVerdict, err error) {
	var e netpolicy.Entry
	if deny {
		e, err = netpolicy.ParseDeny(entry)
	} else {
		e, err = netpolicy.ParseAllow(entry)
	}
	cfgPath := config.ProjectConfigPath(p.path)
	n := p.merged.Network
	if err != nil {
		// A raw connection, such as an IP address and a port, is refused by allow
		// with a message that points to tcp. Say what to do instead.
		if t, terr := netpolicy.ParseTCP(entry); terr == nil {
			return "", v, fmt.Errorf(tcpMessage, t.String(), cfgPath)
		}
		return "", v, err
	}
	canonical = e.String()
	for _, s := range n.TCP {
		t, terr := netpolicy.ParseTCP(s)
		if terr != nil {
			continue
		}
		if !deny && e.Preset == "" && e.Pattern.Host == t.Host && (e.Pattern.Port == 0 || e.Pattern.Port == t.Port) && !e.Pattern.Wildcard {
			return "", v, fmt.Errorf(tcpMessage, t.String(), cfgPath)
		}
		// A wildcard or a preset that takes in the name of a tcp entry: the proxy
		// refuses a policy with a name in both (proxywire.CheckTCPNames), so it is
		// refused here, before the file is written, and not at the reload.
		if !deny && !t.IP && allowCovers(e, t.Host) {
			return "", v, fmt.Errorf("%s takes in %s, which is a raw connection (tcp) in %s. A name cannot be in both allow and tcp: the agent's DNS gives a tcp name a loopback address, so its web traffic would never reach the proxy. Allow the hosts you need by name, or take the entry out of tcp and start a new session", canonical, t.Host, cfgPath)
		}
		if deny && e.Preset == "" && e.Pattern.MatchesDeny(t.Host, t.Port) {
			return "", v, fmt.Errorf(tcpMessage, t.String()+" is covered by this deny entry, and it", cfgPath)
		}
	}

	list, other := n.Allow, n.Deny
	otherName := "deny"
	if deny {
		list, other = other, list
		otherName = "allow"
	}
	same := func(s string, parse func(string) (netpolicy.Entry, error)) bool {
		x, perr := parse(s)
		return perr == nil && x.String() == canonical
	}
	parseThis, parseOther := netpolicy.ParseAllow, netpolicy.ParseDeny
	if deny {
		parseThis, parseOther = netpolicy.ParseDeny, netpolicy.ParseAllow
	}
	for i, s := range other {
		if !same(s, parseOther) {
			continue
		}
		origin := p.merged.NetworkListOrigin(otherName, i)
		if !deny {
			// The same entry in deny: deny wins, whichever file it is in.
			return "", v, fmt.Errorf("%s is in deny (%s file), and deny always wins, so allowing it would change nothing. Remove it from deny in %s first, then run this again", canonical, origin, p.fileOf(origin))
		}
		if origin == config.OriginProject {
			// Both lists of one file would not load.
			return "", v, fmt.Errorf("%s is in allow in this project's file, and an entry cannot be in both lists of one file. Remove it from allow in %s first, then run this again", canonical, cfgPath)
		}
		// In allow of the global file only: deny in the project wins, and loads.
	}
	for _, s := range list {
		if same(s, parseThis) {
			return canonical, netChangeVerdict{Present: true}, nil
		}
	}
	if !deny {
		if msg := p.denyStillWins(e); msg != "" {
			return "", v, errors.New(msg)
		}
	}
	return canonical, v, nil
}

func (p *netProject) fileOf(o config.StepOrigin) string {
	if o == config.OriginGlobal {
		if g, err := config.GlobalConfigPath(); err == nil {
			return g
		}
		return "the global ccodolo.toml"
	}
	return config.ProjectConfigPath(p.path)
}

// denyStillWins is the message for an allow entry that a deny entry covers, or
// "" when none does. It builds the policy with the entry added, and sees whether
// the rule survives: a deny that covers an entry removes it from the policy.
func (p *netProject) denyStillWins(e netpolicy.Entry) string {
	c := *p.merged
	nw := *c.Network
	nw.Allow = append(slices.Clone(nw.Allow), e.String())
	c.Network = &nw
	plan, err := planNetwork(&c)
	if err != nil {
		// The entry makes a set of rules that a launch would refuse (a port that the proxy
		// uses, say). That is not "nothing covers it", and it must not pass as one: the rules
		// would be saved and every launch after would stop.
		return fmt.Sprintf("with %s added, the rules could not be used: %v. Nothing was changed", e.String(), err)
	}
	if ruleSurvives(&plan.policy, e) {
		return ""
	}
	for i, s := range p.merged.Network.Deny {
		d, derr := netpolicy.ParseDeny(s)
		if derr != nil {
			continue
		}
		if e.Preset == "" && d.Preset == "" && d.Pattern.Covers(e.Pattern) {
			origin := p.merged.NetworkListOrigin("deny", i)
			return fmt.Sprintf("%s is covered by %q in deny (%s file), and deny always wins, so allowing it would change nothing. Remove or narrow that entry in %s first, then run this again",
				e.String(), s, origin, p.fileOf(origin))
		}
	}
	return fmt.Sprintf("an entry of deny covers %s, and deny always wins, so allowing it would change nothing. Look at deny in your ccodolo.toml files (`ccodolo dump --project %s` shows where each entry came from)", e.String(), p.name)
}

// ruleSurvives reports whether the policy's allow has a rule that the entry made:
// a pattern, or a member of a preset.
func ruleSurvives(pol *netpolicy.Policy, e netpolicy.Entry) bool {
	for _, r := range pol.Allow {
		if e.Preset != "" {
			if slices.Contains(r.Reasons, "@"+e.Preset) {
				return true
			}
			continue
		}
		if r.Host == e.Pattern.Host && r.Wildcard == e.Pattern.Wildcard && r.Port == e.Pattern.Port && slices.Contains(r.Reasons, netpolicy.ReasonAllow) {
			return true
		}
	}
	return false
}

// runNetChange is `net allow` and `net deny`. It checks the entry, changes the
// project's ccodolo.toml, and sends the new rules to each running proxy of the
// project. It prints what it did, and returns an error when a step failed or a
// session was not reloaded.
func runNetChange(ctx context.Context, w io.Writer, name, entry string, deny bool) error {
	p, err := openNetProject(name)
	if err != nil {
		return err
	}
	if err := p.requireNetwork(); err != nil {
		return err
	}
	verb, list := "Allowed", "allow"
	if deny {
		verb, list = "Denied", "deny"
	}
	canonical, v, err := p.checkNetEntry(entry, deny)
	if err != nil {
		return err
	}
	// The policy a launch would make, with the entry in it. Built before the
	// file is written, so an entry that the proxy's load would refuse changes
	// nothing.
	if !v.Present {
		nw := p.file.Config.Network
		if nw == nil {
			nw = &config.NetworkConfig{}
			p.file.Config.Network = nw
		}
		if deny {
			nw.Deny = append(nw.Deny, canonical)
		} else {
			nw.Allow = append(nw.Allow, canonical)
		}
		if err := p.remerge(); err != nil {
			return fmt.Errorf("adding %s to %s would make %s invalid, so nothing was changed: %w", canonical, list, config.ProjectConfigPath(p.path), err)
		}
		if _, err := p.policyFor("", ""); err != nil {
			return fmt.Errorf("adding %s to %s would be refused at the next launch, so nothing was changed: %w", canonical, list, err)
		}
		if err := p.file.Save(); err != nil {
			if errors.Is(err, config.ErrChangedSinceRead) {
				return fmt.Errorf("%s changed while this command ran, so nothing was written. Run it again", config.ProjectConfigPath(p.path))
			}
			return err
		}
		_, _ = fmt.Fprintf(w, "%s %s: added to %s in %s.\n", verb, canonical, list, config.ProjectConfigPath(p.path))
		_, _ = fmt.Fprintln(w, "The file is rewritten the way --reconfigure writes it: comments and the order of keys are not kept, and every key is.")
	} else {
		_, _ = fmt.Fprintf(w, "%s is already in %s.\n", canonical, list)
	}

	proxies, err := p.runningProxies(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(w, "Could not look for running sessions: %v\n", err)
		return errors.New("the file is as shown above, but no running session was reloaded, because they could not be found. Run `ccodolo net status` when the runtime answers")
	}
	if len(proxies) == 0 {
		if v.Present {
			_, _ = fmt.Fprintln(w, "No session of this project is running, and nothing was changed.")
		} else {
			_, _ = fmt.Fprintf(w, "No session of project %s is running, so nothing was reloaded. The change applies to the next session.\n", name)
		}
		return nil
	}
	return p.reloadAll(ctx, w, proxies, canonical, deny, v.Present)
}

// reloadAll sends each running proxy the rules that the file now makes. With
// onlyBehind it skips a proxy that has them already.
func (p *netProject) reloadAll(ctx context.Context, w io.Writer, proxies []proxySession, entry string, deny, onlyBehind bool) error {
	var failed []string
	for _, s := range proxies {
		st, serr := proxyStatus(ctx, p.rt, s)
		if serr != nil {
			// Without its agent the rules cannot be built for it, and the wrong
			// ones must not be sent.
			if isStarting(serr) {
				_, _ = fmt.Fprintf(w, "Session %s is still starting: its proxy has not been given its settings yet. It was not reloaded, and it will start with the rules of the file if it started after the change. Run the command again once it is up.\n", s.ID)
			} else {
				_, _ = fmt.Fprintf(w, "Session %s was not reloaded: its proxy did not say which agent it is for (%s), and the rules depend on it.\n", s.ID, oneLine(serr.Error()))
			}
			failed = append(failed, s.ID)
			continue
		}
		pol, err := p.policyFor(st.Agent, st.SessionFocus)
		if err != nil {
			failed = append(failed, s.ID)
			_, _ = fmt.Fprintf(w, "Session %s: the rules could not be built: %v\n", s.ID, err)
			continue
		}
		if onlyBehind && st.Policy == pol.Digest() {
			_, _ = fmt.Fprintf(w, "Session %s already has these rules.\n", s.ID)
			continue
		}
		reply, err := proxyReload(ctx, p.rt, s, pol)
		if err != nil {
			failed = append(failed, s.ID)
			_, _ = fmt.Fprintf(w, "Session %s: the reload failed: %s\n", s.ID, oneLine(err.Error()))
			_, _ = fmt.Fprintf(w, "  The file changed and session %s did not: it keeps the rules it had. A new session uses the new rules.\n", s.ID)
			continue
		}
		_, _ = fmt.Fprintf(w, "Session %s: reloaded.\n", s.ID)
		for _, l := range reloadLines(entry, deny, reply) {
			_, _ = fmt.Fprintln(w, "  "+l)
		}
		for _, warn := range reply.Warnings {
			_, _ = fmt.Fprintln(w, "  Warning: "+oneLine(warn))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d sessions were not reloaded: %s", len(failed), len(proxies), strings.Join(failed, ", "))
	}
	return nil
}

// reloadLines says what a reload did to open connections, and never more than
// it knows. After a deny, a stream, a WebSocket or a pooled connection that was
// open can outlast the rule, so each line says whether it was closed.
func reloadLines(entry string, deny bool, r proxywire.ReloadReply) []string {
	var out []string
	if deny {
		out = append(out, "New requests to "+entry+" are refused now.")
	} else {
		out = append(out, "New requests to "+entry+" are decided by the new rules now.")
	}
	c := r.Connections
	if c == nil {
		if deny {
			out = append(out, "This proxy does not say what became of connections that were open, so a stream or a WebSocket to "+entry+
				" may stay open until it ends or the session restarts.")
		}
		return out
	}
	if len(c.Closed) > 0 {
		var parts []string
		total := 0
		for i, h := range c.Closed {
			total += h.Connections
			if i < 5 {
				parts = append(parts, fmt.Sprintf("%s:%d (%d)", logline.Clean(h.Host, 253), h.Port, h.Connections))
			}
		}
		more := ""
		if len(c.Closed) > 5 {
			more = fmt.Sprintf(" and %d more hosts", len(c.Closed)-5)
		}
		out = append(out, fmt.Sprintf("Closed %d open %s: %s%s.", total, plural(total, "connection", "connections"), strings.Join(parts, ", "), more))
	} else if deny && c.Unmatched == 0 {
		out = append(out, "No open connection to a host that this rule refuses was found.")
	}
	if deny && c.Unmatched > 0 {
		out = append(out, fmt.Sprintf("%d open %s could not be matched to a host, so %s left alone. Any of them may be to %s: it stays open until it ends or the session restarts.",
			c.Unmatched, plural(c.Unmatched, "connection", "connections"), plural(c.Unmatched, "it was", "they were"), entry))
	}
	return out
}

// oneLine puts a message on one line and cleans it: it can hold text that the
// sidecar's program printed.
func oneLine(s string) string {
	return logline.Clean(strings.Join(strings.Fields(s), " "), 400)
}
