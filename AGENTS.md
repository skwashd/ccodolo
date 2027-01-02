# AGENTS.md

Briefing notes for coding agents working on CCoDoLo itself. This file is
short on purpose. The detail lives in `docs/`, and this file says where.

`AGENTS.md` is the canonical file, and current Claude Code reads it directly. `CLAUDE.md` is a symlink to it for older Claude Code versions that only look for `CLAUDE.md`. Edit `AGENTS.md`; tools that write through the symlink in place (`sed -i`, `perl -i`) replace it with a regular file, so check `git status` for a `T` (type change) on `CLAUDE.md`.

## What This Project Is

CCoDoLo is a meta project: it provides sandboxed containers for running AI coding assistants, including you. When you change this code, you change the infrastructure that runs agents safely.

What it does for a user is in [README.md](README.md) and [docs/](docs/README.md).

## Read Before You Change

| If you are changing | Read first |
|---------------------|------------|
| Anything a user sees, or how ccodolo behaves | [docs/PRODUCT.md](docs/PRODUCT.md) |
| Any code | [docs/DESIGN.md](docs/DESIGN.md) |
| Secrets, environment variables, mounts, or an error message near a credential | [docs/SECURITY.md](docs/SECURITY.md) |
| `internal/extensions` (`mcp`, `plugins`, `account_connectors`) | [docs/development/extensions.md](docs/development/extensions.md) |
| `cmd/ext*.go`, `cmd/connectorlookup.go` (`--mcps`, `--connectors`, the MCP screen) | [docs/development/mcp-screen.md](docs/development/mcp-screen.md) |
| `internal/secrets`, `.goreleaser.yml`, macOS signing | [docs/development/secrets.md](docs/development/secrets.md) |
| `.github/workflows`, `internal/updater` | [docs/development/ci.md](docs/development/ci.md) |

To find a file, see the [Code Map](docs/development/code-map.md).

## Commands

```bash
scripts/verify.sh quick       # vet, tests and lint, with and without the secrets_1password tag, plus the Windows build
scripts/verify.sh agents      # the real pinned agents against dummy MCP servers; no Docker, no credentials
scripts/verify.sh container   # builds an image and checks inside it; needs Docker
go build -o ccodolo .
./ccodolo --project <name> --rebuild      # force a rebuild after a template or catalog edit
./ccodolo --project <name> --build-only   # print the image tag and exit, as CI does
```

Run `quick` after each change. Run `agents` after a change to `internal/extensions` or to an agent pin. Each check prints PASS, FAIL or NOT RUN, and NOT RUN is never a pass.

The manual checks, including the Windows launch, are in [Testing](docs/development/testing.md).

## Do Not

Each of these has a reason, and the linked page gives it.

- Do not turn `execCLI` on Unix back into `exec.Command`. It uses execve on purpose. [Design](docs/DESIGN.md#handing-over-the-terminal)
- Do not inspect a container path with `path/filepath`. Use `path`. Do not build a Docker bind mount with `-v`. [Design](docs/DESIGN.md#host-paths-and-container-paths)
- Do not change the trap and background `wait` shape of `embedded/scripts/session.sh`, call tmux from the host without `-f /etc/ccodolo/tmux.conf`, or remove the fallback that finds containers from before the labels. [Design](docs/DESIGN.md#sessions)
- Do not build an `exec` argv anywhere but `execArgs`, and do not turn off the `[network]` stop for Apple's runtime without a person's run of `scripts/verify.sh apple`. [Network Controls](docs/development/network-controls.md#apples-runtime)
- Do not put a secret's value in argv, a file, `os.Setenv` or an error message. Functions get names, never values. [Security](docs/SECURITY.md#rules-the-code-keeps)
- Do not read the environment in `extensions.Plan`, and do not write a file from it. `Apply` writes. [Extensions](docs/development/extensions.md#plan-and-apply)
- Do not remove the writable mount of `.git` on itself, or mount anything at a path in `.git` that does not exist. [Design](docs/DESIGN.md#the-git-mounts)
- Do not edit a file in the user's repository. [Product](docs/PRODUCT.md#the-repository-is-read-never-edited)
- Do not add an entitlement to the macOS 1Password build, drop its hardened runtime, give the default build the entitlement, or add a switch that skips the library check. [Secrets build](docs/development/secrets.md#the-one-entitlement)
- Do not remove `-linkmode=internal` from the macOS 1Password builds. [Secrets build](docs/development/secrets.md#linking-the-macos-build)
- Do not import a provider SDK from the always built files of `internal/secrets`. [Secrets build](docs/development/secrets.md#providers-are-opt-in-at-build-time)
- Do not switch the Codex `-c apps=...` override to dotted keys. [Extensions](docs/development/extensions.md#codex-apps)
- Do not put a pinned agent version or a tool version in `README.md` or `docs/*.md`. A test fails, and so does every bump PR. [Design](docs/DESIGN.md#the-docs-are-tested)
- Do not add a custom build step that is not `RUN`, `COPY` or `ADD`. The squash loses it. [Design](docs/DESIGN.md#images)
- Do not change a golden file in `internal/extensions/testdata/` without saying why in the commit message. They change with `-update`.

## Common Changes

**Adding an agent**: Update `internal/agent/agent.go` (add to the registry with install command, entrypoint, config dir, dependencies). Add the setup that only this agent needs in `internal/project/setup.go` and wire it in `cmd/root.go`. Add a planner file in `internal/extensions/` and register it in `planners`, with a row in the combination table test, a golden file, and a `scripts/verify` scenario. Document it in the README's agent list, in `docs/agent-support.md` (the list, and a row in the support table that matches the one in `internal/doccheck/tables_test.go`) and in `docs/authentication.md`.

**Adding a tool**: Update `internal/tool/tool.go` (add to the catalog with source image, default tag, COPY instructions, dependencies). Add a row to the Dev Tools table in `docs/dev-tools.md`: `TestDocsMatchCatalog` (`internal/tool/docs_test.go`) fails without it. Do not put a version number in the row; versions live in `tool.go` only. If the tool needs to authenticate or otherwise run something once at container start, set `StartupHook` (literal shell, not rendered as a template) and `StartupHookVars` (the variables that gate it, see [Startup Hooks](docs/dev-tools.md#startup-hooks)) instead of cramming setup into `Instructions`.

**Adding a secrets provider**: Follow [Providers Are Opt In at Build Time](docs/development/secrets.md#providers-are-opt-in-at-build-time).

**Shell configuration**: Edit `embedded/dotfiles/`. zsh and bash must both work and keep the same features. Test history persistence, rebuild and verify.

**Changing the Dockerfile template**: Edit `embedded/Dockerfile.tmpl`. `ENV`, `USER`, `WORKDIR` and `ENTRYPOINT` must be declared again after the `FROM scratch` squash, because they are metadata only instructions.

**A setup or configuration screen**: Propose the layout to the maintainer before you build it. The rules are in [Product](docs/PRODUCT.md#one-screen-with-checkboxes).

## Docs

- One fact, one home. `README.md` is the overview and the quick start. `docs/*.md` is what a user reads, one topic per page. `docs/PRODUCT.md`, `docs/DESIGN.md` and `docs/SECURITY.md` are the principles. `docs/development/` is for people changing the code.
- Do not grow this file. A new rule gets one line under "Do Not" and its reason in the page it links to.
- A change to a flag, a config key, a tool or what an agent enforces needs a docs change in the same commit. `internal/doccheck` and `internal/tool/docs_test.go` fail on most of the ways to forget: see [The Docs Are Tested](docs/DESIGN.md#the-docs-are-tested).
- Write the docs in Australian English, with headings in Title Case and short sentences. Say what is tested and what is not.
- Two spellings are exceptions: write "catalog" and "program", never "catalogue" or "programme".
- Do not hyphenate words. Write "built in", "read only" and "top level", or reword. Names keep their hyphens: `Hyper-V`, `UTF-8`, `yt-dlp`.

## Before a PR

- [ ] `scripts/verify.sh quick` passes
- [ ] Tested with at least one agent end to end
- [ ] Docs updated for any change a user can see
- [ ] Backward compatible with existing projects
