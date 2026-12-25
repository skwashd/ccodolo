# AGENTS.md - Guide for AI Coding Assistants

This document provides development guidelines for AI-powered coding tools working on the CCoDoLo project itself.

**For project features, usage, and architecture**: See [README.md](README.md)

**Note**: `AGENTS.md` is the canonical file, and current Claude Code reads it directly. `CLAUDE.md` is a symlink to it for older Claude Code versions that only look for `CLAUDE.md`. Edit `AGENTS.md`; tools that write through the symlink in place (`sed -i`, `perl -i`) replace it with a regular file, so check `git status` for a `T` (type change) on `CLAUDE.md`.

## What This Project Is

CCoDoLo is a meta-project - it provides sandboxed Docker containers for running AI coding assistants (including you). When modifying this codebase, you're improving the infrastructure that runs AI agents safely.

## Repository Structure

```
ccodolo/
├── .github/
│   ├── dependabot.yml               # Weekly updates for github-actions and gomod
│   ├── zizmor.yml                   # zizmor security scanner config
│   └── workflows/
│       ├── release.yml              # goreleaser (triggered by v* tags)
│       ├── updates.yml              # daily agent + tool version bumps (opens PRs)
│       ├── validate.yml             # go vet, go test, golangci-lint (default and secrets_1password, plus a macOS secrets_1password leg), cross-platform build, ccodolo-1password snapshot build, real-agents job (`scripts/verify.sh agents`), docker image smoke test
│       ├── verify-macos-signing.yml # codesign checks of the released darwin_all binaries (called by release.yml, or run by hand for a tag)
│       └── zizmor.yml               # GitHub Actions security scanning
├── .golangci.yml                    # Default linters + gofmt as a formatter check
├── .goreleaser.yml                  # Cross-platform binaries (ccodolo and ccodolo-1password) + checksums + build attestation
├── go.mod / go.sum
├── main.go                          # Entrypoint → cmd.Execute()
├── cmd/
│   ├── root.go                      # cobra root command, flags, main run() logic, secrets fetch, TUI
│   ├── dashboard.go                 # dashboard subcommand; deprecated --dashboard flag warning
│   ├── connectorlookup.go           # dockerLookup seam, lookupFor (per-agent lookup), prepareLookup (checks, image build) and lookupRun.run (lookup, parse, save the table)
│   ├── dump.go                      # dump subcommand: print a project's merged config as TOML
│   ├── extconfig.go                 # the MCP configuration screen: one bubbletea model (rows, keys, fetch and dots messages, inline add-a-server, result); runExtConfig starts the program
│   ├── extconfig_test.go            # the model driven by key messages: saved result per cell, identity, global rows, loading, add-a-server, scrolling
│   ├── extflags_test.go             # --mcps/--connectors through runRoot, and which flags show the screens (fake terminal seams)
│   ├── extflow_test.go              # the flow around the screen with a fake screen, and the lookup with fake dockerBuild/dockerLookup
│   ├── extscreens.go                # extFlow: flags, then the screen (extScreen seam); builds the image before it and runs the lookup behind it
│   ├── extselect.go                 # pure logic: flag parsing, projectList (global rules), add-a-server, summary lines
│   ├── extselect_test.go
│   ├── repair.go                    # repair-worktrees subcommand (host-side git worktree repair)
│   ├── secrets_test.go              # --secrets/--no-secrets and launch ordering, through the runRoot seams
│   └── version.go                   # version subcommand (also lists compiled-in secrets providers)
├── internal/
│   ├── agent/
│   │   ├── agent.go                 # Agent enum, metadata registry
│   │   └── agent_test.go
│   ├── config/
│   │   ├── config.go                # TOML struct, Load/Save, merge, validate
│   │   ├── config_test.go
│   │   ├── mcp.go                   # MCPServer, list/server merge, ValidateMerged
│   │   ├── migrate.go               # ccodolo.config → ccodolo.toml migration
│   │   └── migrate_test.go
│   ├── dashboard/                   # `ccodolo dashboard` TUI (bubbletea)
│   │   ├── dashboard.go             # Run(), backend detection
│   │   ├── sources.go               # Stats/events feeds per backend, pause while attached
│   │   ├── model.go                 # State, keys, actions
│   │   ├── view.go                  # Rendering
│   │   └── model_test.go
│   ├── docker/
│   │   ├── actions.go               # Dashboard action argv (attach, shells, tasks, stop) for both backends
│   │   ├── actions_test.go
│   │   ├── build.go                 # Image build orchestration, build-context staging
│   │   ├── build_test.go
│   │   ├── dockerfile.go            # Dockerfile template rendering
│   │   ├── dockerfile_test.go
│   │   ├── exec_unix.go             # execCLI: replace the process via execve (see Architecture Notes)
│   │   ├── exec_windows.go          # execCLI: child process with inherited console (no execve on Windows)
│   │   ├── hash.go                  # SHA-256 image tag computation
│   │   ├── hash_test.go
│   │   ├── hooks.go                 # Host-side startup-hook pre-flight warning
│   │   ├── hooks_test.go
│   │   ├── lookup.go                # Lookup: one non-interactive run of the project's image (argv, stdin kept open until answered, timeout)
│   │   ├── lookup_test.go
│   │   ├── run.go                   # docker run / docker exec argv (--mount binds, env, secrets, TERM defaults), mergeEnv
│   │   ├── run_test.go
│   │   ├── runtime.go               # Runtime enum (docker/apple), host checks
│   │   ├── runtime_test.go
│   │   ├── sessions.go              # Session discovery: labels, inspect, legacy fallback, docker events
│   │   ├── sessions_test.go
│   │   ├── stats.go                 # docker stats stream, apple stats poll, size parsing
│   │   └── stats_test.go
│   ├── extensions/                  # mcp, plugins and account_connectors → per-agent files, args, env
│   │   ├── extensions.go            # Launch, Plan, Apply, CheckVars, CheckUserArgs, Configure
│   │   ├── jsonfile.go              # Parsed-value compare, one-section edit, JSON number fidelity
│   │   ├── tomlfile.go              # Same for TOML (Codex): parsed-value compare, tomlString for -c overrides
│   │   ├── jsonc.go                 # stripJSONC: comments and trailing commas, for Copilot (and OpenCode) files
│   │   ├── claude.go                # one file per agent
│   │   ├── claudelist.go            # account_connectors as a list (Claude Code): saved-table lookup, managed settings file with the allowlist
│   │   ├── connectors.go            # connectors.json table (per project, per agent), ParseClaudeMCPList
│   │   ├── codexapps.go             # account_connectors as a list (Codex): saved-table lookup, one -c apps override
│   │   ├── codexlist.go             # Codex app lookup: codex app-server argv and stdin, the request for each further page, ParseCodexAppList
│   │   ├── copilot.go               # mcpServers in mcp-config.json, --disable-mcp-server for repository servers, --plugin-dir
│   │   ├── opencode.go              # mcp in .opencode/opencode.json[c], OPENCODE_CONFIG_CONTENT for repository servers, --pure
│   │   ├── kiro.go                  # mcpServers in .kiro/settings/mcp.json, ${NAME} credentials, repository checks; plugins stops the launch
│   │   ├── antigravity.go           # mcpServers in .gemini/config/mcp_config.json; a server that needs a variable, or plugins, stops the launch
│   │   ├── cover.go                 # empty read-only mount over a repository file + git clean filter via GIT_CONFIG_* (Kiro, Antigravity)
│   │   ├── opencodetext.go          # Raw-text rules for OpenCode config files: {env:} and {file:} substitution
│   │   ├── codex.go                 # mcp_servers and plugins in config.toml, -c overrides for repository servers and plugins
│   │   └── testdata/                # Golden files: args and file contents per case
│   ├── fsutil/
│   │   ├── copy.go                  # CopyDir/CopyFile, mode-preserving
│   │   ├── copy_test.go
│   │   └── replace.go               # BackupAndReplace: .bak.<UTC time> beside the file, atomic write
│   ├── project/
│   │   ├── project.go               # Dir creation, template copying
│   │   ├── project_test.go
│   │   ├── setup.go                 # Agent-specific JSON config (copilot/kiro)
│   │   └── setup_test.go
│   ├── readmecheck/                # Tests only: README keys, toml blocks, in-page links and the merge, agent support and account connector tables against the code
│   ├── secrets/
│   │   ├── secrets.go               # Provider interface, registry, known providers, spec parsing
│   │   ├── secrets_test.go
│   │   ├── inject.go                # Resolve (fetch with timeout/cancel), name and conflict checks
│   │   ├── inject_test.go
│   │   ├── onepassword.go           # 1Password provider; only built with -tags secrets_1password
│   │   ├── onepassword_test.go      # same tag; no live SDK call
│   │   ├── onepassword_library_darwin.go  # macOS: verify the app's SDK library (path, modes, codesign) before the SDK loads it
│   │   ├── onepassword_library_darwin_test.go
│   │   ├── onepassword_library_other.go   # no-op counterpart for other targets
│   │   └── onepassword_dlprobe*_darwin.go # cgo dlopen probe: recovers the dlerror text the SDK discards
│   ├── tool/
│   │   ├── custom_tools_test.go
│   │   ├── readme_test.go           # Fails when the README Dev Tools table drifts from the catalog
│   │   ├── tool.go                  # Tool catalog, dependency resolution
│   │   └── tool_test.go
│   └── updater/                     # Automated tool-version bumper (not in released binary)
│       ├── main.go                  # Flags: -check, -json, -write, -only, -timeout, -allow-unverified
│       ├── version.go               # Numeric-tuple version parse/compare
│       ├── plan.go                  # Candidate selection, bump classification
│       ├── source.go                # Fetcher interface + registry dispatch
│       ├── fetch_docker.go          # Docker Hub API
│       ├── fetch_github.go          # GitHub Releases API
│       ├── fetch_npm.go             # npm registry API
│       ├── fetch_pypi.go            # PyPI JSON API
│       ├── fetch_quay.go            # quay.io API
│       ├── rewrite.go               # Anchored-regex file rewriters
│       ├── git.go                   # exec-based git helpers
│       ├── version_test.go
│       └── rewrite_test.go
├── embedded/
│   ├── embed.go                     # go:embed directives
│   ├── Dockerfile.tmpl              # Templatized Dockerfile
│   ├── dotfiles/                    # Shell configurations (.bashrc, .zshrc.local, .inputrc)
│   ├── scripts/                     # Container scripts: git worktree hygiene, session.sh (PID 1, agent in tmux), tmux.conf
│   └── terminfo/                    # Terminfo sources Debian lacks (xterm-ghostty), compiled into the image with tic
├── docs/
│   └── custom-tools.md              # Custom tool catalog reference (custom-tools.json)
├── scripts/
│   ├── verify.sh                    # Self-verification: quick, agents, container modes (see Go Code Validation)
│   └── verify/                      # Node helpers for verify.sh agents: dummy MCP servers, fake model, per-agent launch recipes
│       └── plan/                    # Go helper: runs the real extensions.Plan and Apply, prints args as JSON
├── release/
│   ├── macos-entitlements/          # ccodolo-1password.plist: the one entitlement (disable-library-validation) for the signed macOS 1Password build
│   └── macos-frameworks/            # Link-time CoreFoundation stub for the darwin/arm64 ccodolo-1password cross-compile
└── template.example/                # Example project templates
```

Projects are stored in `~/.ccodolo/projects/<name>/` (gitignored).

## Development Guidelines

### Go Code Validation

**Always validate before committing:**

```bash
go vet ./...
go test ./...
golangci-lint run ./...
GOOS=windows go build -o /dev/null ./...   # the binary ships for Windows; catch unix-only imports here

# The same again with the 1Password provider compiled in. Without the tag,
# internal/secrets/onepassword.go is never compiled, tested or linted.
go vet -tags=secrets_1password ./...
go test -tags=secrets_1password ./...
golangci-lint run --build-tags=secrets_1password ./...
```

`scripts/verify.sh` wraps these checks and prints PASS, FAIL or NOT RUN with a reason for each. It exits non-zero on any FAIL, and NOT RUN is never a pass:

- `scripts/verify.sh quick` runs the block above (vet, tests and lint, with and without the tag, and the Windows build). Run it after each change.
- `scripts/verify.sh agents` installs the pinned agents from `internal/agent/agent.go` into `~/.cache/ccodolo-verify/agents` (override with `CCODOLO_VERIFY_AGENTS_DIR`) and launches the real Claude Code, Codex, Copilot and OpenCode against dummy MCP servers and a fake model endpoint. It needs no Docker and no credentials. Each check runs three ways: baseline (the unwanted servers must start), with ccodolo (the real `extensions.Plan` and `Apply`, through `scripts/verify/plan`), and with the blocking arguments removed (the check must then fail). Claude Code, Codex, Copilot and OpenCode have the last two so far. The Claude Code scenario `connectors-list` checks the managed allowlist with dummy servers standing in for claude.ai connectors (no login in CI): Claude Code reads managed settings only from `/etc/claude-code`, so the agent starts in a private mount namespace (`unshare -rm`, else `sudo -n unshare -m`; neither works: NOT RUN) whose `/etc` is a copy holding the file that `Plan` and `Apply` wrote, found through the `mounts` the plan helper prints. Kiro and Antigravity are not covered (they are not pinned and need a login, so the script prints NOT RUN for each; `--allow-not-run=NAME,...` turns every other NOT RUN into a FAIL, which CI uses; the cover is tested with real git in `internal/extensions/cover_git_test.go`, which `quick` runs). OpenCode installs its plugin package into every `.opencode` directory on its first start, from the npm registry, so the script starts it once with a five-minute limit before the checks. A removal that another mechanism also covers proves nothing, so each scenario separates them (Codex: the `-c` override for repository servers and plugins, and the `config.toml` edit for the agent's own). The helper maps container paths such as `/home/coder/.claude` to the throwaway HOME, which is also the project directory
- `scripts/verify.sh container` builds an image and runs basic checks inside it. It prints NOT RUN when Docker is missing.

It installs with `npm install --global=false --location=project --prefix <dir>`, because a user npm config with `global=true` would otherwise install into their home directory.

### Architecture Notes

- The `ccodolo` binary is a cross-platform Go CLI (Linux, macOS, Windows) using cobra for flags and charmbracelet/huh for the agent and tools screens and bubbletea for the MCP configuration screen
- `execCLI` (hand the terminal to `docker`/`container`) is split by build tag. `exec_unix.go` replaces the process with execve — this is load-bearing, not a style choice: running the CLI as a child with forwarded stdio made agent TUIs unresponsive under Ghostty ([#29](https://github.com/skwashd/ccodolo/issues/29), commit `559c549`). Do not "unify" it back to `exec.Command`. `exec_windows.go` has no execve to use and runs a child; it is the one place that class of bug can recur, and CI cannot exercise it (see CI/CD), so a real Windows launch is part of the release check
- Host paths and container paths are different things: container paths are always Linux paths, so inspect them with `path`, never `path/filepath` (`filepath.IsAbs("/home/coder")` is false on Windows). Host paths go through `filepath`. Bind mounts use `--mount type=bind,source=,target=` rather than `-v` because a Windows drive letter makes the colon form ambiguous, and both backends accept the same keys
- `internal/docker` supports two container backends via the `Runtime` enum: `docker` (default) and `apple` (experimental, Apple's `container` CLI on macOS 26/Apple Silicon, opted into via `runtime = "apple"` in ccodolo.toml). The apple path cannot run in CI, so backend argv construction must stay in pure, unit-tested functions (`buildArgs`, `runArgs`, `parse*ContainerList`, `matchContainer`)
- Secrets providers are opt-in at build time. The convention is one build tag and one release build per provider: `secrets_1password` and `ccodolo-1password` today. A tagged provider file only calls `secrets.Register` from `init`; the registry, spec parsing, fetch and conflict checks in `internal/secrets` are always built and must not import a provider SDK. A new provider adds a tagged file, an entry in `knownProviders` (`internal/secrets/secrets.go`) and in `config.SecretProviderNames` (a test keeps the two in step), a goreleaser build, and the tagged runs in `validate.yml`. A default build must still be able to validate a config that has `[secrets]`, and to run `--exec` and `--build-only` against it: `cmd/root.go` calls `secrets.Lookup` only when a container is about to launch
- 1Password is a separate build, not part of the default one, because the SDK links its 9.5 MB WASM core even though desktop-app mode never uses it: the stripped binary goes from about 8 MB to about 26 MB. Desktop-app mode also needs cgo on macOS and Linux (the SDK `dlopen`s the app's `libop_sdk_ipc_client`), and the default build is cgo-free
- The macOS `ccodolo-1password` builds link with `-linkmode=internal`. They are cross-compiled on Linux with `zig cc`, and zig has no macOS SDK stubs, so external linking fails on `-lresolv`, CoreFoundation and Security; Go's internal linker only records those system library paths. Do not remove the flag without a macOS SDK on the runner. darwin/arm64 also needs `release/macos-frameworks`: Go's `runtime/cgo` links `-framework CoreFoundation` there, and if go build cannot link it, it marks `runtime/cgo` as needing external linking and refuses `-linkmode=internal`
- The signed macOS `ccodolo-1password` build has exactly one entitlement, `com.apple.security.cs.disable-library-validation` (`release/macos-entitlements/`, its own `notarize.macos` entry). Without it the hardened runtime refuses the app's AgileBits-signed `libop_sdk_ipc_client.dylib`. Because it turns library validation off for the whole process, `internal/secrets/onepassword_library_darwin.go` restores the Team ID check for that one library before the SDK loads it, and fails closed. Do not add other entitlements (above all not `allow-dyld-environment-variables`), do not drop the hardened runtime, do not give the default build the entitlement, and do not add a switch that skips the check. The SDK picks the library path itself (`find1PasswordLibPath`), so the candidate list mirrors it: recheck it when the SDK is upgraded
- Secret values travel in one way only: `docker.Run` adds them to the environment handed to the runtime CLI (`execCLI`'s `extraEnv`, merged by `mergeEnv`) and `runArgs` emits a bare `-e NAME`. `runArgs` is given names, never values, so a value cannot reach argv. Do not `os.Setenv` them, write them to a file, or print them in an error. `passthrough_vars` uses the same bare `-e NAME` on both runtimes
- `internal/extensions` turns `mcp`, `plugins` and `account_connectors` into per-agent launches. `Plan` runs after the last `config.Save` and before `dockerBuild`, reads files and changes none; `Apply` runs after the build and the secrets fetch, just before `dockerRun`, and runs every edit again on the file as it is then (`Launch.Edits`, set by `planJSON`, `planJSONC` and `planTOML`; `Changes` is only what Plan found, for reports and tests): a session may have written the file during the build, and a file that parsed at Plan may not parse now (then nothing is written). Both get names, never values: do not read the environment in `Plan`, and keep literals that may hold secrets out of error and notice text. A launch adds `Env` and `Mounts` to a copy of the config (`Launch.Configure`), never to the saved one, and its `Args` go in front of the user's. Anything a file edit does goes through `editJSON` or `editTOML`: compare parsed values, replace one section, keep the other keys, back up through `fsutil.BackupAndReplace`. Repository files are only read, never edited, and what they define goes in arguments, so a second `--workdir` rewrites nothing. An agent that cannot enforce a key stops the launch from its own planner (Kiro and Antigravity for `plugins`). Golden files in `testdata/` change with `-update`; explain a changed one in the commit message. See [README → MCP servers](README.md#mcp-servers)
- `account_connectors` as a list of names works for Claude Code and Codex. Copilot keeps its built-in servers off as for `false` and prints one notice, Kiro and Antigravity print one notice that the list is not enforced, and OpenCode stops for a saved `.well-known` login when `mcp` or a list is set (see the OpenCode bullet below), and otherwise ignores it (a test pins each; `TestCombinations` allows no other difference from `false`). ccodolo cannot list the account's connectors itself, so the project holds `connectors.json` (`ReadConnectors`, `WriteConnectors`, `ParseClaudeMCPList`: names and URLs, never a credential or a query string; a parse that finds no connector is an error and the old table stays). A list needs `mcp` to be set, because the limit covers every server. `planClaude` then leaves strict mode off (it blocks connectors) and writes `<project>/managed/claude/50-ccodolo.json` through `Launch.Files`, mounted read-only at `/etc/claude-code/managed-settings.d/50-ccodolo.json`: `allowManagedMcpServersOnly` plus `allowedMcpServers` by command or URL (a connector is allowed only by `serverUrl`, never by name, and a `*` in a selected server is an error since entries treat it as a wildcard) and `deniedMcpServers` by display name (`claude.ai <name>`) for an unlisted connector at the URL of a listed one. It is a managed file because a repository's `.claude/settings.json` can widen an allowlist passed in `--settings`. `disableClaudeAiConnectors` and `syncClaudeAiPlugins` are both set to false in the project's settings.json: a true from any settings file wins. A `StaticFile` may change between launches: `writeStatic` rewrites it atomically when it differs. A list where no name is in the table behaves as `false`, plus a notice.
- With `account_connectors = true` and `mcp` set, Claude Code has no strict mode and `claudeDeniedServers` denies the other servers by name. A listed name is never denied, because the denial would win over `--mcp-config`. When the repository's `.mcp.json` or `.claude.json` defines the same name, Claude Code starts the `--mcp-config` definition: `scripts/verify.sh agents` checks that on each version (`connectors-same-name`). `readObject` drops a leading byte order mark, which Claude Code also accepts
- Codex's account connectors are Apps, and a list needs no `mcp` there. The table (`connectors.json`, `codex` entry) holds `{name, id}`; `planCodexApps` turns the listed names into one `-c apps={_default={enabled=false},"<id>"={enabled=true},"<id>"={enabled=false}}`: `_default` off, each listed app on, each other app the repository's `.codex/config.toml` names off, and `--disable apps` is dropped. It is an argument and not a `config.toml` edit because a trusted repository's config layers over the project's and can turn `_default` or an app back on, and with `-c` a repository can still turn on any app the override does not name by ID, which is why it names theirs (tested against Codex: `scripts/verify.sh agents`, scenario `apps-list`, with FakeThird for `_default`). Every ID is quoted with `tomlString`; the dotted form (`-c apps."a.b".enabled=true`) reads a dotted ID as a path and is rejected, so do not switch to it. Codex has one setting for an app, not for each account linked to it, so two rows with one ID get a notice. The lookup that fills the table is `codex app-server`, not Codex's `.codex/cache/codex_apps_tools` (only written when apps are on, which ccodolo does not do by default): `CodexAppListCommand` gives the argv and the first request, and the input must stay open until `CodexAppListAnswered` (the server exits on end of file before it answers). `app/list` returns ChatGPT's whole app directory, not the account's apps, a page at a time: a real account's first 1000 came with a cursor, and treating that as an error made the lookup fail for every login. `CodexAppListMore` gives the request for the next page from the cursor of the last one (only the first request sets `forceRefetch`), up to `codexAppListMaxPages`. `ParseCodexAppList` reads every page, keeps `isAccessible` apps only, names and IDs, and errors on none: `ErrNoLinkedApps` when the directory has apps and none is linked (a logged-in account, so the screen shows one line and not the one about logging in), another error for an empty directory, which is what no login gives. `scripts/verify.sh agents` runs it against the pinned Codex and a fake directory of 2,500 apps (`agents/codex/lookup/*`, through the plan helper's `-lookup-codex`). With a real login only an account with no apps was tried, before the paging fix
- Codex blocks repository servers and plugins with `-c` overrides, which Codex marks as deprecated: check them on each version bump (`scripts/verify.sh agents` does). The server override is one inline table with a placeholder transport of the same kind (`command` or `url`) next to `enabled = false`, because `enabled = false` alone makes an untrusted directory exit with "invalid transport", and dotted keys cannot carry a dotted name. Every string in it goes through `tomlString`, since names come from a file in the repository
- Copilot gets repository server names as `--disable-mcp-server=<name>`, one token, so a name that starts with a dash is not read as a flag. Copilot takes an exact name match first, which is why a repository name that differs from a listed one only by case is safe; `scripts/verify/agents.js` has a server for it. Plugin directories come from `installedPlugins[].cache_path` in `.copilot/config.json`, the container path the agent recorded, and are passed through unchanged
- OpenCode turns repository servers off with `"enabled": false` in `OPENCODE_CONFIG_CONTENT`, a late config layer (an organisation account's config and a managed config directory come after it; not limited by `mcp`, untested), and reserves that name whenever `mcp` is set (not only when ccodolo sets it), so a secret or `[environment]` entry cannot bring servers in. Its plugins add up across every config file and plugin directory, so `plugins` can only be `--pure`, nothing, or an error: see `planOpenCode`. OpenCode substitutes `{env:}` and `{file:}` in the raw text before parsing, so `opencodetext.go` refuses config files where a reference could change what ccodolo reads (keys, odd names, plugin entries, comments). More generally, `readObject` refuses a JSON key with U+FFFD (a lone surrogate escape reads differently in Go and in the agents), and `stripJSONC` ends a `//` comment at `\n` and `\r` and refuses an unterminated `/*`; each was checked against the real agents (`scripts/verify.sh agents`, `bypass-*` and `mcp-comment-ended-by-cr`). OpenCode also loads MCP servers from a `.well-known` login (type `wellknown` in the project's `.local/share/opencode/auth.json`), whatever `mcp` says (tested on 1.19.6 with fake servers). `opencodeWellKnown` runs before the early return: `account_connectors = true` accepts such a login, `mcp` set or a non-empty list stops the launch, anything else warns. An `auth.json` that does not parse stops the launch only in the second case. The file holds credentials: only each entry's `type` is read and no value or parser message may reach an error, notice or warning. An organisation account (SQLite) is not detected. `--pure` was tested to cover `plugin` arrays and the `plugin` and `plugins` directories; the directories are not in `verify.sh agents`, because they make OpenCode run an npm install
- Kiro and Antigravity cover the repository's server file (`cover.go`): an empty list mounted read-only over it, the real file reached through its directory, mounted read-only at `/etc/ccodolo/covers/original/` (a file mount keeps the old inode when the host replaces the file, as `git pull` does), and a git clean filter set through `GIT_CONFIG_*` so commits keep the real content; the filter acts only when `pwd -P` is the covered working tree, because the attributes apply to every repository in the container (`coverCleanCommand`: quote the path for sh, double each `%`, since git expands `%f`). Support files go in `<project>/covers/<agent>/`, written by `Apply` (`Launch.Files`), never by `Plan`. `Plan` runs `git check-attr` on the host (`gitHostArgs`: global and system config and attributes left out, `core.fsmonitor=false` because git runs a repository-configured fsmonitor program for it, `safe.directory` for this working directory), and stops the launch for any `filter` value but `unspecified` (`-filter` and a bare `filter` too), for a symlink at or above the file, and for git that cannot run inside a repository. The filter needs `smudge` as well as `clean`: with `required` and no smudge, git fails on checkout. An existing `GIT_CONFIG_COUNT` in `[environment]` is appended to (`Launch.Appended` exempts it from the clash check). Kiro and Antigravity are not pinned, so what they do is documented and untested: see [README → A covered repository file](README.md#a-covered-repository-file)
- `CheckVars` compares names after the secrets fetch: a secret, `passthrough_vars` or `[environment]` name that ccodolo sets itself (`Launch.Env`, `Reserved`, `ReservedPrefixes`) is an error; a variable a selected server reads that the container will not get is a warning
- `--mcps`, `--connectors` and the MCP configuration screen (`cmd/extselect.go`, `cmd/extconfig.go`, `cmd/extscreens.go`, `cmd/connectorlookup.go`): the rules are pure functions (`projectList`, `setMCP`, `setConnectors`, `withGlobal`, `addServerTo`, `serverInput.build`, `extDiffLines`), and the screen is one bubbletea model, `extConfigModel`, written directly (no huh). It holds plain data and gets its side effects as functions (`extScreenInput.Fetch`, `Reload`), so `extconfig_test.go` sends it key and window messages and reads its state, its result and its `View()` text, the way `internal/dashboard/model_test.go` does: no terminal, Docker or login. The one place that starts a program is `runExtConfig` (output to stderr, because stdout may be redirected), and `extScreen` is the seam the flow and `runRoot` tests replace. Flags first (`applyExtFlags`), then the screen, then `checkExt`; a run that changed neither key skips the check so existing files are not judged. The screen shows only when no flag names a key: `--reconfigure` with any of `--agent`, `--tools`, `--mcps`, `--connectors` shows no screens, and a new project shows it only when none of `--tools`, `--mcps`, `--connectors` is given and stdin is a terminal (`isInteractive`, `agentToolTUI` and `toolTUI` are variables so tests fake a terminal). A project list only adds to the global one, so `projectList` saves the wanted selection minus the global entries, leaves the key unset when the global list already gives it, saves `[]` for none (which also turns the global entries off), and refuses a selection that leaves a global entry out. The screen never offers that: global entries are rows that cannot be ticked, and a global `mcp` (even `[]`) locks the limit box on. `extConfigModel.build` writes a key only when the user changed what it depends on, so pressing enter on an unchanged screen keeps every key as the file had it (`false` stays `false`, `[]` stays `[]`); keep that when adding rows. The model's maps are shared between copies of the value, which is safe because bubbletea hands the model on one way only; tests build a fresh screen per case. A new project has no login, so no fetch. For an existing project of an agent with connectors, `extFlow.showScreen` calls `prepareLookup` first, because the image build prints on the terminal and would garble the screen, and only the lookup (`lookupRun.run`: `docker.Lookup`, parse, `extensions.WriteConnectors`) runs behind the screen as a `tea.Cmd`, with its standard error collected in a buffer. `backgroundLookup` cancels and waits for a lookup that is still running when the screen ends (esc, ctrl+c, or enter during a fetch), so no container is left behind. A failed build opens the screen with the failure line and no fetch. `docker.Lookup` runs the image once: `run --rm -i`, no `-t`, no labels, no repository or `volumes` mounts, working directory `/tmp`, `CCODOLO_TMUX=0`, none of the launch's own limits (the managed Claude Code file would make `claude mcp list` follow it, and `--setting-sources ""` skips the settings files where `disableClaudeAiConnectors` is written). The container name ends in `-lookup-<time>`; it still starts with `ccodolo-`, so the dashboard's name-prefix fallback may list it for the second it runs. `runLookup` writes each further request that `More` returns (once, and only when a line of output ends) and closes the input from the stdout copier once `Answered` is true, and the write goroutine ends when the pipe closes. Only names, URLs without a query string and IDs are saved or printed; a failed run leaves the table as it was. The screen cannot be driven in a pty here, so a change to its drawing needs a manual try in a terminal
- `internal/readmecheck` fails when README.md drifts from the code: a config key it never mentions, a `toml` block that does not load and validate (a block is one project file, or several when it has `# ~/.ccodolo/...ccodolo.toml` header lines; a fragment gets another fence language), a dead in-page link (GitHub slug rules), or a merge, agent support or account connectors table that differs from the table in the test. The account connectors tests run `Plan` for each cell, including the list column (a list of names, with a `connectors.json` written for the test) and each agent's "A list of names" cell. The agent support table takes its versions from `internal/agent/agent.go`
- Each image contains exactly one agent — no start-agent dispatch script
- `embedded/scripts/session.sh` is PID 1 (the startup runner execs it) and runs the agent in the `agent` tmux session; user-facing behaviour: see [README → Sessions and Dashboard](README.md#sessions-and-dashboard). Its trap/background-`wait` shape is load-bearing: PID 1 has no default SIGTERM action, and sh defers traps until a foreground child exits, so a foreground wait would make `docker stop` hang until SIGKILL. `validate.yml` smoke-tests the exit status and stop latency, the only coverage of the tmux path
- Every tmux call from the host passes `-f /etc/ccodolo/tmux.conf`: whichever call starts the server decides its config, and Ctrl+] detaching depends on it
- Sessions are found by the `ccodolo.*` labels `runArgs` sets (`internal/docker/sessions.go`). Containers from before the labels are recovered from the `ccodolo-` name prefix, the `/workspace/<project>/…` mount, and the image tag; keep that fallback, because those containers can still be running
- The dashboard must stay cheap on the host: long-lived `docker stats`/`docker events` streams, not a process per tick; tmux state read on selection, not per tick; streams paused during `tea.ExecProcess`. Attaching runs `docker exec` as a child of the Go process, the shape behind #29. If a terminal breaks there, the Unix fix is to hand off via `execCLI` and re-exec `ccodolo dashboard` afterwards
- Dockerfile is generated dynamically from `embedded/Dockerfile.tmpl` using `text/template`
- Config, merge semantics, and `ccodolo.config` migration: see [README → Configuration](README.md#configuration); code lives in `internal/config/`
- Image architecture (multi-stage `COPY --from`, `FROM scratch` squash, content-addressed tags): see [README → Image Architecture](README.md#image-architecture)

### CLI Flags

CLI flags are documented in [README → Command / Options](README.md#options). Flags that matter most for development:
- `--build-only` — print the image tag and exit (used in CI)
- `--rebuild` — force a rebuild after template/catalog edits
- `--reconfigure` — re-run agent/tool selection for an existing project, then the MCP configuration screen; any of `--agent`, `--tools`, `--mcps`, `--connectors` shows no screens
- `--mcps`, `--connectors` — set the project's `mcp` and `account_connectors` (new project or `--reconfigure`); with either, no MCP screen is shown

### Docker Best Practices

- Tool source images are pinned in `internal/tool/tool.go`
- Custom build steps and tool dependencies: see [README → Custom Build Steps](README.md#custom-build-steps) and [README → Tool dependencies](README.md#tool-dependencies)

## Testing Changes

Before committing:

1. **Go validation**: `go vet ./...`, `go test ./...`, `golangci-lint run ./...`, then all three again with the `secrets_1password` tag (see Go Code Validation)
2. **Build test**: `go build -o /dev/null .`
3. **Runtime test**: Create test project and verify agent launches
4. **Multi-agent test**: Test with 2+ agents if touching agent selection logic
5. **Windows**: CI runs vet/test/lint on `windows-latest` but cannot launch a Linux container there. A change to `exec_windows.go`, the mount argv, TTY detection, or the environment handed to the runtime CLI needs a manual launch on a Windows machine with Docker Desktop — including typing into the agent TUI (the #29 symptom)

```bash
# Quick test flow
go build -o ccodolo .
./ccodolo --project test-changes --agent claude --create-new --tools python,uv
# Verify: project dir, ccodolo.toml, container launches with python+uv
exit
./ccodolo --project test-changes --agent copilot  # Test switching

# Test reconfigure with flags
./ccodolo --project test-changes --reconfigure --agent antigravity --tools python:3.12-slim,nodejs
# Verify: ccodolo.toml updated, diff shown before applying

# Test the MCP and connector flags (non-interactive; each changes only its own key)
./ccodolo --project test-changes --reconfigure --mcps= --connectors HubSpot
# Verify: mcp = [] and account_connectors = ["HubSpot"] saved, nothing else changed

# Test reconfigure interactive (manual)
./ccodolo --project test-changes --reconfigure
# Verify: agent and tools screens, then the MCP configuration screen (boxes, orange global entries,
# loading. while the connectors are fetched, r, Add a server), diff + confirmation before saving.
# With any of --agent, --tools, --mcps, --connectors no screen opens at all
```

## Common Modifications

**Adding a new agent**: Update `internal/agent/agent.go` (add to registry with install cmd, entrypoint, config dir, dependencies). Add agent-specific setup in `internal/project/setup.go` and wire it in `cmd/root.go`. Document in README.md. Add a planner file in `internal/extensions/` and register it in `planners`, with a row in the combination table test, a golden file, and a `scripts/verify` scenario, and a row in the agent support table of `internal/readmecheck/tables_test.go` and of the README.

**Adding a new tool**: Update `internal/tool/tool.go` (add to catalog with source image, default tag, COPY instructions, dependencies). Add a row to the Dev Tools table in README.md — `TestREADMEMatchesCatalog` (`internal/tool/readme_test.go`) fails without it. Do not put a version number in the row; versions live in `tool.go` only. If the tool needs to authenticate or otherwise run something once at container start, set `StartupHook` (literal shell, not template-rendered) and `StartupHookVars` (env vars gating it — see README → [Startup hooks](README.md#startup-hooks)) instead of cramming setup into `Instructions`.

**Shell configuration**: Edit `embedded/dotfiles/`, ensure both zsh and bash work, test history persistence, rebuild and verify.

**Changing the Dockerfile template**: Edit `embedded/Dockerfile.tmpl`. Note that ENV, USER, WORKDIR, and ENTRYPOINT must be re-declared after the `FROM scratch` squash since they are metadata-only instructions.

## Key Constraints

- Host env vars are not forwarded by default — use `passthrough_vars` (see [README → Passthrough env vars](README.md#passthrough-env-vars)), or `[secrets]` to fetch them from a secrets manager (see [README → Secrets](README.md#secrets))
- The README repeats no pinned agent version: it says the agents are tested at the pinned version, and `internal/readmecheck` fails when a pin appears in it. An `updates.yml` bump PR changes only `internal/agent/agent.go`, so a version in the README would fail every bump
- Both zsh and bash must have feature parity (see [README → Shell Support](README.md#shell-support))
- Project isolation is critical - test that configs don't leak between projects
- Custom steps must be RUN/COPY/ADD only (squash constraint — other instructions are lost in the `FROM scratch` layer)
- All code must pass `golangci-lint` (errcheck, etc.)

## CI/CD

- **validate.yml**: Runs on PRs and non-main pushes — `go vet`, `go test -race`, `golangci-lint` on Ubuntu; the same (minus `-race`) on `windows-latest`, which is the only lint coverage `exec_windows.go` gets; all of those a second time with `-tags secrets_1password`, the only coverage `onepassword.go` gets; a `macos-latest` leg with the tag, the only place the darwin library checks build and run (it calls the real `codesign`); a cgo-free cross-platform build matrix (`linux,darwin,windows` × `amd64,arm64`); a `Build (1password)` job that installs zig and runs `goreleaser build --snapshot --id ccodolo-1password`, which cross-compiles that build's six targets with the real release config; and a Docker image smoke test that builds a `claude` + node/go/python image via `ccodolo --build-only` and runs it to verify the toolchain is launchable inside the squashed image. The `Real agents` job runs `scripts/verify.sh agents --allow-not-run=agents/kiro,agents/antigravity` with no secrets and `contents: read`: the pinned Claude Code, Codex, Copilot CLI and OpenCode against dummy MCP servers. Kiro and Antigravity are the only NOT RUN results it allows; any other NOT RUN fails the job. Its limit is 45 minutes because OpenCode installs its plugin package from the npm registry on first start. The agent pins are in `internal/agent/agent.go`, so the daily bump PRs from `updates.yml` run this job (they are opened with a PAT, which starts workflows, unlike `GITHUB_TOKEN`). The smoke test stays on Ubuntu for good: GitHub's Windows runners have no nested virtualisation, so they cannot run Linux containers
- **release.yml**: Triggered by `v*` tags — installs zig (the C compiler for the cgo targets of `ccodolo-1password`; pinned by commit SHA, keep the version in step with validate.yml), then runs goreleaser to build cross-platform binaries for both builds + `checksums.txt`, and attests the checksums (`actions/attest`); artifacts published to GitHub releases. A final job calls `verify-macos-signing.yml` on `macos-latest`, which checks every slice of both `darwin_all` binaries with `codesign`: signature, hardened runtime, the exact entitlements, and `ccodolo version`. Run it by hand (`workflow_dispatch`) against a tag after signing changes
- **zizmor.yml**: GitHub Actions security scanning
- **updates.yml**: Daily cron (`7 20 * * *`) — two jobs:
  - `update` checks npm for new agent versions, opens one combined PR for minor/patch bumps and a separate PR per major
  - `update-tools` runs `go run ./internal/updater -json` to detect tool catalog updates, then opens PRs the same way
  - Both jobs use the `agent-updates` environment with `UPDATE_AGENTS_TOKEN` (fine-grained PAT with Contents + Pull requests write)
- **dependabot.yml**: Weekly updates for github-actions and gomod ecosystems

### Running the tool updater locally

```bash
# Check what's out of date (no changes written) — this is the default -check mode
go run ./internal/updater

# Output machine-readable JSON plan (used by updates.yml)
go run ./internal/updater -json

# Apply updates and commit each tool separately
go run ./internal/updater -write

# Update only specific tools
go run ./internal/updater -write -only=golang,python,nodejs

# Adjust the per-fetch network timeout (default 2m)
go run ./internal/updater -timeout=5m

# Include candidates with no publish timestamp (normally skipped)
go run ./internal/updater -allow-unverified
```

`internal/updater` is a `package main` that is compiled and tested by `validate.yml` but is not included in the released binary (goreleaser only builds root `main.go`).

## Testing Checklist for PRs

- [ ] `go vet ./...` passes
- [ ] `go test ./...` passes
- [ ] `golangci-lint run ./...` passes
- [ ] The same three pass with the `secrets_1password` tag
- [ ] `GOOS=windows go build -o /dev/null ./...` passes
- [ ] Tested with at least one agent end-to-end
- [ ] README.md updated if adding features/tools
- [ ] Backward compatible with existing projects
