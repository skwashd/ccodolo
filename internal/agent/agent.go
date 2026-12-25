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
	},
	Codex: {
		// Codex and Copilot find their platform package (an optional dependency)
		// at launch. --version fails the build when npm skipped it, instead of
		// at launch.
		Name:       Codex,
		ConfigDir:  ".codex",
		InstallCmd: `RUN npm install -g @openai/codex@v0.180.0 && "$(npm prefix -g)/bin/codex" --version`,
		Entrypoint: []string{"codex", "--dangerously-bypass-approvals-and-sandbox"},
		DependsOn:  []string{"nodejs"},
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
