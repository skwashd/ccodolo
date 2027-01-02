# Git Keys

> **Not ready.** This page describes a feature that ccodolo reads and checks but
> does not run yet. A launch with `[git]` turned on stops with
> `[git] is not ready in this version of ccodolo`. `--exec` and `ccodolo dump` still work, and so does
> `--build-only`, which also gets the gateway image: see
> [Sidecar Images and the Helper](image-builds.md#sidecar-images-and-the-helper). Nothing here limits the agent today.

`[git]` is for an agent that has to push to a forge or sign its commits with your
SSH key, without holding the key. The plan is a small sidecar container, the
git gateway, that keeps the key and lets the agent fetch and push only the
repositories you list. The design is in
[Network Controls and Git Keys](development/network-controls.md#git-over-ssh).

What works today is the config: ccodolo reads `[git]`, merges the global and
project files, checks it, saves it and prints it with `ccodolo dump`. The tests
cover that. They do not cover a launch, a key, a gateway or a forge.

## Turning It On

`key` is the switch. A `[git]` section with no `key` is off.

```toml
[git]
key = "op://Private/GitHub/private key"
name = "Dave Example"
email = "dave@example.com"
sign = true

[[git.hosts]]
host = "github.com"
push = ["skwashd/ccodolo"]
fetch = ["skwashd/shared-library"]
public = false

[[git.hosts]]
host = "git.example.com"
port = 2222
host_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleE"
```

A switch in the global file applies to every project. A project leaves with
`enabled = false` in its own `[git]` section:

```toml
[git]
enabled = false
```

Any other `[git]` setting without a `key` in the merged config stops ccodolo
with a message, so nobody thinks they are protected when they are not. The one
exception is `gateway_image`, which turns nothing on. A company can set it once
in the global file without changing any project.

```toml
# ~/.ccodolo/ccodolo.toml
[git]
gateway_image = "artifactory.example.com/docker-remote/skwashd/ccodolo-git-gateway"
```

## Keys

| Key | Meaning |
|-----|---------|
| `enabled` | Only `false` is useful. It turns a global `[git]` off for one project. |
| `key` | The SSH key. An `op://...` reference to 1Password, or a path that is absolute or starts with `~/`. **This turns `[git]` on.** |
| `signing_key` | A second key for signing, in the same forms. Optional. `key` signs when this is not set. |
| `name`, `email` | The identity on the agent's commits. Both are required when `[git]` is on. They cannot hold a newline, `<` or `>`. |
| `sign` | Sign commits. The default is `true`. |
| `gateway_image` | Where to get the gateway image, for example an internal mirror. An image reference with an optional tag or digest. It cannot have a space or start with `-`. |
| `[[git.hosts]]` | The forges the agent may reach, one table for each. See the next table. |

Each `[[git.hosts]]` table takes these keys:

| Key | Meaning |
|-----|---------|
| `host` | A plain host name or IP address. No scheme, user, port or path. A name whose last part is a number, or that has a part starting with `0x`, is refused, because a resolver can read it as an address. |
| `port` | The SSH port. The default is 22. A host name with another port is a different host. |
| `host_key` | The forge's public host key, as `<type> <base64>`, for example from `ssh-keyscan`. |
| `push` | Repositories the agent may fetch from and push to. Push includes fetch. |
| `fetch` | Repositories the agent may fetch from, and not push to. |
| `public` | `true` also lets the agent fetch any public repository on this host. The default is `false`. |

A repository is `owner/repository`, or `group/subgroup/repository` on GitLab.
ccodolo refuses `..`, wildcards, a leading `/` and a trailing `.git`. List each
repository by name.

An error about `key` or `signing_key` never shows the value, in case it is a private key.

ccodolo stops with a message that names the key and the fix when:

- a `[git]` setting other than `gateway_image` and `enabled` has no `key`;
- `name` or `email` is missing, or has a newline, `<` or `>`;
- a `host` is not a plain host name or IP address;
- `gateway_image` is not an image reference;
- a `push` or `fetch` entry is not a repository name in the form above;
- a `host_key` is not `<type> <base64>`;
- one file lists the same host and port twice. ccodolo checks each file on its own, because merging would hide it;
- `[git]` is on, with no `[[git.hosts]]` and `sign = false`, because it would do nothing.

A host key for an unknown forge is checked at launch, in a later release.

## Key Forms

`key` and `signing_key` take one of two forms.

- **A file.** A path that is absolute or starts with `~/`. ccodolo reads it on the host. It refuses a directory, anything that is not a regular file (such as a named pipe), and a file over 1 MB. A file from `openssl ecparam -genkey` is fine: the `EC PARAMETERS` block before the key is skipped.
- **A 1Password reference.** `op://<vault>/<item>/private key`. It needs the `ccodolo-1password` build, and `OP_ACCOUNT` set to your account name. 1Password asks you to approve it at launch, as it does for [secrets](secrets.md). A default build stops with `install the ccodolo-1password build` before it builds an image.

ccodolo reads OpenSSH, PKCS#1, SEC1 and PKCS#8 private keys, as Ed25519, ECDSA or RSA. 1Password gives a PKCS#8 key unless the reference ends in `?ssh-format=openssh`. Either works, so you do not need to add it.

- **Name the private file.** A path that ends in `.pub` is refused, and so is a file that holds a public key. Drop the ending: `~/.ssh/id_ed25519`, not `~/.ssh/id_ed25519.pub`.
- **A passphrase.** If the key has one, ccodolo asks for it on the terminal without showing it, three times at most. With no terminal, it stops. Ctrl+C at the prompt stops the launch. A wrong passphrase is tried again. A key with an encryption ccodolo cannot read, such as `aes256-gcm@openssh.com`, stops at once: run `ssh-keygen -p -f <file>` to re-encrypt it with the default cipher, or remove the passphrase. The passphrase is removed in memory. ccodolo does not write the key anywhere. A PKCS#8 key with a passphrase is refused: use an OpenSSH key, or run `ssh-keygen -p` to change it.
- **Hardware keys.** A key that lives on a security key (a `sk-` key) or in the Secure Enclave cannot be exported, so ccodolo cannot use it. Make a software key for the agent. A separate key for the agent also limits what a leak costs.

ccodolo's messages about a key name the path or the reference and say what to do. They never show the key or what a parser said about it.

## What the Agent Can Do With a Repository

One rule decides, for SSH now and for HTTPS later:

| Repository | Fetch | Push |
|------------|-------|------|
| In `push` | Yes | Yes |
| Only in `fetch` | Yes | No |
| Any other, with `public = true` | Only if it is public | No |
| Any other | No | No |

One key often covers several clients, so being able to read a repository is not
enough. The agent can fetch only the repositories that are listed.

On `github.com`, `gitlab.com`, `bitbucket.org` and `codeberg.org` on port 22, a name ignores upper and lower case, a leading `/` and a trailing `.git`. On any other host, and on those hosts with another port, only a trailing `.git` is ignored and case matters, because `Team/App` can be a different repository from `team/app` on a self hosted server. A repository name that is not valid, such as `acme/public/../private`, is refused even with `public = true`.

**URL forms on a host that is not one of those four.** Write the remote as `git@host:owner/repository`, or `[git@host:2222]:owner/repository` for a port. Do not use `ssh://git@host/owner/repository` or `ssh://git@host:2222/owner/repository`. Git sends a leading `/` for an `ssh://` URL, and on a plain `sshd` `/owner/repository` and `owner/repository` can be different repositories, so ccodolo refuses the name and the message says which form to use. On the four forges both forms work. A test pins what git sends for each form.

**`public = true` is not instant.** ccodolo checks that a repository is public with a request that has no credential, and remembers a yes for ten minutes and a no for one minute. A repository that is made private stays fetchable with your key for up to ten minutes. The shipped gateway image has no certificate bundle yet, so the check cannot reach `https://` and `public = true` fetches nothing there: it fails closed. Until that changes, list the repositories you need in `fetch`.

Private submodules and private dependencies that git fetches count as
repositories too. List each one in `fetch`, or the agent cannot fetch it.

## Push and Fetch in Both Files

`push`, `fetch` and `public` for a host are not a union, unlike `ports` and
`mcp`. When a project sets one for a host, its value replaces the global one for
that host. A field the project leaves out keeps the global value. So does a host
the project does not mention.

A repository that is still wanted has to be listed again. For example:

```toml
# ~/.ccodolo/ccodolo.toml
[git]
key = "~/.ssh/id_ed25519"
name = "Dave Example"
email = "dave@example.com"

[[git.hosts]]
host = "github.com"
push = ["acme/tools", "acme/docs"]
fetch = ["acme/shared-library"]

# ~/.ccodolo/projects/website/ccodolo.toml
[[git.hosts]]
host = "github.com"
push = ["acme/website"]
```

For the `website` project the result is:

```text
[[git.hosts]]  # global and project
host = "github.com"
push = ["acme/website"]  # project (overrides global: ["acme/tools", "acme/docs"])
fetch = ["acme/shared-library"]  # global
```

The project can push to `acme/website` and fetch `acme/shared-library`. It
cannot push to `acme/tools` or `acme/docs`, and cannot fetch them either. To keep
them, the project's list must be `["acme/website", "acme/tools", "acme/docs"]`.
`push = []` means none.

## Seeing Where a Value Came From

`ccodolo dump --project <name>` prints the merged config. Each `[git]` value
and each host says which file it came from, and shows the global value that a
project replaced. A host that came from the global file shows as `global`, so
you can see what a project inherits without reading both files. A launch will
list the same hosts once launching is built.

## Not in This Version

Starting the gateway, sending it the key, signing, and a setup screen are not
built. ccodolo can read a key, but nothing calls that code yet. A launch with `[git]` on stops until they are.
