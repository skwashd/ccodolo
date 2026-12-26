# Account Connectors

Some agents load integrations from the account you sign in with. For
example, if you connect Gmail in Claude Desktop, Claude Code can use it too.

**ccodolo turns these off by default.** To turn them on, set this top level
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

## Choosing Connectors by Name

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
`--connectors HubSpot,Gmail` (see [Options](cli.md#options)). A name that is not in
the table stays off. The launch continues and prints how to read the list again.

Only `claude` and `codex` can load connectors one by one.

| Agent | `true` and `false` control | A list of names |
|-------|----------------------------|-----------------|
| `claude` | claude.ai connectors, and plugins synced from your claude.ai account | Only the listed ones load. Needs `mcp` |
| `codex` | Apps | Only the listed apps load |
| `copilot` | The built in GitHub MCP servers | Not applied. The built in servers stay off, and a notice says so |
| `opencode` | Servers from a `.well-known` login | Not applied. With a `.well-known` login saved, the launch stops |
| `antigravity`, `kiro` | No effect | Not enforced. A notice says so |

## Using It with `mcp`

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

## Examples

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
global value stands. See [Merge semantics](configuration.md#merge-semantics-global--project).

## How Each Agent Limits a List

- **Claude Code** gets an allowlist in a managed settings file. ccodolo writes
  it to `<project>/managed/claude/50-ccodolo.json` and mounts it read only at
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
- **Copilot** cannot load connectors one by one. With a list, the built in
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

## Things to Know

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
  signed in session. They are not started by a command or a URL, so `mcp`,
  `account_connectors` and the allowlist do not limit them. `/mcp` lists
  them under "Plugin MCPs" and "Other MCPs". ccodolo has no setting that
  turns them off.
- **It is not a security boundary.** The agent can change its own settings,
  and it can start another copy of itself without the limits. To make sure
  Claude Code cannot reach your connectors, sign in with a token from
  `claude setup-token`, which cannot fetch them. See
  [Authentication](authentication.md). ccodolo warns when it finds a saved
  Claude Code login in the project.
- **It applies only inside ccodolo.** For Claude Code on your own machine, set
  `"disableClaudeAiConnectors": true` in `~/.claude/settings.json`.

## What Is Tested

With a real claude.ai login, run outside a container, the
pinned Claude Code loads only the listed connectors, also when the
repository's settings allow every URL. Not tested: the same inside a real
container (the read only mount), an interactive session, and the refresh
inside a container. The Codex list is tested against a fake ChatGPT backend,
not with a real login: the refresh and the app names are untested. OpenCode
is tested with fake account servers. Copilot, Kiro and Antigravity are not
tested with real logins.

To check what a session loaded, run `/mcp` in Claude Code. To see the
merged setting and which file it came from, run
`ccodolo dump --project <name>`.
