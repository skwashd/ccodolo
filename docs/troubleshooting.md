# Troubleshooting

Symptom, cause, fix. For Windows setup problems, see [Windows](windows.md).

## Terminal Size Is Wrong Inside the Container

**Symptom**: the agent's UI stays at 80x24 instead of the full window size,
and does not change when you resize. The keyboard still works.

**Cause**: Docker sizes the container's pseudoterminal from *its own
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

Keep masking on for noninteractive, line based commands, for example
`op run -- ./deploy.sh | tee build.log`. Masking works reliably there.

Any other wrapper that pipes stdout, for example `ccodolo ... | tee` or
some CI runners, causes the same symptom for the same reason.

## Git Says It Could Not Write Config File .git/config

**Symptom**: in the container, git prints `could not write config file
.git/config: Device or resource busy`. Installing git hooks fails with
`Read-only file system`.

**Cause**: ccodolo mounts `.git/config` and `.git/hooks` read only, because git
on your host runs commands from them.

**Fix**: often there is nothing to fix. `git push -u` and `git switch` still do
their main job, and only the upstream is not saved. For `git remote add`,
`git config` and hook installers, run the command on the host between
sessions, or set `protect_git = false` for the project. The full list is in
[What the Agent Can Leave Behind](git-safety.md#what-changes-for-the-agent).

## The 1Password App's SDK Library Could Not Be Loaded

**Symptom**: on macOS, a launch with `--secrets` or `[secrets]` stops with
"the 1Password app's SDK library ... could not be loaded", followed by a
numbered checklist.

**Cause**: ccodolo found the 1Password app's library and its signature
check passed, but macOS did not let ccodolo load it. The text after "could
not be loaded:" is the reason macOS gave. The checklist lists the likely
causes, most likely first.

**Fix**: work down the checklist.

1. Rosetta. This item appears only when an Intel (x86_64) ccodolo meets the
   arm64 only library of Apple Silicon. Run ccodolo natively: do not start
   it with `arch -x86_64` or from a terminal that runs under Rosetta.
2. In the 1Password app, turn on Settings → Developer → "Integrate with
   1Password SDKs".
3. The ccodolo binary may lack the
   `com.apple.security.cs.disable-library-validation` entitlement. The
   release builds have it. `go install` builds do not use the hardened
   runtime, so they do not need it. A binary that was signed again must keep
   it. To check:

   ```bash
   codesign -d --entitlements - "$(which ccodolo)"
   ```

If instead the error starts with "refusing to load the 1Password app's SDK
library", the library failed ccodolo's own check: it is not signed by
AgileBits, it is not inside the 1Password app, or other users can write to
it. Reinstall the 1Password app.

## A Connector or Server Is Missing, or a Launch Stops on `mcp`

- **A claude.ai connector is gone after upgrading.** Account connectors are off by default. List the ones you want in `account_connectors`, or set it to `true`: see [Account connectors](account-connectors.md).
- **A listed connector does not load.** Check that its name is in the saved list (`~/.ccodolo/projects/<project>/connectors.json`) and is spelled the same. A name that is not there stays off, and the launch prints a note. Run `ccodolo --project <name> --reconfigure`, which reads the list from your account again, or press `r` on its screen. Name suffixes such as `Gmail 1a2b3c4d` come from the agent: read the list again after you connect or remove an account.
- **`No apps are linked to your ChatGPT account. Link one in ChatGPT, then press r.`** Codex is logged in, and the account has no app. Link an app in ChatGPT, then press `r` on the screen. The old list is kept.
- **`No connectors found. Start a session, log in to the agent, then run "ccodolo --project <name> --reconfigure".`** The lookup found no connectors. It needs a login saved in that project, and it keeps the old list. Start a session, log in, and run `--reconfigure` again.
- **`account_connectors lists names, which limits every MCP server for claude, so mcp must be set too`.** In Claude Code a list limits every MCP server, so `mcp` must be set. Add `mcp = []` for no other server, or list the servers you want.
- **`a .well-known login is saved in ...` stops an OpenCode launch.** That login loads its MCP servers whatever `mcp` says. Log out with `opencode auth logout`, or set `account_connectors = true` to accept them.
- **The launch stops on a `*` in a server you listed** (Claude Code, with a list). The allowlist reads `*` as a wildcard. Change the server, or do not list connectors.
- **A TOML error such as `incompatible types` for `tools.mcp`.** `mcp`, `plugins` and `account_connectors` are top level keys. After a `[table]` header, TOML reads them as part of the table. Move them above the first header.
- **`mcp names "x", which is not defined`.** Add `[mcp_servers.x]`, in the global or the project file. `ccodolo dump --project <name>` shows the merged result.
- **`<agent> cannot ... plugins`.** Kiro and Antigravity cannot limit plugins. Remove `plugins` from the config: see [Agent support](agent-support.md#what-each-agent-enforces).
- **A launch stops on a covered file** (a symbolic link, a git `filter` attribute, git that cannot run, or `.kiro/settings/cli.json` with `chat.defaultAgent`). The error names the file and what to remove: see [A covered repository file](covered-repository-file.md).
- **`git switch` fails or `git status` shows `.kiro/settings/mcp.json` as modified** in a Kiro or Antigravity project. See [A covered repository file](covered-repository-file.md).
- **A server does not load.** Run `/mcp` in Claude Code. Check that the variables the server reads reach the container: ccodolo warns when they do not.
- **A repository defines a server with the name of a listed one.** The launch stops and names the server and the file. Rename one of them: the one in `[mcp_servers]` and `mcp`, or the one in the repository's file. ccodolo never edits the repository: see [Servers from the Repository](mcp-servers.md#servers-from-the-repository).
- **Restoring a config file.** Copy `<file>.bak.<time>` over the file: see [Config backups](mcp-servers.md#config-backups).

## Git Worktree Looks Broken on the Host

**Symptom**: after a container session, `git worktree list` on the host
shows `/workspace/...` paths marked `prunable`, or git commands in a
worktree fail with `not a git repository`.

**Cause**: worktree links record absolute paths, and container paths do not
exist on the host. Most often the worktree was created *during* a session,
after that session's hygiene step had already run.

**Fix**: run `ccodolo repair-worktrees` from anywhere in the repository (see
[Git Worktrees](git-worktrees.md)). Never run `git worktree prune` on the
host before repairing.

## A Launch With `[git]` Stops, or Git Cannot Reach the Gateway

`[git]` is new and no launch has been run on a real forge yet, so expect some of
these. The page for the feature is [Git Keys](git-keys.md).

- **`[git] host "..." is not one of the forges whose host key ships with ccodolo`.**
  Run the `ssh-keyscan` command in the message, check what it prints against the
  forge's documentation, and put it in `host_key`. ccodolo never trusts a host key
  on first use.
- **`this build of ccodolo has no 1password support`.** The `key` is an `op://`
  reference and this is the default build. Install the `ccodolo-1password` build, or
  use a path to a key file.
- **`ccodolo sets CCODOLO_LIFELINE, CCODOLO_HELD and every CCODOLO_GIT_ variable itself`.** A name
  in `[environment]`, `passthrough_vars` or a secret clashes. Rename it.
- **A launch stops at the key.** The message names the key and what to do. A key with
  a passphrase needs a terminal. A hardware key cannot be used.
- **`starting the git gateway` or `sending the git gateway its settings` fails.** ccodolo
  has stopped the gateway and removed the network. The message has the runtime's own
  words. If the gateway refused its settings, the reason is there, and never the key.
- **Git in the container says the gateway has stopped, and that there is no other
  route.** The gateway stops when its connection to the agent container closes, or two minutes
  after it starts if the agent never connects. The session goes on, but
  git over SSH and signing are gone. Start a new session. ccodolo never falls back to a
  direct connection.
- **The forge shows the commit as Unverified.** The key has to be added to the
  account a second time as a signing key, where the forge has that, and `email` has to
  be a verified address on the account. See [Setting Up the Forge](git-keys.md#setting-up-the-forge).
- **A push is refused.** Only the repositories in `push` can be pushed to, and only
  those in `push` and `fetch` can be fetched. Private submodules count. `public = true`
  does not work in this version.
- **`ssh` in the container ignores the gateway.** A file in `~/.ssh/config` or in a mounted
  directory overrides ccodolo's system config. Remove it: see
  [Your Own SSH Config](git-keys.md#your-own-ssh-config).
- **The gateway's log.** It is in `~/.ccodolo/projects/<project>/sidecar/logs/<session>/git-gateway.log`.
  On Linux the gateway runs as another user, so the file belongs to a user id that is not
  yours. It is readable by you all the same, because the gateway makes it readable by anyone
  who can open the directory, and only you can: see [The Log](network.md#the-log).
- **A network named `ccodolosc-net-...` is left behind.** It is empty and harmless. The
  next launch removes it once it is more than ten minutes old. To remove it now, run
  `docker network rm <name>`, or `container network delete <name>`.
