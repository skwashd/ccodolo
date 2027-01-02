# Testing

Run `scripts/verify.sh quick` after each change. If it fails, the change is
not done.

## Validate Before Committing

```bash
go vet ./...
go test ./...
golangci-lint run ./...
GOOS=windows go build -o /dev/null ./...   # the binary ships for Windows; catch unix-only imports here

# The same again with the 1Password provider compiled in. Without the tag,
# internal/secrets/onepassword.go is never compiled, tested or linted.
go vet -tags=secrets_1password ./...
go test -tags=secrets_1password ./...
golangci-lint run --build-tags=secrets_1password ./...
```

## `scripts/verify.sh`

`scripts/verify.sh` wraps these checks and prints PASS, FAIL or NOT RUN with a reason for each. It exits nonzero on any FAIL, and NOT RUN is never a pass.

### `quick`

Runs the block above (vet, tests and lint, with and without the tag, and the Windows build). Run it after each change.

In Claude Code, a Stop hook (`.claude/hooks/verify.sh`) runs it when Claude stops with uncommitted changes, and sends Claude back once if it fails. It is a reminder, not a gate. Other agents have only the rule in `AGENTS.md`.

### `agents`

`scripts/verify.sh agents` installs the pinned agents from `internal/agent/agent.go` into `~/.cache/ccodolo-verify/agents` (override with `CCODOLO_VERIFY_AGENTS_DIR`) and launches the real Claude Code, Codex, Copilot and OpenCode against dummy MCP servers and a fake model endpoint.

It needs no Docker and no credentials.

Each check runs three ways: baseline (the unwanted servers must start), with ccodolo (the real `extensions.Plan` and `Apply`, through `scripts/verify/plan`), and with the blocking arguments removed (the check must then fail). Claude Code, Codex, Copilot and OpenCode have the last two so far.

The Claude Code scenario `connectors-list` checks the managed allowlist with dummy servers standing in for claude.ai connectors (no login in CI): Claude Code reads managed settings only from `/etc/claude-code`, so the agent starts in a private mount namespace (`unshare -rm`, else `sudo -n unshare -m`; neither works: NOT RUN) whose `/etc` is a copy holding the file that `Plan` and `Apply` wrote, found through the `mounts` the plan helper prints.

Kiro and Antigravity are not covered (they are not pinned and need a login, so the script prints NOT RUN for each; `--allow-not-run=NAME,...` turns every other NOT RUN into a FAIL, which CI uses; the cover is tested with real git in `internal/extensions/cover_git_test.go`, which `quick` runs).

OpenCode installs its plugin package into every `.opencode` directory on its first start, from the npm registry, so the script starts it once with a five minute limit before the checks.

A removal that another mechanism also covers proves nothing, so each scenario separates them (Codex: the `-c` override for repository servers and plugins, and the `config.toml` edit for the agent's own).

The helper maps container paths such as `/home/coder/.claude` to the throwaway HOME, which is also the project directory.

It installs with `npm install --global=false --location=project --prefix <dir>`, because a user npm config with `global=true` would otherwise install into their home directory.

### `container`

Builds an image and runs basic checks inside it. It builds a second image with `[git]` on, from the sidecar images of `scripts/build-sidecars.sh`, and checks that it holds `ccodolo-agent`, that the lifeline holds a connection, that `session.sh` is still PID 1 and that `docker stop` is still fast. It prints NOT RUN when Docker is missing.

## Manual Checks

No script starts a real agent session in a container. Before a commit, do
these by hand:

- **Build test**: `go build -o /dev/null .`
- **Runtime test**: Create test project and verify agent launches
- **Multi agent test**: Test with 2+ agents if touching agent selection logic
- **Windows**: CI runs vet/test/lint on `windows-latest` but cannot launch a Linux container there. A change to `exec_windows.go`, the mount argv, TTY detection, or the environment handed to the runtime CLI needs a manual launch on a Windows machine with Docker Desktop — including typing into the agent TUI (the #29 symptom)

```bash
# Quick test flow
go build -o ccodolo .
./ccodolo --project test-changes --agent claude --create-new --tools python,uv
# Verify: project dir, ccodolo.toml, container launches with python+uv
exit
./ccodolo --project test-changes --agent copilot  # Test switching

# Test reconfigure with flags
./ccodolo --project test-changes --reconfigure --agent antigravity --tools python:3.12-slim,nodejs
# Verify: ccodolo.toml updated, diff shown before applying

# Test the MCP and connector flags (non-interactive; each changes only its own key)
./ccodolo --project test-changes --reconfigure --mcps= --connectors HubSpot
# Verify: mcp = [] and account_connectors = ["HubSpot"] saved, nothing else changed

# Test reconfigure interactive (manual)
./ccodolo --project test-changes --reconfigure
# Verify: agent and tools screens, then the MCP configuration screen (boxes, orange global entries,
# loading. while the connectors are fetched, r, Add a server), diff + confirmation before saving.
# With any of --agent, --tools, --mcps, --connectors no screen opens at all
```

## The Docs Are Tested Too

`quick` runs `internal/doccheck` and `internal/tool/docs_test.go`, which fail
when the docs drift from the code or a link between pages breaks. What they
check is in [Design](../DESIGN.md#the-docs-are-tested).
