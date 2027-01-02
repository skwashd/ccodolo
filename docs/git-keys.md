# Git Keys

> **New, and not yet run on a real forge.** A launch with `[git]` on starts the
> gateway and the agent, and this page says what to expect. What has been
> tested: the config, the key reader, the gateway and signing against a forge
> that runs inside the test, real git on the agent's side, the launch steps with
> a fake container runtime, and the image's Dockerfile. What has **not** been
> run by anyone: a launch in a real container, on Docker or on Apple's runtime,
> and a launch on Windows. Nothing here has been checked against GitHub, GitLab
> or Bitbucket, so a signed commit shown as Verified has not been seen. Apple's
> runtime and Windows are untested for `[git]`. `scripts/verify.sh container`
> holds the checks for Docker and prints NOT RUN without it. The manual steps
> for the rest are in [Testing](development/testing.md#git-launch-checks-for-a-person).

`[git]` is for an agent that has to push to a forge or sign its commits with your
SSH key, without holding the key. A small sidecar container, the git gateway,
keeps the key and lets the agent fetch and push only the repositories you list.
The agent container never has the key: it holds a random token for the session,
which opens the gateway and nothing else. The design is in
[Network Controls and Git Keys](development/network-controls.md#git-over-ssh).

ccodolo reads `[git]`, merges the global and project files, checks it, and
prints it with `ccodolo dump`. A launch then does the work described in
[What a Launch Does](#what-a-launch-does).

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

## Mirroring the Gateway Image

The image is on Docker Hub for `linux/amd64` and `linux/arm64`. Each release of ccodolo
uses the image of its own version, and the release is built with that image's digest.
`ccodolo version` prints the reference that your build uses, on the line that starts with
`git gateway image:`.

A company that cannot pull from Docker Hub copies the image to its own registry and sets
`gateway_image`. There are two ways, and the digest decides which one fits.

- **Keep the digest, and name the repository with no tag.** Copy the whole multi platform
  image with a tool that keeps the digest, such as `crane copy` or
  `skopeo copy --all --preserve-digests`, to the tag of your ccodolo version. A pull
  through repository, such as an Artifactory remote repository, also keeps it. Then set
  `gateway_image` to the repository with no tag and no digest. ccodolo adds its own
  version as the tag and checks the digest that it was built with, so a copy that
  differs is refused. `docker pull`, `docker tag` and `docker push` do not keep the
  digest of an image with more than one platform: do not use them for this.
- **Give a tag or a digest of your own.** If you rebuilt, scanned or signed the image
  again, name it in full, such as `registry.example.com/team/git-gateway:internal`.
  ccodolo uses exactly that, cannot check its contents, and says so at each launch. The
  image needs the label `ccodolo.interface` and, for `public = true`, a certificate
  bundle at `/etc/ssl/certs/ca-certificates.crt`.

To check a copy, compare the digest that the registry gives for the version tag with the
one on the `git gateway image:` line of `ccodolo version`:

```bash
docker buildx imagetools inspect registry.example.com/team/ccodolo-git-gateway:<version>
```

A build that has no digest, such as one from `go install`, pulls the version tag and says
once that it did not check. A build from a checkout never pulls. See
[Install](install.md#sidecar-images).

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

A host that is not `github.com`, `gitlab.com`, `bitbucket.org` or `codeberg.org` on port 22 needs a `host_key`. A launch with such a host and no `host_key` stops before it builds anything. The message shows the command to run, `ssh-keyscan -t ed25519 <host>`, with `-p <port>` for another port. Check what it prints against the forge's own documentation, because ccodolo never trusts a host key on first use.

## Key Forms

`key` and `signing_key` take one of two forms.

- **A file.** A path that is absolute or starts with `~/`. ccodolo reads it on the host. It refuses a directory, anything that is not a regular file (such as a named pipe), and a file over 1 MB. A file from `openssl ecparam -genkey` is fine: the `EC PARAMETERS` block before the key is skipped.
- **A 1Password reference.** `op://<vault>/<item>/private key`. It needs the `ccodolo-1password` build, and `OP_ACCOUNT` set to your account name. 1Password asks you to approve it at launch, as it does for [secrets](secrets.md). A default build stops with `install the ccodolo-1password build` before it builds an image.

ccodolo reads OpenSSH, PKCS#1, SEC1 and PKCS#8 private keys, as Ed25519, ECDSA or RSA. 1Password gives a PKCS#8 key unless the reference ends in `?ssh-format=openssh`. Either works, so you do not need to add it.

- **Name the private file.** A path that ends in `.pub` is refused, and so is a file that holds a public key. Drop the ending: `~/.ssh/id_ed25519`, not `~/.ssh/id_ed25519.pub`.
- **A passphrase.** If the key has one, ccodolo asks for it on the terminal without showing it, three times at most. With no terminal, it stops. Ctrl+C at the prompt stops the launch. A wrong passphrase is tried again. A key with an encryption ccodolo cannot read, such as `aes256-gcm@openssh.com`, stops at once: run `ssh-keygen -p -f <file>` to re-encrypt it with the default cipher, or remove the passphrase. The passphrase is removed in memory. ccodolo does not write the key anywhere. A PKCS#8 key with a passphrase is refused: use an OpenSSH key, or run `ssh-keygen -p` to change it.
- **Hardware keys.** A key that lives on a security key (a `sk-` key) or in the Secure Enclave cannot be exported, so ccodolo cannot use it. Make a software key for the agent. A separate key for the agent also limits what a leak costs.

ccodolo's messages about a key name the path or the reference and say what to do. They never show the key or what a parser said about it.

## What a Launch Does

With `[git]` on, `ccodolo --project <name>` does this, in order. Anything that
can fail without a container comes first.

1. It checks the config, the host key of each host, whether this build can read an
   `op://` key, and that no variable of yours has a name ccodolo sets
   (`CCODOLO_LIFELINE`, `CCODOLO_HELD` and everything that starts with `CCODOLO_GIT_`).
2. It gets the gateway image, checks it, and builds the project image. The image
   gets `openssh-client` and a system SSH config, `/etc/ssh/ssh_config.d/00-ccodolo.conf`,
   that sends every SSH connection to the gateway.
3. It fetches your [secrets](secrets.md), then reads the key, so the approval
   prompts come together. A passphrase is asked for on the terminal.
4. It removes networks that an earlier launch left behind (see
   [When a Session Ends](#when-a-session-ends)), makes one network for this session,
   starts the gateway on it, and sends the gateway its settings and the key on
   standard input. Nothing secret is in an argument, a file or the output of
   `docker inspect`. Your copy of the key is cleared from memory once it is sent.
5. It writes the files that `mcp`, `plugins` and `account_connectors` plan, then
   starts the agent on the same network, with the address of the gateway, its host
   key and the session token.

If a step from 4 on fails, or you press Ctrl+C, ccodolo stops the gateway and
removes the network. The agent never starts without its gateway.

**What you see.** One line names each host, what can be fetched and pushed, and
whether commits are signed:

```text
Git over SSH goes through a gateway that holds your key: github.com (push acme/web; fetch acme/lib) from your global config, so every project gets it. Commits and tags are signed with your key.
```

- A host that comes only from the global config is marked, because it applies to
  every project.
- When a project's `push`, `fetch` or `public` replaces the global one for a host,
  the line says so.
- Without `[network]`, a second line says that the lists limit what your key can
  do, and that the agent can still reach the network by other routes. A key that
  someone gives the agent is not limited by them.
- The first launch with a key says how to add it to the forge: see the next
  section. ccodolo remembers that it has said so in
  `~/.ccodolo/projects/<project>/sidecar/git-key-noted`, by the key's fingerprint,
  and says it again for another key. Nothing is written to your repository.

The gateway is not a session. The dashboard and `--exec` list and attach to
containers whose names start with `ccodolo-`, and the gateway and its network are
named `ccodolosc-git-<id>` and `ccodolosc-net-<id>`, so the dashboard lists one
session and not two. The gateway's log is in
`~/.ccodolo/projects/<project>/sidecar/logs/<session>/git-gateway.log`, in the same format
as the proxy's: see [The Log](network.md#the-log). The agent container never gets
that directory: a `[[volumes]]` entry that contains it, is inside it, or links to
it stops the launch.

A repository that a list names, in `blocklists` of `[network]`, is refused by the gateway even when it is in `push` or `fetch`, or let in by `public = true`. The launch says which of your repositories are on a list. See [Bad Site and Repository Lists](network.md#bad-site-and-repository-lists).

### Setting Up the Forge

Once per account. Use the public key that the first launch prints, which is the
public half of `key`.

| Forge | What to do |
|-------|------------|
| GitHub | Add the key as an authentication key, and add the same key a second time with the type "Signing Key" |
| GitLab | Add the key with the usage type "Authentication & Signing" |
| Bitbucket Cloud | Add the key. Nothing more: the same key does both. |

`email` must also be a verified address on the account. Without both, the push
works and the commit shows as Unverified. The forge's own documentation says where
in its settings each of these is, and none of it has been checked here.

### When a Session Ends

The gateway stops itself. The agent container holds one connection to the gateway
from the moment it starts, and the gateway stops when that connection closes. A
second connection is refused, so the agent cannot take the first one over. This
works when you press Ctrl+D, when `docker stop` or `docker kill` ends the
container, and when ccodolo is killed, because the connection belongs to the
container and not to ccodolo.

On Unix, ccodolo replaces itself with the runtime's CLI at the end of a launch, so
it is not there to clean up. The lifeline is all there is. The network is left
behind, empty. The next launch removes any network that has ccodolo's label, no
containers, and is more than ten minutes old. The age is there because another
launch may have just made one.

On Windows ccodolo stays alive until the container ends, and then also stops the
gateway and removes the network. The lifeline is still what stops the gateway
when ccodolo is killed, for example by closing the console window.

If the gateway stops first, the session goes on without git over SSH and without
signing. Git says that the gateway has stopped and that there is no other route.
It never falls back to a direct connection. Start a new session to get a new gateway.

What happens to the gateway when you detach and reattach, or when the container is
paused, is written in [Testing](development/testing.md#git-launch-checks-for-a-person).
It has not been run.

### Your Own SSH Config

The agent can run anything in its container. A file in `~/.ssh/config`, in a
repository or in a mounted directory can override the system config that sends
connections to the gateway, for example with `ProxyCommand none` and a key that
someone gave the agent. That would go round the gateway, and the lists would not
apply to it. With `[network]` off, ccodolo cannot stop it, which is why the launch
says that the lists limit your key only. With `[network]` on, a connection that does
not go through the gateway has no route out.

On Windows, use `[git]` for SSH and do not mount `.ssh`. The key stays in the gateway,
so Docker Desktop's file modes do not matter. See [Windows](windows.md).

### Git LFS

Git LFS over SSH is refused. The `git-lfs-authenticate` command hands the agent an
HTTPS token, and that token would skip the repository rules. Git LFS over HTTPS is
not affected.

## What the Agent Can Do With a Repository

One rule decides, for SSH and for HTTPS:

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

**`public = true` is not instant.** ccodolo checks that a repository is public with a request that has no credential, and remembers a yes for ten minutes and a no for one minute. A repository that is made private stays fetchable with your key for up to ten minutes. The check goes over `https://`, so it needs the certificate bundle that the shipped gateway image carries. An image that you build or mirror without one cannot make the check, and `public = true` then fetches nothing: it fails closed. The check has not been run against a real forge from a container yet.

Private submodules and private dependencies that git fetches count as
repositories too. List each one in `fetch`, or the agent cannot fetch it.

## Git over HTTPS

With `[network]` on, the proxy applies the same rules to Git over HTTPS. The same code decides, so the table above holds, and so does the way that names are compared. The check runs before `allow`, so a preset such as `@github` does not go round it. It never allows a host: a listed repository still has to be on a host that `allow` or `unknown` lets through. The rules are in [Network Controls](network.md#git-over-https).

An HTTPS request finds its entry by the host name alone, whatever SSH port the entry has. A request for `github.com` uses the `github.com` entry, and a request for `git.example.com` uses the entry with `port = 2222`. If two entries have the same name and different ports, a request must pass both, which is the stricter choice. The comparison of repository names follows the entry's SSH address: case is ignored on the four known forges at port 22 and matters everywhere else.

This covers Git over HTTPS only. The website and the API of the forge are not covered, because one token can read and change a repository there with no Git request at all. The limits of the token apply to them. `public = true` allows an unlisted repository to be fetched only when the request has no credential, and the forge refuses a private one itself.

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

## Signing Commits

With `sign = true`, the default, every commit and annotated tag that git writes
in the container is signed with your SSH key. That covers a new commit, an
amend, a merge, a rebase, a cherry-pick and `git tag -a`. The gateway makes the
signature with the real key, so the agent never holds it. The forge sees an
ordinary SSH signature and can show the commit as Verified.

The key that signs is `signing_key`, or `key` when that is not set. A second key
is optional. It lets you tell the agent's commits from your own.

**What the gateway checks.** It signs only text that is a commit or an annotated
tag, written the way git writes it. It refuses everything else, with a message
that says why:

- plain text, a push certificate, or a commit that already has a signature;
- text with a NUL byte, text over 10 MB, and header lines that end in a
  carriage return;
- a commit or tag without exactly one `committer` (or `tagger`) line, in the
  place git writes it. A line in the message that looks like one does not count;
- a committer or tagger whose address is not exactly `email`;
- a committer or tagger line that is not UTF-8, or a control character in any header.
  The author line may be in another encoding, so a cherry pick of an old commit can be signed.

**The author can differ. The committer cannot.** Rebase and cherry pick keep the
author of the original commit, and that is allowed. The committer is always you,
and the gateway signs only for the address in `email`. The match is exact,
byte for byte, including case: `Dave@example.com` is not `dave@example.com`.
ccodolo sets `user.name` and `user.email` from `[git]`, so a normal commit
matches.

`email` must be an address that git writes as it is. Git removes spaces and
control characters, and any of `,` `:` `;` `<` `>` `"` `\` `'` at the start or end of an
address, and takes `<` and `>` out of the middle. An `email` that git would
change is refused when the config loads, because every commit would then be
refused. ccodolo does not trim it for you. Remove the extra characters.

A launch stops, and names the variable and not its value, when
`GIT_COMMITTER_EMAIL` is set to another address in `[environment]`,
in `passthrough_vars` or by a secret. Every commit would be refused. With
`[network]` on, it also stops when `GIT_COMMITTER_EMAIL` is a secret or is in
`[network.credentials]`, whatever its value: the container would get a replacement
token and not the address. This check
applies only when `sign` is on. `EMAIL` is not checked: git reads it only when
`user.email` is not set, and ccodolo always sets it.

**How it is set up.** ccodolo gives git these settings through its environment:
`gpg.format`, `gpg.ssh.program`, `user.signingkey`, `commit.gpgsign`,
`tag.gpgsign`, `user.name` and `user.email`. The environment wins over
`.git/config`, so a program or key named there, such as one for 1Password on your
host, changes nothing in the container. With `sign = false` only `user.name`
and `user.email` are set.

- With `tag.gpgsign` on, `git tag name` makes a signed annotated tag, and git
  asks for a message. Use `git tag -m "message" name`.
- Signing needs no entry in `[[git.hosts]]` and makes no connection to a forge.
- The agent can still turn signing off for one commit, as with
  `git -c commit.gpgsign=false commit`. To refuse unsigned commits, use the
  forge's branch rules.

**What a signature means.** It says the commit was made in a session that you
started, with your key. It does not say that you read it. The agent can have any
commit signed that passes the checks, without asking.

**Setting up the forge** is in [Setting Up the Forge](#setting-up-the-forge). `email` has to be a verified
address on the account, or the commit shows as Unverified.

**The log.** The gateway logs each signature with the key's fingerprint, the
SHA256 of the text it signed, whether it was a commit or a tag, and the subject
line with control characters removed and cut short. It logs the text itself
never. The SHA256 is not the commit's id, because the id of the signed commit
includes the signature, which the gateway has not seen.

**Verifying inside the container is not set up.** `git log --show-signature`
and `git verify-commit` in the container say that there is no allowed signers
file. Verify on your host, or on the forge.

## Seeing Where a Value Came From

`ccodolo dump --project <name>` prints the merged config. Each `[git]` value
and each host says which file it came from, and shows the global value that a
project replaced. A host that came from the global file shows as `global`, so
you can see what a project inherits without reading both files. The launch line
lists the same hosts. A `key` or `signing_key` that is not a reference or a path is
printed as `(hidden: ...)`, because it may be a private key that was pasted there.

## Not in This Version

- **A launch has not been run.** See the note at the top of this page.
- **Git LFS over SSH** is refused.
- **A setup screen** is not built. Edit `ccodolo.toml`.
- **Hardware keys** cannot be used.
- **Repository rules with no SSH key.** The lists come from `[git]`, which needs a
  `key`. Someone who only uses HTTPS cannot set them yet.
- **The GitHub API** is not covered. `gh` can do whatever its token allows, so use a
  token that is limited to the project's repositories.
- **Verifying signatures in the container.** See [Signing Commits](#signing-commits).
- **Apple's runtime and Windows** are untested. On Apple's runtime the gateway runs
  without `--read-only` and without a tmpfs, because Apple's reference does not say
  who owns a tmpfs and the gateway is not root. The gateway's container is a VM of its
  own, with `--cap-drop ALL`.
