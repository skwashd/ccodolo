# Image Builds

Every project gets its own image, built from a Dockerfile that ccodolo
generates. You can add your own steps to it.

## Image Architecture

ccodolo builds each image dynamically, per project:

1. **Base layer**: Debian trixie-slim with essential system tools (git, zsh, vim, fzf, and more)
2. **Dev tools**: Multistage `COPY --from=<source-image>` for selected tools
3. **Custom steps**: User defined RUN/COPY/ADD instructions
4. **Agent**: Single agent installation
5. **Squash**: `FROM scratch` + `COPY --from=base / /` for a single layer image

ccodolo tags images `ccodolo:<project>-<agent>-<8-hex-sha256>`, based on the
rendered Dockerfile and on the paths and contents of the embedded dotfiles
and startup scripts. It skips rebuilds if the image already exists. Use
`--rebuild` to force one.

With [`runtime = "apple"`](configuration.md#container-runtime-experimental) the identical
Dockerfile builds via the BuildKit builder VM that Apple's container CLI
manages, so the multistage layout and squash work the same way.

## Custom Build Steps

Add custom Dockerfile instructions with `build.custom_steps`:

```toml
[build]
custom_steps = [
    'RUN sudo apt-get update && sudo apt-get install -y postgresql-client',
    'COPY mytools/lint.sh /usr/local/bin/lint.sh',
]
```

Only **RUN**, **COPY**, and **ADD** are allowed. The single layer squash
loses other instructions, for example `ENV` and `WORKDIR`.

COPY/ADD source paths resolve relative to the `common/` directory beside
the config file that declared the step:

| Step declared in | Sources resolve against |
|-------------------|--------------------------|
| `~/.ccodolo/ccodolo.toml` (global) | `~/.ccodolo/common/` |
| `~/.ccodolo/projects/<name>/ccodolo.toml` (project) | `~/.ccodolo/projects/<name>/common/` |

This applies to both `custom_steps` and `root_steps`. `common/` doubles as
both the directory ccodolo mounts into the container (see
[Common Directory](projects.md#common-directory)) and the staging area for build time
COPY/ADD sources. A source that doesn't exist fails the build with an error
naming the step and the directory searched.

### Early Root Steps

`build.root_steps` inserts instructions earlier in the build. They run
immediately after the base `apt` setup and before any step that fetches
from the network, including the `zsh-in-docker` install and all dev tool installs. Use
`root_steps` when a later step depends on this setup. For example, an
internal CA certificate or a private apt source must exist before anything
runs `curl` against internal infrastructure.

`root_steps` COPY/ADD sources are staged the same way as `custom_steps`.
`WORKDIR` is `/` during `root_steps` — it only becomes `/workspace` later,
before `custom_steps` runs — so COPY/ADD destinations in `root_steps`
should be absolute paths. A CA certificate install, fetched over the
network and verified, looks like this:

```toml
[build]
root_steps = [
    '''RUN curl -fsSL https://pki.acme.example/root-ca.crt -o /tmp/internal-ca.crt \
     && openssl x509 -in /tmp/internal-ca.crt -noout -fingerprint -sha256 \
        | grep -q 'SHA256 Fingerprint=3A:1B:5C:...:FF' \
     && mv /tmp/internal-ca.crt /usr/local/share/ca-certificates/internal-ca.crt \
     && update-ca-certificates''',
]
```

`openssl x509 -fingerprint` hashes the DER encoding of the certificate, not
the file bytes. This value matches what your CA publishes. It does not
change with whitespace or line ending differences on the server. If the
fingerprint does not match, `grep -q` fails. The `&&` chain stops. The build
aborts before the certificate reaches the trust store — ccodolo never trusts
a new root silently.

`root_steps` run as `root`, early in the build. `custom_steps` run later,
after tools are installed. Pick `root_steps` only when a downstream step,
for example a network fetch, an apt source, or the trust store, depends on
this setup. Otherwise, pick `custom_steps`.

## Sidecar Images and the Helper

A project that turns on `[git]` has a sidecar container beside the agent. The
agent container also gets a small program, `ccodolo-agent`, which ccodolo takes
out of the sidecar image when it builds the project image. A project with no
sidecar section gets neither. Its Dockerfile and image tag do not change.

With a sidecar section on, ccodolo does this before each build:

1. It works out the image. With no `gateway_image`, that is the image of the
   same release as ccodolo. A release of ccodolo checks the digest that it was
   built with. A `gateway_image` with no tag or digest gets the release's tag and
   the same check. A `gateway_image` with a tag or a digest is used as it
   is, and ccodolo says that it cannot check its contents.
2. It pulls the image only when it is not in the local store. A failed pull stops
   the launch and names the reference. ccodolo never tries another registry.
   Registry logins belong to the runtime (`docker login`, or
   `container registry login`). ccodolo does not read or store them.
3. It reads the image label `ccodolo.interface`. If this ccodolo does not support
   that version, the launch stops.
4. It copies `ccodolo-agent` out of the image with
   `run --rm --entrypoint /ccodolo-agent <image> export`, which works on both
   runtimes. The image is one that ccodolo cannot check, so the container gets
   nothing it does not need: on Docker no network, no capabilities, no new
   privileges, a read only file system and no pull, and on Apple's runtime no
   capabilities. ccodolo keeps the copy in `~/.ccodolo/cache/sidecar/`, named by image ID.
   Later launches start no container.
5. It adds the program to the build context, so its contents are part of the image
   tag, and the image installs it at `/usr/local/bin/ccodolo-agent`.

A build of ccodolo with no digest, such as one installed with `go install`, uses
the tag of its version and says once that it did not check the digest. A build
from a checkout is a development build, even from a clean tag, and so is a
snapshot. It uses `ccodolo-git-gateway:dev` from the local store, whatever
`gateway_image` names, and never pulls. Make that image with `scripts/build-sidecars.sh [docker|container]`.

At the top of `/usr/local/bin/ccodolo-startup`, before git hygiene and the tool
hooks, the image runs `ccodolo-agent hold` when the environment variable
`CCODOLO_LIFELINE` is set. It connects to each address in the variable, then
replaces itself with the startup runner. It does not stay as a parent, so
`session.sh` is still PID 1. The connections stay open until the container ends,
and that tells a sidecar to stop. With no `CCODOLO_LIFELINE`, as in `--build-only`,
the image runs as it does without a sidecar.

Because `--build-only` builds the project image, it also needs the sidecar image
when `[git]` is on.

With `[git]` on, the image also gets `openssh-client` in its package list and a root
owned file, `/etc/ssh/ssh_config.d/00-ccodolo.conf`. Debian's `/etc/ssh/ssh_config`
includes that directory. The file sends every SSH connection through
`ccodolo-agent connect`, trusts the gateway's host key for the session through
`ccodolo-agent known-hosts`, and turns off identity files, agents and connection
sharing. `ccodolo-ssh-sign` is linked too, as git's signing program. With no
`[git]`, none of this is in the Dockerfile, and the image tag is what it was.

## Shell Support

The container supports both **zsh** (default) and **bash**:

- Default shell: zsh, with oh-my-zsh and the default powerlevel10k theme
- Switch to bash: `ccodolo --project myapp --exec` then `/bin/bash`
- Both shells: 100k history, fzf integration, Shift+Enter mapping
- History files stored in `/commandhistory/` persist across container restarts

The `zsh-in-docker` installer generates `~/.zshrc` at build time. ccodolo's
own dotfile is copied to `~/.zshrc.local` instead and sourced at the end of
the generated `~/.zshrc`, so it always applies. Add your own aliases,
prompt tweaks, or `bindkey`s the same way: a `custom_steps`/`root_steps`
step that appends to `~/.zshrc.local` picks them up on the next shell.
