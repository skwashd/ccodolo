# MCP Servers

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
[Account connectors](account-connectors.md).

A server has either `command` (it runs in the container) or `url` (a
streamable HTTP address). These fields exist:

| Field | Applies to | Meaning |
|-------|-----------|---------|
| `command`, `args` | Local | Program to run in the container |
| `env` | Local | Literal values that are not secret |
| `env_vars` | Local | Names of container variables to pass on |
| `url` | Remote | Streamable HTTP address |
| `headers` | Remote | Literal values that are not secret |
| `env_headers` | Remote | Header name to variable name |
| `bearer_token_env` | Remote | Variable holding a bearer token |

Server names use letters, digits, `-` and `_`. `github-mcp-server` is
reserved for Copilot's built in server and needs no entry.

## Credentials Are Variable Names

ccodolo never copies the value of a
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

## Servers from the Repository

`mcp` also blocks the servers the repository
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
Copilot this includes a built in server that stays on. The repository's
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
- Copilot matches names case insensitively but takes an exact match first, so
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

## Kiro and Antigravity

Kiro and Antigravity have no option to skip the repository's server file,
so ccodolo covers it: see
[A covered repository file](covered-repository-file.md). Kiro reads servers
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

## Kiro and Antigravity Are Documented, Not Tested

They are not pinned: the
image installs the latest release, so behaviour can change between builds.
Neither runs without a login, so no check started either agent with these
files. What was checked: the file formats against the docs (Kiro 3.14.0 and
Antigravity 1.6.4 were also unpacked, and `antigravity mcp list` read the
project level file and accepted `serverUrl` and `url`), and the git cover with
real git.

## Browser Sign In

A server with a `url` and no credential fields can use
the agent's own sign in. ccodolo does not take part. This is untested in a
container.

## Limits

- An agent started by hand from an `--exec` or dashboard shell has none of
  these limits.
- A server or plugin added during a session may load until that session ends.
- Sessions of one project share the config files, so a running session may
  pick up a change a later launch makes. ccodolo warns if one is running.
- `localhost` in a server's `url` means the container.
- This is not a security boundary: see
  [What this does and does not protect](SECURITY.md#what-this-does-and-does-not-protect).
- `--exec` and `--build-only` check `mcp` and `plugins` but change no file.

## The MCP Configuration Screen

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
  [Account connectors](account-connectors.md).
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

## Config Backups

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
