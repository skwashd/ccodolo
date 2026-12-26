# Plugins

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
[Merge semantics](configuration.md#merge-semantics-global--project). ccodolo never installs
plugins.

## Claude Code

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

## Codex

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

## Copilot

For Copilot, `plugins` sets `COPILOT_PLUGIN_DIR_ONLY=true`, which turns off
automatic plugin discovery, and adds `--plugin-dir=<directory>` for each
listed plugin. The directories come from `installedPlugins` in the project's
`.copilot/config.json` (the `cache_path` Copilot recorded when the plugin was
installed in the container). A listed plugin that is not there is reported and
ignored. A plugin enabled through a directory marketplace has no such entry,
so it is not loaded. For Copilot, `mcp` does not stop the MCP servers of an
installed plugin either; set `plugins` as well. Whether a plugin's server can
replace a listed server of the same name is untested.

## OpenCode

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

A listed name that no file configures is reported and ignored. Plugin
directories were checked by hand, not by `scripts/verify.sh agents`: OpenCode
starts an npm install when one exists, which the script avoids. OpenCode also
writes a `package.json` and `node_modules` into each `.opencode` directory it
finds, the repository's included. ccodolo does not cause that and cannot stop
it.

## Kiro and Antigravity

Kiro (powers) and Antigravity (plugins) stop the launch when `plugins` is set,
including `plugins = []`. Kiro's documented switch for powers, `includePowers`,
exists only in a custom agent, which would replace Kiro's default agent. For
Antigravity, the docs show `agy plugin enable` and `disable` per plugin and
no switch for all of them. Remove `plugins` from the config.
