package agent

import "fmt"

// Agent represents a supported AI coding agent.
type Agent string

const (
	Antigravity Agent = "antigravity"
	Claude      Agent = "claude"
	Codex       Agent = "codex"
	Copilot     Agent = "copilot"
	Kiro        Agent = "kiro"
	OpenCode    Agent = "opencode"
)

// All returns all supported agents.
func All() []Agent {
	return []Agent{Antigravity, Claude, Codex, Copilot, Kiro, OpenCode}
}

// AllNames returns the string names of all supported agents.
func AllNames() []string {
	agents := All()
	names := make([]string, len(agents))
	for i, a := range agents {
		names[i] = string(a)
	}
	return names
}

// Valid returns true if the agent name is recognized.
func Valid(name string) bool {
	for _, a := range All() {
		if string(a) == name {
			return true
		}
	}
	return false
}

// Parse validates and returns an Agent from a string.
func Parse(name string) (Agent, error) {
	if Valid(name) {
		return Agent(name), nil
	}
	return "", fmt.Errorf("unknown agent %q, must be one of: %v", name, AllNames())
}

// Meta holds metadata for an agent.
type Meta struct {
	Name       Agent
	ConfigDir  string            // project-relative config directory, e.g. ".claude"
	ExtraFiles []string          // extra files to mount, e.g. ".claude.json"
	ExtraDirs  []string          // extra directories to mount, e.g. ".claude-plugin"
	CreateDirs bool              // create ExtraDirs on launch; otherwise mount them only if they exist
	InstallCmd string            // Dockerfile RUN instruction to install the agent
	Entrypoint []string          // container ENTRYPOINT
	ExtraEnv   map[string]string // extra env vars for the container
	DependsOn  []string          // tool names auto-included (e.g. "nodejs" for npm agents)

	// Network says which hosts the agent contacts, for [network]. See NetworkHosts.
	Network NetworkHosts
}

// NetworkHosts are the hosts an agent contacts, for the network rules of
// [network]. Only the hosts that were seen in a real session are listed.
//
// Observed is false for an agent that nobody has watched. Its lists are empty
// then, and mean "not known", not "none": the launch must not treat it as an
// agent that needs nothing. A recording fills them in.
type NetworkHosts struct {
	Observed bool
	// Spike says that the lists come from the spike's session, which was made
	// before this code and through another proxy, and not from the recording
	// steps of netresults.go. Observed with no Spike needs results there.
	Spike bool
	// Always are the hosts the model and the login need. They are allowed
	// whenever [network] is on.
	Always []string
	// Connectors are the hosts of the account connectors. They are allowed
	// only when account_connectors allows a connector.
	Connectors []string
	// Undecided were contacted, and are refused until a session with each
	// refused shows whether the agent still works. They are not allowed.
	Undecided []string
	// Never were contacted and are never allowed, such as telemetry.
	Never []string
}

var registry = map[Agent]Meta{
	Antigravity: {
		Name:       Antigravity,
		ConfigDir:  ".gemini",
		InstallCmd: `RUN curl -fsSL https://antigravity.google/cli/install.sh | bash`,
		Entrypoint: []string{"agy", "--dangerously-skip-permissions"},
	},
	Claude: {
		// install.cjs exits 0 and leaves a stub at bin/claude.exe when npm
		// skipped the platform package (an optional dependency, so a failed
		// download is not an error). The stub exits 1, so the --version check
		// fails the build instead of producing an image whose agent cannot start.
		Name:       Claude,
		ConfigDir:  ".claude",
		ExtraFiles: []string{".claude.json"},
		ExtraDirs:  []string{".claude-plugin"},
		InstallCmd: `RUN npm install -g @anthropic-ai/claude-code@v2.1.358 && node "$(npm root -g)/@anthropic-ai/claude-code/install.cjs" && "$(npm root -g)/@anthropic-ai/claude-code/bin/claude.exe" --version`,
		Entrypoint: []string{"claude", "--dangerously-skip-permissions"},
		DependsOn:  []string{"nodejs"},
		// Seen in a login and a short session on OrbStack: see "What an Agent
		// Contacts" in docs/development/network-controls.md.
		Network: NetworkHosts{
			Observed:   true,
			Spike:      true,
			Always:     []string{"api.anthropic.com", "platform.claude.com"},
			Connectors: []string{"mcp-proxy.anthropic.com"},
			Undecided:  []string{"downloads.claude.ai", "raw.githubusercontent.com", "registry.npmjs.org"},
			Never:      []string{"http-intake.logs.us5.datadoghq.com"},
		},
	},
	Codex: {
		// Codex and Copilot find their platform package (an optional dependency)
		// at launch. --version fails the build when npm skipped it, instead of
		// at launch.
		Name:       Codex,
		ConfigDir:  ".codex",
		InstallCmd: `RUN npm install -g @openai/codex@v0.180.0 && "$(npm prefix -g)/bin/codex" --version`,
		// --disable shell_snapshot: with it on, Codex writes every exported
		// variable, secrets and their values included, to a file in its
		// config directory for the length of the session.
		// --no-daemon: Codex otherwise shares a background server between its
		// sessions, and that server keeps feature settings of its own in the
		// config directory. They differ from the flags that ccodolo passes, so a
		// second launch of a project stopped at a question about restarting it.
		Entrypoint: []string{"codex", "--dangerously-bypass-approvals-and-sandbox", "--disable", "shell_snapshot", "--no-daemon"},
		DependsOn:  []string{"nodejs"},
		// Recorded on OrbStack with a device code login: a pass with unknown = "allow" and a
		// pass with unknown = "deny", where the login, the task and the search worked with
		// the two Always hosts only. auth.openai.com is the login. Storage hosts under
		// oaiusercontent.com and files.openai.com were tried and refused in the deny pass
		// and nothing stopped, and they are in no list, because what they are for is not known.
		Network: NetworkHosts{
			Observed:  true,
			Always:    []string{"chatgpt.com", "auth.openai.com"},
			Undecided: []string{"ab.chatgpt.com", "releases.openai.com"},
		},
	},
	Copilot: {
		Name:       Copilot,
		ConfigDir:  ".copilot",
		InstallCmd: `RUN npm install -g @github/copilot@v1.0.129 && "$(npm prefix -g)/bin/copilot" --version`,
		Entrypoint: []string{"copilot", "--allow-all"},
		DependsOn:  []string{"nodejs"},
	},
	Kiro: {
		Name:       Kiro,
		ConfigDir:  ".kiro",
		InstallCmd: `RUN curl -fsSL https://cli.kiro.dev/install | bash`,
		Entrypoint: []string{"kiro-cli", "chat", "--trust-all-tools"},
		ExtraEnv:   map[string]string{"Q_FAKE_IS_REMOTE": "1"},
	},
	OpenCode: {
		// Same as Claude: bin/opencode.exe is a stub until postinstall.mjs
		// replaces it, and npm 12 skips install scripts by default.
		Name:       OpenCode,
		ConfigDir:  ".opencode",
		InstallCmd: `RUN npm install -g opencode-ai@v1.19.6 && node "$(npm root -g)/opencode-ai/postinstall.mjs" && "$(npm root -g)/opencode-ai/bin/opencode.exe" --version`,
		Entrypoint: []string{"opencode", "--yolo"},
		// Sign-ins live in auth.json here, not under ConfigDir.
		ExtraDirs:  []string{".local/share/opencode"},
		CreateDirs: true,
		DependsOn:  []string{"nodejs"},
	},
}

// LaunchDirs returns the ExtraDirs that must exist on the host before launch.
func (m Meta) LaunchDirs() []string {
	if m.CreateDirs {
		return m.ExtraDirs
	}
	return nil
}

// Get returns the metadata for the given agent.
func Get(a Agent) (Meta, error) {
	m, ok := registry[a]
	if !ok {
		return Meta{}, fmt.Errorf("no metadata for agent %q", a)
	}
	return m, nil
}

// RequiredTools returns tool names that the agent requires (e.g. nodejs for npm-based agents).
func RequiredTools(a Agent) []string {
	m, err := Get(a)
	if err != nil {
		return nil
	}
	return m.DependsOn
}
