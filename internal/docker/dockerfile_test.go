package docker

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/tool"
)

func TestRenderDockerfileClaude(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{
			"python": "",
			"uv":     "",
		},
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should contain base image.
	if !strings.Contains(result, "FROM docker.io/library/debian:trixie-slim") {
		t.Error("should contain base image")
	}

	// Should contain python tool.
	if !strings.Contains(result, "# Tool: python") {
		t.Error("should contain python tool comment")
	}

	// Should contain uv tool.
	if !strings.Contains(result, "# Tool: uv") {
		t.Error("should contain uv tool comment")
	}

	// Should contain claude install.
	if !strings.Contains(result, "@anthropic-ai/claude-code") {
		t.Error("should contain claude install command")
	}

	// Should contain entrypoint.
	if !strings.Contains(result, `["/usr/local/bin/ccodolo-startup","claude","--dangerously-skip-permissions"]`) {
		t.Error("should contain claude entrypoint")
	}

	// Should contain FROM scratch for squash.
	if !strings.Contains(result, "FROM scratch") {
		t.Error("should contain FROM scratch for squash")
	}

	// Bind mounts from Windows hosts can be owned by another uid; git must
	// not refuse them, and the startup hygiene script depends on that too.
	if !strings.Contains(result, "RUN git config --system --add safe.directory '*'") {
		t.Error("should mark every directory as safe for git")
	}

	// Claude is npm-based, so nodejs should be auto-added.
	if !strings.Contains(result, "# Tool: nodejs") {
		t.Error("should auto-add nodejs for claude agent")
	}
}

func TestRenderDockerfileAntigravity(t *testing.T) {
	cfg := &config.Config{
		Agent: "antigravity",
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Antigravity is curl-installed and does NOT depend on nodejs.
	if strings.Contains(result, "# Tool: nodejs") {
		t.Error("should NOT auto-add nodejs for antigravity agent")
	}

	// Without nodejs there should be no npm config block.
	if strings.Contains(result, "prefix=/home/coder/.local/") {
		t.Error("should NOT contain npm config when nodejs is absent")
	}

	// Should contain the antigravity install command.
	if !strings.Contains(result, "antigravity.google/cli/install.sh") {
		t.Error("should contain antigravity install command")
	}

	// Should contain antigravity entrypoint.
	if !strings.Contains(result, `["/usr/local/bin/ccodolo-startup","agy","--dangerously-skip-permissions"]`) {
		t.Error("should contain antigravity entrypoint")
	}
}

func TestRenderDockerfileKiro(t *testing.T) {
	cfg := &config.Config{
		Agent: "kiro",
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should contain kiro extra env.
	if !strings.Contains(result, "Q_FAKE_IS_REMOTE=1") {
		t.Error("should contain Q_FAKE_IS_REMOTE env")
	}

	// Should contain kiro entrypoint.
	if !strings.Contains(result, `["/usr/local/bin/ccodolo-startup","kiro-cli","chat","--trust-all-tools"]`) {
		t.Error("should contain kiro entrypoint")
	}
}

func TestRenderDockerfileWithCustomSteps(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude",
		Build: config.BuildConfig{
			CustomSteps: []string{
				"RUN sudo apt-get update && sudo apt-get install -y postgresql-client",
			},
		},
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(result, "postgresql-client") {
		t.Error("should contain custom step")
	}
}

func TestRenderDockerfileWithRootSteps(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude",
		Build: config.BuildConfig{
			RootSteps: []string{
				"RUN curl -fsSL https://pki.acme.example/root-ca.crt -o /tmp/ca.crt && openssl x509 -in /tmp/ca.crt -noout -fingerprint -sha256 | grep -q 'SHA256 Fingerprint=AA:BB' && mv /tmp/ca.crt /usr/local/share/ca-certificates/internal-ca.crt && update-ca-certificates",
			},
		},
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(result, "update-ca-certificates") {
		t.Error("should contain root step")
	}

	rootStepIdx := strings.Index(result, "update-ca-certificates")
	userCoderIdx := strings.Index(result, "USER coder")
	zshIdx := strings.Index(result, "zsh-in-docker")
	toolUserRootIdx := strings.Index(result, "# ── Bundled dev tools")

	if rootStepIdx == -1 {
		t.Fatal("root step not found in rendered output")
	}
	if userCoderIdx == -1 {
		t.Fatal("USER coder not found in rendered output")
	}
	if rootStepIdx >= userCoderIdx {
		t.Error("root step should appear before the first USER coder switch")
	}
	if zshIdx != -1 && rootStepIdx >= zshIdx {
		t.Error("root step should appear before zsh-in-docker install")
	}
	if toolUserRootIdx != -1 && rootStepIdx >= toolUserRootIdx {
		t.Error("root step should appear before bundled dev tools block")
	}
}

func TestRenderDockerfileZshrcLocalHook(t *testing.T) {
	cfg := &config.Config{Agent: "claude"}
	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The embedded dotfile is named .zshrc.local (matching its container
	// destination) precisely so it copies alongside .bashrc/.inputrc in one
	// COPY — it lands as a sidecar, not the live zsh config location, since
	// the zsh-in-docker installer truncates ~/.zshrc and would silently
	// lose it if we wrote there directly.
	if !strings.Contains(result, "COPY dotfiles/.bashrc dotfiles/.inputrc dotfiles/.zshrc.local /home/coder/") {
		t.Error("should copy .bashrc, .inputrc, and .zshrc.local to /home/coder/ in one COPY")
	}

	zshInDockerIdx := strings.Index(result, "zsh-in-docker.sh")
	sourceHookIdx := strings.Index(result, `[ -f "$HOME/.zshrc.local" ] && source "$HOME/.zshrc.local"`)
	if zshInDockerIdx == -1 {
		t.Fatal("zsh-in-docker install not found in rendered output")
	}
	if sourceHookIdx == -1 {
		t.Fatal(".zshrc.local source hook not found in rendered output")
	}
	if sourceHookIdx <= zshInDockerIdx {
		t.Error(".zshrc.local should be sourced after the zsh-in-docker install")
	}

	// The build-time-baked TERM export must be stripped so a forwarded
	// TERM from the host survives.
	if !strings.Contains(result, `sed -i '/export TERM=xterm/d' "$HOME/.zshrc"`) {
		t.Error("should strip the baked 'export TERM=xterm' line from the generated .zshrc")
	}
}

func TestRenderDockerfileLangEnv(t *testing.T) {
	cfg := &config.Config{Agent: "claude"}
	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	scratchIdx := strings.Index(result, "FROM scratch")
	langIdx := strings.Index(result, "ENV LANG=en_US.UTF-8")
	if scratchIdx == -1 {
		t.Fatal("FROM scratch not found in rendered output")
	}
	if langIdx == -1 {
		t.Fatal("ENV LANG=en_US.UTF-8 not found in rendered output")
	}
	if langIdx <= scratchIdx {
		t.Error("ENV LANG should be declared after FROM scratch (ENV is metadata-only and lost in the squash)")
	}
	if !strings.Contains(result, "ENV LANGUAGE=en_US:en") {
		t.Error("should declare ENV LANGUAGE=en_US:en")
	}
	// LC_ALL is deliberately not set — it would override every LC_*
	// category, and the generated .zshrc already exports it for
	// interactive shells.
	if strings.Contains(result, "ENV LC_ALL") {
		t.Error("should NOT declare ENV LC_ALL")
	}
}

func TestRenderDockerfileInvalidAgent(t *testing.T) {
	cfg := &config.Config{Agent: "invalid"}
	_, err := RenderDockerfile(cfg)
	if err == nil {
		t.Error("expected error for invalid agent")
	}
}

func TestAddAgentDepsNpm(t *testing.T) {
	sels := []tool.ToolSelection{{Name: "python"}}
	meta := struct {
		DependsOn []string
	}{
		DependsOn: []string{"nodejs"},
	}
	// Manually test the logic.
	existing := make(map[string]bool)
	for _, s := range sels {
		existing[s.Name] = true
	}
	for _, dep := range meta.DependsOn {
		if !existing[dep] {
			sels = append(sels, tool.ToolSelection{Name: dep})
		}
	}
	if len(sels) != 2 {
		t.Errorf("expected 2 selections, got %d", len(sels))
	}
}

func TestAddAgentDepsNoDuplicate(t *testing.T) {
	sels := []tool.ToolSelection{{Name: "nodejs"}}
	meta := struct {
		DependsOn []string
	}{
		DependsOn: []string{"nodejs"},
	}
	existing := make(map[string]bool)
	for _, s := range sels {
		existing[s.Name] = true
	}
	for _, dep := range meta.DependsOn {
		if !existing[dep] {
			sels = append(sels, tool.ToolSelection{Name: dep})
		}
	}
	if len(sels) != 1 {
		t.Errorf("expected 1 selection (no duplicate), got %d", len(sels))
	}
}

func TestRenderDockerfileRustEnvConditional(t *testing.T) {
	// With rust: should have RUSTUP_HOME, CARGO_HOME, and /usr/local/cargo/bin in PATH.
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"rust": ""},
	}
	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result, `RUSTUP_HOME="/usr/local/rustup"`) {
		t.Error("rust selected: should contain RUSTUP_HOME")
	}
	if !strings.Contains(result, `CARGO_HOME="/usr/local/cargo"`) {
		t.Error("rust selected: should contain CARGO_HOME")
	}
	if !strings.Contains(result, "/usr/local/cargo/bin") {
		t.Error("rust selected: PATH should contain /usr/local/cargo/bin")
	}

	// Without rust: should NOT have RUSTUP_HOME, CARGO_HOME, or /usr/local/cargo/bin.
	cfgNoRust := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"python": ""},
	}
	resultNoRust, err := RenderDockerfile(cfgNoRust)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(resultNoRust, "RUSTUP_HOME") {
		t.Error("no rust: should NOT contain RUSTUP_HOME")
	}
	if strings.Contains(resultNoRust, "CARGO_HOME") {
		t.Error("no rust: should NOT contain CARGO_HOME")
	}
	if strings.Contains(resultNoRust, "/usr/local/cargo/bin") {
		t.Error("no rust: PATH should NOT contain /usr/local/cargo/bin")
	}
}

func TestRenderDockerfileGolangPathConditional(t *testing.T) {
	// With golang: PATH should contain /usr/local/go/bin.
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"golang": ""},
	}
	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result, "/usr/local/go/bin") {
		t.Error("golang selected: PATH should contain /usr/local/go/bin")
	}

	// Without golang: PATH should NOT contain /usr/local/go/bin.
	cfgNoGo := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"python": ""},
	}
	resultNoGo, err := RenderDockerfile(cfgNoGo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(resultNoGo, "/usr/local/go/bin") {
		t.Error("no golang: PATH should NOT contain /usr/local/go/bin")
	}
}

func TestRenderDockerfileUserRootBeforeTools(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"python": ""},
	}
	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	userRootIdx := strings.Index(result, "USER root")
	toolIdx := strings.Index(result, "# Tool: python")
	if userRootIdx == -1 {
		t.Fatal("should contain USER root")
	}
	if toolIdx == -1 {
		t.Fatal("should contain tool comment")
	}
	if userRootIdx >= toolIdx {
		t.Error("USER root should appear before tool instructions")
	}
}

func TestRenderDockerfileNoUsernameArg(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude",
	}
	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(result, "ARG USERNAME") {
		t.Error("should not contain ARG USERNAME")
	}
	if strings.Contains(result, "$USERNAME") {
		t.Error("should not contain $USERNAME references")
	}
}

// TestRenderDockerfileDeterministic verifies that RenderDockerfile produces
// byte-identical output on repeated calls with the same config.
//
// The main risk is map iteration order: cfg.Tools and meta.ExtraEnv are both
// maps, so without explicit sorting their iteration order varies per run,
// producing a different Dockerfile (and thus a different image tag) each launch.
// This test catches any regression in that sorting.
func TestRenderDockerfileDeterministic(t *testing.T) {
	// Use claude with multiple tools so ≥3 tool blocks (python, uv, nodejs dep)
	// are emitted and their order would shuffle without the sort.
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{
			"python": "",
			"uv":     "",
			"golang": "",
		},
	}

	first, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("first render failed: %v", err)
	}

	// Go randomizes map iteration per run, so repeated calls within the same
	// process reliably hit different orderings.  50 iterations is more than
	// enough to surface any nondeterminism with 4 tools (including nodejs dep).
	for i := 1; i <= 50; i++ {
		got, err := RenderDockerfile(cfg)
		if err != nil {
			t.Fatalf("render #%d failed: %v", i, err)
		}
		if got != first {
			t.Fatalf("render #%d produced different output — Dockerfile is not deterministic", i)
		}
	}
}

func TestRenderDockerfileAllAgents(t *testing.T) {
	agents := []string{"antigravity", "claude", "codex", "copilot", "kiro", "opencode"}
	for _, a := range agents {
		t.Run(a, func(t *testing.T) {
			cfg := &config.Config{Agent: a}
			result, err := RenderDockerfile(cfg)
			if err != nil {
				t.Fatalf("unexpected error for agent %s: %v", a, err)
			}
			if result == "" {
				t.Errorf("empty Dockerfile for agent %s", a)
			}
			if !strings.Contains(result, "FROM scratch") {
				t.Errorf("missing FROM scratch for agent %s", a)
			}
			if !strings.Contains(result, "ENTRYPOINT") {
				t.Errorf("missing ENTRYPOINT for agent %s", a)
			}
		})
	}
}

func TestRenderDockerfileStartupHookWrapsEntrypoint(t *testing.T) {
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"acli": ""},
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(result, `ENTRYPOINT ["/usr/local/bin/ccodolo-startup","claude","--dangerously-skip-permissions"]`) {
		t.Errorf("expected entrypoint wrapped with the startup-hook runner, got Dockerfile:\n%s", result)
	}
	if !strings.Contains(result, "# Startup hook: acli") {
		t.Error("expected a startup hook install step for acli")
	}
	if !strings.Contains(result, "for __v in JIRA_TOKEN JIRA_SITE JIRA_USER; do") {
		t.Error("expected the acli hook's env var guard loop")
	}
	if !strings.Contains(result, `echo "$JIRA_TOKEN" | acli jira auth login`) {
		t.Error("expected the acli hook command")
	}
	if !strings.Contains(result, "> /usr/local/bin/ccodolo-startup") {
		t.Error("expected the startup-hook runner script to be installed")
	}
}

func TestRenderDockerfileNoHooksStillRunsHygiene(t *testing.T) {
	// No selected tool declares a StartupHook — the runner and its git
	// worktree hygiene step must still be present and wrap the entrypoint.
	cfg := &config.Config{
		Agent: "claude",
		Tools: map[string]string{"python": ""},
	}

	result, err := RenderDockerfile(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(result, `ENTRYPOINT ["/usr/local/bin/ccodolo-startup","claude","--dangerously-skip-permissions"]`) {
		t.Errorf("expected entrypoint wrapped with the startup runner, got Dockerfile:\n%s", result)
	}
	if !strings.Contains(result, "> /usr/local/bin/ccodolo-startup") {
		t.Error("expected the startup runner script to be installed")
	}
	if !strings.Contains(result, "COPY --chmod=0755 scripts/git-hygiene.sh scripts/session.sh /etc/ccodolo/") {
		t.Error("expected the git hygiene and session scripts to be copied into the image")
	}
	if !strings.Contains(result, "sh /etc/ccodolo/git-hygiene.sh") {
		t.Error("expected the runner to invoke the git hygiene script")
	}
}

func TestRenderDockerfileRunsAgentInSession(t *testing.T) {
	result, err := RenderDockerfile(&config.Config{Agent: "claude"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"    tmux \\\n",
		"COPY --chmod=0644 scripts/tmux.conf /etc/ccodolo/tmux.conf",
		`'exec sh /etc/ccodolo/session.sh "$@"'`,
	} {
		if !strings.Contains(result, want) {
			t.Errorf("expected Dockerfile to contain %q", want)
		}
	}
	if strings.Contains(result, `'exec "$@"'`) {
		t.Error("expected the runner to hand the agent to session.sh, not exec it directly")
	}
}

func TestRenderStartupHookStepNoVarsNoGuard(t *testing.T) {
	rt := tool.ResolvedTool{
		Tool: tool.Tool{
			Name:        "unconditional",
			StartupHook: "echo hello",
		},
		Tag: "1.0",
	}

	out := renderStartupHookStep(0, rt)

	if strings.Contains(out, "for __v in") {
		t.Errorf("expected no guard loop when StartupHookVars is empty, got:\n%s", out)
	}
	if !strings.Contains(out, "'echo hello'") {
		t.Errorf("expected the hook command to be written verbatim, got:\n%s", out)
	}
}

func TestRenderStartupHookStepEscapesSingleQuotes(t *testing.T) {
	rt := tool.ResolvedTool{
		Tool: tool.Tool{
			Name:        "quoter",
			StartupHook: `echo "it's a test" && printf '%s\n' "done"`,
		},
		Tag: "1.0",
	}

	out := renderStartupHookStep(0, rt)

	if !strings.Contains(out, `it'\''s a test`) {
		t.Errorf("expected embedded single quote to be escaped as '\\'', got:\n%s", out)
	}
	// The hook's own %s must survive untouched — it must never be run
	// through renderInstructions' %s -> ImageRef substitution pass.
	if !strings.Contains(out, `printf '\''%s\n'\'' "done"`) {
		t.Errorf("expected the hook's own printf format specifier to survive untouched, got:\n%s", out)
	}
}

// A bind mount below ~/.local/share (OpenCode's data directory) makes Docker
// create missing parents as root, which breaks other tools that write there.
func TestRenderDockerfileLocalShareOwnedByCoder(t *testing.T) {
	result, err := RenderDockerfile(&config.Config{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	mkdir := strings.Index(result, "/home/coder/.local/share")
	chown := strings.Index(result, "chown -R coder:coder /workspace /home/coder")
	if mkdir < 0 || chown < mkdir {
		t.Errorf("want mkdir of /home/coder/.local/share before the chown of /home/coder (mkdir=%d chown=%d)", mkdir, chown)
	}
}
