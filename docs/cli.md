# Command Reference

One command does nearly everything. The only thing it insists on is a project
name.

```bash
ccodolo --project <project-name> [OPTIONS] [-- extra-agent-args]
```

## Options

| Flag | Description | Default |
|------|-------------|---------|
| `--project <name>` | Project name (required) | — |
| `--workdir <path>` | Working directory to mount | Current directory |
| `--agent <name>` | Agent to use | `claude` (or from configuration) |
| `--tools <list>` | Comma separated dev tools (supports version pinning: `python:3.12-slim`) | Interactive TUI |
| `--create-new` | Skip confirmation for new project | — |
| `--reconfigure` | Update agent, tools, MCP servers and account connectors for existing project | — |
| `--mcps <list>` | Comma separated MCP servers to load. Saved as the project's `mcp`. Each must be defined under `[mcp_servers]` (or be `github-mcp-server`). An empty value (`--mcps=`) saves `mcp = []`, no servers. For a new project or with `--reconfigure` | Interactive screen |
| `--connectors <list>` | Comma separated account connectors to turn on. Saved as the project's `account_connectors`. Names may contain spaces (`Google Calendar`). An empty value saves `[]`, none. For a new project or with `--reconfigure` | Interactive screen |
| `--exec` | Attach to existing container | — |
| `--rebuild` | Force image rebuild | — |
| `--build-only` | Build image without launching | — |
| `--secrets <provider>:<ref>` | Fetch secrets from this source for this run, instead of the sources in `[secrets]`. Repeatable. Never saved to `ccodolo.toml`. See [Secrets](secrets.md) | From configuration |
| `--no-secrets` | Skip the sources in `[secrets]` for this run | — |
| `--focus <sentence>` | What this session is for, in a sentence or two, for this run. The judge of `[network]` compares each request with it, in place of the `focus` key. Never saved to `ccodolo.toml`. See [The Focus of a Session](network.md#the-focus-of-a-session) | `focus` from configuration, or a generic focus |

## Subcommands

ccodolo also has a `version` subcommand, which prints the build version, the
commit hash, and the build date, then the secrets providers in this build
(`secrets: none` or `secrets: 1password`). There is no `--version` flag.

The `repair-worktrees` subcommand fixes git worktree links after container
use — see [Git Worktrees](git-worktrees.md). It takes an optional `--workdir`
flag (defaults to the current directory); any directory inside the
repository works, since the worktree conventions are resolved from the
repository root.

The `dashboard` subcommand shows all running sessions in a live dashboard —
see [Dashboard](sessions.md#dashboard). It takes no flags. The old `--dashboard` flag
still works but is deprecated: it prints a warning to stderr and will be
removed in a future release.

The `dump` subcommand prints the merged config for a project as TOML: the
global `~/.ccodolo/ccodolo.toml` merged with the project's `ccodolo.toml` (see
[Merge semantics](configuration.md#merge-semantics-global--project)). It takes `--project
<name>` (required). It builds nothing, starts no container, and changes no
file. A comment at the top gives the path of each file. A comment on each
entry says which file it came from, `global` or `project`. If the entry
replaced a value from the global file, the comment also shows the old value.
The same applies to a volume that replaced an earlier volume with the same
`container` path in the same file. If the global file lists a `container`
path more than once, the launch mounts it more than once and the container
fails to start. `dump` prints each copy and marks the repeats as
`duplicate container path`. An agent that neither file sets shows as
`default`. Each name in `mcp` and `plugins`, and each field of a
server in `mcp_servers`, is marked the same way; see
[MCP servers](mcp-servers.md). The `[git]` section, and each
`[[git.hosts]]` entry, is marked the same way; see [Git Keys](git-keys.md). The `[network]` section and each entry in it are marked the same way; see [Network Controls](network.md). If the merged
config is invalid, `dump` still prints it, then reports the error and exits
with a nonzero status. A project that still has an old `ccodolo.config` must
be migrated first (see [Migration from
ccodolo.config](configuration.md#migration-from-ccodoloconfig)).

The `net` subcommand shows what the proxy refused, and allows or denies a host while a session runs: see
[Changing the Rules While a Session Runs](network.md#changing-the-rules-while-a-session-runs). It has four
subcommands, and each takes `--project <name>` (required).

| Command | What it does |
|---------|--------------|
| `net log` | Shows what the proxy refused, newest last. `--all` shows every line, allowed requests too, from every kept session. `--follow` goes on until Ctrl+C. |
| `net allow <entry>` | Adds an entry to `allow` in the project's `ccodolo.toml`, and reloads each running proxy of the project. |
| `net deny <entry>` | The same for `deny`. It closes the open connections to the host that it can, and says which it could not. |
| `net status` | Shows the saved rules, and whether each running session has loaded them. |

`net allow` and `net deny` change inspected web access only. They refuse a `tcp` entry and say to edit the file and
start a new session. They need `[network]` on for the project.

The `completion` subcommand prints a shell completion script: see
[Shell Completion](install.md#shell-completion).

## Flag Combinations

`--secrets` cannot combine with `--exec`, `--build-only`, or `--no-secrets`.
Secrets are set when a container starts: `--exec` attaches to one that is
already running, and `--build-only` never starts one.

`--focus` cannot combine with `--exec` or `--build-only`, for the same reason: the
focus is given to the proxy when a session starts. It is refused for a project
whose `[network]` does not have `unknown = "judge"`.

`--reconfigure` cannot combine with `--create-new`, `--exec`, or
`--build-only`. If you run `--reconfigure` with no terminal attached, for
example inside a script, you must also pass `--agent`, `--tools`, `--mcps`,
`--connectors`, or any of them.

`--reconfigure` with any of `--agent`, `--tools`, `--mcps` or `--connectors`
shows no screens, in a terminal or not. ccodolo applies the flags you gave,
shows the summary, and in a terminal asks you to confirm. A key without a flag
is never changed. With none of the four flags, in a terminal, `--reconfigure`
shows the agent screen, the tools screen and the MCP configuration screen, in
that order. A new project shows the MCP configuration screen after the tools
screen, unless you gave `--tools`, `--mcps` or `--connectors`.

`--mcps` and `--connectors` change only their own key. They cannot combine
with `--exec` or `--build-only`, and on an existing project they need
`--reconfigure`. A project list only adds to a list in the global config. The
flag's names are added to the global entries, and entries the global config
already has are not written to the project file. An empty value turns the
global entries off too. For Claude Code, connector names also need `mcp` to
be set: add `--mcps` (`--mcps=` for no servers). `account_connectors = true`
is set by the screen (tick the first box and leave the limit off) or in the
config file, not by a flag.

`--reconfigure` with none of those flags opens the MCP configuration screen:
see [The MCP Configuration Screen](mcp-servers.md#the-mcp-configuration-screen).

## Examples

```bash
# Create project with specific tools (no TUI)
ccodolo --project myapp --create-new --tools python,uv,terraform

# Create project with pinned tool versions
ccodolo --project myapp --create-new --tools python:3.12-slim,nodejs:22-slim

# Use existing project (agent from ccodolo.toml)
ccodolo --project myapp

# Switch agent for a session
ccodolo --project myapp --agent antigravity

# Reconfigure existing project (interactive TUI)
ccodolo --project myapp --reconfigure

# Reconfigure via flags (non-interactive)
ccodolo --project myapp --reconfigure --agent antigravity --tools python,uv,terraform

# Choose MCP servers and account connectors (non-interactive)
ccodolo --project myapp --reconfigure --mcps linear,github --connectors HubSpot,Gmail

# Attach to running container
ccodolo --project myapp --exec

# Show the merged global + project config
ccodolo dump --project myapp

# Watch and manage every running session
ccodolo dashboard

# See what the proxy refused, and allow a host without a restart
ccodolo net log --project myapp
ccodolo net allow --project myapp docs.example.com

# Pass flags directly to the agent
ccodolo --project myapp -- -p "Refactor the auth module"

# Launch with secrets from a 1Password Environment (needs the ccodolo-1password build)
ccodolo --project my-app --secrets 1password:my.1password.com/<env-id>

# Build image for CI/CD
IMAGE=$(ccodolo --project myapp --build-only)

# Force rebuild after configuration changes
ccodolo --project myapp --rebuild
```
