package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/dashboard"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/extensions"
	"github.com/skwashd/ccodolo/internal/project"
	"github.com/skwashd/ccodolo/internal/secrets"
	"github.com/skwashd/ccodolo/internal/tool"
)

// errAborted is returned when the user declines to apply changes.
var errAborted = errors.New("aborted")

var (
	flagProject     string
	flagWorkdir     string
	flagAgent       string
	flagTools       string
	flagCreateNew   bool
	flagExec        bool
	flagRebuild     bool
	flagBuildOnly   bool
	flagReconfigure bool
	flagDashboard   bool
	flagSecrets     []string
	flagNoSecrets   bool
	flagFocus       string
	flagMCPs        string
	flagConnectors  string
)

// runRoot reaches the container runtime and the secrets providers only
// through these, so tests can check what a launch would do, and in what
// order, without docker or a provider.
var (
	dockerExec     = docker.Exec
	dockerBuild    = docker.Build
	dockerRun      = docker.Run
	secretsLookup  = secrets.Lookup
	secretsResolve = secrets.Resolve
	listSessions   = func(ctx context.Context, rt docker.Runtime) ([]docker.Session, error) {
		return docker.NewLister(rt).List(ctx)
	}
)

// sessionListTimeout bounds the look for a running session of the project.
const sessionListTimeout = 5 * time.Second

// secretsFetchTimeout bounds the whole fetch. It is long enough to answer
// an approval prompt (Touch ID, a password) from the provider's app.
const secretsFetchTimeout = 2 * time.Minute

var rootCmd = &cobra.Command{
	Use:   "ccodolo",
	Short: "Multi-agent coding environment in Docker",
	Long:  "CCoDoLo launches sandboxed Docker containers for AI coding assistants with isolated project environments.",
	// Accept arbitrary args after --.
	Args:               cobra.ArbitraryArgs,
	DisableFlagParsing: false,
	SilenceUsage:       true,
	RunE:               runRoot,
}

func init() {
	rootCmd.Flags().StringVar(&flagProject, "project", "", "Project name (required)")
	rootCmd.Flags().StringVar(&flagWorkdir, "workdir", "", "Working directory (default: current directory)")
	rootCmd.Flags().StringVar(&flagAgent, "agent", "", "Agent to use: antigravity, claude, codex, copilot, kiro, opencode")
	rootCmd.Flags().StringVar(&flagTools, "tools", "", "Comma-separated list of dev tools to install")
	rootCmd.Flags().BoolVar(&flagCreateNew, "create-new", false, "Create new project without confirmation prompt")
	rootCmd.Flags().BoolVar(&flagExec, "exec", false, "Attach to existing container instead of creating new one")
	rootCmd.Flags().BoolVar(&flagRebuild, "rebuild", false, "Force image rebuild")
	rootCmd.Flags().BoolVar(&flagBuildOnly, "build-only", false, "Build the image but don't launch a container")
	rootCmd.Flags().BoolVar(&flagReconfigure, "reconfigure", false, "Update agent, tools, MCP servers and account connectors for an existing project")
	rootCmd.Flags().StringVar(&flagMCPs, "mcps", "", "Comma-separated MCP servers to load, saved as the project's mcp; servers must be defined under [mcp_servers]. Empty means none. For a new project or with --reconfigure")
	rootCmd.Flags().StringVar(&flagConnectors, "connectors", "", "Comma-separated account connectors to turn on, saved as the project's account_connectors; names may contain spaces. Empty means none. For a new project or with --reconfigure")
	rootCmd.Flags().StringArrayVar(&flagSecrets, "secrets", nil, "Secrets source as <provider>:<ref>, for this run only; repeatable. Replaces [secrets] from config")
	rootCmd.Flags().BoolVar(&flagNoSecrets, "no-secrets", false, "Skip the secrets sources in config for this run")
	rootCmd.Flags().StringVar(&flagFocus, "focus", "", "What this session is for, in a sentence or two, for this run only. The judge of [network] compares each request with it, in place of focus in config")
	// Deprecated in favour of the dashboard subcommand; hidden from help but
	// still accepted so existing scripts and aliases keep working.
	rootCmd.Flags().BoolVar(&flagDashboard, "dashboard", false, "Deprecated: use `ccodolo dashboard`")
	_ = rootCmd.Flags().MarkHidden("dashboard")

	// --project is required except with --dashboard, so runRoot checks it
	// rather than cobra.MarkFlagRequired.
	for _, other := range []string{"project", "exec", "reconfigure", "build-only", "create-new", "secrets", "no-secrets"} {
		rootCmd.MarkFlagsMutuallyExclusive("dashboard", other)
	}
	_ = rootCmd.RegisterFlagCompletionFunc("project", completeProjects)
	_ = rootCmd.RegisterFlagCompletionFunc("agent", cobra.FixedCompletions(agent.AllNames(), cobra.ShellCompDirectiveNoFileComp))

	rootCmd.AddCommand(versionCmd)
}

// Execute runs the root command.
func Execute() error {
	return rootCmd.Execute()
}

func runRoot(cmd *cobra.Command, args []string) error {
	if flagDashboard {
		warnDashboardFlagDeprecated(cmd.ErrOrStderr())
		return dashboard.Run()
	}
	if flagProject == "" {
		return errors.New(`required flag(s) "project" not set`)
	}

	// Validate flag combinations.
	if flagReconfigure {
		if flagCreateNew {
			return fmt.Errorf("--reconfigure and --create-new are mutually exclusive")
		}
		if flagExec {
			return fmt.Errorf("--reconfigure and --exec are mutually exclusive")
		}
		if flagBuildOnly {
			return fmt.Errorf("--reconfigure and --build-only are mutually exclusive")
		}
	}

	// --mcps and --connectors save to the project file, so they need a run
	// that can write it.
	ef := readExtFlags(cmd)
	if ef.any() {
		switch {
		case flagExec:
			return fmt.Errorf("%s cannot be used with --exec: it saves a setting of the project, and --exec only attaches to a running container", ef.given())
		case flagBuildOnly:
			return fmt.Errorf("%s cannot be used with --build-only: it saves a setting of the project, and --build-only only builds the image", ef.given())
		}
	}

	// Secrets are set when a container starts, so --secrets only makes
	// sense on a run that starts one. Parsing the specs here means a typo
	// fails before anything is created or built; it does not touch a
	// provider.
	var flagSources []secrets.Source
	if len(flagSecrets) > 0 {
		switch {
		case flagNoSecrets:
			return fmt.Errorf("--secrets and --no-secrets are mutually exclusive")
		case flagExec:
			return fmt.Errorf("--secrets cannot be used with --exec: secrets are set when the container starts; --exec attaches to a running one")
		case flagBuildOnly:
			return fmt.Errorf("--secrets cannot be used with --build-only: secrets are set when the container starts, and are not available during the image build")
		}
		var err error
		flagSources, err = secrets.ParseSpecs(flagSecrets)
		if err != nil {
			return err
		}
	}

	// --build-only never prompts or launches a container, so it needs no
	// console.
	if !flagBuildOnly {
		warnIfMinTTY()
	}

	// Resolve project path.
	projectPath, err := config.ProjectPath(flagProject)
	if err != nil {
		return fmt.Errorf("getting home directory: %w", err)
	}

	// Resolve workdir.
	workdir := flagWorkdir
	if workdir == "" {
		workdir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("getting current directory: %w", err)
		}
	}

	// Check if project exists (for new-project detection).
	projectExists := dirExists(projectPath)
	if ef.any() && projectExists && !flagReconfigure {
		return fmt.Errorf("%s cannot change the existing project %q without --reconfigure: add --reconfigure", ef.given(), flagProject)
	}

	// Load config: global merged with project (with migration).
	cfg, err := config.Load(projectPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// Work out the secrets sources and check that this build has each
	// provider, so a default build asked to launch with secrets fails
	// before a project is created or an image is built. Nothing is fetched
	// yet, and neither project creation nor --reconfigure changes [secrets].
	// --exec and --build-only skip this: neither launches a container, so a
	// default build can still use a config that has [secrets].
	var secretSources []secrets.Source
	if !flagExec && !flagBuildOnly {
		secretSources, err = launchSecretSources(cfg, flagSources)
		if err != nil {
			return err
		}
	}

	// CLI --agent overrides config.
	if flagAgent != "" {
		if !agent.Valid(flagAgent) {
			return fmt.Errorf("invalid agent %q, must be one of: %v", flagAgent, agent.AllNames())
		}
		cfg.Agent = flagAgent
	}

	// Default agent to claude.
	if cfg.Agent == "" {
		cfg.Agent = "claude"
	}

	// A new project's --mcps and --connectors are checked before anything is
	// created or asked.
	if !projectExists && !flagReconfigure && ef.any() {
		global, err := config.LoadGlobalOnly()
		if err != nil {
			return fmt.Errorf("loading global config: %w", err)
		}
		if err := dryRunExtFlags(global, cfg.Agent, ef); err != nil {
			return err
		}
	}

	// Handle --reconfigure mode.
	if flagReconfigure {
		if !projectExists {
			return fmt.Errorf("project %q does not exist; use --create-new to create it", flagProject)
		}
		if err := runReconfigure(projectPath, cfg, ef); err != nil {
			if errors.Is(err, errAborted) {
				return nil
			}
			return err
		}
		// Reload merged config so the build/run uses the updated settings.
		cfg, err = config.Load(projectPath)
		if err != nil {
			return fmt.Errorf("reloading config: %w", err)
		}
		if cfg.Agent == "" {
			cfg.Agent = "claude"
		}
	}

	// Create project directory if needed.
	if !projectExists {
		if !flagCreateNew {
			fmt.Fprintf(os.Stderr, "Project directory does not exist. Create new project '%s'? (y/n) ", flagProject)
			var answer string
			_, _ = fmt.Scanln(&answer)
			answer = strings.ToLower(strings.TrimSpace(answer))
			if answer != "y" && answer != "yes" {
				fmt.Fprintln(os.Stderr, "Aborted.")
				return nil
			}
		}

		fmt.Fprintf(os.Stderr, "Creating project directory at %s\n", projectPath)
		if err := os.MkdirAll(projectPath, 0o755); err != nil {
			return fmt.Errorf("creating project directory: %w", err)
		}

		// Copy template.
		if err := project.CopyTemplate(projectPath); err != nil {
			return fmt.Errorf("copying template: %w", err)
		}

		// Tool selection for new projects. A new project has no config
		// file yet, so every tool in cfg so far came from the global config.
		inheritedTools := maps.Clone(cfg.Tools)
		toolScreen := flagTools == "" && isInteractive()
		if flagTools != "" {
			tools, err := parseToolFlag(flagTools)
			if err != nil {
				return err
			}
			cfg.SetTools(tools)
		} else if toolScreen {
			// Launch interactive TUI for tool selection.
			selected, err := toolTUI(cfg)
			if err != nil {
				return fmt.Errorf("tool selection: %w", err)
			}
			cfg.SetTools(selected)
		}

		// Save only what belongs to the project. cfg is merged with the
		// global config, and saving it whole would copy global settings
		// into the project file: build steps would then run twice, and
		// [secrets], volumes and the rest would stop following later
		// changes to the global file.
		newCfg := newProjectConfig(cfg, inheritedTools)

		// mcp and account_connectors: the flags, then the screens for the
		// keys without a flag, which follow the tools screen.
		global, err := config.LoadGlobalOnly()
		if err != nil {
			return fmt.Errorf("loading global config: %w", err)
		}
		if err := runExtSetup(extSetup{
			// The screen follows the tools screen, and only when no flag
			// names a key it would change.
			flags: ef, screens: toolScreen && !ef.any(), isNew: true,
			project: flagProject, projectPath: projectPath,
			global: global, projectCfg: newCfg,
		}); err != nil {
			if errors.Is(err, errAborted) {
				// Nothing is deleted: the directory stays, as it does when
				// the tools screen is aborted, with no ccodolo.toml in it.
				fmt.Fprintf(os.Stderr, "Aborted. No config was saved in %s.\n", projectPath)
				return nil
			}
			return err
		}

		if err := config.Save(newCfg, config.ProjectConfigPath(projectPath)); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}
		if newCfg.MCP != nil || newCfg.AccountConnectors != nil || len(newCfg.MCPServers) > 0 {
			// The merged config the launch uses must have the new keys.
			cfg, err = config.Load(projectPath)
			if err != nil {
				return fmt.Errorf("reloading config: %w", err)
			}
			if cfg.Agent == "" {
				cfg.Agent = "claude"
			}
		}
	}

	// Get agent metadata for directory setup.
	a, err := agent.Parse(cfg.Agent)
	if err != nil {
		return err
	}
	meta, err := agent.Get(a)
	if err != nil {
		return err
	}

	// Ensure project directories exist.
	if err := project.EnsureDirs(projectPath, meta.ConfigDir, meta.LaunchDirs()...); err != nil {
		return fmt.Errorf("setting up project directories: %w", err)
	}

	// Agent-specific setup.
	switch a {
	case agent.Antigravity:
		if err := project.SetupAntigravity(projectPath); err != nil {
			return fmt.Errorf("configuring antigravity: %w", err)
		}
	case agent.Copilot:
		if err := project.SetupCopilot(projectPath, flagProject); err != nil {
			return fmt.Errorf("configuring copilot: %w", err)
		}
	case agent.Kiro:
		if err := project.SetupKiro(projectPath); err != nil {
			return fmt.Errorf("configuring kiro: %w", err)
		}
	}

	// Validate workdir exists.
	if !dirExists(workdir) {
		return fmt.Errorf("--workdir doesn't exist: %s", workdir)
	}

	// Validate config. ValidateMerged also checks that mcp names defined
	// servers, so --exec and --build-only validate mcp and plugins too.
	if err := config.ValidateMerged(cfg); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	// Resolve the container runtime and hard-fail early on unsupported
	// hosts. Kept out of config.Validate so a config with runtime = "apple"
	// still parses and validates on any platform (e.g. Linux CI).
	rt, err := docker.ParseRuntime(cfg.Runtime)
	if err != nil {
		return err
	}
	if err := rt.CheckHost(); err != nil {
		return err
	}

	// --focus is the focus of this run, for the judge. The proxy is given it when the
	// session starts, so it means nothing on a run that starts none.
	if flagFocus != "" {
		switch {
		case flagExec:
			return fmt.Errorf("--focus cannot be used with --exec: the focus is set when the session starts; --exec attaches to a running one")
		case flagBuildOnly:
			return fmt.Errorf("--focus cannot be used with --build-only: the focus is set when the session starts, and a build has none")
		}
		if err := cfg.ApplyFocus(flagFocus); err != nil {
			return err
		}
	}

	// Handle --exec mode. [secrets] from config is ignored: the running
	// container already has the values it was started with.
	if flagExec {
		return dockerExec(rt, flagProject, workdir)
	}

	// A launch that [network] would change stops here, before anything is
	// planned or built. --build-only starts no container, so it is not
	// stopped. With both sections on, this stop is the one the user sees.
	if !flagBuildOnly {
		if err := checkNetworkReady(cfg, rt); err != nil {
			return err
		}
		// What the proxy's load would refuse, and the host can know now.
		if err := checkNetworkLoad(cfg); err != nil {
			return err
		}
		// What can be checked about [git] without a container, before the
		// build: the host key of each host, whether this build can read the
		// key, a variable that ccodolo owns, and an address that the gateway
		// would refuse.
		if err := checkGitHostKeys(cfg); err != nil {
			return err
		}
		if err := checkGitKeyBuild(cfg); err != nil {
			return err
		}
		if err := checkGitReservedNames(cfg, nil); err != nil {
			return err
		}
		if err := checkNetworkReservedNames(cfg, nil); err != nil {
			return err
		}
		if err := checkGitIdentityEnvironment(cfg); err != nil {
			return err
		}
	}

	// Work out the mcp, plugins and account_connectors launch before the
	// slow image build, so every error it can raise comes first. This is
	// after the last config.Save: what it adds (variables, mounts) goes to a
	// copy of cfg and is never written to ccodolo.toml. Plan changes no
	// file; Apply does, just before the container starts. --build-only
	// neither plans nor changes anything.
	var ext extensions.Launch
	if !flagBuildOnly {
		ext, err = extensions.Plan(a, cfg, projectPath, workdir)
		if err != nil {
			return err
		}
		if err := ext.CheckUserArgs(args); err != nil {
			return err
		}
		// A name from [environment] or passthrough_vars that ccodolo sets
		// itself is known now, so it stops the launch before the build. The
		// names of fetched secrets, and the warnings, come after it.
		if _, err := ext.CheckVars(cfg, nil, func(string) bool { return true }); err != nil {
			return fmt.Errorf("mcp, plugins or account_connectors: %w", err)
		}
		reportLaunch(os.Stderr, ext)
		warnRunningSessions(os.Stderr, rt, flagProject, ext)
	}

	// A bad mount should fail before the slow image build, not after it.
	if err := docker.CheckMounts(rt, cfg, workdir, projectPath); err != nil {
		return err
	}
	if !flagBuildOnly {
		if n := docker.GitGuardNotice(cfg, workdir); n != "" {
			fmt.Fprintln(os.Stderr, "Note:", n)
		}
		if w := docker.RuntimeSocketWarning(rt, cfg, workdir); w != "" {
			fmt.Fprintln(os.Stderr, "Warning:", w)
		}
	}

	// Build image.
	imageTag, imageCA, err := buildProjectImageCA(rt, cfg, flagProject, projectPath, flagRebuild)
	if err != nil {
		return fmt.Errorf("building image: %w", err)
	}

	// Handle --build-only mode.
	if flagBuildOnly {
		fmt.Println(imageTag)
		return nil
	}

	// Fetch secrets only now, so the provider's approval prompt appears
	// next to the launch rather than before a build that can take minutes.
	secretVars, err := fetchSecrets(secretSources, cfg)
	if err != nil {
		return err
	}
	// passthrough_vars and secrets are known now: the same check for them.
	if err := checkGitIdentityVars(cfg, secretVars, os.Getenv); err != nil {
		return err
	}
	if err := checkGitReservedNames(cfg, secrets.Names(secretVars)); err != nil {
		return err
	}
	if err := checkNetworkReservedNames(cfg, secrets.Names(secretVars)); err != nil {
		return err
	}
	// Each name in [network.credentials] needs a value, from the secrets that were
	// just fetched or from the environment. The launch stops here, before the
	// sidecars, and names the variables and no value.
	if err := checkNetworkCredentialValues(cfg, secretVars, os.Getenv); err != nil {
		return err
	}
	// The judge's key, the same way: a name with no value stops the launch.
	if err := checkNetworkJudgeKey(cfg, secretVars, os.Getenv); err != nil {
		return err
	}

	// Secrets and passthrough_vars are known now, so names can be compared:
	// a clash with a variable ccodolo sets is an error, and a variable a
	// server needs but will not get is a warning. Files change only after
	// this, so an error leaves them as they were.
	// A name in [network.credentials] reaches the container too, as a placeholder,
	// so a server that reads it is not a warning.
	varNames := secrets.Names(secretVars)
	if cfg.NetworkEnabled() {
		varNames = append(varNames, cfg.Network.CredentialNames()...)
	}
	warnings, err := ext.CheckVars(cfg, varNames, func(name string) bool {
		return os.Getenv(name) != ""
	})
	if err != nil {
		return fmt.Errorf("mcp, plugins or account_connectors: %w", err)
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "Warning:", w)
	}
	// Run container. The launch arguments go in front of the user's.
	runArgs := append(slices.Clone(ext.Args), args...)

	reportUnusedBlocklists(cfg)
	// With [network] on (Docker only: checkNetworkReady stopped the rest), the
	// proxy comes up first, and with [git] the gateway beside it.
	if cfg.NetworkEnabled() {
		return launchWithNetwork(rt, cfg, ext, flagProject, projectPath, workdir, imageTag, imageCA, runArgs, secretVars)
	}
	// With [git] on, the gateway comes up before anything is written, and the
	// agent starts only if it did.
	if cfg.GitEnabled() {
		return launchWithGit(rt, cfg, ext, flagProject, projectPath, workdir, imageTag, runArgs, secretVars)
	}
	if err := ext.Apply(time.Now()); err != nil {
		return err
	}
	return dockerRun(rt, ext.Configure(cfg), flagProject, workdir, imageTag, runArgs, secretVars)
}

// reportLaunch prints the notices and warnings Plan returned.
func reportLaunch(w io.Writer, l extensions.Launch) {
	for _, n := range l.Notices {
		_, _ = fmt.Fprintln(w, "Note:", n)
	}
	for _, n := range l.Warnings {
		_, _ = fmt.Fprintln(w, "Warning:", n)
	}
}

// warnRunningSessions warns when another session of the project is running
// and a file it reads is about to change. A failure to list sessions is not
// worth stopping a launch for.
func warnRunningSessions(w io.Writer, rt docker.Runtime, project string, l extensions.Launch) {
	if len(l.Changes) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionListTimeout)
	defer cancel()
	sessions, err := listSessions(ctx, rt)
	if err != nil {
		return
	}
	for _, s := range sessions {
		if s.Running && s.Project == project {
			_, _ = fmt.Fprintf(w, "Warning: another session of project %q is running and may read %s, which this launch will change. It can pick up the change before it ends\n", project, l.Changes[0].Path)
			return
		}
	}
}

// newProjectConfig returns the config to save for a new project: the agent,
// and each selected tool that the global config does not already give it at
// the same version.
func newProjectConfig(cfg *config.Config, inheritedTools map[string]string) *config.Config {
	projectCfg := &config.Config{Agent: cfg.Agent}
	for name, version := range cfg.Tools {
		if inherited, ok := inheritedTools[name]; ok && inherited == version {
			continue
		}
		if projectCfg.Tools == nil {
			projectCfg.Tools = make(map[string]string)
		}
		projectCfg.Tools[name] = version
	}
	return projectCfg
}

// launchSecretSources returns the secrets sources for a launch: the
// --secrets flag if it was given, nothing with --no-secrets, and otherwise
// [secrets] from config. It fails if this build lacks a provider.
func launchSecretSources(cfg *config.Config, flagSources []secrets.Source) ([]secrets.Source, error) {
	if flagNoSecrets {
		return nil, nil
	}
	sources, fromConfig := flagSources, false
	if len(sources) == 0 {
		sources, fromConfig = secrets.SourcesFromConfig(cfg), true
	}
	for _, src := range sources {
		if _, err := secretsLookup(src.Provider); err != nil {
			if fromConfig {
				return nil, fmt.Errorf("[secrets] in config: %w (or pass --no-secrets to launch without them)", err)
			}
			return nil, err
		}
	}
	return sources, nil
}

// fetchSecrets fetches the variables for sources and checks that they can
// be injected alongside cfg. Any failure aborts the launch. Ctrl+C and the
// timeout end the wait even if the provider is stuck on a prompt: see
// secrets.Resolve.
func fetchSecrets(sources []secrets.Source, cfg *config.Config) ([]secrets.Var, error) {
	if len(sources) == 0 {
		return nil, nil
	}

	names := make([]string, len(sources))
	for i, src := range sources {
		names[i] = src.String()
	}
	fmt.Fprintf(os.Stderr, "Fetching secrets from %s\n", strings.Join(names, ", "))

	// stop runs before the runtime CLI takes over the terminal, so Ctrl+C
	// goes back to its normal handling for the container.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, secretsFetchTimeout)
	defer cancel()

	vars, err := secretsResolve(ctx, sources)
	if err != nil {
		return nil, err
	}
	vars, err = secrets.CheckConflicts(vars, cfg)
	if err != nil {
		return nil, fmt.Errorf("secrets cannot be injected:\n%w", err)
	}
	return vars, nil
}

// runToolTUI launches the interactive tool selection TUI.
func runToolTUI(cfg *config.Config) ([]config.ToolEntry, error) {
	// Pre-select tools from config.
	preSelected := make(map[string]bool)
	for name := range cfg.Tools {
		preSelected[name] = true
	}

	// Collect existing version overrides.
	existingVersions := make(map[string]string)
	for name, version := range cfg.Tools {
		if version != "" {
			existingVersions[name] = version
		}
	}

	fmt.Fprintf(os.Stderr, "Creating project '%s' with agent '%s'\n\n", flagProject, cfg.Agent)

	selectedTools, err := runToolSelectTUI(preSelected)
	if err != nil {
		return nil, err
	}

	return resolveAndPinTools(selectedTools, existingVersions)
}

// isInteractive returns true if stdin is a terminal. Stdout is deliberately
// not checked: prompts and huh forms render to stderr, so a redirected
// stdout (a log file, `op run --`) must not silently skip a confirmation.
// term.IsTerminal rather than os.File.Stat because the latter does not
// reliably report the character-device bit on Windows (golang/go#23123).
var isInteractive = func() bool {
	return term.IsTerminal(os.Stdin.Fd())
}

// toolTUI and agentToolTUI are the huh screens for tools, and for agent and
// tools. Variables so tests can run the flows without a terminal.
var (
	toolTUI      = runToolTUI
	agentToolTUI = runAgentAndToolTUI
)

// warnIfMinTTY prints a hint when ccodolo runs under Git Bash / MSYS2
// (MSYSTEM is set) without a Windows console on stdin. MinTTY exposes a
// pipe, so the prompts, the TUI and `docker run -it` would otherwise all
// fail with unhelpful errors.
func warnIfMinTTY() {
	if runtime.GOOS != "windows" || os.Getenv("MSYSTEM") == "" {
		return
	}
	if term.IsTerminal(os.Stdin.Fd()) {
		return
	}
	fmt.Fprintln(os.Stderr, "Warning: stdin is not a Windows console (Git Bash/MinTTY?). Interactive prompts and the agent TUI need one: run ccodolo from Windows Terminal or PowerShell, or prefix the command with winpty.")
}

// parseToolFlag parses a comma-separated tool list with optional version pinning.
// Format: "python:3.12-slim,uv,nodejs:22-slim"
func parseToolFlag(flagValue string) ([]config.ToolEntry, error) {
	var entries []config.ToolEntry
	for _, item := range strings.Split(flagValue, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, ":", 2)
		name := parts[0]
		if !tool.Valid(name) {
			return nil, fmt.Errorf("unknown tool %q, must be one of: %v", name, tool.AllNames())
		}
		entry := config.ToolEntry{Name: name}
		if len(parts) == 2 {
			entry.Version = parts[1]
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// reconfigResult holds the result of the interactive agent+tool selection TUI.
type reconfigResult struct {
	agent string
	tools []config.ToolEntry
}

// runReconfigure handles the --reconfigure flow.
func runReconfigure(projectPath string, mergedCfg *config.Config, ef extFlags) error {
	// Load only the project-level config so we don't write global values back.
	projectCfg, err := config.LoadProjectOnly(projectPath)
	if err != nil {
		return fmt.Errorf("loading project config: %w", err)
	}

	// Keep a copy of the original for diff display.
	originalAgent := projectCfg.Agent
	originalTools := projectCfg.ToolEntries()
	originalExt := snapshotExt(projectCfg)
	global, err := config.LoadGlobalOnly()
	if err != nil {
		return fmt.Errorf("loading global config: %w", err)
	}
	wizard := false

	if flagAgent != "" {
		projectCfg.Agent = flagAgent
	}

	if flagTools != "" {
		// Parse --tools flag with version support.
		tools, err := parseToolFlag(flagTools)
		if err != nil {
			return err
		}
		projectCfg.SetTools(tools)
	}
	// Any of the four flags means no screens, in a terminal or not: the
	// flags are applied, and a key without a flag is never changed.
	if flagAgent == "" && flagTools == "" && !ef.any() {
		if !isInteractive() {
			return fmt.Errorf("--reconfigure requires --agent, --tools, --mcps and/or --connectors in non-interactive mode, or run interactively")
		}
		// Interactive: launch TUI with current values pre-selected.
		result, err := agentToolTUI(mergedCfg)
		if err != nil {
			return fmt.Errorf("reconfigure: %w", err)
		}
		projectCfg.Agent = result.agent
		projectCfg.SetTools(result.tools)
		wizard = true
	}

	// mcp and account_connectors: the flags, then the screens for the keys
	// without a flag, after the agent and tools screens. A key without a
	// flag is never changed without a terminal.
	if err := runExtSetup(extSetup{
		flags: ef, screens: wizard,
		project: flagProject, projectPath: projectPath,
		global: global, projectCfg: projectCfg,
	}); err != nil {
		if errors.Is(err, errAborted) {
			fmt.Fprintln(os.Stderr, "Aborted.")
		}
		return err
	}

	// Validate before saving.
	if err := config.Validate(projectCfg); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	// Show diff and confirm.
	hasChanges := showConfigDiff(originalAgent, originalTools, projectCfg)
	extLines, extChanged := extDiffLines(originalExt, projectCfg, global)
	for _, l := range extLines {
		fmt.Fprintln(os.Stderr, l)
	}
	hasChanges = hasChanges || extChanged
	if !hasChanges {
		fmt.Fprintln(os.Stderr, "No changes detected, launching with current config.")
		return nil
	}

	// In interactive mode, confirm before saving.
	if isInteractive() {
		for {
			fmt.Fprintf(os.Stderr, "\nApply these changes? (y/n) ")
			var answer string
			_, _ = fmt.Scanln(&answer)
			answer = strings.ToLower(strings.TrimSpace(answer))
			if answer == "" {
				continue
			}
			if answer == "y" || answer == "yes" {
				break
			}
			fmt.Fprintln(os.Stderr, "Aborted.")
			return errAborted
		}
	}

	// Save updated project config.
	if err := config.Save(projectCfg, config.ProjectConfigPath(projectPath)); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	fmt.Fprintf(os.Stderr, "Project %q reconfigured successfully.\n", flagProject)
	return nil
}

// runAgentAndToolTUI launches the interactive agent and tool selection TUI.
func runAgentAndToolTUI(cfg *config.Config) (reconfigResult, error) {
	selectedAgent := cfg.Agent
	if selectedAgent == "" {
		selectedAgent = "claude"
	}

	agentOptions := make([]huh.Option[string], 0, len(agent.AllNames()))
	for _, name := range agent.AllNames() {
		agentOptions = append(agentOptions, huh.NewOption(name, name))
	}

	// Pre-select tools from current config.
	preSelected := make(map[string]bool)
	for name := range cfg.Tools {
		preSelected[name] = true
	}

	// Collect existing version overrides.
	existingVersions := make(map[string]string)
	for name, version := range cfg.Tools {
		if version != "" {
			existingVersions[name] = version
		}
	}

	fmt.Fprintf(os.Stderr, "Reconfiguring project '%s'\n\n", flagProject)

	// Step 1: Agent selection.
	agentForm := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Select agent").
				Options(agentOptions...).
				Value(&selectedAgent),
		),
	)
	if err := agentForm.Run(); err != nil {
		return reconfigResult{}, err
	}

	// Step 2: Tool selection + dependency resolution + version pinning.
	selectedTools, err := runToolSelectTUI(preSelected)
	if err != nil {
		return reconfigResult{}, err
	}

	entries, err := resolveAndPinTools(selectedTools, existingVersions)
	if err != nil {
		return reconfigResult{}, err
	}

	return reconfigResult{
		agent: selectedAgent,
		tools: entries,
	}, nil
}

// toolLabel builds the display label for a tool in the TUI, appending
// dependency info derived from the tool's Dependencies field.
func toolLabel(t tool.Tool) string {
	desc := t.Description
	if len(t.Dependencies) > 0 {
		desc += " (installs " + strings.Join(t.Dependencies, ", ") + ")"
	}
	return fmt.Sprintf("%-14s %s", t.Name, desc)
}

// runToolSelectTUI shows the multi-select tool picker and returns the selected tool names.
func runToolSelectTUI(preSelected map[string]bool) ([]string, error) {
	var selectedTools []string

	// Sort tools alphabetically by name.
	allTools := make([]tool.Tool, len(tool.All()))
	copy(allTools, tool.All())
	sort.Slice(allTools, func(i, j int) bool {
		return allTools[i].Name < allTools[j].Name
	})

	var options []huh.Option[string]
	for _, t := range allTools {
		options = append(options, huh.NewOption(toolLabel(t), t.Name).Selected(preSelected[t.Name]))
	}

	form := huh.NewForm(
		huh.NewGroup(
			huh.NewMultiSelect[string]().
				Title("Select dev tools to install").
				Height(len(options) + 2).
				Options(options...).
				Value(&selectedTools),
		),
	)

	if err := form.Run(); err != nil {
		return nil, err
	}
	return selectedTools, nil
}

// resolveAndPinTools takes selected tool names, resolves dependencies, and
// optionally prompts for version pinning on tools that support it.
func resolveAndPinTools(selectedTools []string, existingVersions map[string]string) ([]config.ToolEntry, error) {
	// Resolve dependencies — this may add tools the user didn't explicitly pick.
	resolved := tool.ResolveDependencyNames(selectedTools)

	// Inform user about auto-added dependencies.
	selectedSet := make(map[string]bool, len(selectedTools))
	for _, name := range selectedTools {
		selectedSet[name] = true
	}
	var autoAdded []string
	for _, name := range resolved {
		if !selectedSet[name] {
			autoAdded = append(autoAdded, name)
		}
	}
	if len(autoAdded) > 0 {
		fmt.Fprintf(os.Stderr, "Auto-installing dependencies: %s\n\n", strings.Join(autoAdded, ", "))
	}

	// Identify tools that support version pinning (those with a DefaultTag).
	type pinnable struct {
		name       string
		defaultTag string
		version    string // pointer to form value
	}
	var pinnableTools []pinnable
	for _, name := range resolved {
		t, err := tool.Get(name)
		if err != nil || t.DefaultTag == "" {
			continue
		}
		initial := t.DefaultVersion()
		if v, ok := existingVersions[name]; ok {
			initial = v
		}
		pinnableTools = append(pinnableTools, pinnable{name: name, defaultTag: t.DefaultVersion(), version: initial})
	}

	// Show version pinning form if there are pinnable tools.
	if len(pinnableTools) > 0 && isInteractive() {
		var fields []huh.Field
		for i := range pinnableTools {
			p := &pinnableTools[i]
			fields = append(fields, huh.NewInput().
				Title(p.name).
				Description(fmt.Sprintf("default: %s", p.defaultTag)).
				Value(&p.version))
		}

		versionForm := huh.NewForm(
			huh.NewGroup(fields...).
				Title("Pin tool versions (leave as-is for defaults)"),
		)

		if err := versionForm.Run(); err != nil {
			return nil, err
		}
	}

	// Build the final tool entries.
	// Create a map of pinned versions.
	pinnedVersions := make(map[string]string)
	for _, p := range pinnableTools {
		// Only set version if it differs from the default.
		if p.version != p.defaultTag {
			pinnedVersions[p.name] = p.version
		}
	}

	var entries []config.ToolEntry
	for _, name := range resolved {
		entry := config.ToolEntry{Name: name}
		if v, ok := pinnedVersions[name]; ok {
			entry.Version = v
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// showConfigDiff displays the differences between old and new configuration.
// Returns true if there are any changes.
func showConfigDiff(oldAgent string, oldTools []config.ToolEntry, newCfg *config.Config) bool {
	hasChanges := false

	fmt.Fprintf(os.Stderr, "\nChanges to project '%s':\n", flagProject)

	// Agent diff.
	if oldAgent != newCfg.Agent {
		old := oldAgent
		if old == "" {
			old = "(default)"
		}
		fmt.Fprintf(os.Stderr, "  Agent: %s -> %s\n", old, newCfg.Agent)
		hasChanges = true
	}

	// Tool diff.
	oldToolMap := make(map[string]string) // name -> version
	for _, t := range oldTools {
		oldToolMap[t.Name] = t.Version
	}

	var added, removed, versionChanged, unchanged []string

	for name, version := range newCfg.Tools {
		if oldVer, ok := oldToolMap[name]; ok {
			if oldVer != version {
				if oldVer == "" {
					oldVer = "(default)"
				}
				ver := version
				if ver == "" {
					ver = "(default)"
				}
				versionChanged = append(versionChanged, fmt.Sprintf("%s: %s -> %s", name, oldVer, ver))
			} else {
				unchanged = append(unchanged, name)
			}
		} else {
			added = append(added, name)
		}
	}
	for _, t := range oldTools {
		if _, ok := newCfg.Tools[t.Name]; !ok {
			removed = append(removed, t.Name)
		}
	}

	if len(added) > 0 {
		fmt.Fprintf(os.Stderr, "  Tools added: %s\n", strings.Join(added, ", "))
		hasChanges = true
	}
	if len(removed) > 0 {
		fmt.Fprintf(os.Stderr, "  Tools removed: %s\n", strings.Join(removed, ", "))
		hasChanges = true
	}
	if len(versionChanged) > 0 {
		fmt.Fprintf(os.Stderr, "  Tools version changed: %s\n", strings.Join(versionChanged, ", "))
		hasChanges = true
	}
	if len(unchanged) > 0 {
		fmt.Fprintf(os.Stderr, "  Tools unchanged: %s\n", strings.Join(unchanged, ", "))
	}

	return hasChanges
}

// completeProjects offers existing project names for --project. New project
// names can't be predicted, so it never falls back to file completion.
func completeProjects(_ *cobra.Command, _ []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	names, err := config.ListProjects()
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	var matches []cobra.Completion
	for _, name := range names {
		if strings.HasPrefix(name, toComplete) {
			matches = append(matches, name)
		}
	}
	return matches, cobra.ShellCompDirectiveNoFileComp
}

// dirExists returns true if the path exists and is a directory.
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
