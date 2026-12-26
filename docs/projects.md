# Projects

A project is a directory under `~/.ccodolo/projects/`. It holds the config,
the agent's login, and anything else you want to outlive the container.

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
[Config backups](mcp-servers.md#config-backups). For Kiro and Antigravity it also writes
`covers/<agent>/` (an empty server list and a git attributes file) when it
covers a repository file: see
[A covered repository file](covered-repository-file.md). Those two files
never change and get no backup. A list in `account_connectors` adds two more
files. `connectors.json` is the table that `--reconfigure` fills from your account: names
with URLs or IDs, no credentials, written without a backup and replaced on
each refresh. For Claude Code, `managed/claude/50-ccodolo.json` is the
allowlist that ccodolo writes at each launch, with no backup, and mounts
read only in the container. See [Account connectors](account-connectors.md).

OpenCode keeps its logins (`auth.json`) and session data in `.local/share/opencode/`, which ccodolo mounts at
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

- Scripts and utilities that work with any agent
- Skills and prompts shared across sessions
- Documentation or notes you want available in the container but not
  committed to your working directory

## Project Templates

Create a template at `~/.ccodolo/template/`. ccodolo copies it to new
projects:

```bash
mkdir -p ~/.ccodolo/template/common
cp my-config ~/.ccodolo/template/
```

See `template.example/` in this repository for example templates. They
include a Claude Code status line, a hook that commits automatically, and a PyPI version
lookup skill.

**Note**: user templates go in `~/.ccodolo/template/` (gitignored). The
`template.example/` directory in the repository is for reference only.
