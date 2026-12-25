# CCoDoLo: Multi-Agent Coding Environment

CCoDoLo runs AI coding assistants in sandboxed Docker containers, in YOLO
mode. Each project gets an isolated container with only the agent and the
dev tools you need.

The name combines Claude Code, Docker, and YOLO — the three original
components of the environment.

## Contents

- [Prerequisites](#prerequisites)
- [Quickstart](#quickstart)
- [Supported Agents](#supported-agents)
- [Command](#command)
- [Sessions and Dashboard](#sessions-and-dashboard)
- [Configuration](#configuration)
  - [MCP servers](#mcp-servers)
  - [Plugins](#plugins)
  - [Account connectors](#account-connectors)
  - [Agent support](#agent-support)
  - [A covered repository file](#a-covered-repository-file)
  - [Config backups](#config-backups)
- [Dev Tools](#dev-tools)
- [Custom Tools](#custom-tools)
- [Custom Build Steps](#custom-build-steps)
- [Project Directories](#project-directories)
- [Git Worktrees](#git-worktrees)
- [Image Architecture](#image-architecture)
- [Shell Support](#shell-support)
- [Authentication](#authentication)
  - [Agent logins](#agent-logins)
- [Project Templates](#project-templates)
- [Troubleshooting](#troubleshooting)
- [Migrating from the Shell Script](#migrating-from-the-shell-script)
- [License](#license)

## Prerequisites

- [Docker](https://docs.docker.com/get-docker/) installed and running
- Windows: Docker Desktop with the Hyper-V or WSL2 backend, run from Windows
  Terminal or PowerShell — see [Windows](#windows) for the file sharing
  setup and the known limitations
- Experimental: on macOS 26 with Apple Silicon, [Apple's container CLI](https://github.com/apple/container)
  can replace Docker — see [Container runtime](#container-runtime-experimental)

## Quickstart

### Install

```bash
# macOS — Homebrew (notarized universal binary, recommended for macOS)
brew install --cask skwashd/tap/ccodolo

# Using Go
go install github.com/skwashd/ccodolo@latest

# Or download a pre-built binary from GitHub releases:
# 1. Download the archive for your OS/architecture from:
#    https://github.com/skwashd/ccodolo/releases/latest
#    macOS: ccodolo_*_darwin_all.tar.gz  (universal binary, runs on Intel and Apple Silicon)
#    Linux: ccodolo_*_linux_amd64.tar.gz or ccodolo_*_linux_arm64.tar.gz
#    Windows: ccodolo_*_windows_amd64.zip or ccodolo_*_windows_arm64.zip
#      (Expand-Archive the zip and put ccodolo.exe on your PATH)
# 2. Extract and move to a directory in your PATH:
tar xzf ccodolo_*.tar.gz
sudo mv ccodolo /usr/local/bin/
# Or install to a user-local directory (no sudo required):
mkdir -p ~/.local/bin && mv ccodolo ~/.local/bin/
# Ensure ~/.local/bin is in your PATH (add to ~/.bashrc or ~/.zshrc):
# export PATH="$HOME/.local/bin:$PATH"
```

> **macOS note:** Apple signs and notarizes release binaries with a
> Developer ID certificate. An archive downloaded through a browser passes
> Gatekeeper's online check on first run, which needs network access to
> Apple's servers. A binary installed with `go install`, or downloaded with
> `curl` or `wget`, carries no quarantine flag, so Gatekeeper does not run
> for those paths.

#### The 1Password build

`ccodolo-1password` is the same program with one addition: it can fetch
secrets from 1Password at launch (see [Secrets](#secrets)). Install it
instead of `ccodolo` if you want that. It is a separate build because the
1Password SDK makes the binary about 18 MB larger. Both install a command
named `ccodolo`, so install only one of them.

```bash
# macOS — Homebrew. The two casks conflict; uninstall ccodolo first.
brew install --cask skwashd/tap/ccodolo-1password

# Using Go. macOS and Linux need a C compiler, because the build uses cgo.
go install -tags secrets_1password github.com/skwashd/ccodolo@latest

# Or download an archive from GitHub releases and install it as above:
#    macOS: ccodolo-1password_*_darwin_all.tar.gz
#    Linux: ccodolo-1password_*_linux_amd64.tar.gz or ccodolo-1password_*_linux_arm64.tar.gz
#    Windows: ccodolo-1password_*_windows_amd64.zip or ccodolo-1password_*_windows_arm64.zip
```

`ccodolo version` shows which one you have: its second line is
`secrets: 1password` for this build and `secrets: none` for the default one.

On macOS, the release build of `ccodolo-1password` is signed with one extra
entitlement, `com.apple.security.cs.disable-library-validation`. Without it,
macOS does not let ccodolo load the 1Password app's library, because
AgileBits signed that library and not ccodolo's developer. Before ccodolo
loads the library, it checks that the library is signed by AgileBits, and it
stops if the check fails. Install from the Homebrew cask or the release
archive. If you re-sign the binary, keep the entitlement.

### Build from source

```bash
git clone https://github.com/skwashd/ccodolo.git
cd ccodolo
go build -o ccodolo .
# Optionally move to a directory in your PATH:
sudo mv ccodolo /usr/local/bin/
```

To include the 1Password secrets provider, build with
`go build -tags secrets_1password -o ccodolo .` instead. On macOS and Linux
this needs cgo, so a C compiler must be installed.

### Launch

```bash
cd /path/to/your/repo
ccodolo --project my-first-project --create-new
```

The interactive TUI lets you select dev tools. The container starts with
Claude Code, the default agent. ccodolo mounts your working directory at
`/workspace/my-first-project/<repo>` inside the container.

## Supported Agents

- **antigravity** - Google Antigravity CLI
- **claude** - Anthropic Claude Code
- **codex** - OpenAI Codex
- **copilot** - GitHub Copilot CLI
- **kiro** - Kiro AI CLI
- **opencode** - OpenCode AI

## Command

```bash
ccodolo --project <project-name> [OPTIONS] [-- extra-agent-args]
```

### Options

| Flag | Description | Default |
|------|-------------|---------|
| `--project <name>` | Project name (required) | — |
| `--workdir <path>` | Working directory to mount | Current directory |
| `--agent <name>` | Agent to use | `claude` (or from configuration) |
| `--tools <list>` | Comma-separated dev tools (supports version pinning: `python:3.12-slim`) | Interactive TUI |
| `--create-new` | Skip confirmation for new project | — |
| `--reconfigure` | Update agent, tools, MCP servers and account connectors for existing project | — |
| `--mcps <list>` | Comma-separated MCP servers to load. Saved as the project's `mcp`. Each must be defined under `[mcp_servers]` (or be `github-mcp-server`). An empty value (`--mcps=`) saves `mcp = []`, no servers. For a new project or with `--reconfigure` | Interactive screen |
| `--connectors <list>` | Comma-separated account connectors to turn on. Saved as the project's `account_connectors`. Names may contain spaces (`Google Calendar`). An empty value saves `[]`, none. For a new project or with `--reconfigure` | Interactive screen |
| `--exec` | Attach to existing container | — |
| `--rebuild` | Force image rebuild | — |
| `--build-only` | Build image without launching | — |
| `--secrets <provider>:<ref>` | Fetch secrets from this source for this run, instead of the sources in `[secrets]`. Repeatable. Never saved to `ccodolo.toml`. See [Secrets](#secrets) | From configuration |
| `--no-secrets` | Skip the sources in `[secrets]` for this run | — |

ccodolo also has a `version` subcommand, which prints the build version, the
commit hash, and the build date, then the secrets providers in this build
(`secrets: none` or `secrets: 1password`). There is no `--version` flag.

The `repair-worktrees` subcommand fixes git worktree links after container
use — see [Git Worktrees](#git-worktrees). It takes an optional `--workdir`
flag (defaults to the current directory); any directory inside the
repository works, since the worktree conventions are resolved from the
repository root.

The `dashboard` subcommand shows all running sessions in a live dashboard —
see [Dashboard](#dashboard). It takes no flags. The old `--dashboard` flag
still works but is deprecated: it prints a warning to stderr and will be
removed in a future release.

The `dump` subcommand prints the merged config for a project as TOML: the
global `~/.ccodolo/ccodolo.toml` merged with the project's `ccodolo.toml` (see
[Merge semantics](#merge-semantics-global--project)). It takes `--project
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
[MCP servers](#mcp-servers). If the merged
config is invalid, `dump` still prints it, then reports the error and exits
with a non-zero status. A project that still has an old `ccodolo.config` must
be migrated first (see [Migration from
ccodolo.config](#migration-from-ccodoloconfig)).

The `completion` subcommand prints a shell completion script for `bash`,
`zsh`, `fish`, or `powershell`. With it loaded, `--project <TAB>` completes
the names of existing projects and `--agent <TAB>` completes the supported
agents. The Homebrew cask installs the bash, zsh, and fish scripts for you;
they load if your shell is set up for
[Homebrew completions](https://docs.brew.sh/Shell-Completion). For other
installs, load the script yourself. For example, add this to `~/.zshrc`:

```zsh
source <(ccodolo completion zsh)
```

Run `ccodolo completion <shell> --help` for the setup steps for each shell.

`--secrets` cannot combine with `--exec`, `--build-only`, or `--no-secrets`.
Secrets are set when a container starts: `--exec` attaches to one that is
already running, and `--build-only` never starts one.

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

The **MCP configuration** screen sets `mcp`, `account_connectors` and the
servers you add, for this project only:

```
MCP configuration

[x] Enable claude.ai connectors
[x] Limit MCPs to the ones I choose

    ✓ Server: glob   (from global config, always on)
    [x] Connector: Gmail
    [ ] Connector: HubSpot
    [ ] Server: linear   (from global config)
    + Add a server…

↑/↓: move   space: tick   r: refresh   enter: save   esc: leave unchanged
```

- The first box is there for `claude` ("Enable claude.ai connectors") and
  `codex` ("Enable ChatGPT apps") only. Ticked, the agent loads connectors.
  Leave the second box off and it loads all of them. See
  [Account connectors](#account-connectors).
- The second box limits the MCP servers to the ones you tick. Unticked, the
  project sets no `mcp`, and the agent loads every server it finds. The list
  of servers, and of connectors when the first box is ticked, shows only while
  this box is ticked.
- Entries that the global config's lists already have come first, in orange,
  as `✓ ... (from global config, always on)`. You cannot untick them, because
  a project list only adds to the global one. When the global config sets
  `mcp` at all, the second box is ticked, orange and locked too: a project
  cannot lift that limit.
- A server that only the global config defines is a checkbox marked `(from
  global config)`. A connector the project lists that is not in the saved
  table is marked `(not in your account's list)`, and a server that is not
  defined is marked `(not defined under [mcp_servers])`.
- **Add a server…** opens three fields under the row: a name, a URL or a
  command, and the *name* of the variable that holds a bearer token (for a
  URL) or the names of the variables to pass on (for a command), never a
  secret. Tab and shift+tab move between the fields, enter adds the server,
  and esc closes the fields. The new server shows as a ticked row.
- Keys: up and down (or `k` and `j`) move, space ticks, `r` asks the account
  for the connectors again and reads the server definitions in the config
  files again, enter saves, esc leaves these settings as they were, and
  ctrl+c stops ccodolo. A long list scrolls.

Enter with no change leaves the project's file as it was.

The connector rows come from the project's saved table. With `--reconfigure`
the screen reads the table from your account each time it opens: ccodolo
builds the image first, then asks the agent while the screen is open, and the
connector rows show `loading.` until the answer comes. A new project has no
login yet, so it has no connectors to choose from: the screen says to log in
to the agent in a session, then run `ccodolo --project <name> --reconfigure`.

### Examples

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

# Pass flags directly to the agent
ccodolo --project myapp -- -p "Refactor the auth module"

# Launch with secrets from a 1Password Environment (needs the ccodolo-1password build)
ccodolo --project my-app --secrets 1password:my.1password.com/<env-id>

# Build image for CI/CD
IMAGE=$(ccodolo --project myapp --build-only)

# Force rebuild after configuration changes
ccodolo --project myapp --rebuild
```

## Sessions and Dashboard

### Agent sessions

The agent runs inside a tmux session in the container. ccodolo configures
tmux to stay out of the way: there is no status bar and no prefix key.

- **Ctrl+]** detaches. With Docker you get your host shell back, and the
  agent keeps working. With the Apple runtime, tmux detaches and the
  launch terminal prints a reminder; close the window.
- **Closing the terminal window** also leaves the session running.
- **Reattach** from `ccodolo dashboard`.
- **The session ends** when the agent exits, or when you stop it from the
  dashboard. The container is removed as before.

**Scrollback.** Your terminal's own scrollback cannot see output inside
tmux. Scroll with the mouse wheel instead (this enters tmux copy mode;
press `q` to leave it). To select text with the terminal rather than tmux,
hold Shift while dragging in most terminals. Copying from tmux reaches your
clipboard through OSC 52 where the terminal supports it.

To run the agent directly instead, set the top-level key `tmux = false`.
This brings back the old behaviour: closing the window ends the session.
You do not need to rebuild. The first launch after upgrading rebuilds every
project's image once, to add tmux.

### Dashboard

```bash
ccodolo dashboard
```

The dashboard lists every ccodolo session from every installed backend
(Docker, and the Apple runtime where it is available). Each row shows:

- project
- agent
- runtime
- uptime
- CPU (100% is one core)
- memory (used, limit, and percent)
- network and block I/O
- process count
- host working directory

Stats refresh every second. With container CLI versions whose `container stats`
call itself takes 2 seconds, Apple runtime stats refresh every 2 seconds.

| Key | Action |
|-----|--------|
| `enter` / `a` | Attach to the agent. **Ctrl+]** returns to the dashboard; the agent keeps running. |
| `s` | Open a new shell in the container. Ctrl+] returns, and the shell keeps running. |
| `S` | List the open shells and reattach one. |
| `b` | Run a command in the background. |
| `t` | List background commands: view output (`enter`), attach (`a`), dismiss finished ones (`d`). |
| `r` | Review the agent's scrollback. `/` searches, `n`/`N` step through matches. |
| `x` | Stop the session, or every marked session, after a confirmation. |
| `space` | Mark a session. |
| `c` | Remove stopped ccodolo containers. |
| `o` / `O` | Change the sort column (session, uptime, CPU, memory) / reverse the order. |
| `/` | Filter by project, agent, or path. |
| `?` | Help. |
| `q` | Quit. Sessions keep running. |

Background commands run in the container's working directory. Their output
is also written to
`~/.ccodolo/projects/<project>/common/.ccodolo/tasks/<task>.log` on the host,
so it is still there after the container exits.

The dashboard keeps its load on the host low:

- Docker uses one `docker stats` stream and one `docker events` stream,
  instead of starting a new process every second.
- The Apple runtime has no event or stats stream, so it runs one
  `container ls` and one `container stats` per second.
- Each container's tmux sessions are read when you select it.
- Both streams pause while you are attached.

Limits:

- Review shows tmux's history: the last 50,000 lines. Agents that draw a
  full-screen interface, such as OpenCode, leave no history behind, so
  review shows only their current screen.
- Sessions with `tmux = false`, and containers started before this
  version, show stats and can be stopped. `s` opens a plain shell in them;
  type `exit` to return. Attach, background commands, and review need tmux.

## Configuration

CCoDoLo uses TOML configuration with two levels:

- **Global**: `~/.ccodolo/ccodolo.toml` — defaults for all projects
- **Project**: `~/.ccodolo/projects/<name>/ccodolo.toml` — project-specific overrides

### Example configuration

```toml
agent = "claude"
# runtime = "apple"  # experimental Apple container backend; default is "docker"
# memory = "8g"      # container memory limit; unset means no limit (docker) or 4g (apple)
# tmux = false       # run the agent directly instead of in a detachable tmux session
passthrough_vars = [
    "GITHUB_TOKEN",
    "AWS_SECRET_ACCESS_KEY",
    "ANTHROPIC_API_KEY",
]
# Which MCP servers and plugins the agent may load. Unset leaves loading
# unchanged; [] allows none. Top-level keys: they must come before any [table].
# mcp = ["github", "aws-docs"]
# plugins = ["terraform@my-marketplace"]
# account_connectors = ["HubSpot"]   # integrations from the agent's signed-in account; off unless set. true is all of them

[tools]
python = ""
uv = ""
nodejs = ""

[build]
root_steps = [
    '''RUN curl -fsSL https://pki.acme.example/root-ca.crt -o /tmp/internal-ca.crt \
     && openssl x509 -in /tmp/internal-ca.crt -noout -fingerprint -sha256 \
        | grep -q 'SHA256 Fingerprint=3A:1B:5C:...:FF' \
     && mv /tmp/internal-ca.crt /usr/local/share/ca-certificates/internal-ca.crt \
     && update-ca-certificates''',
]
custom_steps = [
    'RUN sudo apt-get update && sudo apt-get install -y postgresql-client',
]

[[volumes]]
host = "~/.aws"
container = "/home/coder/.aws"
readonly = true

[environment]
AWS_PROFILE = "dev"

# Needs the ccodolo-1password build. One ref, or a list of refs.
[secrets]
1password = "my.1password.com/<env-id>"

# A catalogue of servers. `mcp` picks from it. A server has a command (local)
# or a url (remote). Credential fields hold variable names, never values.
[mcp_servers.github]
url = "https://mcp.example.com/mcp"
bearer_token_env = "GITHUB_TOKEN"

[mcp_servers.aws-docs]
command = "uvx"
args = ["example-aws-docs-server"]
env_vars = ["AWS_PROFILE"]
```

If a config file does not parse, has a value of the wrong type, or has a key
ccodolo does not know (for example `[secret]` for `[secrets]`), ccodolo stops
and names the file.

### Merge semantics (global + project)

| Field | Strategy |
|-------|----------|
| `agent` | Project overrides global |
| `runtime` | Project overrides global |
| `memory` | Project overrides global |
| `tmux` | Project overrides global |
| `tools` | Union, deduplicated by name. Project version overrides. |
| `build.root_steps` | Concatenated (global first, then project) |
| `build.custom_steps` | Concatenated (global first, then project) |
| `volumes` | Union (project overrides if same container path) |
| `environment` | Merged (project keys override global) |
| `passthrough_vars` | Union, deduplicated, order preserved. Global entries first. |
| `mcp`, `plugins` | Union, deduplicated, global entries first. A project list that is present but empty (`mcp = []`) turns everything off, including global entries. An empty global list with no project list stays empty. |
| `account_connectors` | Project not set: the global value. Project `false` or `[]`: none. Project `true`: all. Names in both: union, global names first. Project names with a global `true`, `false` or nothing: the project's names. |
| `mcp_servers` | Union by name. A server defined in both files merges field by field, as the next rows say. |
| `command`, `args`, `url`, `bearer_token_env` (in a server) | Project overrides global |
| `env`, `headers`, `env_headers` (in a server) | Merged by key; project keys override global. Header names compare case-insensitively. |
| `env_vars` (in a server) | Union |
| Changing `command` or `url` | The project server starts afresh: nothing is inherited from the global entry, so a global credential is never sent to a different server. Restating the same `command` or `url` is not a change. |
| A header or variable set in one field | Replaces the same name from any other global field of that server. For example, a project `env_headers` entry for `Authorization` replaces a global `bearer_token_env`, and a project `env` key replaces a global `env_vars` entry of the same name. |
| `secrets` | Per provider key, global refs then project refs; a ref in both is fetched once. A project secret overrides a global secret of the same name. A project key with an empty list (`1password = []`) turns that provider off, including its global refs. |

### Passthrough env vars

`passthrough_vars` lists host environment variable names to forward into
the container at run time. ccodolo reads each value from the shell that
invokes it. Use this for secrets, for example API keys and tokens. Do not
commit these values to `ccodolo.toml`. To fetch the values from a secrets
manager instead of your shell, see [Secrets](#secrets). For who can read a
forwarded value, see
[What this does and does not protect](#what-this-does-and-does-not-protect).

The host name is reused as the container name. If a listed variable is not
set on the host, ccodolo prints a warning to stderr and omits the variable.
The container still starts.

`passthrough_vars` is a top-level key. Like `agent` and `tools`, it must
appear *before* any `[table]` header (`[environment]`, `[build]`,
`[[volumes]]`), or TOML scopes it inside that table instead.

Some tools use a passed-through variable to authenticate automatically at
container start — see [Startup hooks](#startup-hooks).

### Secrets

ccodolo can fetch environment variables from a secrets source when it
launches a container, and set them in the container's environment. The
values are fetched on the host each time a container starts. They are never
written to `ccodolo.toml` or to any other file.

The one source so far is a
[1Password Environment](https://developer.1password.com/docs/sdks/environments),
read through the 1Password desktop app. It needs the `ccodolo-1password`
build (see [The 1Password build](#the-1password-build)). 1Password's
Environments API is in beta.

```toml
[secrets]
1password = "my.1password.com/<env-id>"
```

Every variable in the Environment becomes an environment variable in the
container, under the same name.

**Set up the 1Password app.** Install the 1Password desktop app and sign in.
In Settings → Developer, turn on "Integrate with 1Password SDKs". When ccodolo
asks for the Environment, the app asks you to approve it, for example with
Touch ID. ccodolo fetches after the image build, so the prompt appears just
before the container starts. If the prompt is not answered within two
minutes, ccodolo stops. Ctrl+C stops it at once.

**Find the Environment ID.** In the 1Password app, go to Developer → View
Environments, open the Environment, open the ⋮ menu, and choose "Copy
environment ID".

**Choose the account.** A ref is `<account>/<env-id>`. The account is the
name shown at the top of the sidebar in the 1Password app, or the account
UUID. You can leave the account out and write only `<env-id>`; ccodolo then
reads the account from the `OP_ACCOUNT` variable in your shell, which is the
variable the `op` CLI uses. If the ref has no account and `OP_ACCOUNT` is
not set, ccodolo stops and shows both forms.

**Use several Environments.** Give a list. ccodolo fetches them in order.

```toml
[secrets]
1password = ["my.1password.com/<shared-env-id>", "my.1password.com/<project-env-id>"]
```

`[secrets]` works in the global and the project config. ccodolo fetches the
global sources and then the project sources. If a project source and a
global source set the same variable, the project value is used; see
[Merge semantics](#merge-semantics-global--project).

**Use a different source for one run.** `--secrets <provider>:<ref>`
replaces every source in `[secrets]` for that run. Repeat the flag for
several sources. It is never saved.

```bash
ccodolo --project my-app --secrets 1password:my.1password.com/<env-id>
```

**Turn secrets off.** `--no-secrets` skips the configured sources for one
run. To turn off a global source for one project, give that project an empty
list:

```toml
[secrets]
1password = []
```

**Name conflicts stop the launch.** A secret may not have the same name as:

- a key in `[environment]`, in the global or the project config;
- an entry in `passthrough_vars`;
- a variable from another secrets source in the same config file, or from
  another `--secrets` source.

The error names each secret, the source it came from, and what it conflicts
with. Rename or remove one of the two. A secret that has the same name as a
host variable which is *not* in `passthrough_vars` is fine: the container
gets the secret.

**Some names are not allowed.** ccodolo hands the secrets to the `docker` or
`container` CLI through that CLI's environment, so a secret may not be a
name that changes how the CLI itself runs. These are:

- where the CLI finds programs and files: `PATH`, `HOME`, `TMPDIR`,
  `XDG_CONFIG_HOME`, `XDG_RUNTIME_DIR`, and on Windows `USERPROFILE`,
  `APPDATA`, `LOCALAPPDATA`, `SystemRoot` and similar;
- how the CLI reaches the daemon: `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`,
  `ALL_PROXY` (in either case), `SSL_CERT_FILE`, `SSL_CERT_DIR`,
  `SSH_AUTH_SOCK`;
- docker CLI settings, for example `DOCKER_HOST`, `DOCKER_CONFIG` and
  `DOCKER_CONTEXT`, and any name that starts with `DOCKER_CLI_`;
- Go runtime settings, for example `GODEBUG`;
- any name that starts with `LD_` or `DYLD_`.

Other `DOCKER_` names, for example `DOCKER_USERNAME` and `DOCKER_PASSWORD`,
are allowed. The full list is in `internal/secrets/inject.go`. Names that
start with `CCODOLO_` are reserved for ccodolo. A name must also be a valid variable name (letters,
digits and `_`, not starting with a digit). If an Environment contains one
of these, ccodolo stops and names it. Rename the variable in 1Password. To
set a variable such as `PATH` inside the container, use `[environment]`.

**Variables ccodolo sets.** With `mcp`, `plugins` or a covered repository file
(see [MCP servers](#mcp-servers)), ccodolo sets a few container variables
itself. A secret, a `passthrough_vars` entry or an `[environment]` key with one
of these names is an error. ccodolo checks `[environment]` and
`passthrough_vars` before the image build, and the names of fetched secrets
after the fetch, never their values.

| Variable | Set when |
|----------|----------|
| `OPENCODE_CONFIG_CONTENT` | The agent is `opencode` and `mcp` is set |
| `COPILOT_PLUGIN_DIR_ONLY` | The agent is `copilot` and `plugins` is set |
| `GIT_CONFIG_COUNT` and every `GIT_CONFIG_KEY_*` and `GIT_CONFIG_VALUE_*` | The agent is `kiro` or `antigravity` and a repository file is covered. An `[environment]` key is allowed: ccodolo adds its entries after yours. |

**Any failure stops the launch.** If a source cannot be fetched, ccodolo
does not start the container with some of its secrets missing.

**The default build has no providers.** If you ask the default `ccodolo`
build to launch with secrets, from `--secrets` or from `[secrets]`, it stops
before the image build and tells you to install `ccodolo-1password`.
`--no-secrets` lets it launch without them. `--exec` and `--build-only`
never use secrets, so they work in any build with any config.

Things to know:

- Secrets are set when the container starts. They are not available during
  the image build, so `custom_steps` and `root_steps` cannot use them.
- A [startup hook](#startup-hooks) that waits for a variable runs when a
  secret supplies it.
- An `--exec` shell and a [dashboard](#dashboard) shell see the same
  variables as the agent.
- Linux: the Flatpak and Snap installs of 1Password are not supported. They
  sandbox the app, and ccodolo may not find its library. Use the `.deb`,
  `.rpm` or tarball install.
- macOS: ccodolo checks the signature of the 1Password app's library before
  it loads it, and stops if the library is not signed by AgileBits. See
  [The 1Password build](#the-1password-build) for why the release build
  needs this. If the library does not load, see
  [Troubleshooting](#the-1password-apps-sdk-library-could-not-be-loaded).
- Intel Macs: the macOS binary is universal and includes an Intel build, but
  nobody has tested it on an Intel Mac.

**Share an agent login between projects.** Agent logins are a good use of
secrets. Put each token in a 1Password Environment, list that Environment in
the global `~/.ccodolo/ccodolo.toml`, and every project gets the login without
a browser sign-in. The variable names are in
[Authentication](#agent-logins). A project can use another account by
listing its own Environment in its `[secrets]`: a project value overrides a
global one of the same name. This needs the `ccodolo-1password` build.
Untested: no real 1Password app was used with an agent's token.

**Bitwarden is not supported.** The Bitwarden Secrets Manager SDK is not
open source. Its
[license](https://github.com/bitwarden/sdk-sm/blob/main/LICENSE) does not
let the SDK be redistributed, or let an application built with it be offered
to others. A ccodolo release that included it would break those terms, so
there is no Bitwarden provider. You can still use Bitwarden secrets: run
ccodolo under the `bws` CLI, for example
`bws run --project-id <project-id> -- ccodolo --project my-app`, and list
the variable names in `passthrough_vars`.

### MCP servers

`mcp` lists the servers the agent may load. `[mcp_servers]` defines them.
Define a server once, in the global file if every project needs it, and each
project picks the ones it wants. Defining a server does not load it.

```toml
# Top-level keys: they must come before any [table].
mcp = ["github", "aws-docs"]

[mcp_servers.github]
url = "https://mcp.example.com/mcp"
bearer_token_env = "GITHUB_TOKEN"

[mcp_servers.aws-docs]
command = "uvx"
args = ["example-aws-docs-server"]
env_vars = ["AWS_PROFILE"]
```

| `mcp` | Result |
|-------|--------|
| Not set | MCP loading is unchanged |
| `[]` | No servers |
| `["a", "b"]` | Only these servers |

Servers that are part of the agent itself are not limited. In Claude Code,
`easel` and `claude-artifacts` still load with `mcp = []`: see
[Account connectors](#account-connectors).

A server has either `command` (it runs in the container) or `url` (a
streamable HTTP address). These fields exist:

| Field | Applies to | Meaning |
|-------|-----------|---------|
| `command`, `args` | Local | Program to run in the container |
| `env` | Local | Literal, non-secret values |
| `env_vars` | Local | Names of container variables to pass on |
| `url` | Remote | Streamable HTTP address |
| `headers` | Remote | Literal, non-secret values |
| `env_headers` | Remote | Header name to variable name |
| `bearer_token_env` | Remote | Variable holding a bearer token |

Server names use letters, digits, `-` and `_`. `github-mcp-server` is
reserved for Copilot's built-in server and needs no entry.

**Credentials are variable names.** ccodolo never copies the value of a
variable into an agent's config file or into its arguments. `env_vars`,
`env_headers` and `bearer_token_env` hold names. The values reach the
container through `passthrough_vars` or `[secrets]`, and the agent reads them
there. For Claude Code and Copilot, ccodolo writes `${GITHUB_TOKEN}` and the
agent expands it. For OpenCode it writes `{env:GITHUB_TOKEN}`. For Codex,
ccodolo writes the variable name in `bearer_token_env_var`,
`env_http_headers` or `env_vars`, which Codex reads when it starts the
server. If a selected server reads a variable the container will not get,
ccodolo warns before it starts. These are errors:

- A `$` or `{env:` reference in `env` or `headers`. Use `env_vars` or
  `env_headers`.
- A literal `Authorization` header, which is almost always a pasted token.
  Use `bearer_token_env`.

Other literals in `env` and `headers` are copied as written, so they must not
hold secrets. To use a different token in one project, either set the same
variable from the project's `[secrets]`, or override only the credential
field in the project file and keep the global `url`:

```toml
# ~/.ccodolo/ccodolo.toml
[mcp_servers.github]
url = "https://mcp.example.com/mcp"
bearer_token_env = "GITHUB_TOKEN"

# ~/.ccodolo/projects/acme/ccodolo.toml
mcp = ["github"]
passthrough_vars = ["ACME_GITHUB_TOKEN"]

[mcp_servers.github]
bearer_token_env = "ACME_GITHUB_TOKEN"
```

Changing `command` or `url` in the project starts the server afresh, so a
global credential is never sent to a different server. A name cannot come
from both `[secrets]` and `passthrough_vars`.

**Servers from the repository.** `mcp` also blocks the servers the repository
defines, and ccodolo never edits a file in the repository. How it blocks them
depends on the agent:

| Agent | Repository files read | How the servers are blocked |
|-------|-----------------------|-----------------------------|
| `claude` | `.mcp.json` | Strict mode. With `account_connectors = true`, `deniedMcpServers`. With a list, the managed allowlist |
| `codex` | `<workdir>/.codex/config.toml` | One `-c mcp_servers=...` override with `enabled = false`, which works whether or not Codex trusts the directory yet |
| `copilot` | `.mcp.json` and `.github/mcp.json` | One `--disable-mcp-server=<name>` argument per server |
| `opencode` | `opencode.json` or `opencode.jsonc`, in the root and in `.opencode/` | `"enabled": false` in `OPENCODE_CONFIG_CONTENT` |
| `kiro`, `antigravity` | One server file | Covered: see below |

If the repository defines a server with the name of a listed one, the launch
stops and names the server and the file (Codex, Copilot and OpenCode). For
Copilot this includes a built-in server that stays on. The repository's
definition would replace yours.

Details, tested on the pinned versions unless marked:

- Codex reads `.codex/config.toml` in the working directory and in the
  directories above it, up to the one with `.git`. Only the working directory
  is in the container, and ccodolo reads only that file. Codex does not read
  files in subdirectories.
- Copilot reads the same two files in the directories above the working
  directory (per `copilot help mcp`), which are not in the container. It
  ignores `.github/mcp.json` when `.mcp.json` is next to it; ccodolo reads
  both. Comments and trailing commas in them are read by Copilot and by
  ccodolo. A `//` comment ends at a line feed or a carriage return in both,
  and not at U+2028 or U+2029.
- Copilot matches names case-insensitively but takes an exact match first, so
  a repository server that differs from a listed one only by case is turned
  off by its own name and the listed one stays.
- Copilot expands `${VAR}` in values, not in keys or in the raw text of a
  file, so what ccodolo reads from `.mcp.json` is what Copilot reads.
- OpenCode merges `OPENCODE_CONFIG_CONTENT` after the repository's and the
  project's files. It holds server names only. When `mcp` is set, a secret,
  a `passthrough_vars` entry or an `[environment]` key with that name is an
  error. `.opencode/opencode.jsonc` is read with comments and trailing
  commas. If it and `opencode.json` both exist in the project's `.opencode/`,
  the launch stops and asks for one to be removed.
- OpenCode replaces `{env:NAME}` and `{file:PATH}` in the raw text of a file
  before it parses it, so a key `"m{env:NOPE}cp"` is `mcp` to OpenCode. With
  `mcp` or `plugins` set, the launch stops, naming the file and never quoting
  it, if a file of the repository or the project has an `{env:...}` that is
  not a plain variable name, a `{file:...}` whose path holds a quote,
  backslash or line break, or an object key with either. With `plugins` set,
  a plugin entry with a reference stops the launch too. A reference inside a
  comment stops it as well: what it turns into (a file that holds `*/`) can end
  the comment. References inside string values, such as
  `"Bearer {env:TOKEN}"`, work as before.
- A name that ccodolo and the agent could read differently stops the launch,
  naming the file and quoting nothing from it: an object key with a lone
  surrogate escape such as `\ud800` or invalid UTF-8, in any JSON file ccodolo
  reads, and the same in a plugin name (Claude Code and OpenCode keep a lone
  surrogate, and Go reads U+FFFD, so the name to turn off would be wrong;
  Copilot refuses such a file). A `/*` comment that never ends stops it too:
  Copilot and OpenCode refuse such a file.
- Claude Code with `account_connectors = true` denies repository servers by
  name, and Claude Code cannot deny a server whose name is empty or has
  white space at either end: it loads anyway. The launch stops and names the
  file. Rename the server, or leave `account_connectors` off.
- Not covered, and untested: OpenCode's `OPENCODE_CONFIG` and
  `OPENCODE_CONFIG_DIR`, servers from an OpenCode organisation account or a
  managed config directory.

**Kiro and Antigravity** have no option to skip the repository's server file,
so ccodolo covers it: see
[A covered repository file](#a-covered-repository-file). Kiro reads servers
from `mcpServers` in `.kiro/settings/mcp.json`, and Antigravity from
`mcpServers` in `.gemini/config/mcp_config.json`. ccodolo manages that file in
the project directory, and the agent keeps its other settings.

- Kiro: a local server is `command`, `args` and `env`. A remote one is `url`
  and `headers`, with no `type`. A credential is written as `${NAME}`, the
  form its docs show. Kiro expands only variables you approve (the "Mcp
  Approved Env Vars" setting), so you may have to approve the names. ccodolo
  prints a note when a server reads a variable.
- Antigravity: a local server is `command`, `args` and `env`. A remote one is
  `serverUrl` and `headers`. Its docs show no way to read a variable from the
  environment, so a selected server that sets `env_vars`, `env_headers` or
  `bearer_token_env` stops the launch, naming the server and the variable.
  Use a server with no variable, or another agent.

Both agents can get servers from places the cover does not reach, so `mcp`
stops the launch when it finds them in the repository, and names the file:

- Kiro: `.kiro/settings/cli.json` that sets `chat.defaultAgent`, in the
  repository or in the project's own `.kiro` directory (that agent can define
  servers, and Kiro would start it instead of the default one), and `.amazonq/mcp.json` with servers. A repository with
  files in `.kiro/agents` gets a note: if you switch to one of those agents,
  its servers load.
- Antigravity: a plugin in `.agents/plugins/<name>/` that has an
  `mcp_config.json`.

ccodolo checks these from the agents' docs and, for Kiro, from strings in its
binary. Other repository files may add servers; they are unchecked.

**Kiro and Antigravity are documented, not tested.** They are not pinned: the
image installs the latest release, so behaviour can change between builds.
Neither runs without a login, so no check started either agent with these
files. What was checked: the file formats against the docs (Kiro 3.14.0 and
Antigravity 1.6.4 were also unpacked, and `antigravity mcp list` read the
project-level file and accepted `serverUrl` and `url`), and the git cover with
real git.

**Browser sign-in.** A server with a `url` and no credential fields can use
the agent's own sign-in. ccodolo does not take part. This is untested in a
container.

Limits:

- An agent started by hand from an `--exec` or dashboard shell has none of
  these limits.
- A server or plugin added during a session may load until that session ends.
- Sessions of one project share the config files, so a running session may
  pick up a change a later launch makes. ccodolo warns if one is running.
- `localhost` in a server's `url` means the container.
- This is not a security boundary: see
  [What this does and does not protect](#what-this-does-and-does-not-protect).
- `--exec` and `--build-only` check `mcp` and `plugins` but change no file.

### Plugins

`plugins` is one list for every agent. Each agent loads the listed plugins it
has installed and ignores the rest, so names for different agents can sit side
by side. ccodolo prints the names the current agent does not have, so a typo
shows. Names must match exactly, in the form the agent uses: `name@marketplace`
for Claude Code, Codex and Copilot, or the plain name for a Copilot
plugin installed directly from a directory or URL. For OpenCode it is the npm
package name without a version (`pkg`, `@scope/pkg`), the text of a file
entry (`file:///x/plugin.js`), or the file name without the extension for a
plugin in a `.opencode/plugin` or `.opencode/plugins` directory.

| `plugins` | Result |
|-----------|--------|
| Not set | Plugin loading is unchanged |
| `[]` | No plugins |
| `["a@m"]` | Only these plugins |

`mcp` and `plugins` merge like the other lists: see
[Merge semantics](#merge-semantics-global--project). ccodolo never installs
plugins.

For Claude Code, the plugins ccodolo knows about are those under the
project's `.claude` (`settings.json` and `plugins/installed_plugins.json`) and
those the repository's `.claude/settings.json` and `settings.local.json`
enable. Each listed one is switched on and every other known one is switched
off, for this launch only. A plugin synced from your claude.ai account is
listed as `<name>@synced`. Listing one sets `syncClaudeAiPlugins` to `true`
for the launch, because the project's settings file has it `false` while
`account_connectors` is off. Plugins synced from your account that ccodolo
does not know by name may then load too, and ccodolo prints a note. Whether a
synced plugin loads is untested (it needs a claude.ai account).

A plugin can bring its own MCP servers. Claude Code skips them when `mcp` is
set and `account_connectors` is off (strict mode). With
`account_connectors = true` and `mcp` set, the servers of every plugin that
loads still load: tested with `plugins` unset. ccodolo then prints
a note naming the plugins it knows, as it does for Codex and Copilot. Set
`plugins` to choose which ones load.

For Codex, `plugins = []` is `--disable plugins`. A list sets `enabled` for
each plugin in the project's `.codex/config.toml` (true for a listed one,
false for the others), and adds an entry for a listed plugin that is
installed under `.codex/plugins/cache` but has none. The repository's
`.codex/config.toml` can set plugins too, so ccodolo passes a `-c` override
for each plugin it names: off for an unlisted one, on for a listed one that
is installed. Codex honours `enabled = false` for a single plugin,
but a plugin without an entry in `config.toml` does not load anyway. Other
keys of a plugin's entry stay as they were.

For Codex, `mcp` does not stop the MCP servers of an enabled plugin. Set
`plugins` as well. ccodolo prints a note when `mcp` is set, `plugins` is not
and `config.toml` enables plugins.

For Copilot, `plugins` sets `COPILOT_PLUGIN_DIR_ONLY=true`, which turns off
automatic plugin discovery, and adds `--plugin-dir=<directory>` for each
listed plugin. The directories come from `installedPlugins` in the project's
`.copilot/config.json` (the `cache_path` Copilot recorded when the plugin was
installed in the container). A listed plugin that is not there is reported and
ignored. A plugin enabled through a directory marketplace has no such entry,
so it is not loaded. For Copilot, `mcp` does not stop the MCP servers of an
installed plugin either; set `plugins` as well. Whether a plugin's server can
replace a listed server of the same name is untested.

OpenCode adds up the plugins from every config file and plugin directory, so
no list can remove one, and the only switch is `--pure`, which turns off all
external plugins. Tested, `--pure` stops a plugin named in the
`plugin` array of the project's `.opencode/opencode.json`, of the
repository's `opencode.json` and of its `.opencode/opencode.jsonc`, and one
in a `.opencode/plugin` or `.opencode/plugins` directory of the project or the
repository. MCP servers are not affected.

In those two directories OpenCode loads a file, or a link to one, whose name
ends in `.ts` or `.js`, hidden files included (tested). It does not
load a subdirectory or an index file in one, `.mjs`, `.cjs` or `.tsx` files, or
a link to a directory. ccodolo counts the same files, and names a plugin by the
file name without its extension.

ccodolo reads those places, and then:

- `plugins = []` is `--pure`.
- If none of the configured plugins is listed, or none is configured, it is
  `--pure`: a plugin may come from a place ccodolo does not read.
- If every configured plugin is listed, nothing changes.
- If only some are listed, the launch stops and names both groups. List all
  of them, or none, or remove the others from their files.

Kiro (powers) and Antigravity (plugins) stop the launch when `plugins` is set,
including `plugins = []`. Kiro's documented switch for powers, `includePowers`,
exists only in a custom agent, which would replace Kiro's default agent. For
Antigravity, the docs show `agy plugin enable` and `disable` per plugin and
no switch for all of them. Remove `plugins` from the config.

A listed name that no file configures is reported and ignored. Plugin
directories were checked by hand, not by `scripts/verify.sh agents`: OpenCode
starts an npm install when one exists, which the script avoids. OpenCode also
writes a `package.json` and `node_modules` into each `.opencode` directory it
finds, the repository's included. ccodolo does not cause that and cannot stop
it.

### Account connectors

Some agents load integrations from the account you sign in with. For
example, if you connect Gmail in Claude Desktop, Claude Code can use it too.

**ccodolo turns these off by default.** To turn them on, set this top-level
key in the global or the project `ccodolo.toml`:

```toml
mcp = []
account_connectors = ["HubSpot", "Gmail"]   # only these
# account_connectors = true                 # or all of them
```

| `account_connectors` | What loads |
|----------------------|------------|
| Not set, `false` or `[]` | No connectors |
| A list of names | Only these connectors |
| `true` | All connectors |

Leaving the key out means **no** connectors. This differs from `mcp` and
`plugins`, where leaving the key out changes nothing.

#### Choosing connectors by name

You write only names. ccodolo keeps a table of what each project's account
has, in `~/.ccodolo/projects/<project>/connectors.json`: names, with the URL
or ID the agent needs. It holds no credentials. To fill it:

1. Start a session and log in to the agent.
2. Run `ccodolo --project <name> --reconfigure`. ccodolo builds the project's
   image if needed, then the MCP configuration screen opens and asks your
   account for its connectors. The connector rows show `loading.` until the
   answer comes.
3. Tick "Enable claude.ai connectors" (or "Enable ChatGPT apps" for Codex) and
   "Limit MCPs to the ones I choose". Tick the connectors you want, and press
   enter.

Press `r` on the screen to ask the account again, for example after you
connect a new account. Ticks you made stay. With the first box ticked and the
second one not, the project saves `account_connectors = true`: all connectors.
With both ticked, it saves the names you ticked. Entries the global config
already lists are shown in orange and stay on. If you tick nothing and the
global config lists none, the project saves `[]`.

The lookup builds the project's image if it is not built yet, and runs it
once without a terminal and without your repository. It gives up after two
minutes. It needs the login of that project, so a new project has nothing to
look up until you have logged in. If it finds nothing, it keeps the old table,
shows the rows of that table, and puts this above them, with the reason on the
next line:

```
No connectors found. Start a session, log in to the agent, then run "ccodolo --project <name> --reconfigure".
```

Codex lists ChatGPT's whole app directory and marks the apps your account
has linked. When you are logged in and have linked none, the screen says so
instead:

```
No apps are linked to your ChatGPT account. Link one in ChatGPT, then press r.
```

You can also write the names in `ccodolo.toml` by hand, or pass them with
`--connectors HubSpot,Gmail` (see [Options](#options)). A name that is not in
the table stays off. The launch continues and prints how to read the list again.

Only `claude` and `codex` can load connectors one by one.

| Agent | `true` and `false` control | A list of names |
|-------|----------------------------|-----------------|
| `claude` | claude.ai connectors, and plugins synced from your claude.ai account | Only the listed ones load. Needs `mcp` |
| `codex` | Apps | Only the listed apps load |
| `copilot` | The built-in GitHub MCP servers | Not applied. The built-in servers stay off, and a notice says so |
| `opencode` | Servers from a `.well-known` login | Not applied. With a `.well-known` login saved, the launch stops |
| `antigravity`, `kiro` | No effect | Not enforced. A notice says so |

#### Using it with `mcp`

`account_connectors` and `mcp` are separate. `mcp` never turns an account
connector on or off, with one exception for Copilot (see below). The table
shows Claude Code.

| `mcp` | `account_connectors` not set, or `false` | `account_connectors = true` | A list of names |
|-------|------------------------------------------|-----------------------------|-----------------|
| Not set | All configured servers | All configured servers, and account connectors | The launch stops: set `mcp` |
| `[]` | Nothing | Account connectors only | The listed connectors only |
| `["github"]` | `github` only | `github`, and account connectors | `github`, and the listed connectors |

"Configured servers" are the ones in the agent's own config and in your
repository, for example `.mcp.json`.

#### Examples

No integrations at all:

```toml
mcp = []
```

In Claude Code, only HubSpot and one Gmail account, and no server from the
repository:

```toml
mcp = []
account_connectors = ["HubSpot", "Gmail"]
```

Every account connector, and no server from the repository:

```toml
mcp = []
account_connectors = true
```

Off everywhere, but on for one project:

```toml
# ~/.ccodolo/projects/personal/ccodolo.toml
account_connectors = true
```

If both files have a list, the lists combine, global names first. A project
`true` means all, and a project `false` or `[]` means none. A project list
replaces a global `true` or `false`. If the project does not set the key, the
global value stands. See [Merge semantics](#merge-semantics-global--project).

#### How each agent limits a list

- **Claude Code** gets an allowlist in a managed settings file. ccodolo writes
  it to `<project>/managed/claude/50-ccodolo.json` and mounts it read-only at
  `/etc/claude-code/managed-settings.d/50-ccodolo.json`. A repository's own
  settings cannot widen it. The allowlist covers every MCP server, which is
  why a list needs `mcp`: a server that is not in `mcp` or in the list is
  blocked. Without `mcp`, the launch stops with
  `account_connectors lists names, which limits every MCP server for claude,
  so mcp must be set too`. Set `mcp = []` to allow no other server. Servers
  passed after `--`, added during a session, brought by a plugin or defined
  by the repository load only if their command or URL is the same as an
  allowed one. A `*` in the command, arguments or URL of a server you list
  stops the launch, because the allowlist reads `*` as a wildcard. In
  `.claude/settings.json`, ccodolo sets `disableClaudeAiConnectors` and
  `syncClaudeAiPlugins` to `false`, and plugin sync stays off.
- **Codex** treats connectors as Apps. A list turns on only the listed apps
  and does not need `mcp`.
- **Copilot** cannot load connectors one by one. With a list, the built-in
  servers stay off and a notice says the list is not applied. To turn on the
  GitHub server alone, add `github-mcp-server` to `mcp`. You can also use the
  `gh` tool instead.
- **Kiro and Antigravity** do not enforce a list. A notice says so.
- **OpenCode** loads servers from a `.well-known` login whatever `mcp` says.
  ccodolo finds such a login in the project's `auth.json`
  (`.local/share/opencode/`). If `mcp` is set or `account_connectors` lists
  names, the launch stops and says how to log out. With neither, it prints a
  warning. `account_connectors = true` accepts those servers, and nothing
  stops. Servers from an organisation account are not limited, and ccodolo
  does not detect them.

#### Things to know

- **A name that is not in the table stays off.** If no listed name is in
  it, the connectors are off as for `false`.
- **Two accounts on one service.** Claude Code names them, for example,
  `Gmail` and `Gmail 1a2b3c4d`, without the address. `/mcp` may help to tell
  them apart. Both have the same URL, so ccodolo blocks the one you did not
  list by name. Whether the suffix stays the same is unknown. If two names
  swap, the wrong account loads. Disconnecting the account you do not want in
  claude.ai is the only certain fix. Codex cannot separate two accounts of
  one app, and a notice says so.
- **A new account on an allowed service loads** until you refresh the list,
  because it has the URL of an allowed one. A new connector on any other URL
  stays off.
- **Synced plugins.** To keep one claude.ai plugin while connectors are off,
  add it to `plugins` as `<name>@synced`.
- **Plugin servers in Claude Code.** With `mcp` set and
  `account_connectors = true`, MCP servers that belong to a listed plugin
  also load. With `account_connectors` off, they do not. With a list, they
  load only if their command or URL is allowed.
- **Claude Code settings.** With connectors off, ccodolo sets
  `disableClaudeAiConnectors: true` and `syncClaudeAiPlugins: false` in the
  project's `.claude/settings.json`, so a second `claude` started inside the
  container follows them too. Setting the key to `true` undoes this, but
  only if those settings are in the file. If the repository's own settings
  turn connectors off, they stay off.
- **Strict mode.** With `mcp` set and connectors off, Claude Code runs in
  strict mode, which also blocks connectors. With `true` or a list, ccodolo
  cannot use strict mode. With `true` it denies by name every server from
  `.claude.json` and the repository's `.mcp.json` that `mcp` does not list.
  With a list, the allowlist does that job.
- **Claude Code's own tools still load.** Some MCP servers are part of
  Claude Code itself, for example `easel` and `claude-artifacts` in a
  signed-in session. They are not started by a command or a URL, so `mcp`,
  `account_connectors` and the allowlist do not limit them. `/mcp` lists
  them under "Plugin MCPs" and "Other MCPs". ccodolo has no setting that
  turns them off.
- **It is not a security boundary.** The agent can change its own settings,
  and it can start another copy of itself without the limits. To make sure
  Claude Code cannot reach your connectors, sign in with a token from
  `claude setup-token`, which cannot fetch them. See
  [Authentication](#authentication). ccodolo warns when it finds a saved
  Claude Code login in the project.
- **It applies only inside ccodolo.** For Claude Code on your own machine, set
  `"disableClaudeAiConnectors": true` in `~/.claude/settings.json`.

**What is tested.** With a real claude.ai login, run outside a container, the
pinned Claude Code loads only the listed connectors, also when the
repository's settings allow every URL. Not tested: the same inside a real
container (the read-only mount), an interactive session, and the refresh
inside a container. The Codex list is tested against a fake ChatGPT backend,
not with a real login: the refresh and the app names are untested. OpenCode
is tested with fake account servers. Copilot, Kiro and Antigravity are not
tested with real logins.

To check what a session loaded, run `/mcp` in Claude Code. To see the
merged setting and which file it came from, run
`ccodolo dump --project <name>`.

### Agent support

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

### A covered repository file

Kiro reads `.kiro/settings/mcp.json` and Antigravity reads
`.agents/mcp_config.json` in the working directory, and neither has an option
to ignore it. When `mcp` is set and the repository has that file, ccodolo
mounts an empty server list over it, read-only. Only the project's own list
counts: the repository's is not merged.

Without a guard, `git add -A` in the container would commit the empty list.
So when the working directory has a `.git`, ccodolo also sets a git clean
filter for that one path, with `GIT_CONFIG_*` variables in the container. The
filter prints the real file, so git records the real content, for a tracked
file and for an untracked one. The file's directory is mounted read-only at
`/etc/ccodolo/covers/original/`, and not the file itself: a mount of one file
keeps the file it had at launch, and `git pull` on the host replaces the file.
The filter acts only in the covered working tree. In a linked worktree, a
submodule or another clone in the container, it passes its input through, so a
commit there records what you changed (tested with real git, including
commits from a subdirectory, `git commit -a` and `git -C`). The filter is `required`: if it
fails, the commit fails and does not record the empty list. If you already set
`GIT_CONFIG_COUNT` in `[environment]`, ccodolo adds its entries after yours. A
count that is not a number is an error. A secret or `passthrough_vars` entry
named `GIT_CONFIG_*` is an error while the cover is on.

**If the host replaces the file during a session, the cover is lost.** A `git
pull` or a branch switch on the host does this. The container then sees the
new file at the covered path, with its servers, until you launch again. This
cannot be prevented with a file mount. It was tested with a Linux bind
mount, not in a container. The launch notice says so.

Two small files, an empty list and a git attributes file, go in
`covers/<agent>/` in the project directory. ccodolo writes them just before
the launch. They never change, so they get no backup.

The launch stops, before the image build, when:

- The file, or a directory on the way to it, is a symbolic link. Git does not
  filter a symbolic link, and the mount would land on the file it points to.
- The path is not a regular file.
- The repository sets a git `filter` attribute for the path, in
  `.gitattributes` or `.git/info/attributes`: `filter=x`, `-filter` or a bare
  `filter`. Each would make git commit the empty list. The error names the
  path. ccodolo asks git on the host, leaving out your own global and system
  git config and attributes, since the container does not have them. The
  question runs no program the repository configures (`core.fsmonitor` is
  turned off on the command line: git 2.47.3 ran it for `git check-attr`), and
  it names the working directory in `safe.directory`, so a checkout that
  another user owns, such as a shared one, still launches. Git honours
  `safe.directory` on the command line from 2.35.2, where it was added.
  Untested with a real repository of another owner.
- The working directory has a `.git`, and git cannot run on the host.

A working directory without `.git` gets the cover only. Git in the container
sees a repository only when `.git` is inside the working directory, so a
working directory inside a bigger repository is treated as no repository.

What git does, with real git and the exact values ccodolo sets (the
read-only mount is stood in for by directory permissions, not a container):

- **Commits** keep the original content. A commit made while the file is
  covered records what is in your working copy on the host.
- **`git status`** lists a tracked file as ` M` although its content is the
  same, because git compares sizes first. `git add <file>` clears it. This
  can show on the host too, after the session. `git diff` shows nothing.
- **`git stash`** and `git stash pop` leave the file alone.
- **Switching to a branch, or pulling a commit, that changes the file**
  fails. While `git status` lists the file as modified, git refuses with
  "Your local changes ... would be overwritten". After `git add` clears the
  status line, git moves the branch, prints `unable to unlink old` and leaves
  the covered file as it was. A later commit then records your host's copy of
  the file, not the branch's.
- If you change the file on the host during a session, the container sees
  the change through the directory mount, and a commit records it, also when
  the host replaces the file.

To recover from a half-done switch, run on the host
`git checkout HEAD -- <file>`, then check `git status`.

The filter is set only while the mount is there. Otherwise real edits to the
file would be ignored.

### Config backups

When `mcp`, `plugins` or `account_connectors` makes ccodolo change an agent
config file that already exists, it first copies it to
`<file>.bak.YYYYMMDDhhmmss` beside it (UTC), for example
`settings.json.bak.20261224050900`. It prints the file, the backup and any
servers it removed.

- ccodolo compares parsed values, not text. A file that already holds the
  right values, even if the agent reformatted it, is left alone and gets no
  backup. A new file gets no backup either.
- The image build can take minutes, and a running session may change the
  file in that time. ccodolo reads each file again just before it writes, and
  edits what it finds: keys a session added stay, and a file that is already
  right is left alone. If a file no longer parses by then, the launch stops
  and nothing is written.
- In a TOML or JSONC file (Codex's `config.toml`, Copilot's
  `mcp-config.json`), comments are lost when the file is rewritten. The
  backup keeps them.
- ccodolo replaces only its own keys, and keeps the others. Servers added by
  hand to `ccodolo-mcp.json` are removed at the next launch, because
  `ccodolo.toml` is the source of truth. The backup keeps them.
- To restore one, copy the backup over the file.
- ccodolo never deletes a backup. A backup is an exact copy, so it keeps any
  token that was in the original file.
- If `mcp` is later deleted from `ccodolo.toml`, ccodolo stops managing
  the file and leaves its last contents.

### What this does and does not protect

This applies to `[environment]`, `passthrough_vars` and `[secrets]` alike.
All three put values in the container's environment.

- Every process in the container can read them. That includes the agent,
  and anything the agent runs.
- On the host, anyone who can use the Docker socket can read them with
  `docker inspect`. With the Apple runtime, the same goes for anyone who
  can run `container inspect`.

So none of the three hides a value from the agent. Give the container only
credentials you are willing to let the agent use, and prefer ones with a
narrow scope and a short life.

What differs is where else the value appears on the host:

| | In `ccodolo.toml` | In the runtime CLI's arguments (visible in `ps`) |
|---|---|---|
| `[environment]` | Yes | Yes |
| `passthrough_vars` | No | No |
| `[secrets]` | No | No |

A value from `passthrough_vars` or `[secrets]` is passed to the runtime CLI
in its environment, not in its arguments, and is never written to a file.

The `mcp`, `plugins` and `account_connectors` settings are not a security
boundary either. The agent runs with a shell, so it can start another copy of
itself without the limits. This holds for a list of connectors too: Claude
Code's allowlist sits in a read-only managed file, but it limits only Claude
Code, and the agent can run anything else the container has. Access control
belongs in the credentials and volumes you give the container.

### Container memory

`memory` sets the container's memory limit, passed to the backend as
`--memory`:

```toml
memory = "8g"
```

The value is a number with a `k`, `m`, or `g` suffix (a trailing `b` is
also accepted, e.g. `"8gb"`).

When `memory` is unset, the behaviour depends on the backend. Docker
containers share host memory with no limit. The Apple runtime boots each
container in its own VM, whose CLI default of 1GB is too small for an
agent plus its toolchain — ccodolo defaults it to `4g` instead.

`memory` is a top-level key. Like `agent` and `passthrough_vars`, it must
appear *before* any `[table]` header, or TOML scopes it inside that table.

### Container runtime (experimental)

`runtime` selects the container backend: `"docker"` (the default) or
`"apple"` for [Apple's native container CLI](https://github.com/apple/container),
which runs each container in its own lightweight VM for stronger isolation
and a smaller memory footprint than Docker Desktop.

```toml
runtime = "apple"
```

The Apple runtime requires macOS 26 on Apple Silicon, with the container
CLI installed and its service running:

```bash
brew install --cask container
container system start
```

If the host cannot run the Apple runtime, ccodolo refuses to launch with an
error explaining what is missing. To go back to Docker, remove the
`runtime` key (or set it to `"docker"`).

Each container VM gets 4GB of memory by default — see
[Container memory](#container-memory) to change it.

`runtime` is a top-level key. Like `agent` and `passthrough_vars`, it must
appear *before* any `[table]` header, or TOML scopes it inside that table.
A `runtime` set in the global config is copied into each new project's
`ccodolo.toml` when the project is created, the same as `agent`.

This feature is experimental and has no CI coverage (the Apple runtime
cannot run on CI hosts). Single-file mounts (such as claude's
`.claude.json`) and `readonly` volumes are the areas most likely to differ
from Docker — please report issues.

Bind mounts are passed as `-v host:container` on this runtime, where Docker
gets `--mount`. The container CLI's `--mount` parser rejects a `=` anywhere
in a path, and there is no drive-letter ambiguity on macOS to justify the
switch. The comma and double-quote restriction on volume paths (see
[Authentication](#authentication)) therefore does not apply here.

### Migration from ccodolo.config

If you have an existing `ccodolo.config`, ccodolo migrates it to
`ccodolo.toml` automatically on first run. ccodolo renames the old file to
`ccodolo.config.bak`.

## Dev Tools

ccodolo installs tools with multi-stage `COPY --from`, for fast and
reproducible builds. Select tools during project creation in the TUI, with
`--tools`, or later with `--reconfigure`:

| Tool | Category | Description |
|------|----------|-------------|
| `bun` | Language Runtimes | Bun runtime |
| `deno` | Language Runtimes | Deno runtime |
| `dotnet` | Language Runtimes | .NET SDK |
| `golang` | Language Runtimes | Go |
| `java` | Language Runtimes | Java (Eclipse Temurin) JDK |
| `nodejs` | Language Runtimes | Node.js |
| `php` | Language Runtimes | PHP |
| `python` | Language Runtimes | Python |
| `ruby` | Language Runtimes | Ruby |
| `rust` | Language Runtimes | Rust toolchain (includes cargo) |
| `composer` | Package Managers | Composer PHP package manager |
| `gradle` | Package Managers | Gradle build tool |
| `maven` | Package Managers | Apache Maven |
| `pixi` | Package Managers | Conda/PyPI package manager (prefix-dev/pixi) |
| `pnpm` | Package Managers | pnpm package manager |
| `skills` | Package Managers | Vercel skill installer |
| `uv` | Package Managers | Python package manager (astral-sh/uv) |
| `yarn` | Package Managers | Yarn package manager |
| `aws-cdk` | Cloud / IaC | AWS CDK |
| `aws-cli` | Cloud / IaC | AWS CLI v2 |
| `azure-cli` | Cloud / IaC | Azure CLI |
| `cloudflare-cli` | Cloud / IaC | Cloudflare CLI (cf) — Workers, Pages, DNS, D1, R2, KV, and more |
| `gcloud` | Cloud / IaC | Google Cloud CLI |
| `helm` | Cloud / IaC | Helm package manager for Kubernetes |
| `kubectl` | Cloud / IaC | Kubernetes CLI |
| `opentofu` | Cloud / IaC | OpenTofu (open-source Terraform fork, tofu CLI) |
| `terraform` | Cloud / IaC | HashiCorp Terraform |
| `terraform-docs` | Cloud / IaC | terraform-docs documentation generator |
| `tflint` | Cloud / IaC | TFLint Terraform linter |
| `wrangler` | Cloud / IaC | Cloudflare Workers CLI |
| `duckdb` | Database Clients | DuckDB analytical database CLI |
| `mysql-client` | Database Clients | MySQL/MariaDB client |
| `postgresql-client` | Database Clients | PostgreSQL client |
| `redis-cli` | Database Clients | Redis CLI client |
| `sqlite` | Database Clients | SQLite database engine |
| `hugo` | Testing | Hugo static site generator (extended) |
| `playwright` | Testing | Playwright browser testing CLI with pre-built Chromium |
| `playwright-cli` | Testing | Playwright agent CLI with SKILLs (@playwright/cli) |
| `chromium` | Testing | Chromium browser (headless-capable, for browser automation/testing) |
| `lighthouse` | Testing | Google Lighthouse web page auditing CLI |
| `obscura` | Testing | Obscura headless browser for AI agents and web scraping |
| `acli` | Utilities | Atlassian CLI |
| `ffmpeg` | Utilities | FFmpeg audio/video toolkit |
| `gh` | Utilities | GitHub CLI |
| `golangci-lint` | Utilities | Go linters aggregator |
| `imagemagick` | Utilities | ImageMagick image processing suite |
| `linear-cli` | Utilities | Linear CLI (unofficial) |
| `lychee` | Utilities | Lychee link checker |
| `make` | Utilities | GNU Make |
| `mermaid-cli` | Utilities | Mermaid diagram renderer CLI (mmdc) |
| `op` | Utilities | 1Password CLI |
| `pinact` | Utilities | Pin GitHub Actions versions |
| `readwise` | Utilities | Readwise Reader CLI |
| `rumdl` | Utilities | Markdown linter |
| `ssh` | Utilities | OpenSSH client |
| `twg` | Utilities | Atlassian Teamwork Graph CLI |
| `wget` | Utilities | GNU Wget |
| `youtube-transcript-api` | Utilities | Python library/CLI to fetch YouTube transcripts |
| `yt-dlp` | Utilities | yt-dlp video downloader |
| `zizmor` | Utilities | GitHub Actions workflow security analyzer |

Default versions are pinned in `internal/tool/tool.go` and are bumped
automatically by the updater. See
[Running the tool updater locally](AGENTS.md#running-the-tool-updater-locally)
in `AGENTS.md`.

### Tool dependencies

These tools install their dependencies automatically:

- `composer` installs `php`
- `gradle` installs `java`
- `maven` installs `java`
- `pnpm` installs `nodejs`
- `skills` installs `nodejs`
- `yarn` installs `nodejs`
- `aws-cdk` installs `nodejs`
- `cloudflare-cli` installs `nodejs`
- `tflint` installs `terraform`
- `hugo` installs `golang`
- `golangci-lint` installs `golang`
- `playwright` installs `nodejs`
- `playwright-cli` installs `playwright`
- `lighthouse` installs `nodejs` and `chromium`
- `mermaid-cli` installs `nodejs` and `chromium`
- `wrangler` installs `nodejs`
- `readwise` installs `nodejs`
- `youtube-transcript-api` installs `python`
- `yt-dlp` installs `python`
- npm-based agents (`claude`, `codex`, `copilot`, `opencode`) auto-install `nodejs`

### Base system tools (always installed)

Every container includes these, regardless of tool selection:

- **Shell**: zsh (default), bash
- **Editor**: vim
- **Git**: git
- **Security**: ca-certificates, gpg
- **Utilities**: curl, fzf, jq, less, procps, sudo, tmux, unzip, xxd, xz-utils
- **System**: adduser, libatomic1, locales (locale set to `en_US.UTF-8`)

### Startup hooks

A tool can declare a `startup_hook`: a shell command run once, inside the
container, before the agent launches — for example, logging a CLI in with a
token. If the tool also declares `startup_hook_vars`, the hook only runs
when every listed environment variable is present *and non-empty* in the
container; otherwise the hook is skipped and ccodolo prints a warning before
launching:

```
Warning: skipping startup hook for "acli": JIRA_TOKEN, JIRA_SITE, JIRA_USER not available in container
```

This does not add passthrough, mounts, or any other plumbing — getting the
variables into the container is still up to `passthrough_vars`,
`[environment]` or `[secrets]` (see
[Passthrough env vars](#passthrough-env-vars) and [Secrets](#secrets)). A hook
that exits non-zero logs a one-line warning inside the container and the
agent still launches; hook output is written to
`/tmp/ccodolo-startup.log` inside the container.

`acli` ships with a startup hook that logs in to Jira from `JIRA_TOKEN`,
`JIRA_SITE`, and `JIRA_USER`:

```toml
passthrough_vars = ["JIRA_TOKEN", "JIRA_SITE", "JIRA_USER"]

[tools]
acli = ""
```

Startup hooks only run on the agent launch path (`ccodolo --project ...`);
they do not run for `--exec` shells attached to an already-running
container.

The startup runner is always installed, even when no tool declares a hook —
it also runs the [git worktree hygiene](#git-worktrees) step before the
agent launches. Hygiene output goes to the terminal, not the log file.

## Custom Tools

You can add tools, override a built-in tool, or remove a built-in tool.
Create `~/.ccodolo/custom-tools.json`. ccodolo reads this file on every run.
If the file does not exist, nothing happens. If the file exists but fails to
parse, ccodolo prints a warning to stderr, ignores the file, and continues
the build with the built-in catalog.

See [docs/custom-tools.md](docs/custom-tools.md) for the file format,
template placeholders, and failure modes.

## Custom Build Steps

Add custom Dockerfile instructions with `build.custom_steps`:

```toml
[build]
custom_steps = [
    'RUN sudo apt-get update && sudo apt-get install -y postgresql-client',
    'COPY mytools/lint.sh /usr/local/bin/lint.sh',
]
```

Only **RUN**, **COPY**, and **ADD** are allowed. The single-layer squash
loses other instructions, for example `ENV` and `WORKDIR`.

COPY/ADD source paths resolve relative to the `common/` directory beside
the config file that declared the step:

| Step declared in | Sources resolve against |
|-------------------|--------------------------|
| `~/.ccodolo/ccodolo.toml` (global) | `~/.ccodolo/common/` |
| `~/.ccodolo/projects/<name>/ccodolo.toml` (project) | `~/.ccodolo/projects/<name>/common/` |

This applies to both `custom_steps` and `root_steps`. `common/` doubles as
both the directory ccodolo mounts into the container (see
[Common Directory](#common-directory)) and the staging area for build-time
COPY/ADD sources. A source that doesn't exist fails the build with an error
naming the step and the directory searched.

### Early root steps

`build.root_steps` inserts instructions earlier in the build. They run
immediately after the base `apt` setup and before any network-fetching
step, including the `zsh-in-docker` install and all dev-tool installs. Use
`root_steps` when a later step depends on this setup. For example, an
internal CA certificate or a private apt source must exist before anything
runs `curl` against internal infrastructure.

`root_steps` COPY/ADD sources are staged the same way as `custom_steps`.
`WORKDIR` is `/` during `root_steps` — it only becomes `/workspace` later,
before `custom_steps` runs — so COPY/ADD destinations in `root_steps`
should be absolute paths. A CA-certificate install, fetched over the
network and verified, looks like this:

```toml
[build]
root_steps = [
    '''RUN curl -fsSL https://pki.acme.example/root-ca.crt -o /tmp/internal-ca.crt \
     && openssl x509 -in /tmp/internal-ca.crt -noout -fingerprint -sha256 \
        | grep -q 'SHA256 Fingerprint=3A:1B:5C:...:FF' \
     && mv /tmp/internal-ca.crt /usr/local/share/ca-certificates/internal-ca.crt \
     && update-ca-certificates''',
]
```

`openssl x509 -fingerprint` hashes the DER encoding of the certificate, not
the file bytes. This value matches what your CA publishes. It does not
change with whitespace or line-ending differences on the server. If the
fingerprint does not match, `grep -q` fails. The `&&` chain stops. The build
aborts before the certificate reaches the trust store — ccodolo never trusts
a new root silently.

`root_steps` run as `root`, early in the build. `custom_steps` run later,
after tools are installed. Pick `root_steps` only when a downstream step,
for example a network fetch, an apt source, or the trust store, depends on
this setup. Otherwise, pick `custom_steps`.

## Project Directories

Each project keeps its configuration under
`~/.ccodolo/projects/<project-name>/`. ccodolo creates three items on every
run: `ccodolo.toml`, `commandhistory/`, and `common/`. It also creates the
configuration directory for the agent you select, for example `.claude/`
for Claude Code:

```
~/.ccodolo/projects/myapp/
├── ccodolo.toml         # Project configuration
├── commandhistory/      # Shell history persistence
├── common/               # ~/project in container (agent-agnostic)
└── .claude/              # Config for the agent you last used
```

Directories for other agents appear the first time you use them. For Claude
Code, ccodolo also creates `.claude.json`. If `.claude-plugin/` or
`.claude.json` already exist in the project directory, ccodolo mounts them
into the container.

`mcp`, `plugins` and `account_connectors` add a few items. ccodolo edits
files in the agent's directory, for example `.claude/settings.json`,
`.claude/ccodolo-mcp.json`, `.codex/config.toml`, `.copilot/mcp-config.json`,
`.opencode/opencode.json`, `.kiro/settings/mcp.json` and
`.gemini/config/mcp_config.json`. Before it changes a file that exists, it
saves a `<file>.bak.<time>` backup beside it: see
[Config backups](#config-backups). For Kiro and Antigravity it also writes
`covers/<agent>/` (an empty server list and a git attributes file) when it
covers a repository file: see
[A covered repository file](#a-covered-repository-file). Those two files
never change and get no backup. A list in `account_connectors` adds two more
files. `connectors.json` is the table that `--reconfigure` fills from your account: names
with URLs or IDs, no credentials, written without a backup and replaced on
each refresh. For Claude Code, `managed/claude/50-ccodolo.json` is the
allowlist that ccodolo writes at each launch, with no backup, and mounts
read-only in the container. See [Account connectors](#account-connectors).

OpenCode keeps its sign-ins (`auth.json`) and session data in `.local/share/opencode/`, which ccodolo mounts at
`~/.local/share/opencode`, so they should survive the container (untested
in a container).

```
~/.ccodolo/projects/myapp/
├── .claude/
│   ├── settings.json
│   ├── settings.json.bak.20261224050900   # a backup
│   └── ccodolo-mcp.json                   # Claude Code, when mcp is set
├── managed/claude/50-ccodolo.json         # Claude Code, with a list of account connectors
├── connectors.json                        # account connectors found by --reconfigure
├── covers/kiro/                           # Kiro or Antigravity, when a file is covered
│   ├── empty.json
│   └── attributes
└── .local/share/opencode/                 # OpenCode only
```

### Common Directory

ccodolo mounts `common/` to `~/project` in the container, for **all**
agents. Use it for:

- Agent-agnostic scripts and utilities
- Skills and prompts shared across sessions
- Documentation or notes you want available in the container but not
  committed to your working directory

## Git Worktrees

Only your working directory is mounted into the container, and the mount
path (`/workspace/<project>/<dirname>`) differs from the host path. That
has two consequences for `git worktree`:

- A worktree created as a **sibling** of the mounted directory (for example
  `git worktree add ../feature`) lives in the container's ephemeral
  filesystem and is **lost when the container exits**.
- Worktree links record absolute paths, so a worktree that works in the
  container looks broken on the host, and vice versa.

The supported convention is to create worktrees **inside** the repository,
under `.worktrees/`:

```bash
git worktree add .worktrees/feature -b feature
```

These live on the mount, so they survive container exits. At container
start, ccodolo runs a hygiene step that keeps `.worktrees/` and
`.claude/worktrees/` (where Claude Code's worktree isolation puts its
worktrees) out of `git status` via `.git/info/exclude`, repairs the worktree
links under both, and rewrites each worktree's `.git` file to a relative
path so git commands run *inside* a worktree also work on the host with no
extra steps.

The hygiene step runs **at container start**, so it covers worktrees that
already exist then. A worktree the agent creates *during* a session is
handled at the next container start, or immediately by running
`ccodolo repair-worktrees` on the host. (Repos with a separate git dir —
`git clone --separate-git-dir`, or a submodule checkout — skip the relative
rewrite and say so: the git dir is at no fixed offset from the worktrees,
and usually outside the mount altogether.)

If agents in your projects create worktrees themselves, add a line like
this to your repository's `CLAUDE.md` or `AGENTS.md`:

```
Create git worktrees under .worktrees/ (e.g. git worktree add .worktrees/<name>).
```

**Host-side commands from the main repository** (`git worktree list`,
`remove`, `prune`) still see container paths until you repair them:

```bash
ccodolo repair-worktrees
```

Run it from anywhere in the repository (or point `--workdir` at one). It
covers both convention directories, skips anything under them that is not a
linked worktree, and restores the relative `.git` pointer that
`git worktree repair` on its own replaces with a host absolute path.

Do **not** run `git worktree prune` on the host before repairing — git
would treat the container-pathed worktrees as missing and discard their
metadata. Files under `.worktrees/` are never deleted by any of this.

## Image Architecture

ccodolo builds each image dynamically, per project:

1. **Base layer**: Debian trixie-slim with essential system tools (git, zsh, vim, fzf, and more)
2. **Dev tools**: Multi-stage `COPY --from=<source-image>` for selected tools
3. **Custom steps**: User-defined RUN/COPY/ADD instructions
4. **Agent**: Single agent installation
5. **Squash**: `FROM scratch` + `COPY --from=base / /` for a single-layer image

ccodolo tags images `ccodolo:<project>-<agent>-<8-hex-sha256>`, based on the
rendered Dockerfile and on the paths and contents of the embedded dotfiles
and startup scripts. It skips rebuilds if the image already exists. Use
`--rebuild` to force one.

With [`runtime = "apple"`](#container-runtime-experimental) the identical
Dockerfile builds via the BuildKit builder VM that Apple's container CLI
manages, so the multi-stage layout and squash work the same way.

## Shell Support

The container supports both **zsh** (default) and **bash**:

- Default shell: zsh, with oh-my-zsh and the default powerlevel10k theme
- Switch to bash: `ccodolo --project myapp --exec` then `/bin/bash`
- Both shells: 100k history, fzf integration, Shift+Enter mapping
- History files stored in `/commandhistory/` persist across container restarts

The `zsh-in-docker` installer generates `~/.zshrc` at build time. ccodolo's
own dotfile is copied to `~/.zshrc.local` instead and sourced at the end of
the generated `~/.zshrc`, so it always applies. Add your own aliases,
prompt tweaks, or `bindkey`s the same way: a `custom_steps`/`root_steps`
step that appends to `~/.zshrc.local` picks them up on the next shell.

## Authentication

Each agent needs authentication inside the container. Credentials live in
agent-specific project directories, for isolation between agents.

By default, ccodolo does not forward host environment variables into the
container. To forward specific variables, for example API keys, add them to
`passthrough_vars` (see [Passthrough env vars](#passthrough-env-vars)), or
fetch them from a secrets manager with `[secrets]` (see
[Secrets](#secrets)). To mount credential files, for example `~/.aws`, use `[[volumes]]` instead.

A `[[volumes]]` host path must already exist; ccodolo does not create an
empty directory for it. With the Docker runtime neither path may contain a
comma or a double quote, which the `--mount` syntax cannot express. ccodolo
checks both before it builds the image.

### Agent logins

Where an agent accepts a token, prefer it to a browser login. Pass it with
`passthrough_vars` or `[secrets]`, which also lets projects share it (see
[Secrets](#secrets)).

| Agent | Variable | Notes |
|-------|----------|-------|
| `claude` | `CLAUDE_CODE_OAUTH_TOKEN`, from `claude setup-token` | Uses your subscription. Claude Code's docs say it cannot fetch claude.ai connectors, so it is the surest way to keep them out. No Remote Control. |
| `copilot` | `COPILOT_GITHUB_TOKEN` | A fine-grained token with the "Copilot Requests" permission |
| `codex` | `CODEX_ACCESS_TOKEN` | For Business and Enterprise workspaces. Otherwise `OPENAI_API_KEY`, at API prices. |
| `kiro` | `KIRO_API_KEY` | For non-interactive runs on paid plans. Use the browser login for normal sessions. |
| `antigravity` | `GEMINI_API_KEY` | Also needs a provider setting |
| `opencode` | The model provider's own key | Not confirmed |

The names come from the agents' docs. The strings `CLAUDE_CODE_OAUTH_TOKEN`,
`CODEX_ACCESS_TOKEN`, `COPILOT_GITHUB_TOKEN` and `OPENAI_API_KEY` are in the
pinned Claude Code, Codex, Copilot and OpenCode. No login with any of these
tokens was tried, so each row is untested.

ccodolo warns when it finds a saved Claude Code login in the project, because
that login can reach your claude.ai connectors.

**The `gh` token and Copilot.** Copilot also logs in with `GH_TOKEN` or
`GITHUB_TOKEN`, in that order of precedence (from its README at the pinned version). A
token you pass in for the `gh` tool therefore becomes Copilot's login too,
unless `COPILOT_GITHUB_TOKEN` is set. Untested: which of them wins when both
are set.

### Claude Code
- **Config directory**: `.claude/`
- **Setup**: Automatically prompted on first run
- **Token (recommended)**: see [Agent logins](#agent-logins). A browser login saved in the project can reach claude.ai connectors.
- **Documentation**: https://claude.ai

### GitHub Copilot
- **Config directory**: `.copilot/`
- **Setup**: Run `gh auth login` inside the container on first use
- **Requirements**: GitHub account with Copilot subscription
- **Documentation**: https://github.com/github/copilot-cli

### OpenAI Codex
- **Config directory**: `.codex/`
- **Setup**: Authenticate within the container on first run
- **Requirements**: ChatGPT Plus, Pro, Team, Edu, or Enterprise account
- **Documentation**: https://openai.com/codex

### Google Antigravity
- **Config directory**: `.gemini/` (Antigravity reuses Gemini's settings tree at `~/.gemini/antigravity-cli/settings.json`)
- **Setup**: Authenticate within the container on first run
- **Documentation**: https://antigravity.google/docs
- **Version**: the image installs the latest release, so behaviour can change between builds

### Kiro
- **Config directory**: `.kiro/`
- **Setup**: Uses device flow authentication on first launch (no browser required)
- **Documentation**: https://kiro.dev/docs/cli/
- **Version**: the image installs the latest release, so behaviour can change between builds

### OpenCode AI
- **Config directory**: `.opencode/`
- **Data directory**: `.local/share/opencode/`
- **Setup**: Authenticate within the container on first run. The sign-in is
  stored in the project's `.local/share/opencode/auth.json`, so it should survive
  the container (untested in a container). Projects created before this
  change sign in once more.
- **Documentation**: https://opencode.ai

## Project Templates

Create a template at `~/.ccodolo/template/`. ccodolo copies it to new
projects:

```bash
mkdir -p ~/.ccodolo/template/common
cp my-config ~/.ccodolo/template/
```

See `template.example/` in this repository for example templates. They
include a Claude Code status line, an auto-commit hook, and a PyPI version
lookup skill.

**Note**: user templates go in `~/.ccodolo/template/` (gitignored). The
`template.example/` directory in the repository is for reference only.

## Troubleshooting

### Terminal size is wrong inside the container

**Symptom**: the agent's UI stays at 80x24 instead of the full window size,
and does not change when you resize. The keyboard still works.

**Cause**: Docker sizes the container's pseudo-terminal from *its own
stdout*, and follows window resizes only when that descriptor is a real
terminal. If something between your shell and `ccodolo` replaces stdout
with a pipe, Docker reads no size. The pty stays at the daemon default and
never resizes.

The usual cause is the 1Password CLI. `op run` masks secrets by default. To
redact them, it reads the child process's output, so it gives the child
pipes for stdout and stderr instead of a terminal. stdin stays a real
terminal. This is why only the size is wrong.

**Fix**: turn masking off, which leaves all three streams attached to the
terminal:

```bash
op run --no-masking -- ccodolo --project myapp
```

With masking off, secrets that print inside the container are not redacted
in your terminal history.

Masking gives little protection in this case. With a TTY, Docker merges the
container's stdout and stderr into one raw stream of ANSI escapes and
partial redraws. `op`'s substring match only catches a secret when its
bytes land together in a single read.

Keep masking on for non-interactive, line-based commands, for example
`op run -- ./deploy.sh | tee build.log`. Masking works reliably there.

Any other wrapper that pipes stdout, for example `ccodolo ... | tee` or
some CI runners, causes the same symptom for the same reason.

### The 1Password app's SDK library could not be loaded

**Symptom**: on macOS, a launch with `--secrets` or `[secrets]` stops with
"the 1Password app's SDK library ... could not be loaded", followed by a
numbered checklist.

**Cause**: ccodolo found the 1Password app's library and its signature
check passed, but macOS did not let ccodolo load it. The text after "could
not be loaded:" is the reason macOS gave. The checklist lists the likely
causes, most likely first.

**Fix**: work down the checklist.

1. Rosetta. This item appears only when an Intel (x86_64) ccodolo meets the
   arm64-only library of Apple Silicon. Run ccodolo natively: do not start
   it with `arch -x86_64` or from a terminal that runs under Rosetta.
2. In the 1Password app, turn on Settings → Developer → "Integrate with
   1Password SDKs".
3. The ccodolo binary may lack the
   `com.apple.security.cs.disable-library-validation` entitlement. The
   release builds have it. `go install` builds do not use the hardened
   runtime, so they do not need it. A binary that was re-signed must keep
   it. To check:

   ```bash
   codesign -d --entitlements - "$(which ccodolo)"
   ```

If instead the error starts with "refusing to load the 1Password app's SDK
library", the library failed ccodolo's own check: it is not signed by
AgileBits, it is not inside the 1Password app, or other users can write to
it. Reinstall the 1Password app.

### A connector or server is missing, or a launch stops on `mcp`

- **A claude.ai connector is gone after upgrading.** Account connectors are off by default. List the ones you want in `account_connectors`, or set it to `true`: see [Account connectors](#account-connectors).
- **A listed connector does not load.** Check that its name is in the saved list (`~/.ccodolo/projects/<project>/connectors.json`) and is spelled the same. A name that is not there stays off, and the launch prints a note. Run `ccodolo --project <name> --reconfigure`, which reads the list from your account again, or press `r` on its screen. Name suffixes such as `Gmail 1a2b3c4d` come from the agent: read the list again after you connect or remove an account.
- **`No apps are linked to your ChatGPT account. Link one in ChatGPT, then press r.`** Codex is logged in, and the account has no app. Link an app in ChatGPT, then press `r` on the screen. The old list is kept.
- **`No connectors found. Start a session, log in to the agent, then run "ccodolo --project <name> --reconfigure".`** The lookup found no connectors. It needs a login saved in that project, and it keeps the old list. Start a session, log in, and run `--reconfigure` again.
- **`account_connectors lists names, which limits every MCP server for claude, so mcp must be set too`.** In Claude Code a list limits every MCP server, so `mcp` must be set. Add `mcp = []` for no other server, or list the servers you want.
- **`a .well-known login is saved in ...` stops an OpenCode launch.** That login loads its MCP servers whatever `mcp` says. Log out with `opencode auth logout`, or set `account_connectors = true` to accept them.
- **The launch stops on a `*` in a server you listed** (Claude Code, with a list). The allowlist reads `*` as a wildcard. Change the server, or do not list connectors.
- **A TOML error such as `incompatible types` for `tools.mcp`.** `mcp`, `plugins` and `account_connectors` are top-level keys. After a `[table]` header, TOML reads them as part of the table. Move them above the first header.
- **`mcp names "x", which is not defined`.** Add `[mcp_servers.x]`, in the global or the project file. `ccodolo dump --project <name>` shows the merged result.
- **`<agent> cannot ... plugins`.** Kiro and Antigravity cannot limit plugins. Remove `plugins` from the config: see [Agent support](#agent-support).
- **A launch stops on a covered file** (a symbolic link, a git `filter` attribute, git that cannot run, or `.kiro/settings/cli.json` with `chat.defaultAgent`). The error names the file and what to remove: see [A covered repository file](#a-covered-repository-file).
- **`git switch` fails or `git status` shows `.kiro/settings/mcp.json` as modified** in a Kiro or Antigravity project. See [A covered repository file](#a-covered-repository-file).
- **A server does not load.** Run `/mcp` in Claude Code. Check that the variables the server reads reach the container: ccodolo warns when they do not.
- **A repository defines a server with the name of a listed one.** The launch stops and names the server and the file. Rename one of them: the one in `[mcp_servers]` and `mcp`, or the one in the repository's file. ccodolo never edits the repository: see [Servers from the repository](#mcp-servers).
- **Restoring a config file.** Copy `<file>.bak.<time>` over the file: see [Config backups](#config-backups).

### Git worktree looks broken on the host

**Symptom**: after a container session, `git worktree list` on the host
shows `/workspace/...` paths marked `prunable`, or git commands in a
worktree fail with `not a git repository`.

**Cause**: worktree links record absolute paths, and container paths do not
exist on the host. Most often the worktree was created *during* a session,
after that session's hygiene step had already run.

**Fix**: run `ccodolo repair-worktrees` from anywhere in the repository (see
[Git Worktrees](#git-worktrees)). Never run `git worktree prune` on the
host before repairing.

### Windows

`ccodolo.exe` is a native Windows binary that drives Docker Desktop. The
image it builds and runs is the same Linux image as on macOS and Linux.

**Setup**

- Docker Desktop with the Hyper-V backend (Windows Pro, Enterprise or
  Education; the installer needs admin rights and adds users to the
  `docker-users` group) or the WSL2 backend.
- Under Settings → Resources → File sharing, both the project working
  directory and `%USERPROFILE%\.ccodolo` must be shareable. If either is
  not, `docker run` fails with a "mounts denied" error from Docker, not
  from ccodolo. Hardened Docker Desktop can lock this list by policy, in
  which case an administrator has to add the directories.
- Run ccodolo from Windows Terminal, PowerShell or `cmd.exe`. Git Bash and
  other MinTTY terminals do not give `docker run -it` a console, so the
  prompts and the agent TUI do not work. ccodolo prints a warning when it
  detects one; prefix the command with `winpty` or switch terminals.
- Windows Terminal sets neither `TERM` nor `COLORTERM`. ccodolo forwards
  `TERM=xterm-256color` and `COLORTERM=truecolor` when it detects Windows
  Terminal (`WT_SESSION`); set either in `[environment]` to override.

**Limitations**

- SSH and GPG keys cannot be bind-mounted. Docker Desktop shares Windows
  files as mode 0777 and documents this as not configurable, so OpenSSH
  rejects any mounted private key and GnuPG rejects its home directory.
  ccodolo warns when a `[[volumes]]` entry mounts `.ssh` or `.gnupg`, or
  anything inside either, from whichever side of the mount names it. Use
  HTTPS remotes with a credential helper or a token instead. SSH agent
  forwarding from Docker Desktop is only available on macOS and Linux.
- Files shared from Windows may not be owned by the container user. The
  image sets git's `safe.directory` to `*` system-wide (on every platform)
  so git does not refuse them with "dubious ownership".
- Bind mounts cross a userspace file-sharing layer (gRPC-FUSE). Whole-tree
  operations such as `git status`, searches and package installs are slower
  than on Linux. There is no fix on the ccodolo side.
- Release binaries are not code-signed. SmartScreen may warn on first run;
  verify the download against `checksums.txt` on the release page.

## Migrating from the Shell Script

If you previously used the shell script version of CCoDoLo:

1. Install the Go binary (see [Install](#install) above)
2. Remove the old shell script from your PATH
3. Run `ccodolo --project <name> --reconfigure` for each existing project,
   to verify and update your configuration

Existing project directories under `~/.ccodolo/projects/` stay compatible.
ccodolo migrates the `ccodolo.config` shell format to `ccodolo.toml`
automatically on first run.

## License

MIT License - see [LICENSE](LICENSE)
