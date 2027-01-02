# Install

ccodolo is one binary. Homebrew is the easy path on macOS, `go install` works
anywhere Go does, and everything else is a release archive.

## Prerequisites

- [Docker](https://docs.docker.com/get-docker/) installed and running
- Windows: Docker Desktop with the Hyper-V or WSL2 backend, run from Windows
  Terminal or PowerShell — see [Windows](windows.md) for the file sharing
  setup and the known limitations
- Experimental: on macOS 26 with Apple Silicon, [Apple's container CLI](https://github.com/apple/container),
  version 1.2.0 or later, can replace Docker — see [Container runtime](configuration.md#container-runtime-experimental)

## Release Builds

```bash
# macOS — Homebrew (notarised universal binary, recommended for macOS)
brew install --cask skwashd/tap/ccodolo

# Using Go
go install github.com/skwashd/ccodolo@latest

# Or download a pre-built binary from GitHub releases:
# 1. Download the archive for your OS/architecture from:
#    https://github.com/skwashd/ccodolo/releases/latest
#    macOS: ccodolo_*_darwin_all.tar.gz  (universal binary, runs on Intel and Apple Silicon)
#    Linux: ccodolo_*_linux_amd64.tar.gz or ccodolo_*_linux_arm64.tar.gz
#    Windows: ccodolo_*_windows_amd64.zip or ccodolo_*_windows_arm64.zip
#      (Expand-Archive the zip and put ccodolo.exe on your PATH)
# 2. Extract and move to a directory in your PATH:
tar xzf ccodolo_*.tar.gz
sudo mv ccodolo /usr/local/bin/
# Or install to a user-local directory (no sudo required):
mkdir -p ~/.local/bin && mv ccodolo ~/.local/bin/
# Ensure ~/.local/bin is in your PATH (add to ~/.bashrc or ~/.zshrc):
# export PATH="$HOME/.local/bin:$PATH"
```

> **macOS note:** Apple signs and notarises release binaries with a
> Developer ID certificate. An archive downloaded through a browser passes
> Gatekeeper's online check on first run, which needs network access to
> Apple's servers. A binary installed with `go install`, or downloaded with
> `curl` or `wget`, carries no quarantine flag, so Gatekeeper does not run
> for those paths.

## The 1Password Build

`ccodolo-1password` is the same program with one addition: it can fetch
secrets from 1Password at launch (see [Secrets](secrets.md)). Install it
instead of `ccodolo` if you want that. It is a separate build because the
1Password SDK makes the binary about 18 MB larger. Both install a command
named `ccodolo`, so install only one of them.

```bash
# macOS — Homebrew. The two casks conflict; uninstall ccodolo first.
brew install --cask skwashd/tap/ccodolo-1password

# Using Go. macOS and Linux need a C compiler, because the build uses cgo.
go install -tags secrets_1password github.com/skwashd/ccodolo@latest

# Or download an archive from GitHub releases and install it as above:
#    macOS: ccodolo-1password_*_darwin_all.tar.gz
#    Linux: ccodolo-1password_*_linux_amd64.tar.gz or ccodolo-1password_*_linux_arm64.tar.gz
#    Windows: ccodolo-1password_*_windows_amd64.zip or ccodolo-1password_*_windows_arm64.zip
```

`ccodolo version` shows which one you have: its second line is
`secrets: 1password` for this build and `secrets: none` for the default one.

On macOS, the release build of `ccodolo-1password` is signed with one extra
entitlement, `com.apple.security.cs.disable-library-validation`. Without it,
macOS does not let ccodolo load the 1Password app's library, because
AgileBits signed that library and not ccodolo's developer. Before ccodolo
loads the library, it checks that the library is signed by AgileBits, and it
stops if the check fails. Install from the Homebrew cask or the release
archive. If you sign the binary again, keep the entitlement.

## Sidecar Images

When `[git]` is on, ccodolo starts a second container, the git gateway, from an image on
Docker Hub (`skwashd/ccodolo-git-gateway`, for `linux/amd64` and `linux/arm64`). When
`[network]` is on, it starts the proxy, from `skwashd/ccodolo-proxy`. It pulls an image
the first time it needs it, and not again while the image is in the local store.
`ccodolo version` prints the reference that your build uses for each image.

- **A release build** pulls the image of its own version, by the digest that the release was
  built with. If the registry gives other contents for that digest, the pull fails.
- **A `go install` build** pulls by the version tag, because it has no digest, and says once
  that it did not check the contents.
- **A build from a checkout, and a snapshot,** never pull. They use
  `ccodolo-git-gateway:dev` and `ccodolo-proxy:dev` from the local image store. Make them with
  `scripts/build-sidecars.sh`.

A project with neither `[git]` nor `[network]` pulls nothing extra. To get an image from
another registry, see [Mirroring the Gateway Image](git-keys.md#mirroring-the-gateway-image)
and [Mirroring the Proxy Image](network.md#mirroring-the-proxy-image).

## Build from Source

```bash
git clone https://github.com/skwashd/ccodolo.git
cd ccodolo
go build -o ccodolo .
# Optionally move to a directory in your PATH:
sudo mv ccodolo /usr/local/bin/
```

To include the 1Password secrets provider, build with
`go build -tags secrets_1password -o ccodolo .` instead. On macOS and Linux
this needs cgo, so a C compiler must be installed.

## Shell Completion

The `completion` subcommand prints a shell completion script for `bash`,
`zsh`, `fish`, or `powershell`. With it loaded, `--project <TAB>` completes
the names of existing projects and `--agent <TAB>` completes the supported
agents. `ccodolo net <TAB>` completes `log`, `allow`, `deny` and `status`, and `--project <TAB>`
completes project names after each of them. The Homebrew cask installs the bash, zsh, and fish scripts for you;
they load if your shell is set up for
[Homebrew completions](https://docs.brew.sh/Shell-Completion). For other
installs, load the script yourself. For example, add this to `~/.zshrc`:

```zsh
source <(ccodolo completion zsh)
```

Run `ccodolo completion <shell> --help` for the setup steps for each shell.

## Migrating from the Shell Script

If you previously used the shell script version of CCoDoLo:

1. Install the Go binary (see [Install](install.md) above)
2. Remove the old shell script from your PATH
3. Run `ccodolo --project <name> --reconfigure` for each existing project,
   to verify and update your configuration

Existing project directories under `~/.ccodolo/projects/` stay compatible.
ccodolo migrates the `ccodolo.config` shell format to `ccodolo.toml`
automatically on first run.
