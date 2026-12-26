# CCoDoLo

CCoDoLo runs AI coding agents in YOLO mode, inside a container that can only
touch what you gave it.

Agents do their best work with the permission prompts off. They are also one
bad `rm -rf` away from ruining your afternoon. So give the agent a sandbox:
a container per project, holding your working directory, the dev tools you
picked, and nothing else from your machine.

The name is Claude Code + Docker + YOLO, the three original parts. It now
runs six agents:

- `claude`: Anthropic Claude Code (the default)
- `codex`: OpenAI Codex
- `copilot`: GitHub Copilot CLI
- `opencode`: OpenCode AI
- `kiro`: Kiro AI CLI
- `antigravity`: Google Antigravity CLI

## What You Get

- An image built for the project: one agent, plus the dev tools you tick.
  Python, Node.js, Go, Terraform, the AWS CLI and
  [a few dozen more](docs/dev-tools.md).
- A clean environment. No host environment variable gets in unless you list
  it. Account connectors, such as the Gmail you linked to Claude, stay off
  until you turn them on.
- Sessions that outlive your terminal. The agent runs in tmux. Ctrl+]
  detaches, and `ccodolo dashboard` shows every session and gets you back in.
- A say in what the agent loads: MCP servers, plugins and account connectors,
  set per project.
- Secrets fetched from 1Password at launch and never written to a file.
- Dev server ports published on localhost, and nowhere else.
- Linux, macOS and Windows. Docker by default, or Apple's `container` CLI if
  you like your runtimes experimental.

## Quick Start

You need [Docker](https://docs.docker.com/get-docker/) installed and running.

```bash
# macOS
brew install --cask skwashd/tap/ccodolo

# Anywhere with Go
go install github.com/skwashd/ccodolo@latest
```

Release archives, Windows, the 1Password build and building from source are
in [Install](docs/install.md).

Then start a project from the repository you want to work on:

```bash
cd /path/to/your/repo
ccodolo --project my-first-project --create-new
```

Pick your dev tools on the screen that opens. ccodolo builds the image and
starts Claude Code with your working directory mounted at
`/workspace/my-first-project/<repo>`. Log in to the agent when it asks.
[Authentication](docs/authentication.md) lists the options for each agent.
Where an agent takes a token, use the token.

From there:

```bash
ccodolo --project my-first-project                 # the same project, later
ccodolo --project my-first-project --agent codex   # the same project, another agent
ccodolo --project my-first-project --reconfigure   # change the agent, tools or MCP servers
ccodolo dashboard                                  # every running session
```

## A Sandbox, Not a Vault

The container keeps the agent away from the rest of your machine. It hides
nothing inside the container from the agent. Whatever you mount or pass in,
the agent can read and use. Hand over credentials with a narrow scope and a
short life.

[Security](docs/SECURITY.md) says what is protected and what is not. Read
[What the Agent Can Leave Behind](docs/git-safety.md) before you run git, CI or
your editor on an agent's work.

## Documentation

The rest lives in [docs/](docs/README.md).

Use it:

- [Install](docs/install.md)
- [Command Reference](docs/cli.md)
- [Sessions and Dashboard](docs/sessions.md)
- [Troubleshooting](docs/troubleshooting.md)
- [Windows](docs/windows.md)

Set it up:

- [Configuration](docs/configuration.md): the two `ccodolo.toml` files and
  how they merge
- [Authentication](docs/authentication.md) and [Secrets](docs/secrets.md)
- [Dev Tools](docs/dev-tools.md) and [Custom Tools](docs/custom-tools.md)
- [Image Builds](docs/image-builds.md)
- [Projects](docs/projects.md) and [Git Worktrees](docs/git-worktrees.md)
- [What the Agent Can Leave Behind](docs/git-safety.md): git, CI and editor
  files

Limit what the agent loads:

- [MCP Servers](docs/mcp-servers.md)
- [Plugins](docs/plugins.md)
- [Account Connectors](docs/account-connectors.md)
- [Agent Support](docs/agent-support.md): what each agent can enforce, and
  what is tested

Change it:

- [Product](docs/PRODUCT.md), [Design](docs/DESIGN.md) and
  [Security](docs/SECURITY.md): why it works the way it does
- [AGENTS.md](AGENTS.md) and [docs/development/](docs/development/): for
  people and coding agents working on ccodolo itself

## Licence

MIT. See [LICENSE](LICENSE).
