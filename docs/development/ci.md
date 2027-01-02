# CI and Releases

## Workflows

### `validate.yml`

Runs on PRs and on pushes to any branch but main — `go vet`, `go test -race`, `golangci-lint` on Ubuntu; the same (minus `-race`) on `windows-latest`, which is the only lint coverage `exec_windows.go` gets; all of those a second time with `-tags secrets_1password`, the only coverage `onepassword.go` gets; a `macos-latest` leg with the tag, the only place the darwin library checks build and run (it calls the real `codesign`); a cross platform build matrix without cgo (`linux,darwin,windows` × `amd64,arm64`); a `Build (1password)` job that installs zig and runs `goreleaser build --snapshot --id ccodolo-1password`, which cross compiles that build's six targets with the real release config; a `Sidecar images` job (see below); and a Docker image smoke test that builds a `claude` + node/go/python image via `ccodolo --build-only` and runs it to verify the toolchain is launchable inside the squashed image.

The `Real agents` job runs `scripts/verify.sh agents --allow-not-run=agents/kiro,agents/antigravity` with no secrets and `contents: read`: the pinned Claude Code, Codex, Copilot CLI and OpenCode against dummy MCP servers. Kiro and Antigravity are the only NOT RUN results it allows; any other NOT RUN fails the job. Its limit is 45 minutes because OpenCode installs its plugin package from the npm registry on first start.

The `Sidecar images` job stages the build contexts with `scripts/build-sidecars.sh stage`, builds the gateway image and the proxy image for `linux/amd64` and `linux/arm64` with buildx and `push: false`, then runs `scripts/verify.sh container`. It has `contents: read`, no login and no secret, so it runs the same on a fork. The release job pushes what that job builds. The only NOT RUN results it allows are the ones that need a person, a Mac, a Windows machine or two minutes of waiting, and they are named in the workflow: if the checks that need Docker are NOT RUN, the job fails. The `verify.sh container` checks have not been run on a real Docker daemon, so the first run of this job may find failures in the checks. It also builds the development images with the script and the Dockerfile, so it is the first place that the `TARGETARCH` copy lines run.

The agent pins are in `internal/agent/agent.go`, so the daily bump PRs from `updates.yml` run this job (they are opened with a PAT, which starts workflows, unlike `GITHUB_TOKEN`).

The `Proxy sidecar against the real iron-proxy` job runs `scripts/verify.sh proxy --allow-not-run=proxy/slow,proxy/npm,proxy/memory` with `contents: read`: it downloads the pinned iron-proxy release, checks it against `internal/ironpin`, and runs the sidecar tests against it as a process. A new iron-proxy that behaves differently fails it. The `Sidecar images` job builds the image of the proxy sidecar, for both platforms, and `scripts/verify.sh container` checks the development build of it.

The smoke test stays on Ubuntu for good: GitHub's Windows runners have no nested virtualisation, so they cannot run Linux containers.

### `release.yml`

Triggered by `v*` tags. Four jobs run in this order: `images`, then `releaser`, then `verify-macos-signing` and `verify-images` together.

- **`images`** publishes the sidecar images. It is the only job that logs in to Docker Hub, and it uses the `release` environment. See [Sidecar Images](#sidecar-images) below.
- **`releaser`** needs `images`. It installs zig (the C compiler for the cgo targets of `ccodolo-1password`; pinned by commit SHA, keep the version in step with validate.yml), checks that the digest of each published image is a `sha256:` digest, then runs goreleaser to build cross platform binaries for both builds + `checksums.txt`, and attests the checksums (`actions/attest`); artifacts published to GitHub releases.
- **`verify-macos-signing`** calls `verify-macos-signing.yml` on `macos-latest`, which checks every slice of both `darwin_all` binaries with `codesign`: signature, hardened runtime, the exact entitlements, and `ccodolo version`. Run it by hand (`workflow_dispatch`) against a tag after signing changes.
- **`verify-images`** needs `releaser`. For each build it downloads the `linux_amd64` archive and runs `scripts/sidecar-release.sh check` on the binary. That runs `ccodolo version`, and fails unless each image line is `<repository>:<version>@sha256:<digest>` and the registry gives that digest for the tag today. It has no credentials, because the repositories are public. The other platforms are not run: `internal/sidecar/goreleaser_test.go` checks that every build in `.goreleaser.yml` has the same `-X` values.

A tag must be `vX.Y.Z`. ccodolo treats any other version, such as `v1.2.3-rc1`, as a development build that never pulls an image, so `images` stops on one. A test release on a fork is a plain version tag.

No prerelease tag has been used so far: every tag in the history is `vX.Y.Z`, and `.goreleaser.yml` does not set `prerelease`. If one is wanted later, the `images` job and the digest checks need a rule for it (skip the publish and leave the digests empty, as a snapshot does), because a prerelease binary behaves as a development build for sidecars.

### Sidecar Images

The `images` job makes the git gateway image and the proxy image, each for `linux/amd64` and `linux/arm64`, and gives the digest of its multi platform index to goreleaser.

1. `scripts/build-sidecars.sh stage` cross compiles the static Go programs on the runner for both architectures and writes one build context for each image. The script is the one definition of what goes into an image: `scripts/build-sidecars.sh [docker|container]` uses the same function for the development image, and `validate.yml` uses `stage` too. Nothing is emulated: the Dockerfile copies `bin/$TARGETARCH`, and buildx assembles the platforms.
2. The composite action `.github/actions/publish-sidecar` looks for `<repository>:<version>` with `scripts/sidecar-release.sh lookup`. Only the answer "not found" means that the tag does not exist. Any other failure, such as a missing login or repository, stops the job.
3. If the tag exists, nothing is built or pushed, and the digest on the registry is used. If not, it builds and pushes with `docker/build-push-action`, with provenance and SBOM off so that the index holds only the two platforms.
4. The digest is the digest of the multi platform index and not of one platform's manifest. For a push it is the `digest` output of the build action, and for a tag that exists it is `.digest` of `docker buildx imagetools inspect --format '{{json .Manifest}}'`. Either way, the registry is asked once more, and the job fails unless the tag is on that digest.
5. The action attests the image with `actions/attest`, as the checksums are attested (`subject-name` is `index.docker.io/<repository>`, `subject-digest` is the digest). It runs on a rerun too, because an earlier run may have stopped before it. The job has `id-token`, `attestations` and `artifact-metadata` write and `contents: read`, and nothing else.
6. goreleaser gets the digests as `CCODOLO_GIT_GATEWAY_DIGEST` and `CCODOLO_PROXY_DIGEST`. `.goreleaser.yml` stamps it with `-X github.com/skwashd/ccodolo/internal/sidecar.GitGatewayDigest=...` in every `ldflags` list that sets `main.version`, and `ProxyDigest` the same way. In a release, a variable that is not set stops goreleaser. In a snapshot, such as the `Build (1password)` job of `validate.yml`, each defaults to empty.

**A second run of the same tag works.** If goreleaser fails after the images are pushed, run the failed jobs again, or delete the GitHub release and the tag and push the tag again at the same commit. `images` finds the tag on the registry, pushes nothing and uses its digest, so the second run stamps the same digest. **A version tag is never moved to a different digest.** There is no input to overwrite one. A rebuild is not byte for byte the same (the binaries are close to reproducible, but the layer timestamps change), so the workflow does not rely on a rebuild giving the same digest: it relies on never rebuilding. If an image is wrong, release a new version.

`scripts/sidecar-release.sh` lists the images that a release publishes, with the label that `ccodolo version` prints for each. Both this script and the job need an entry for a new image.

#### What a Person Sets Up

None of this exists until a person does it, and none of it has been run.

1. On Docker Hub, create two public repositories under `skwashd`: `ccodolo-git-gateway` and `ccodolo-proxy`. Both are published by every release. The release stops if the repository for an image it publishes is missing, because `lookup` does not take that for "not found".
2. On Docker Hub, make an access token for the account that owns them, with the scope Read & Write (not Delete, and not Admin). A token for one account can write to all of its repositories: if the account holds other repositories, use an account or organisation team that holds only these.
3. In the GitHub repository, under the `release` environment, add the secret `DOCKERHUB_TOKEN` (the token) and the variable `DOCKERHUB_USERNAME`. Keep the environment's protection rules: required reviewers, and deployment limited to `v*` tags, mean that no pull request can reach the token. Do not add the token to the repository secrets, which every workflow can read.
4. Create the `docker` label that `dependabot.yml` uses, so that the base image PRs get it.
5. Test on a fork, with its own `release` environment, secret, variable and Docker Hub repositories (use your own account name in `repository:` of `release.yml` for the test, and put it back), or on the real repository with a plain version tag that is marked as a prerelease on GitHub. Push the tag and check:
   - `images` is green, and `docker buildx imagetools inspect docker.io/skwashd/ccodolo-git-gateway:<version>` lists `linux/amd64` and `linux/arm64`.
   - `gh attestation verify oci://docker.io/skwashd/ccodolo-git-gateway@<digest> --repo skwashd/ccodolo` passes.
   - `ccodolo version` of the released binary prints `git gateway image: docker.io/skwashd/ccodolo-git-gateway:<version>@sha256:...`, and `verify-images` is green.
   - Run `docker pull` of that reference on an `arm64` machine and on an `amd64` machine.
   - Run the failed jobs again, or push the tag again after deleting it, and check that `images` says the tag exists and pushes nothing, and that the digest is the same.
   - With `gateway_image` set to a copy of the image that has no tag (made with a tool that keeps the digest), a launch pulls the version tag from the copy and passes the digest check. With `gateway_image` set to a different image with no tag, the launch stops. A `go install` build of the tag pulls by the version tag and says that it did not check the digest.
6. After the test, delete the test tag, the GitHub release and the test images from Docker Hub. A tag that was released for real stays: users pull it.

### `zizmor.yml`

GitHub Actions security scanning.

### `updates.yml`

Daily cron (`7 20 * * *`) — two jobs:

- `update` checks npm for new agent versions, opens one combined PR for minor/patch bumps and a separate PR per major
- `update-tools` runs `go run ./internal/updater -json` to detect tool catalog updates, then opens PRs the same way
- Both jobs use the `agent-updates` environment with `UPDATE_AGENTS_TOKEN` (fine grained PAT with Contents + Pull requests write)

**iron-proxy is not in the updater yet.** Its pin (`internal/ironpin`) is six values that depend on each other: the version, the tag's commit, the digest of the official image, and the checksums of two archives and two programs, and the digest also sits in `sidecar/proxy/Dockerfile`. A bump has to be its own pull request, whatever its size, and it has to refuse itself when the proto in `internal/decisiond/proto` differs at the new tag, because that needs a person to read the new source. Until that is written, a bump is by hand: take the release's `checksums.txt`, the digest of the image tag from the registry, and the checksum of the program in each archive (and compare it with the one in the image), then run `scripts/verify.sh proxy`. The tests tell what changed.

### `dependabot.yml`

Daily updates for the `github-actions` (the workflows and `.github/actions/*`), `gomod` and `docker` ecosystems. The `docker` entry covers the base image of each sidecar Dockerfile, which is pinned by digest. A new image adds its directory to that list.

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
