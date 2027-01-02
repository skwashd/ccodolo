// Package extensions turns the mcp, plugins and account_connectors settings
// into what each agent understands: edits to the agent's own config file in
// the project directory, launch arguments and environment variables.
//
// Plan works out all of it and changes nothing. Apply writes the files, after
// the image has been built. Neither is given a variable's value: names only,
// so no value can reach a file, an argument or an error message. CCoDoLo
// never edits a file in the repository.
package extensions

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/fsutil"
	"github.com/skwashd/ccodolo/internal/gitenv"
)

// Launch is everything one launch needs beyond the project's own config.
type Launch struct {
	// Args go to the front of the user's arguments after the agent's
	// entrypoint.
	Args []string
	// Env is added to the container's environment. Values are literals
	// ccodolo chose; they never come from the host or from a secret.
	Env map[string]string
	// Changes are the files whose parsed content differs from what the
	// config asks for, as Plan found them. They are for reporting and
	// tests: Apply does not write them as they are, see Edits.
	Changes []FileChange
	// Edits are every edit Plan ran, also those that found the file as it
	// should be. Apply runs each one again on the file as it is then, because
	// a running session may have changed the file since Plan read it, in the
	// minutes an image build takes.
	Edits []func() (*FileChange, error)
	// Mounts are extra bind mounts (a covered repository file).
	Mounts []config.Volume
	// Files are written by Apply with no backup: their content never changes
	// (the empty server list and git attributes of a covered file).
	Files []StaticFile

	// Notices and Warnings are for the user; the launch continues. Notices
	// are neutral facts, warnings call for attention.
	Notices  []string
	Warnings []string

	// NeedVars are the container variables the selected servers read: the
	// names in env_vars, env_headers and bearer_token_env.
	NeedVars []string
	// Reserved are variable names, and ReservedPrefixes name prefixes, that
	// ccodolo itself sets in the container beyond Env. A secret or
	// passthrough_vars entry with one of them is an error.
	Reserved         []string
	ReservedPrefixes []string
	// OwnFlags are flags the Args above set. A user passing one of them
	// after -- would silently replace ccodolo's, so it is an error.
	OwnFlags []string
	// GitEntries are the git settings behind the GIT_CONFIG_* variables in Env
	// (a covered repository file). SetGitSettings builds one list from them
	// and the identity and signing settings.
	GitEntries []gitenv.Entry
	// Appended are Env names whose value builds on the [environment] entry
	// of the same name, so that entry is not a clash.
	Appended []string

	// Out receives the lines Apply prints. Nil means standard error.
	Out io.Writer
}

// FileChange is one file Apply will write.
type FileChange struct {
	Path string
	Data []byte
	// Exists is true when Path exists now, so Apply makes a backup first.
	Exists bool
	// Removed are the servers in the managed section of the old file that the
	// new one drops.
	Removed []string
}

// editFunc changes the parsed document of a file and returns the servers it
// removed.
type editFunc = func(doc map[string]any) (removed []string, err error)

// planEdit runs one edit now, to report its error before the build and to
// record its change, and keeps it for Apply to run again.
func (l *Launch) planEdit(run func() (*FileChange, error)) error {
	ch, err := run()
	if err != nil {
		return err
	}
	l.Edits = append(l.Edits, run)
	if ch != nil {
		l.Changes = append(l.Changes, *ch)
	}
	return nil
}

func (l *Launch) planJSON(path string, edit editFunc) error {
	return l.planEdit(func() (*FileChange, error) { return editJSON(path, edit) })
}

func (l *Launch) planJSONC(path string, edit editFunc) error {
	return l.planEdit(func() (*FileChange, error) { return editJSONC(path, edit) })
}

func (l *Launch) planTOML(path string, edit editFunc) error {
	return l.planEdit(func() (*FileChange, error) { return editTOML(path, edit) })
}

// planner builds the Launch for one agent.
type planner func(in *input) (Launch, error)

// input is what every planner reads.
type input struct {
	cfg         *config.Config
	projectPath string
	workdir     string
}

// planners lists the agents that render mcp and plugins. An agent that cannot
// enforce a key stops the launch from its own planner.
var planners = map[agent.Agent]planner{
	agent.Claude:      planClaude,
	agent.Codex:       planCodex,
	agent.Copilot:     planCopilot,
	agent.OpenCode:    planOpenCode,
	agent.Kiro:        planKiro,
	agent.Antigravity: planAntigravity,
}

// Plan reads the config and the agent's files and returns the launch, or an
// error that stops it. It changes nothing on disk, reads no environment
// variable and sees variable names only. Call it after the last config.Save:
// the Env and Mounts it returns must never reach ccodolo.toml.
func Plan(a agent.Agent, cfg *config.Config, projectPath, workdir string) (Launch, error) {
	if err := config.ValidateMerged(cfg); err != nil {
		return Launch{}, err
	}
	in := &input{cfg: cfg, projectPath: projectPath, workdir: workdir}
	p, ok := planners[a]
	if !ok {
		// An agent with no planner launches as before, unless a key asks for
		// something it cannot enforce.
		switch {
		case cfg.MCP != nil:
			return Launch{}, fmt.Errorf("%s cannot enforce mcp. Remove mcp from ccodolo.toml, or use an agent that supports it", a)
		case cfg.Plugins != nil:
			return Launch{}, fmt.Errorf("%s cannot enforce plugins. Remove plugins from ccodolo.toml, or use an agent that supports it", a)
		}
		return Launch{NeedVars: neededVars(cfg)}, nil
	}
	l, err := p(in)
	if err != nil {
		return Launch{}, err
	}
	l.NeedVars = neededVars(cfg)
	return l, nil
}

// namedConnectors reports whether account_connectors is a non-empty list.
func namedConnectors(cfg *config.Config) bool {
	return cfg.AccountConnectors.IsList() && len(cfg.AccountConnectors.Names) > 0
}

// connectorsOn reports whether account_connectors = true.
func connectorsOn(cfg *config.Config) bool {
	return cfg.AccountConnectors.IsAll()
}

// selectedServers returns the servers `mcp` picks, in order, skipping the
// reserved github-mcp-server, which has no definition.
func selectedServers(cfg *config.Config) []string {
	var names []string
	for _, n := range cfg.MCP {
		if n != config.GitHubMCPServer {
			names = append(names, n)
		}
	}
	return names
}

// neededVars returns the variable names the selected servers read, sorted.
func neededVars(cfg *config.Config) []string {
	set := make(map[string]bool)
	for _, n := range selectedServers(cfg) {
		s := cfg.MCPServers[n]
		for _, v := range s.EnvVars {
			set[v] = true
		}
		for _, v := range s.EnvHeaders {
			set[v] = true
		}
		if s.BearerTokenEnv != "" {
			set[s.BearerTokenEnv] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(set))
}

// CheckUserArgs errors when the user's arguments after -- contain a flag the
// launch sets itself and that takes one value, since the last one would
// silently replace ccodolo's.
func (l Launch) CheckUserArgs(userArgs []string) error {
	for _, a := range userArgs {
		for _, f := range l.OwnFlags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return fmt.Errorf("%s after -- would replace the one ccodolo sets for mcp, plugins or account_connectors; remove it from the arguments, or change those settings in ccodolo.toml", f)
			}
		}
	}
	return nil
}

// CheckVars runs once secrets are fetched, and compares names only. It errors
// when a secret, a passthrough_vars entry or an [environment] key has a name
// ccodolo itself sets for this launch. It returns a warning for each variable
// the selected servers read that the container will not get: not in
// [environment], not set on the host for passthrough_vars, and not fetched.
// hostSet reports whether the host has a non-empty value for a name.
func (l Launch) CheckVars(cfg *config.Config, secretNames []string, hostSet func(string) bool) ([]string, error) {
	ours := make(map[string]bool)
	for k := range l.Env {
		ours[k] = true
	}
	for _, k := range l.Reserved {
		ours[k] = true
	}
	clash := func(name string) bool {
		return ours[name] || slices.ContainsFunc(l.ReservedPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
	}

	var problems []string
	for _, n := range secretNames {
		if clash(n) {
			problems = append(problems, fmt.Sprintf("secret %q: ccodolo sets this variable itself for mcp, plugins or account_connectors", n))
		}
	}
	for _, n := range cfg.PassthroughVars {
		if clash(n) {
			problems = append(problems, fmt.Sprintf("passthrough_vars entry %q: ccodolo sets this variable itself for mcp, plugins or account_connectors", n))
		}
	}
	for _, n := range slices.Sorted(maps.Keys(cfg.Environment)) {
		if ours[n] && !slices.Contains(l.Appended, n) {
			problems = append(problems, fmt.Sprintf("[environment] key %q: ccodolo sets this variable itself for mcp, plugins or account_connectors", n))
		}
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "\n"))
	}

	var warnings []string
	for _, n := range l.NeedVars {
		if v, ok := cfg.Environment[n]; ok && v != "" {
			continue
		}
		if slices.Contains(cfg.PassthroughVars, n) && hostSet(n) {
			continue
		}
		if slices.Contains(secretNames, n) {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("an MCP server reads %s, which will not reach the container: add it to passthrough_vars, [secrets] or [environment]", n))
	}
	return warnings, nil
}

// Configure returns a copy of cfg with the launch's Env and Mounts added, for
// the container run. cfg itself is left alone so they are never saved.
func (l Launch) Configure(cfg *config.Config) *config.Config {
	c := *cfg
	if len(l.Env) > 0 {
		c.Environment = maps.Clone(cfg.Environment)
		if c.Environment == nil {
			c.Environment = make(map[string]string)
		}
		maps.Copy(c.Environment, l.Env)
	}
	if len(l.Mounts) > 0 {
		c.Volumes = append(slices.Clone(cfg.Volumes), l.Mounts...)
	}
	return &c
}

// Apply runs every edit again on the file as it is now and writes each
// change, backing up an existing file first (see fsutil.BackupAndReplace),
// and prints one line per file. Call it as late as possible: after the image
// build and the secrets fetch. A file that was fine at Plan may have changed
// since, and a running agent may have added keys: the edit starts from what
// is there now, so those keys stay, and a file that already holds what the
// config asks for is not written. When a file no longer parses, Apply
// returns the error and writes nothing.
func (l Launch) Apply(now time.Time) error {
	out := l.Out
	if out == nil {
		out = os.Stderr
	}
	var changes []FileChange
	for _, run := range l.Edits {
		c, err := run()
		if err != nil {
			return err
		}
		if c != nil {
			changes = append(changes, *c)
		}
	}
	if err := writeStatic(l.Files); err != nil {
		return err
	}
	for _, c := range changes {
		backup, err := fsutil.BackupAndReplace(c.Path, c.Data, 0o644, now)
		if err != nil {
			return fmt.Errorf("updating %s: %w", c.Path, err)
		}
		verb := "created"
		if backup != "" {
			verb = "updated"
		}
		line := fmt.Sprintf("ccodolo: %s %s", verb, c.Path)
		if backup != "" {
			line += " (backup: " + backup + ")"
		}
		if len(c.Removed) > 0 {
			line += "; removed servers: " + strings.Join(c.Removed, ", ")
		}
		_, _ = fmt.Fprintln(out, line)
	}
	return nil
}

// SetGitSettings adds the git identity and signing settings to the launch,
// and rebuilds the GIT_CONFIG_* variables as one list: the entries that cover
// a repository file first, then these, after any count that [environment]
// sets. A second set of variables with its own count would make git read one
// set and drop the other, with no error. environment is the config's
// [environment] table.
func (l *Launch) SetGitSettings(environment map[string]string, s gitenv.Settings) error {
	env, err := gitenv.Env(environment, l.GitEntries, &s)
	if err != nil {
		return err
	}
	for k := range l.Env {
		if gitenv.IsOurs(k) {
			delete(l.Env, k)
		}
	}
	if l.Env == nil {
		l.Env = make(map[string]string)
	}
	maps.Copy(l.Env, env)
	if !slices.Contains(l.Appended, gitenv.CountVar) {
		l.Appended = append(l.Appended, gitenv.CountVar)
	}
	if !slices.Contains(l.ReservedPrefixes, gitenv.Prefix) {
		l.ReservedPrefixes = append(l.ReservedPrefixes, gitenv.Prefix)
	}
	return nil
}
