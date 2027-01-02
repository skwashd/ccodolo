# Design

The decisions in the code that carry weight. Most of them look like something
you would tidy up. Read the reason first.

What ccodolo is for is in [Product](PRODUCT.md). What it protects is in
[Security](SECURITY.md). Where the code lives is in the
[Code Map](development/code-map.md).

## The Shape

`ccodolo` is one cross platform Go binary (Linux, macOS, Windows). It builds
an image, then hands your terminal to the `docker` or `container` CLI. There
is no daemon and no service of its own.

Flags are cobra. The agent and tools screens are charmbracelet/huh. The MCP
configuration screen and the dashboard are bubbletea models, written
directly, so tests can drive them with key messages.

Each image holds exactly one agent. There is no dispatch script that picks an
agent at start.

## Handing Over the Terminal

`execCLI` hands the terminal to `docker` or `container`. It is split by build
tag.

`exec_unix.go` replaces the process with execve. This is load bearing, not a
style choice: running the CLI as a child with forwarded stdio made agent TUIs
unresponsive under Ghostty
([#29](https://github.com/skwashd/ccodolo/issues/29), commit `559c549`). Do
not "unify" it back to `exec.Command`.

`exec_windows.go` has no execve to use and runs a child. It is the one place
that class of bug can recur, and CI cannot exercise it, so a real Windows
launch is part of the release check: see [Testing](development/testing.md).

A session with sidecars cannot clean up after itself on Unix, because execve
replaces ccodolo. So a sidecar stops when the agent container's connection to it
ends: see [Sidecar Sessions](#sidecar-sessions). `execCLIAfter` runs a callback
when the CLI ends, which only the Windows file can do, and it stops the sidecars
there as well. The Unix file ignores the callback. Do not make it wait for the CLI.

## Host Paths and Container Paths

They are different things. Container paths are always Linux paths, so inspect
them with `path`, never `path/filepath`: `filepath.IsAbs("/home/coder")` is
false on Windows. Host paths go through `filepath`.

Bind mounts use `--mount type=bind,source=,target=` and not `-v`, because a
Windows drive letter makes the colon form ambiguous, and both backends accept
the same keys.

## The Git Mounts

`.git` is mounted on itself, writable, below the read only mounts of
`.git/config` and `.git/hooks`. It looks redundant. Without it,
`mv .git x && git init` gets around the other two, because Linux renames a
directory that contains mount points but not one that is a mount point.

Do not mount anything at a path in `.git` that does not exist. The runtime
creates the path on the host first, and an empty `.git/commondir` breaks the
repository.

## Two Runtimes

`internal/docker` supports two backends through the `Runtime` enum: `docker`
(the default) and `apple` (experimental, Apple's `container` CLI on macOS 26
with Apple Silicon, chosen with `runtime = "apple"`). `Runtime.CheckHost`
stops a launch on a host that cannot run the chosen backend. For `apple` that
includes a `container` CLI older than `MinAppleVersion`, so new code need not
handle what older releases print.

The apple path cannot run in CI. So backend argv construction stays in pure,
unit tested functions: `buildArgs`, `runArgs`, `parse*ContainerList`,
`matchContainer`. Keep new backend logic in that shape.

## Images

The Dockerfile is rendered from `embedded/Dockerfile.tmpl` with
`text/template`. The layout (multistage `COPY --from`, a `FROM scratch`
squash, content addressed tags) is described in
[Image Builds](image-builds.md#image-architecture).

The squash keeps files and drops metadata. Two rules follow:

- `ENV`, `USER`, `WORKDIR` and `ENTRYPOINT` must be declared again after the
  `FROM scratch` line.
- Custom steps may only be `RUN`, `COPY` and `ADD`. Any other instruction is
  lost.

Tool source images are pinned in `internal/tool/tool.go`. Agent versions are
pinned in `internal/agent/agent.go`.

## Sessions

`embedded/scripts/session.sh` is PID 1 (the startup runner execs it) and runs
the agent in the `agent` tmux session. What a user sees is in
[Sessions and Dashboard](sessions.md).

Its trap and background `wait` shape is load bearing. PID 1 has no default
SIGTERM action, and sh defers traps until a foreground child exits, so a
foreground wait would make `docker stop` hang until SIGKILL. `validate.yml`
smoke tests the exit status and the stop latency. That is the only coverage
the tmux path has.

Every tmux call from the host passes `-f /etc/ccodolo/tmux.conf`. Whichever
call starts the server decides its config, and Ctrl+] detaching depends on
it.

Sessions are found by the `ccodolo.*` labels that `runArgs` sets
(`internal/docker/sessions.go`). Containers from before the labels are
recovered from the `ccodolo-` name prefix, the `/workspace/<project>/…`
mount and the image tag. Keep that fallback: those containers can still be
running.

## Sidecar Sessions

A launch with `[git]` on makes a network, a gateway container on it and then
the agent container on the same network (`internal/docker/gitsession.go`). The
proxy sidecar will use the same pieces.

- **One seam.** Every runtime call goes through `docker.CLI`, which a test replaces
  with a recorder of argv, standard input and environment. Argv is built in pure
  functions for both runtimes (`sidecar_argv.go`), and each runtime's output is read
  in pure functions with recorded data (`sidecar_parse.go`). Do not call the CLI any
  other way, or the tests that look for secrets in every call stop covering it.
- **Names have no `ccodolo-`.** A sidecar is `ccodolosc-git-<id>` and its network is
  `ccodolosc-net-<id>`, labelled `ccodolo.role` and `ccodolo.session`. The
  dashboard's `docker ps --filter name=ccodolo-` matches any part of a name, and
  `--exec` matches on the prefix, so a name that contained it would be listed as a
  second session.
- **The agent gets an address, not a name.** Apple's runtime has no names on a custom
  network, so the launch reads the gateway's address with `inspect`.
- **The lifeline.** The agent container holds a connection to each sidecar's port
  7000, started by `ccodolo-agent hold` before anything else, and a sidecar stops when
  it closes. A second connection is refused. If the gateway stops first, the session
  goes on without it and never falls back.
- **Secrets.** The key and the session token go to the gateway on standard input of
  `exec -i <gateway> ... load`, built by `gitwire.EncodeLoad` from byte slices that
  are cleared afterwards. The token reaches the agent as a bare `-e NAME`, with
  its value in the environment of the CLI.
- **Failure.** Any failure after the network exists, and Ctrl+C, stop the gateway and
  remove the network, on a context of their own. A launch also removes networks of
  ours that are empty and older than ten minutes: the age is there because another
  launch may have just made one.
- **The sidecar directory** of a project is never mounted into the agent.
  `CheckMounts` refuses a volume that contains it, is inside it, or links to it.
- **The lists' cache.** `sidecar/cache/` holds the parsed bad site and repository lists. The proxy mounts it writable and the gateway read only, and only when `blocklists` is set (`SidecarMount.ReadOnly`, `NetSessionSpec.CacheDir`, `GitSessionSpec.CacheDir`). A launch without it has no argument and no mount that it did not have before.

## The Dashboard

The dashboard must stay cheap on the host. It refreshes every second for as
long as it is open.

- Long lived `docker stats` and `docker events` streams, not a process per
  tick.
- tmux state is read when a session is selected, not per tick.
- Streams pause during `tea.ExecProcess`.
- The network view of a session (the refusals of its proxy) is read for the selected session only: when the
  selection changes, after an action and every fifth tick. The log is read from where the last read stopped,
  and the proxy's state is one `inspect`. Do not read it for every row, or on every tick.
- `A` allows the host of a refusal by running `ccodolo net allow`, the same binary and command, so the key
  and the command cannot differ. `a` stays the attach key, and a refusal that is a likely leak has no key.

Attaching runs `docker exec` as a child of the Go process, which is the shape
behind #29. If a terminal breaks there, the Unix fix is to hand off through
`execCLI` and exec `ccodolo dashboard` again afterwards.

## The Log and `ccodolo net`

The proxy and the git gateway write one format, `internal/logline`, which `net log`, `net status` and the
dashboard read. What the agent chooses (host, method, path) is text that someone reads in a terminal, so it is
redacted and stripped of escape sequences before it is written, and stripped again by every reader. Keep
both. A new field of text goes through `Line.Sanitize`, and a test sets every text field by reflection.

- **A directory for each session.** The sidecars get `sidecar/logs/<session>/` and nothing above it, so
  they cannot read, change or delete another session's log. The launch removes all but the newest 30. The
  files are 0644 and the directory 0777 under `sidecar/` at 0700: the sidecar's user wrote the file, and
  you have to read it.
- **Sessions of a project** are the running proxies, found by their `ccodolo.role` label, whose
  `ccodolo.project` label is the project. A proxy started before that label is the project's if it has a directory
  in the project's logs. The launch never removes the log of a session whose sidecar runs, and removes none when
  it cannot ask the runtime. The agent container carries `ccodolo.session` so the dashboard finds its
  log.
- **A reload closes what it denies.** iron-proxy decides a request when it starts, and has no call to close
  a connection. The proxy's front reads the TLS server name at the start of each connection and keeps the
  connection in a set. A reload asks the old policy and the new one about each open host, and closes the
  connection where the first said yes and the second says no. Any message about a deny says only what it
  knows: how many were closed, how many it could not match to a host, and that those stay open.
- **`allow` and `deny` write the file, then reload.** The file is the truth. They write by rename and stop if
  it changed since it was read. They build the policy for each session's own agent (`ccodolo-proxy status`
  says which), because a session started with `--agent` has other hosts.
- **`OnReload`** gets `netpolicy.Change` with the hosts that changed. The budget is told first, by `Budget.Apply`, with the same `Change`. The judge's memory is not told with it: the proxy drops it on every reload itself, before `OnReload`.
- **The judge is not a check that reads the network.** `Decide` is pure, so the last check, `checkJudge`, only builds an `Ask` and returns a refusal (`judge_unavailable`) that carries it. The decision service passes it
  through `netpolicy.Resolve` with an `Asker`, which is the judge client in the proxy sidecar, and the result goes to `Review` like any other allowance. A caller with no judge refuses, so forgetting to wire it fails closed. `Decide` and the leak set run with
  a fake `Asker` and no network.

## Configuration

Two TOML files, global and project, merged at load. The rules are in
[Configuration](configuration.md#merge-semantics-global--project), and the
code is in `internal/config/`.

Project isolation is critical. A config, a login or a
history file must not leak from one project to another. Test for it when you
touch project setup.

Both shells, zsh and bash, get the same features: see
[Shell Support](image-builds.md#shell-support).

## Secrets

Secrets providers are opt in at build time: one build tag and one release
build per provider. The default build has no provider, does not use cgo, and
must still validate a config that has `[secrets]`.

The detail, including why 1Password is its own build and how the macOS build
is linked and signed, is in
[Secrets Providers and the 1Password Build](development/secrets.md).

## MCP Servers, Plugins and Account Connectors

`internal/extensions` turns the three keys into a launch for each agent. Four
rules hold for every agent:

- `Plan` reads files and changes none. `Apply` runs just before the
  container starts and does every edit again on the file as it is then.
- Both get names, never values.
- Repository files are read, never edited. What they define goes in
  arguments.
- An agent that cannot enforce a key stops the launch from its own planner.

Each agent needs its own mechanism. The reasons are in
[MCP Servers, Plugins and Account Connectors](development/extensions.md) and
[The MCP Configuration Screen](development/mcp-screen.md).

## The Docs Are Tested

`internal/doccheck` fails when the docs drift from the code:

- a config key that `README.md` and `docs/*.md` never mention;
- a `toml` block that does not load and validate. A block is one project
  file, or several when it has `# ~/.ccodolo/...ccodolo.toml` header lines.
  A fragment gets another fence language;
- a link to a heading or a file that does not exist, in any page, including
  `AGENTS.md` and `docs/development/`;
- a merge, agent support or account connectors table that differs from the
  table in the test. The account connectors tests run `Plan` for each cell.

`internal/tool/docs_test.go` does the same for the Dev Tools table.

The user docs repeat no pinned agent version. They say "the pinned version",
and `doccheck` fails when a pin appears in `README.md` or `docs/*.md`. A bump
PR from `updates.yml` changes only `internal/agent/agent.go`, so a version in
the docs would fail every bump. The pages under `docs/development/` may name
the version something was tested on.
