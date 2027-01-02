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

## Under `[network]`

With `[network]` on, an agent reaches only the hosts it is allowed. So each agent needs a list of its own hosts, taken from a real session, and four steps that show it works behind the proxy:

1. Log in as a new user.
2. Ask one question that reads a file and edits it.
3. Ask for a web search, and note whether it ran in the container or at the provider.
4. Leave the session open past the life of the token, then ask again.

Each step is recorded for each runtime and each way of signing in that [Authentication](authentication.md#agent-logins) lists. The record is in `internal/agent/netresults.go`, with the version of the agent and the date for every step that was run. This page repeats none of them, so a version bump does not touch it. The table says what the record holds across all runtimes and ways: Passed if every one passed, Failed if any failed, Not run if every one is not run, and Partly otherwise.

| Agent | Login | Task | Search | Refresh | Hosts |
|-------|-------|------|--------|---------|-------|
| `antigravity` | Not run | Not run | Not run | Not run | None |
| `claude` | Partly | Partly | Partly | Not run | From the spike |
| `codex` | Partly | Partly | Partly | Not run | Recorded |
| `copilot` | Not run | Not run | Not run | Not run | None |
| `kiro` | Not run | Not run | Not run | Not run | None |
| `opencode` | Not run | Not run | Not run | Not run | None |

Claude Code and Codex have a record. For Claude Code, a person ran the login, the task and the search with a browser login on Docker, first with `unknown = "allow"` and then with `unknown = "deny"`, and all three passed with only its two hosts allowed. The search ran at the provider. On Apple's runtime, the maintainer ran the task and the search in a real session with `unknown = "deny"` and a browser login that the project already held, so the login step was not run there. The cells say Partly because the token way of signing in was not run, and the refresh step was not waited for. The Claude Code host list comes from one login and a short session in the spike, made before this code existed and through another proxy, and the recorded session contacted the same hosts. For Codex, a person ran the same three steps in the same two passes with a device code login, and they passed with `chatgpt.com` and `auth.openai.com` allowed, which are its list. Storage hosts under `oaiusercontent.com`, and `files.openai.com`, were refused in the second pass and nothing stopped working, so they are in no list. Its other ways of signing in and the refresh step were not run. The other four agents have no list. Their provider's hosts have to be in `allow`, whatever `unknown` is, so they will not work until a person records them with `scripts/verify.sh network-agents`: see [Recording an Agent](development/testing.md#recording-an-agent).

A step that was not run stops nothing, and a launch does not mention it: this table is where to look. For an agent with no host list, a launch warns that no host is allowed for it. A step that failed stops the launch, and says which step, for which way of signing in, with its version and date. Telemetry and update checks are refused unless the agent fails without them.
