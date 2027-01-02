# MCP Servers, Plugins and Account Connectors: How It Works

`internal/extensions` turns `mcp`, `plugins` and `account_connectors` into
a launch for each agent. This page is the why behind each agent's planner. What a
user sees is in [MCP Servers](../mcp-servers.md), [Plugins](../plugins.md),
[Account Connectors](../account-connectors.md) and
[Agent Support](../agent-support.md).

Every agent does this differently. `scripts/verify.sh agents` runs the real
pinned agents on every version bump, and that is what keeps this page
honest: see [Testing](testing.md).

## Plan and Apply

`Plan` runs after the last `config.Save` and before `dockerBuild`, reads files and changes none; `Apply` runs after the build and the secrets fetch, just before `dockerRun`, and runs every edit again on the file as it is then (`Launch.Edits`, set by `planJSON`, `planJSONC` and `planTOML`; `Changes` is only what Plan found, for reports and tests): a session may have written the file during the build, and a file that parsed at Plan may not parse now (then nothing is written).

Both get names, never values: do not read the environment in `Plan`, and keep literals that may hold secrets out of error and notice text.

A launch adds `Env` and `Mounts` to a copy of the config (`Launch.Configure`), never to the saved one, and its `Args` go in front of the user's.

Anything a file edit does goes through `editJSON` or `editTOML`: compare parsed values, replace one section, keep the other keys, back up through `fsutil.BackupAndReplace`.

Repository files are only read, never edited, and what they define goes in arguments, so a second `--workdir` rewrites nothing.

An agent that cannot enforce a key stops the launch from its own planner (Kiro and Antigravity for `plugins`).

Golden files in `testdata/` change with `-update`; explain a changed one in the commit message. See [MCP servers](../mcp-servers.md)

## Account Connectors as a List

`account_connectors` as a list of names works for Claude Code and Codex. Copilot keeps its built in servers off as for `false` and prints one notice, Kiro and Antigravity print one notice that the list is not enforced, and OpenCode stops for a saved `.well-known` login when `mcp` or a list is set (see the OpenCode bullet below), and otherwise ignores it (a test pins each; `TestCombinations` allows no other difference from `false`).

ccodolo cannot list the account's connectors itself, so the project holds `connectors.json` (`ReadConnectors`, `WriteConnectors`, `ParseClaudeMCPList`: names and URLs, never a credential or a query string; a parse that finds no connector is an error and the old table stays).

A list needs `mcp` to be set, because the limit covers every server. `planClaude` then leaves strict mode off (it blocks connectors) and writes `<project>/managed/claude/50-ccodolo.json` through `Launch.Files`, mounted read only at `/etc/claude-code/managed-settings.d/50-ccodolo.json`: `allowManagedMcpServersOnly` plus `allowedMcpServers` by command or URL (a connector is allowed only by `serverUrl`, never by name, and a `*` in a selected server is an error since entries treat it as a wildcard) and `deniedMcpServers` by display name (`claude.ai <name>`) for an unlisted connector at the URL of a listed one.

It is a managed file because a repository's `.claude/settings.json` can widen an allowlist passed in `--settings`.

`disableClaudeAiConnectors` and `syncClaudeAiPlugins` are both set to false in the project's settings.json: a true from any settings file wins.

A `StaticFile` may change between launches: `writeStatic` rewrites it atomically when it differs. A list where no name is in the table behaves as `false`, plus a notice.

## Claude Code with `account_connectors = true`

With `account_connectors = true` and `mcp` set, Claude Code has no strict mode and `claudeDeniedServers` denies the other servers by name. A listed name is never denied, because the denial would win over `--mcp-config`.

When the repository's `.mcp.json` or `.claude.json` defines the same name, Claude Code starts the `--mcp-config` definition: `scripts/verify.sh agents` checks that on each version (`connectors-same-name`).

`readObject` drops a leading byte order mark, which Claude Code also accepts.

## Codex Apps

Codex's account connectors are Apps, and a list needs no `mcp` there. The table (`connectors.json`, `codex` entry) holds `{name, id}`; `planCodexApps` turns the listed names into one `-c apps={_default={enabled=false},"<id>"={enabled=true},"<id>"={enabled=false}}`: `_default` off, each listed app on, each other app the repository's `.codex/config.toml` names off, and `--disable apps` is dropped.

It is an argument and not a `config.toml` edit because a trusted repository's config layers over the project's and can turn `_default` or an app back on, and with `-c` a repository can still turn on any app the override does not name by ID, which is why it names theirs (tested against Codex: `scripts/verify.sh agents`, scenario `apps-list`, with FakeThird for `_default`).

Every ID is quoted with `tomlString`; the dotted form (`-c apps."a.b".enabled=true`) reads a dotted ID as a path and is rejected, so do not switch to it. Codex has one setting for an app, not for each account linked to it, so two rows with one ID get a notice.

The lookup that fills the table is `codex app-server`, not Codex's `.codex/cache/codex_apps_tools` (only written when apps are on, which ccodolo does not do by default): `CodexAppListCommand` gives the argv and the first request, and the input must stay open until `CodexAppListAnswered` (the server exits on end of file before it answers).

`app/list` returns ChatGPT's whole app directory, not the account's apps, a page at a time: a real account's first 1000 came with a cursor, and treating that as an error made the lookup fail for every login. `CodexAppListMore` gives the request for the next page from the cursor of the last one (only the first request sets `forceRefetch`), up to `codexAppListMaxPages`.

`ParseCodexAppList` reads every page, keeps `isAccessible` apps only, names and IDs, and errors on none: `ErrNoLinkedApps` when the directory has apps and none is linked (a logged in account, so the screen shows one line and not the one about logging in), another error for an empty directory, which is what no login gives.

`scripts/verify.sh agents` runs it against the pinned Codex and a fake directory of 2,500 apps (`agents/codex/lookup/*`, through the plan helper's `-lookup-codex`). With a real login only an account with no apps was tried, before the paging fix.

## Codex Overrides for Repository Servers and Plugins

Codex blocks repository servers and plugins with `-c` overrides, which Codex marks as deprecated: check them on each version bump (`scripts/verify.sh agents` does).

The server override is one inline table with a placeholder transport of the same kind (`command` or `url`) next to `enabled = false`, because `enabled = false` alone makes an untrusted directory exit with "invalid transport", and dotted keys cannot carry a dotted name. Every string in it goes through `tomlString`, since names come from a file in the repository.

## Copilot

Copilot gets repository server names as `--disable-mcp-server=<name>`, one token, so a name that starts with a dash is not read as a flag. Copilot takes an exact name match first, which is why a repository name that differs from a listed one only by case is safe; `scripts/verify/agents.js` has a server for it.

Plugin directories come from `installedPlugins[].cache_path` in `.copilot/config.json`, the container path the agent recorded, and are passed through unchanged.

## OpenCode

OpenCode turns repository servers off with `"enabled": false` in `OPENCODE_CONFIG_CONTENT`, a late config layer (an organisation account's config and a managed config directory come after it; not limited by `mcp`, untested), and reserves that name whenever `mcp` is set (not only when ccodolo sets it), so a secret or `[environment]` entry cannot bring servers in.

Its plugins add up across every config file and plugin directory, so `plugins` can only be `--pure`, nothing, or an error: see `planOpenCode`.

OpenCode substitutes `{env:}` and `{file:}` in the raw text before parsing, so `opencodetext.go` refuses config files where a reference could change what ccodolo reads (keys, odd names, plugin entries, comments).

More generally, `readObject` refuses a JSON key with U+FFFD (a lone surrogate escape reads differently in Go and in the agents), and `stripJSONC` ends a `//` comment at `\n` and `\r` and refuses an unterminated `/*`; each was checked against the real agents (`scripts/verify.sh agents`, `bypass-*` and `mcp-comment-ended-by-cr`).

OpenCode also loads MCP servers from a `.well-known` login (type `wellknown` in the project's `.local/share/opencode/auth.json`), whatever `mcp` says (tested on 1.19.6 with fake servers).

`opencodeWellKnown` runs before the early return: `account_connectors = true` accepts such a login, `mcp` set or a list with an entry stops the launch, anything else warns. An `auth.json` that does not parse stops the launch only in the second case.

The file holds credentials: only each entry's `type` is read and no value or parser message may reach an error, notice or warning. An organisation account (SQLite) is not detected.

`--pure` was tested to cover `plugin` arrays and the `plugin` and `plugins` directories; the directories are not in `verify.sh agents`, because they make OpenCode run an npm install.

## Kiro and Antigravity: The Cover

Kiro and Antigravity cover the repository's server file (`cover.go`): an empty list mounted read only over it, the real file reached through its directory, mounted read only at `/etc/ccodolo/covers/original/` (a file mount keeps the old inode when the host replaces the file, as `git pull` does), and a git clean filter set through `GIT_CONFIG_*` so commits keep the real content; the filter acts only when `pwd -P` is the covered working tree, because the attributes apply to every repository in the container (`coverCleanCommand`: quote the path for sh, double each `%`, since git expands `%f`).

Support files go in `<project>/covers/<agent>/`, written by `Apply` (`Launch.Files`), never by `Plan`.

`Plan` runs `git check-attr` on the host (`gitHostArgs`: global and system config and attributes left out, `core.fsmonitor=false` because git runs an fsmonitor program that the repository configures for it, `safe.directory` for this working directory), and stops the launch for any `filter` value but `unspecified` (`-filter` and a bare `filter` too), for a symlink at or above the file, and for git that cannot run inside a repository.

The filter needs `smudge` as well as `clean`: with `required` and no smudge, git fails on checkout.

An existing `GIT_CONFIG_COUNT` in `[environment]` is appended to (`Launch.Appended` exempts it from the clash check).

The git settings of `[git]` (identity and signing) share that count. `internal/gitenv` builds the one list from the covered entries (`Launch.GitEntries`), the `[environment]` count and the settings, and `Launch.SetGitSettings` rebuilds `Launch.Env` with it. Two lists with two counts would make git read one and drop the other without an error.

Kiro and Antigravity are not pinned, so what they do is documented and untested: see [A covered repository file](../covered-repository-file.md)

## Variable Checks

`CheckVars` compares names after the secrets fetch: a secret, `passthrough_vars` or `[environment]` name that ccodolo sets itself (`Launch.Env`, `Reserved`, `ReservedPrefixes`) is an error; a variable a selected server reads that the container will not get is a warning.
