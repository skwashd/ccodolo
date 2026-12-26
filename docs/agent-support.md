# Agent Support

Six agents, and nearly as many ways to limit an MCP server. This page says
what ccodolo can enforce on each one, and how much of that is tested.

## Supported Agents

- `antigravity`: Google Antigravity CLI
- `claude`: Anthropic Claude Code
- `codex`: OpenAI Codex
- `copilot`: GitHub Copilot CLI
- `kiro`: Kiro AI CLI
- `opencode`: OpenCode AI

## What Each Agent Enforces

ccodolo stops the launch when an agent cannot enforce a key you set. A
project that sets neither `mcp` nor `plugins` launches as before, except that
account connectors are off.

"Tested" means that `scripts/verify.sh agents` starts the real agent with
dummy MCP servers and a fake model, and that CI (`validate.yml`) runs it on
every pull request and every push to a branch other than `main`. It runs the version pinned in `internal/agent/agent.go`, so a
version bump runs it too. This README gives no version numbers: the pin is the
one place that names one. Kiro and Antigravity are not pinned and need a login,
so nothing tests them against the real agent.

| Agent | `mcp` | `plugins` | `account_connectors` |
|-------|-------|-----------|----------------------|
| `claude` | Enforced (tested). With `account_connectors = true`, plugin servers still load unless `plugins` is set | Enforced (tested) | Off unless set, and `true` loads all. A list loads only the listed ones and needs `mcp` (tested with a real login outside a container; not in one) |
| `codex` | Enforced (tested). Plugin servers still load unless `plugins` is set | Enforced, per plugin and with `[]` (tested) | `--disable apps`. A list turns on only the listed apps (tested against a fake backend; untested with a real login) |
| `copilot` | Enforced (tested). Plugin servers still load unless `plugins` is set | Enforced (tested) | `--disable-builtin-mcps` (flag accepted; untested with a real account). A list is not applied |
| `opencode` | Enforced (tested) | Only `[]`, none of the configured ones listed (or none configured), or all listed (tested); otherwise stops the launch | Stops the launch for a saved `.well-known` login when `mcp` or a list is set (tested with fake account servers). Servers from an organisation account are not limited |
| `kiro` | Enforced by a covered repository file and a project file (documented, not tested; latest release, not pinned). Stops the launch for repository settings it cannot cover | Stops the launch | A list is not enforced: a notice says so (documented, not tested) |
| `antigravity` | Same (documented, not tested). Stops the launch for a server that needs a variable | Stops the launch | A list is not enforced: a notice says so (documented, not tested) |
