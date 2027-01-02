# CI and Releases

## Workflows

### `validate.yml`

Runs on PRs and on pushes to any branch but main — `go vet`, `go test -race`, `golangci-lint` on Ubuntu; the same (minus `-race`) on `windows-latest`, which is the only lint coverage `exec_windows.go` gets; all of those a second time with `-tags secrets_1password`, the only coverage `onepassword.go` gets; a `macos-latest` leg with the tag, the only place the darwin library checks build and run (it calls the real `codesign`); a cross platform build matrix without cgo (`linux,darwin,windows` × `amd64,arm64`); a `Build (1password)` job that installs zig and runs `goreleaser build --snapshot --id ccodolo-1password`, which cross compiles that build's six targets with the real release config; and a Docker image smoke test that builds a `claude` + node/go/python image via `ccodolo --build-only` and runs it to verify the toolchain is launchable inside the squashed image.

The `Real agents` job runs `scripts/verify.sh agents --allow-not-run=agents/kiro,agents/antigravity` with no secrets and `contents: read`: the pinned Claude Code, Codex, Copilot CLI and OpenCode against dummy MCP servers. Kiro and Antigravity are the only NOT RUN results it allows; any other NOT RUN fails the job. Its limit is 45 minutes because OpenCode installs its plugin package from the npm registry on first start.

The agent pins are in `internal/agent/agent.go`, so the daily bump PRs from `updates.yml` run this job (they are opened with a PAT, which starts workflows, unlike `GITHUB_TOKEN`).

The `Proxy sidecar against the real iron-proxy` job runs `scripts/verify.sh proxy --allow-not-run=proxy/slow,proxy/npm` with `contents: read`: it downloads the pinned iron-proxy release, checks it against `internal/ironpin`, and runs the sidecar tests against it as a process. A new iron-proxy that behaves differently fails it. The image build of the proxy sidecar is not in CI yet: that is the release job of task 07.

The smoke test stays on Ubuntu for good: GitHub's Windows runners have no nested virtualisation, so they cannot run Linux containers.

### `release.yml`

Triggered by `v*` tags — installs zig (the C compiler for the cgo targets of `ccodolo-1password`; pinned by commit SHA, keep the version in step with validate.yml), then runs goreleaser to build cross platform binaries for both builds + `checksums.txt`, and attests the checksums (`actions/attest`); artifacts published to GitHub releases.

A final job calls `verify-macos-signing.yml` on `macos-latest`, which checks every slice of both `darwin_all` binaries with `codesign`: signature, hardened runtime, the exact entitlements, and `ccodolo version`. Run it by hand (`workflow_dispatch`) against a tag after signing changes.

### `zizmor.yml`

GitHub Actions security scanning.

### `updates.yml`

Daily cron (`7 20 * * *`) — two jobs:

- `update` checks npm for new agent versions, opens one combined PR for minor/patch bumps and a separate PR per major
- `update-tools` runs `go run ./internal/updater -json` to detect tool catalog updates, then opens PRs the same way
- Both jobs use the `agent-updates` environment with `UPDATE_AGENTS_TOKEN` (fine grained PAT with Contents + Pull requests write)

**iron-proxy is not in the updater yet.** Its pin (`internal/ironpin`) is six values that depend on each other: the version, the tag's commit, the digest of the official image, and the checksums of two archives and two programs, and the digest also sits in `sidecar/proxy/Dockerfile`. A bump has to be its own pull request, whatever its size, and it has to refuse itself when the proto in `internal/decisiond/proto` differs at the new tag, because that needs a person to read the new source. Until that is written, a bump is by hand: take the release's `checksums.txt`, the digest of the image tag from the registry, and the checksum of the program in each archive (and compare it with the one in the image), then run `scripts/verify.sh proxy`. The tests tell what changed.

### `dependabot.yml`

Weekly updates for github-actions and gomod ecosystems.

## Running the Tool Updater Locally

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
