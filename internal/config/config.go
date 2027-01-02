package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/fsutil"
	"github.com/skwashd/ccodolo/internal/tool"
)

// Config represents the ccodolo.toml configuration.
type Config struct {
	Agent           string            `toml:"agent"`
	Runtime         string            `toml:"runtime,omitempty"`
	Memory          string            `toml:"memory,omitempty"`
	CPUs            *int              `toml:"cpus,omitempty"`
	Tmux            *bool             `toml:"tmux,omitempty"`
	ProtectGit      *bool             `toml:"protect_git,omitempty"`
	Tools           map[string]string `toml:"tools"`
	Build           BuildConfig       `toml:"build"`
	Volumes         []Volume          `toml:"volumes"`
	Environment     map[string]string `toml:"environment"`
	PassthroughVars []string          `toml:"passthrough_vars"`

	// Ports lists the container ports to publish on the host's loopback
	// address. Nil and empty differ, as they do for MCP: see mergePorts.
	Ports []string `toml:"ports"`

	// MCP and Plugins name the servers and plugins the agent may load. Nil
	// (key absent) leaves loading unchanged; an empty list allows none. They
	// carry no omitempty, and nil stays distinct from empty through Merge,
	// Save and Load: Save skips a nil slice and writes an empty one as "[]",
	// and Load gives back the same. Dropping an empty list would turn "allow
	// none" into "unrestricted".
	MCP     []string `toml:"mcp"`
	Plugins []string `toml:"plugins"`

	// AccountConnectors turns on integrations that come from the agent's
	// signed-in account: true for all, false or a list of names for some. Nil means off.
	AccountConnectors *AccountConnectors `toml:"account_connectors,omitempty"`

	// MCPServers is the catalogue of servers that MCP picks from.
	MCPServers map[string]MCPServer `toml:"mcp_servers,omitempty"`

	// Secrets names the secret sources to fetch at launch, keyed by
	// provider name ("1password"). A map keeps a new provider to zero
	// schema changes. A key that is present with an empty list is not the
	// same as an absent key: see Merge.
	Secrets map[string]SecretRefs `toml:"secrets,omitempty"`

	// Git is the [git] section. Nil when a file has none, so a config
	// without it is saved, dumped and launched as it always was.
	Git *GitConfig `toml:"git,omitempty"`

	// Network is the [network] section. Nil when a file has none, so a config
	// without it is saved, dumped and launched as it always was.
	Network *NetworkConfig `toml:"network,omitempty"`

	// EnvironmentOrigins records which config file each Environment key
	// came from, so a secret that clashes with one can name the file.
	// Populated by Merge; never serialised. Read it through
	// EnvironmentOrigin, for the same reason as CustomStepOrigin.
	EnvironmentOrigins map[string]StepOrigin `toml:"-"`

	// SecretOrigins runs parallel to each Secrets list, recording which
	// config file each ref came from, so a project secret can override a
	// global one of the same name. Populated by Merge; never serialised.
	// Read it through SecretOrigin, for the same reason as CustomStepOrigin.
	SecretOrigins map[string][]StepOrigin `toml:"-"`

	// MCPOrigins and PluginOrigins run parallel to MCP and Plugins, and
	// MCPServerOrigins records the origin of each server field. Populated by
	// Merge; never serialised. Read them through MCPOrigin, PluginOrigin and
	// MCPServerFieldOrigins, for the same reason as CustomStepOrigin.
	MCPOrigins       []StepOrigin               `toml:"-"`
	PluginOrigins    []StepOrigin               `toml:"-"`
	MCPServerOrigins map[string]MCPFieldOrigins `toml:"-"`

	// ConnectorOrigins runs parallel to AccountConnectors.Names. Populated by
	// Merge; never serialised. Read it through ConnectorOrigin.
	ConnectorOrigins []StepOrigin `toml:"-"`

	// GitOrigins records the file each [git] value came from. Populated by
	// Merge; never serialised. Read it through GitOrigin and GitHostOrigin.
	GitOrigins *GitOrigins `toml:"-"`

	// NetworkOrigins records the file each [network] value came from. Populated
	// by Merge; never serialised. Read it through NetworkOrigin and the other
	// Network accessors.
	NetworkOrigins *NetworkOrigins `toml:"-"`
}

// SecretProviderNames returns every secrets provider name that may appear
// as a key under [secrets]. It lists providers that exist in the codebase,
// whether or not this build has them compiled in: a config must validate
// the same way in every build (see internal/secrets for the build tags).
func SecretProviderNames() []string {
	return []string{"1password"}
}

// SecretRefs is the list of refs under one [secrets] provider key. A config
// file may give a string for one ref or an array of strings for any number;
// Save always writes an array.
type SecretRefs []string

// UnmarshalTOML accepts a string or an array of strings.
func (r *SecretRefs) UnmarshalTOML(data any) error {
	switch v := data.(type) {
	case string:
		*r = SecretRefs{v}
		return nil
	case []any:
		refs := make(SecretRefs, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return fmt.Errorf("secrets refs must be strings, got %T", item)
			}
			refs = append(refs, s)
		}
		*r = refs
		return nil
	default:
		return fmt.Errorf("secrets value must be a string or an array of strings, got %T", data)
	}
}

// envVarNameRegexp matches a valid POSIX environment variable name.
var envVarNameRegexp = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidEnvVarName reports whether name is a valid POSIX environment
// variable name: [A-Za-z_][A-Za-z0-9_]*.
func ValidEnvVarName(name string) bool {
	return envVarNameRegexp.MatchString(name)
}

// memoryRegexp matches a memory size in the subset of formats accepted by
// both docker and Apple's container CLI: a number with a k, m, or g suffix
// (optionally followed by b), e.g. "4g", "4gb", "512M".
var memoryRegexp = regexp.MustCompile(`^[0-9]+[kKmMgG][bB]?$`)

// ValidMemory reports whether s is a memory size in the form of memoryRegexp.
// The memory key and [network] proxy_memory both use it.
func ValidMemory(s string) bool {
	_, ok := MemoryBytes(s)
	return ok
}

// MemoryBytes returns the size that a memory value names, in bytes, with k, m and
// g as powers of 1024 as Docker reads them. It is false for a value that
// memoryRegexp refuses, or that does not fit.
func MemoryBytes(s string) (int64, bool) {
	if !memoryRegexp.MatchString(s) {
		return 0, false
	}
	s = strings.TrimRight(s, "bB")
	n, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
	if err != nil {
		return 0, false
	}
	shift := map[byte]int{'k': 10, 'm': 20, 'g': 30}[s[len(s)-1]|0x20]
	if n > (1<<62)>>shift {
		return 0, false
	}
	return n << shift, true
}

// Runtime values accepted by the top-level runtime key. An empty value
// means RuntimeDocker.
const (
	// RuntimeDocker is the default container backend.
	RuntimeDocker = "docker"
	// RuntimeApple is Apple's native container CLI (github.com/apple/container).
	// Experimental; requires macOS 26 on Apple Silicon.
	RuntimeApple = "apple"
)

// AllRuntimeNames returns the accepted runtime names.
func AllRuntimeNames() []string {
	return []string{RuntimeDocker, RuntimeApple}
}

// ValidRuntime returns true if the runtime name is recognized.
func ValidRuntime(name string) bool {
	for _, r := range AllRuntimeNames() {
		if r == name {
			return true
		}
	}
	return false
}

// TmuxEnabled reports whether the agent runs inside a tmux session. Unset
// means enabled; tmux = false opts out.
func (cfg *Config) TmuxEnabled() bool {
	return cfg.Tmux == nil || *cfg.Tmux
}

// GitProtected reports whether the repository's hooks and config are mounted
// read only. Unset means they are; protect_git = false opts out.
func (cfg *Config) GitProtected() bool {
	return cfg.ProtectGit == nil || *cfg.ProtectGit
}

// ToolEntry represents a tool selection used internally.
type ToolEntry struct {
	Name    string
	Version string
}

// ToolEntries returns the Tools map as a slice of ToolEntry for processing.
func (cfg *Config) ToolEntries() []ToolEntry {
	var entries []ToolEntry
	for name, version := range cfg.Tools {
		entries = append(entries, ToolEntry{Name: name, Version: version})
	}
	return entries
}

// SetTools updates the Tools map from a slice of ToolEntry.
func (cfg *Config) SetTools(entries []ToolEntry) {
	cfg.Tools = make(map[string]string, len(entries))
	for _, e := range entries {
		cfg.Tools[e.Name] = e.Version
	}
}

// StepOrigin records which config file declared a build step, so COPY/ADD
// sources in that step resolve against the matching common/ directory.
type StepOrigin string

const (
	// OriginGlobal marks a step declared in the global ~/.ccodolo/ccodolo.toml.
	OriginGlobal StepOrigin = "global"
	// OriginProject marks a step declared in a project's ccodolo.toml.
	OriginProject StepOrigin = "project"
)

// BuildConfig holds custom Dockerfile build steps.
type BuildConfig struct {
	CustomSteps []string `toml:"custom_steps"`
	RootSteps   []string `toml:"root_steps"`

	// CustomStepOrigins and RootStepOrigins run parallel to the step slices
	// above, recording which config file declared each step so COPY/ADD
	// sources resolve against the matching common/ directory. Populated by
	// Merge; never serialised (configs built by LoadProjectOnly or directly
	// in tests never go through Merge, so callers must use the
	// CustomStepOrigin/RootStepOrigin accessors rather than indexing these
	// slices directly).
	CustomStepOrigins []StepOrigin `toml:"-"`
	RootStepOrigins   []StepOrigin `toml:"-"`
}

// CustomStepOrigin returns the origin of CustomSteps[i], defaulting to
// OriginProject when the origins slice is shorter than i — configs built by
// LoadProjectOnly or directly in tests never go through Merge and won't have
// origins populated.
func (cfg *Config) CustomStepOrigin(i int) StepOrigin {
	if i < 0 || i >= len(cfg.Build.CustomStepOrigins) {
		return OriginProject
	}
	return cfg.Build.CustomStepOrigins[i]
}

// RootStepOrigin returns the origin of RootSteps[i], defaulting to
// OriginProject when the origins slice is shorter than i — see
// CustomStepOrigin.
func (cfg *Config) RootStepOrigin(i int) StepOrigin {
	if i < 0 || i >= len(cfg.Build.RootStepOrigins) {
		return OriginProject
	}
	return cfg.Build.RootStepOrigins[i]
}

// EnvironmentOrigin returns the config file that declared Environment[key],
// defaulting to OriginProject when origins were never populated — see
// CustomStepOrigin.
func (cfg *Config) EnvironmentOrigin(key string) StepOrigin {
	if origin, ok := cfg.EnvironmentOrigins[key]; ok {
		return origin
	}
	return OriginProject
}

// SecretOrigin returns the origin of Secrets[provider][i], defaulting to
// OriginProject when origins were never populated: see CustomStepOrigin.
func (cfg *Config) SecretOrigin(provider string, i int) StepOrigin {
	origins := cfg.SecretOrigins[provider]
	if i < 0 || i >= len(origins) {
		return OriginProject
	}
	return origins[i]
}

// Volume represents an additional volume mount.
type Volume struct {
	Host      string `toml:"host"`
	Container string `toml:"container"`
	ReadOnly  bool   `toml:"readonly,omitempty"`
}

// GlobalConfigDir returns the global config directory path.
func GlobalConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("getting home directory: %w", err)
	}
	return filepath.Join(home, ".ccodolo"), nil
}

// GlobalConfigPath returns the path to the global ccodolo.toml.
func GlobalConfigPath() (string, error) {
	dir, err := GlobalConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ccodolo.toml"), nil
}

// ProjectConfigPath returns the path to a project's ccodolo.toml.
func ProjectConfigPath(projectPath string) string {
	return filepath.Join(projectPath, "ccodolo.toml")
}

// ProjectPath returns the on-disk directory for a project, given its name.
func ProjectPath(name string) (string, error) {
	dir, err := ProjectsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// ProjectsDir returns the directory that holds every project.
func ProjectsDir() (string, error) {
	dir, err := GlobalConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "projects"), nil
}

// ListProjects returns the names of existing projects, sorted. A missing
// projects directory means no projects, not an error.
func ListProjects() ([]string, error) {
	dir, err := ProjectsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading projects directory: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// CommonDir returns the common/ directory beside a project's ccodolo.toml.
// COPY/ADD sources in project-origin build steps resolve against this dir.
func CommonDir(projectPath string) string {
	return filepath.Join(projectPath, "common")
}

// GlobalCommonDir returns the common/ directory beside the global
// ccodolo.toml. COPY/ADD sources in global-origin build steps resolve
// against this dir.
func GlobalCommonDir() (string, error) {
	dir, err := GlobalConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "common"), nil
}

// Load loads and merges the global and project configs.
// It also handles migration from the old ccodolo.config format.
//
// A missing file is an empty config. A file that exists but cannot be read
// or parsed, or holds a key ccodolo does not know, is an error: skipping it
// would drop every setting in the file without a word.
func Load(projectPath string) (*Config, error) {
	global, err := LoadGlobalOnly()
	if err != nil {
		return nil, err
	}

	// Try migration for the project config.
	projectToml := ProjectConfigPath(projectPath)
	if _, err := os.Stat(projectToml); os.IsNotExist(err) {
		if err := tryMigrate(projectPath); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: config migration failed: %v\n", err)
		}
	}

	project, err := loadFileIfExists(projectToml)
	if err != nil {
		return nil, err
	}

	// Check for stale old config.
	oldConfig := filepath.Join(projectPath, "ccodolo.config")
	if _, err := os.Stat(projectToml); err == nil {
		if _, err := os.Stat(oldConfig); err == nil {
			fmt.Fprintf(os.Stderr, "Warning: both ccodolo.toml and ccodolo.config exist; using ccodolo.toml (consider removing ccodolo.config)\n")
		}
	}

	// Merge folds a host that one file lists twice, so each file is
	// checked on its own first.
	if err := ValidateGitFiles(global, project); err != nil {
		return nil, err
	}
	if err := ValidateNetworkFiles(global, project); err != nil {
		return nil, err
	}
	merged := Merge(global, project)
	return merged, nil
}

// LoadGlobalOnly loads only the global ~/.ccodolo/ccodolo.toml. Returns an
// empty Config if it doesn't exist.
func LoadGlobalOnly() (*Config, error) {
	globalPath, err := GlobalConfigPath()
	if err != nil {
		return nil, err
	}
	return loadFileIfExists(globalPath)
}

// LoadProjectOnly loads only the project-level config, without merging global.
// Returns an empty Config if the project config file doesn't exist.
func LoadProjectOnly(projectPath string) (*Config, error) {
	return loadFileIfExists(ProjectConfigPath(projectPath))
}

// loadFileIfExists is loadFile, except that a missing file is an empty
// Config.
func loadFileIfExists(path string) (*Config, error) {
	cfg, err := loadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{}, nil
	}
	return cfg, err
}

// loadFile loads a single TOML config file. A key that maps to no Config
// field is an error, so a typo such as [secret] for [secrets] is reported
// rather than ignored.
func loadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("parsing %s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	return &cfg, nil
}

// Save writes a config to the given path, through a temporary file in the same
// directory and a rename, so that a reader sees the old file or the new one and a
// failure part way leaves the old one. The file keeps its mode. A path that is a
// symbolic link stays one, and the file it points to is the one replaced.
func Save(cfg *Config, path string) error {
	out, err := encode(cfg)
	if err != nil {
		return err
	}
	target, err := writeTarget(path)
	if err != nil {
		return err
	}
	return fsutil.WriteFile(target, out, filePerm(target))
}

// Merge combines global and project configs according to the merge semantics:
// - agent: project overrides global
// - runtime: project overrides global
// - memory: project overrides global
// - cpus: project overrides global
// - tmux: project overrides global (unset in both means enabled)
// - protect_git: project overrides global (unset in both means enabled)
// - ports: see mergePorts in ports.go
// - tools: union (deduplicated by name; project version overrides)
// - build.custom_steps: concatenated (global first, then project)
// - build.root_steps: concatenated (global first, then project)
// - volumes: union (project overrides if same container path)
// - environment: merged (project keys override global)
// - passthrough_vars: union (deduplicated, preserves order; global entries first)
// - secrets: per provider, global refs then project refs (a ref in both kept once; an empty project list turns the provider off)
// - mcp, plugins, account_connectors, mcp_servers: see mergeLists and mergeServer in mcp.go
// - git: see mergeGit in git.go
// - network: see mergeNetwork in network.go
//
// Merge copies what it keeps from its inputs and changes neither.
func Merge(global, project *Config) *Config {
	result := &Config{}

	// Agent: project overrides global.
	result.Agent = global.Agent
	if project.Agent != "" {
		result.Agent = project.Agent
	}

	// Runtime: project overrides global.
	result.Runtime = global.Runtime
	if project.Runtime != "" {
		result.Runtime = project.Runtime
	}

	// Memory: project overrides global.
	result.Memory = global.Memory
	if project.Memory != "" {
		result.Memory = project.Memory
	}

	// Tmux: project overrides global.
	result.Tmux = global.Tmux
	if project.Tmux != nil {
		result.Tmux = project.Tmux
	}

	// CPUs: project overrides global.
	result.CPUs = global.CPUs
	if project.CPUs != nil {
		result.CPUs = project.CPUs
	}

	// ProtectGit: project overrides global.
	result.ProtectGit = global.ProtectGit
	if project.ProtectGit != nil {
		result.ProtectGit = project.ProtectGit
	}

	result.Ports = mergePorts(global.Ports, project.Ports)

	// Tools: union; project version overrides global.
	result.Tools = make(map[string]string)
	for name, version := range global.Tools {
		result.Tools[name] = version
	}
	for name, version := range project.Tools {
		result.Tools[name] = version
	}

	// Build.CustomSteps: concatenated. Origins run in lockstep so COPY/ADD
	// sources later resolve against the matching common/ directory.
	result.Build.CustomSteps = append(result.Build.CustomSteps, global.Build.CustomSteps...)
	result.Build.CustomSteps = append(result.Build.CustomSteps, project.Build.CustomSteps...)
	for range global.Build.CustomSteps {
		result.Build.CustomStepOrigins = append(result.Build.CustomStepOrigins, OriginGlobal)
	}
	for range project.Build.CustomSteps {
		result.Build.CustomStepOrigins = append(result.Build.CustomStepOrigins, OriginProject)
	}

	// Build.RootSteps: concatenated, with origins in lockstep (see above).
	result.Build.RootSteps = append(result.Build.RootSteps, global.Build.RootSteps...)
	result.Build.RootSteps = append(result.Build.RootSteps, project.Build.RootSteps...)
	for range global.Build.RootSteps {
		result.Build.RootStepOrigins = append(result.Build.RootStepOrigins, OriginGlobal)
	}
	for range project.Build.RootSteps {
		result.Build.RootStepOrigins = append(result.Build.RootStepOrigins, OriginProject)
	}

	// Volumes: union, project overrides by container path.
	volMap := make(map[string]Volume)
	var volOrder []string
	for _, v := range global.Volumes {
		volMap[v.Container] = v
		volOrder = append(volOrder, v.Container)
	}
	for _, v := range project.Volumes {
		if _, exists := volMap[v.Container]; !exists {
			volOrder = append(volOrder, v.Container)
		}
		volMap[v.Container] = v
	}
	for _, cp := range volOrder {
		result.Volumes = append(result.Volumes, volMap[cp])
	}

	// Environment: merged, project overrides. Origins record which file
	// each surviving key came from.
	result.Environment = make(map[string]string)
	result.EnvironmentOrigins = make(map[string]StepOrigin)
	for k, v := range global.Environment {
		result.Environment[k] = v
		result.EnvironmentOrigins[k] = OriginGlobal
	}
	for k, v := range project.Environment {
		result.Environment[k] = v
		result.EnvironmentOrigins[k] = OriginProject
	}
	if len(result.Environment) == 0 {
		result.Environment = nil
		result.EnvironmentOrigins = nil
	}

	// PassthroughVars: union, preserving order, global entries first.
	seen := make(map[string]bool)
	for _, name := range global.PassthroughVars {
		if !seen[name] {
			seen[name] = true
			result.PassthroughVars = append(result.PassthroughVars, name)
		}
	}
	for _, name := range project.PassthroughVars {
		if !seen[name] {
			seen[name] = true
			result.PassthroughVars = append(result.PassthroughVars, name)
		}
	}

	// Secrets: per provider, the global refs then the project refs, with a
	// ref listed in both kept once, as a project ref. Origins run in
	// lockstep, so a project secret can later override a global secret of
	// the same name (see secrets.CheckConflicts). Presence is what counts,
	// not length: an empty project list is kept, and turns the provider
	// off, including its global refs.
	if len(global.Secrets)+len(project.Secrets) > 0 {
		result.Secrets = make(map[string]SecretRefs)
		result.SecretOrigins = make(map[string][]StepOrigin)
		for provider, refs := range global.Secrets {
			projectRefs, inProject := project.Secrets[provider]
			if inProject && len(projectRefs) == 0 {
				continue
			}
			for _, ref := range refs {
				if slices.Contains(projectRefs, ref) {
					continue
				}
				result.Secrets[provider] = append(result.Secrets[provider], ref)
				result.SecretOrigins[provider] = append(result.SecretOrigins[provider], OriginGlobal)
			}
		}
		for provider, refs := range project.Secrets {
			result.Secrets[provider] = append(SecretRefs{}, result.Secrets[provider]...)
			result.Secrets[provider] = append(result.Secrets[provider], refs...)
			for range refs {
				result.SecretOrigins[provider] = append(result.SecretOrigins[provider], OriginProject)
			}
		}
	}

	result.MCP, result.MCPOrigins = mergeLists(global.MCP, project.MCP)
	result.Plugins, result.PluginOrigins = mergeLists(global.Plugins, project.Plugins)

	result.AccountConnectors, result.ConnectorOrigins = mergeConnectors(global.AccountConnectors, project.AccountConnectors)

	result.MCPServers, result.MCPServerOrigins = mergeServers(global.MCPServers, project.MCPServers)

	result.Git, result.GitOrigins = mergeGit(global.Git, project.Git)

	result.Network, result.NetworkOrigins = mergeNetwork(global, project)

	return result
}

// Validate checks one config for errors. It is safe to run on a single file,
// such as the project-only config that --reconfigure loads: it never needs
// the other file. The checks that need the merged config, namely that every
// `mcp` entry is defined and that every server has a command or a url, are in
// ValidateMerged.
func Validate(cfg *Config) error {
	if cfg.Agent != "" && !agent.Valid(cfg.Agent) {
		return fmt.Errorf("invalid agent %q, must be one of: %v", cfg.Agent, agent.AllNames())
	}

	if cfg.Runtime != "" && !ValidRuntime(cfg.Runtime) {
		return fmt.Errorf("invalid runtime %q, must be one of: %v", cfg.Runtime, AllRuntimeNames())
	}

	if cfg.Memory != "" && !ValidMemory(cfg.Memory) {
		return fmt.Errorf(`invalid memory %q: must be a number with a k, m, or g suffix, e.g. "4g"`, cfg.Memory)
	}

	if cfg.CPUs != nil && *cfg.CPUs < 1 {
		return fmt.Errorf("invalid cpus %d: must be a whole number, 1 or more", *cfg.CPUs)
	}

	if err := validatePorts(cfg.Ports); err != nil {
		return err
	}

	for name := range cfg.Tools {
		if !tool.Valid(name) {
			return fmt.Errorf("unknown tool %q, must be one of: %v", name, tool.AllNames())
		}
	}

	for _, step := range cfg.Build.CustomSteps {
		if err := validateCustomStep(step); err != nil {
			return err
		}
	}

	for _, step := range cfg.Build.RootSteps {
		if err := validateCustomStep(step); err != nil {
			return err
		}
	}

	// Container paths are Linux paths on every host; filepath.IsAbs would
	// reject "/home/coder/..." on Windows for lacking a drive letter.
	for _, v := range cfg.Volumes {
		if !path.IsAbs(v.Container) {
			return fmt.Errorf("volume container path must be absolute: %q", v.Container)
		}
	}

	seenPassthrough := make(map[string]bool)
	for _, name := range cfg.PassthroughVars {
		if !envVarNameRegexp.MatchString(name) {
			return fmt.Errorf("invalid passthrough_vars entry %q: must match [A-Za-z_][A-Za-z0-9_]*", name)
		}
		if seenPassthrough[name] {
			return fmt.Errorf("duplicate passthrough_vars entry %q", name)
		}
		seenPassthrough[name] = true
	}

	// Whether a provider is compiled into this build is deliberately not
	// checked here: that waits until a container is about to launch, so a
	// config with [secrets] validates in a default build and in CI.
	for _, provider := range slices.Sorted(maps.Keys(cfg.Secrets)) {
		if !slices.Contains(SecretProviderNames(), provider) {
			return fmt.Errorf("unknown secrets provider %q, must be one of: %v", provider, SecretProviderNames())
		}
		seenRefs := make(map[string]bool)
		for _, ref := range cfg.Secrets[provider] {
			if strings.TrimSpace(ref) == "" {
				return fmt.Errorf("empty ref under [secrets] %s", provider)
			}
			if seenRefs[ref] {
				return fmt.Errorf("duplicate ref %q under [secrets] %s", ref, provider)
			}
			seenRefs[ref] = true
		}
	}

	if err := validateGit(cfg.Git); err != nil {
		return err
	}

	if err := validateNetwork(cfg.Network); err != nil {
		return err
	}

	return validateMCP(cfg)
}

// validateCustomStep checks that a custom step starts with an allowed instruction.
func validateCustomStep(step string) error {
	trimmed := strings.TrimSpace(step)
	upper := strings.ToUpper(trimmed)
	for _, prefix := range []string{"RUN ", "COPY ", "ADD "} {
		if strings.HasPrefix(upper, prefix) {
			return nil
		}
	}
	return fmt.Errorf(
		"custom step must start with RUN, COPY, or ADD (got %q); "+
			"other instructions (ENV, WORKDIR, USER, etc.) are lost during the single-layer squash",
		trimmed,
	)
}

// ToolSelections converts config tools to tool.ToolSelection for resolution.
func (cfg *Config) ToolSelections() []tool.ToolSelection {
	var sels []tool.ToolSelection
	for name, version := range cfg.Tools {
		sels = append(sels, tool.ToolSelection{
			Name:    name,
			Version: version,
		})
	}
	return sels
}

// ExpandHome replaces a leading ~ with the user's home directory.
func ExpandHome(path string) (string, error) {
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("getting home directory: %w", err)
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}
