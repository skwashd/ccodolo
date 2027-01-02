# CCoDoLo Docs

Each page covers one topic and stands on its own. Start with the
[README](../README.md) if you have not installed ccodolo yet.

## Using ccodolo

- [Install](install.md): Homebrew, `go install`, release archives, the 1Password build, shell completion
- [Command Reference](cli.md): every flag and subcommand, which flags combine, examples
- [Sessions and Dashboard](sessions.md): detaching, reattaching, and `ccodolo dashboard`
- [Troubleshooting](troubleshooting.md): symptoms, causes and fixes
- [Windows](windows.md): Docker Desktop setup and what does not work there

## Setting It Up

- [Configuration](configuration.md): the global and project `ccodolo.toml`, how they merge, passthrough variables, volumes, ports, memory, CPU, the container runtime
- [Authentication](authentication.md): logging each agent in, and the tokens to use instead of a browser
- [Secrets](secrets.md): fetching variables from 1Password at launch
- [Git Keys](git-keys.md): `[git]`, pushing and signing with your SSH key without holding it. New, and not yet run on a real forge.
- [Network Controls](network.md): `[network]`, limiting where the agent can connect. Experimental, Docker only, and not yet run in a real container.
- [Dev Tools](dev-tools.md): the tool catalog, tool dependencies, startup hooks
- [Custom Tools](custom-tools.md): adding, replacing and removing tools with `custom-tools.json`
- [Image Builds](image-builds.md): how an image is put together, custom build steps, shells
- [Projects](projects.md): what is in a project directory, the common directory, templates
- [Git Worktrees](git-worktrees.md): where to put worktrees so they survive the container
- [What the Agent Can Leave Behind](git-safety.md): `protect_git`, and the git, CI and editor files to read before your host runs them

## Limiting What the Agent Loads

- [MCP Servers](mcp-servers.md): `mcp` and `[mcp_servers]`, servers from the repository, the configuration screen, config backups
- [Plugins](plugins.md): `plugins`, agent by agent
- [Account Connectors](account-connectors.md): `account_connectors`, which is off by default, all, or a list of names
- [Agent Support](agent-support.md): what each agent can enforce, and what is tested
- [A Covered Repository File](covered-repository-file.md): how Kiro and Antigravity are kept from a repository's server file

## Why It Works the Way It Does

These three are for people and for coding agents. Read them before you change
how ccodolo behaves.

- [Product](PRODUCT.md): who ccodolo is for and the calls it makes on their behalf
- [Design](DESIGN.md): the decisions in the code that must not be tidied away
- [Security](SECURITY.md): the threat model, with what the sandbox protects, what it does not, and the rules the code keeps

## Working on ccodolo

[AGENTS.md](../AGENTS.md) is the short brief. The detail is here:

- [Testing](development/testing.md): `scripts/verify.sh`, the manual checks, and the tests that keep these docs honest
- [CI and Releases](development/ci.md): the workflows, the release build, the tool updater
- [Code Map](development/code-map.md): where things live
- [MCP Servers, Plugins and Account Connectors](development/extensions.md): how each agent's limits are planned and applied, and why
- [The MCP Configuration Screen](development/mcp-screen.md): the screen, the flags and the connector lookup
- [Secrets Providers and the 1Password Build](development/secrets.md): build tags, linking, signing, and how a value travels
