# Network Controls

> **Not ready.** This page describes a feature that ccodolo reads and checks but
> does not run yet. A launch with `[network]` turned on stops with
> `[network] is not ready in this version of ccodolo`. `--build-only`, `--exec` and
> `ccodolo dump` still work. Nothing here limits the agent today.

`[network]` is for limiting where the agent's container can connect. The plan is a
proxy sidecar container. The agent container would have no other way out, and the
proxy would pass only the hosts that you list. The design is in
[Network Controls and Git Keys](development/network-controls.md#network-rules).

What works today is the config. ccodolo reads `[network]`, merges the global and
project files, checks it, saves it and prints it with `ccodolo dump`. It can also work
out the full list of rules for a launch. It also has the decision service: the code that says
allow or refuse for each request, under [How a Request Is Decided](#how-a-request-is-decided). Its tests cover requests,
the refusals and a gRPC call over a socket. They do not cover a launch, a proxy, a certificate or a
connection, so nothing runs it yet.

The proxy sidecar program is built as well: it runs iron-proxy, the decision service and the raw TCP
forwarding, and it has an image. It is tested against the real iron-proxy as a process, on Linux. It is not
launched from ccodolo, and it has not run in a container. See [What Was Tested](#what-was-tested).

## Turning It On

`unknown` is the switch. It says what happens to a host that no rule names. A
`[network]` section with no `unknown` is off.

```toml
[network]
unknown = "deny"
allow = ["@github", "@npm", "docs.example.com", "api.example.com:8443"]
tcp = ["primary.db.example.com:5432", "10.20.0.15:5432"]
deny = ["gist.github.com"]
```

| `unknown` | Use it for |
|-----------|------------|
| `deny` | Coding against known hosts. The strictest. |
| `judge` | Research, triage and mixed work. Needs `purpose` and `[network.judge]`. |
| `allow` | Learning what a project needs. It limits only what the checks catch. |

There is no setting that turns the network off, because the agent has to reach its
model provider. The nearest is an empty `allow` with `unknown = "deny"`. That allows the
hosts of the agent and of the remote servers in `mcp`, and nothing else.

A switch in the global file applies to every project. A project leaves with
`enabled = false` in its own section:

```toml
[network]
enabled = false
```

Any other `[network]` setting without an `unknown` in the merged config stops
ccodolo with a message, so nobody thinks they are limited when they are not. The
exception is `proxy_image`, which turns nothing on. A company can set it once in the
global file without limiting any project.

```toml
# ~/.ccodolo/ccodolo.toml
[network]
proxy_image = "artifactory.example.com/docker-remote/skwashd/ccodolo-proxy"
```

## Mirroring the Proxy Image

The image is on Docker Hub for `linux/amd64` and `linux/arm64`. Each release of ccodolo
uses the image of its own version, and the release is built with that image's digest.
`ccodolo version` prints the reference that your build uses, on the line that starts with
`proxy image:`.

A company that cannot pull from Docker Hub copies the image to its own registry and sets
`proxy_image`. The two ways are the same as for the git gateway image, and
[Mirroring the Gateway Image](git-keys.md#mirroring-the-gateway-image) has the steps:

- **Keep the digest, and name the repository with no tag.** Copy the whole multi platform
  image with `crane copy` or `skopeo copy --all --preserve-digests`, to the tag of your
  ccodolo version. ccodolo adds its own version as the tag and checks the digest that it
  was built with, so a copy that differs is refused. Do not use `docker pull`,
  `docker tag` and `docker push` for this: they do not keep the digest.
- **Give a tag or a digest of your own.** ccodolo uses exactly that, cannot check its
  contents, and says so at each launch. The image needs the label `ccodolo.interface`.

A build that has no digest, such as one from `go install`, pulls the version tag and says
once that it did not check. A build from a checkout never pulls. See
[Install](install.md#sidecar-images).

## Keys

| Key | Meaning |
|-----|---------|
| `enabled` | Only `false` is useful. It turns a global `[network]` off for one project. |
| `unknown` | `deny`, `judge` or `allow`. **This turns `[network]` on.** There is no default. |
| `allow` | Web traffic, which the proxy inspects. Entries are in the next section. |
| `tcp` | Raw connections, which nothing inspects. Each is `host:port`. |
| `deny` | Takes what `allow` takes, and an IPv4 address too. It always wins. |
| `allow_runtime_socket` | Default `false`. Lets the agent container mount a container runtime socket, which is a way round every limit. |
| `purpose` | What the session is for, in one or two sentences. Needed with `judge`. It cannot hold a newline. |
| `proxy_image` | Where to get the proxy image, for example an internal mirror. An image reference with an optional tag or digest. It cannot have a space or start with `-`. |
| `[network.credentials]` | A variable name and the hosts its real value goes to. See below. |
| `[network.judge]` | `url` of your judge, and `threshold`. See below. |

## Entries of allow and deny

An entry is one of these, in any case. ccodolo compares host names in lower case, with no
trailing dot, and international names in their ASCII form.

| Entry | Meaning |
|-------|---------|
| `docs.example.com` | That host, on ports 443 and 80 |
| `api.example.com:8443` | That host, on that port only, as HTTPS |
| `*.example.com` | Any host below `example.com`, at any depth. It does not match `example.com` itself. |
| `@github` | A preset: a list of hosts that ccodolo keeps |

ccodolo refuses:

- an IP address, and a name that a resolver reads as one. That is one to four parts that are
  each a number, in decimal, octal (a leading 0) or hex (`0x` and hex digits), such as `127.1`,
  `2130706433`, `0x7f.1` and `017700000001`. A name whose last part is all digits is refused too.
  A real name with a part that starts with `0x`, such as `api.0x.org`, is accepted. The proxy cannot inspect HTTPS to an address, because the connection has
  no server name. The message points to `tcp`.
- a scheme, a path, a query or a user name. An entry is a host, not a URL.
- `*` alone, a wildcard that is not the first part, and a wildcard on a public suffix,
  such as `*.com` or `*.co.uk`.
- a wildcard on a domain where anyone can publish under a shared name, such as
  `*.amazonaws.com`, `*.cloudfront.net` or `*.github.io`, and on any name below one.
  List the exact hosts instead. This is a short list that ccodolo keeps, on top of the
  public suffix list, and it is not complete. An exact host on one of them is accepted.
- a preset that does not exist.

An error repeats an entry only when it looks like a host name, a host and port, a wildcard
or a preset name. Anything else is described and not quoted, in case you pasted a secret into
it. The message still says what is wrong, such as "leave off the path".

`deny` takes the same entries. It takes an IPv4 address too, so a project can remove a
global `tcp` entry that has no name. An entry with no port in `deny` is for every port.
An entry with a port is for that port only.

## Entries of tcp

A `tcp` entry is an exact host name or IPv4 address, and a port. Some internal services have
no name. Nothing sent over a `tcp` connection is inspected or checked.

```toml
[network]
unknown = "deny"
tcp = ["primary.db.example.com:5432", "10.20.0.15:5432"]
```

ccodolo refuses:

- no port.
- ports 22 and 53. They would go round the git gateway and the DNS of the proxy. A git
  server with only an IP address goes in [`[[git.hosts]]`](git-keys.md).
- ports 80 and 443 for a name, because `allow` inspects those. They are accepted for an IP
  address, and are not inspected.
- an IP address that is loopback, link local, multicast, unspecified or the address of a
  cloud metadata service, and an IPv6 address or a range. Those are not supported yet.
- a wildcard, a preset, or an entry that is also in `allow`.

A web host in `tcp` works, but nothing about it is checked. Put web hosts in `allow`.

### How a tcp Connection Gets There

Every name in the agent's DNS has the proxy's address, so two databases on port 5432 would look the same. So each
name in `tcp` gets its own loopback address in the agent container (`127.0.1.1`, `127.0.1.2` and so on), and an IP address
is added to the loopback interface as it is. A small program, `ccodolo-agent forward`, listens there and tells
the proxy which entry the connection is for, by its number in the list. The proxy connects to that entry's host. It
takes a number and never an address, so the agent can reach only what is listed.

- **A `tcp` connection is not inspected.** Nothing is read, swapped or judged. The log has the host, the port, the
  bytes each way and the time.
- **A name in `tcp` must not lead to this machine, the link local range or a cloud metadata address.** The proxy
  looks the name up, and refuses the connection if any of its addresses is one of those. An IP address that you list
  is your word, and is not checked.
- **A program in the container that listens on every address cannot use the same port as a `tcp` entry.** The
  forwarder could not listen there, and the session would not start.
- **A change to `tcp` needs a new session.** A change to `allow` or `deny` does not.
- A name cannot be in both `allow` and `tcp`: its web traffic would go to the loopback address, not to the proxy.

## Presets

A preset is a name that starts with `@`. Each one holds only what a clone, a fetch or an
install needs. A host where anyone can publish for free under a shared name is not in one.
For example, `gist.github.com` is not in `@github`, and neither are the
`githubusercontent.com` hosts that serve release assets and raw files.

| Preset | Hosts |
|--------|-------|
| `@github` | `api.github.com`, `codeload.github.com`, `github.com` |
| `@gitlab` | `gitlab.com` |
| `@bitbucket` | `api.bitbucket.org`, `bitbucket.org` |
| `@npm` | `registry.npmjs.org` |
| `@pypi` | `files.pythonhosted.org`, `pypi.org` |
| `@go` | `proxy.golang.org`, `sum.golang.org` |
| `@crates` | `index.crates.io`, `static.crates.io` |
| `@debian` | `deb.debian.org` |

How each host was found is in `internal/netpolicy/presets.go`. Most were seen by running a
clone or an install on 27 December 2026. A few come from the vendor's own documentation, and
the comment says which. A project that needs another host adds it to `allow`.

## Credentials

`[network.credentials]` names variables that the agent should get as placeholders. The
proxy would swap in the real value, and only at the hosts you list.

```toml
[network]
unknown = "deny"
allow = ["@github"]

[network.credentials]
GH_TOKEN = ["github.com", "api.github.com"]
```

The value comes from [`[secrets]`](secrets.md), or from the environment of the shell that
runs ccodolo when no secret has that name. ccodolo stops with a message when:

- the same name is in `passthrough_vars` or `[environment]`. One asks for the real value in
  the container and the other for a placeholder. The message names both files, and says to
  remove one. It is checked after the merge, so a global `passthrough_vars` entry counts.
- a host is not covered by `allow`, by a preset, or by the hosts of the agent and of the
  servers in `mcp`. A host that `deny` removes is not covered.
- a host is a wildcard, a preset, an IP address or has a port.
- a name starts with `AWS_`. AWS keys sign each request and are not sent as they are, so a
  placeholder cannot stand in for one.
- a name has no hosts.

The check that each value is set and not empty needs the secrets, which ccodolo fetches
after the build. It is written and tested, and the launch that starts the proxy will call
it. Its message holds names and never values.

A project's hosts for a name replace the global ones. A project removes a global credential
with an empty list, as `push = []` removes the repositories of a git host:

```toml
# ~/.ccodolo/ccodolo.toml
[network]
unknown = "deny"
allow = ["@github"]

[network.credentials]
GH_TOKEN = ["github.com"]

# ~/.ccodolo/projects/website/ccodolo.toml
[network.credentials]
GH_TOKEN = []
```

An empty list in the global file, or in a project when the global file has no credential of
that name, stops ccodolo with a message. `dump` shows the removal as a comment. An error
never shows a credential name that is not a valid variable name, in case it is a pasted token.

## The Judge

`unknown = "judge"` sends each unknown request to an endpoint that you run. It needs a
`purpose` and a `url`:

```toml
[network]
unknown = "judge"
purpose = "Triage and refine tickets."
allow = ["@github"]

[network.judge]
url = "http://host.docker.internal:8000"
threshold = 0.9
```

`threshold` is over 0 and up to 1. The default is 0.9. The `url` must be an `http` or
`https` URL with a host, and no user name, password, query or fragment, because a key can be in
any of them. A key for the judge will come from `[secrets]`, by name, in a later release. An
error never shows the URL, and `ccodolo dump` prints a marker in its place when it has one of
those parts. The judge is not built.

## How a Request Is Decided

The decision service checks each request in this order. The first check that decides ends
it. A request that no check names is refused.

1. **The request must be readable.** The URL, the `Host` header, the TLS server name and the
   tunnel target must all name the same host and port. If they differ, the request is refused.
   Otherwise an agent could name an allowed host and reach another one on the same CDN. A host
   with a user part, a space, a percent escape or a character that is not ASCII is refused. So is
   a port of 0, over 65535 or with a sign. Write an international name in its ASCII form, such
   as `xn--bcher-kva.example`. Case and one trailing dot do not matter.
2. **Port and protocol.** Port 443 is allowed. A request that is not TLS is plain HTTP, and
   is allowed for `GET` and `HEAD` only, on any port, with no credential header (`Authorization`,
   `Cookie`, or any header whose name has `auth`, `token`, `key`, `secret` or the like) and no body.
   Plain HTTP to port 443 is refused, and port 80 is held to the same rule with TLS. Port 22 is
   refused. Another port passes
   only when an `allow` entry names it, such as `api.example.com:8443`. `unknown = "allow"` never
   lets another port through.
3. **An IP address instead of a name.** Refused, in every form that a resolver reads as an
   address: `127.1`, `2130706433`, `[::1]`, `[::ffff:127.0.0.1]`. Use `tcp` for those.
4. **DNS over HTTPS.** Refused by content type, by a `/dns-query` path and by a list of well
   known servers. This comes before `allow`, so listing one does not help.
5. **`deny`.**
6. **Git over HTTPS.** See below.
7. **A large body.** See below.
8. **`allow`**, the hosts of the agent and the hosts of `mcp` servers.
9. **`unknown`.** `deny` refuses. `allow` lets the request through on ports 443 and 80.
   `judge` goes on to the judge, which is not built, so for now it refuses with the code
   `judge_unavailable` and never allows.

The secret checks, the bad site lists, the budgets and the judge are not built, and nothing swaps
a credential yet. The method does not decide anything: a `GET` with a token in its URL leaks as
well as a `POST`. A redirect is a new request to a new host, and is decided again.

### Large Bodies

The proxy shows the decision service only the first 8 MiB of a request body. A body of 8 MiB or more
was probably cut, and the part after the cut was not checked. To a host that is not in `allow` it is
refused, even with `unknown = "allow"`. To a host in `allow` it should pass, and the log should say it was
not fully checked, because a Git push or an upload needs that. **That is not so yet:** the iron-proxy that
this version runs cuts the body there and does not send the rest, so the server would get a shorter body and
say nothing. So it is refused too, with the code `body_too_large`, until iron-proxy sends the rest.

### Git over HTTPS

When `[git]` lists a host, its repository rules apply to Git over HTTPS as well as to SSH.
They apply before `allow`, so a preset such as `@github` does not go round them. A listed
repository passes this check, and the request then goes on to `allow` and `unknown` like any
other. These rules do not allow a host.

| Request | Needs |
|---------|-------|
| `info/refs?service=git-upload-pack`, `POST .../git-upload-pack` | Fetch |
| `info/refs?service=git-receive-pack`, `POST .../git-receive-pack` | Push |
| `.../info/lfs/...` | Fetch. Push for an upload, for any other method than `GET` and `HEAD`, and when the body cannot be read. |
| GitLab's `.../gitlab-lfs/objects/...` | `PUT` is a push, `GET` and `HEAD` are a fetch |
| `info/refs` with no service, `HEAD`, `objects/...` | Fetch over plain HTTP, for a listed repository only |

With `public = true`, an unlisted repository can be fetched when the request carries no credential.
The forge then refuses a private one itself. A fetch of an unlisted repository over plain HTTP is
refused, public or not.

A path that looks like Git but cannot be read exactly is refused: extra parts after `info/refs`,
a dot segment, an empty segment, a percent escape or a backslash. This applies only to a path that has a Git marker once it is decoded, so the GitLab API and website pages such as `/o/r/tree/HEAD` are not affected. An LFS batch counts as a download only when its body says exactly `"operation":"download"` once.

LFS object transfers that a forge sends to a separate storage host with a signed URL, as the LFS
protocol allows, have no repository in their path, so nothing can check them by repository. Only the
batch call on the forge's own host is checked. GitLab and Gitea keep objects on the forge's host, and
those are checked. I could not confirm where GitHub and Bitbucket send them.

**This covers Git only.** The website and the API of the forge can also read and change a
repository, and the proxy does not look at them. The limits of the token apply there. How a host
in `[[git.hosts]]` is found for HTTPS is in [Git Keys](git-keys.md#git-over-https).

### What a Refusal Looks Like

The agent gets a 403 with `Content-Type: text/plain` and the header `X-Ccodolo-Denied` set to a
code. The text says why, and what to do next when that would help:

```text
ccodolo: example.com is not allowed for this project. Do not try another route.
Ask the user to run: ccodolo net allow --project triage example.com
```

The second line is there only when adding the host to `allow` would let the request pass. It is
not there for a `deny` rule, an IP address, DNS over HTTPS, a port that is never allowed, a Git
repository or a body that was cut. The text never repeats anything from the request except the
host name that was checked.

| Code | Why |
|------|-----|
| `not_allowed` | No rule names the host, and `unknown` is `deny` |
| `judge_unavailable` | No rule names the host, and `unknown` is `judge`, which is not built |
| `denied` | An entry of `deny` names it |
| `bad_request`, `host_mismatch` | The request could not be read, or names more than one host |
| `port`, `plain_http` | Port 22, or plain HTTP with more than a bare `GET` or `HEAD`, or to port 443 |
| `ip_address`, `dns_over_https` | An address, or DNS over HTTPS |
| `git_repository`, `git_request` | A repository that `[git]` does not list, or a Git request that cannot be read |
| `body_cut` | A body that may have been cut, to a host not in `allow` |
| `private_address` | A name that leads to the address of a private web host that is listed in `allow` with its port, under another name |
| `body_too_large` | A request to a host in `allow` whose body is 8 MiB or more, while the proxy it runs on would cut it short without saying so |
| `lookup_failed` | The proxy had to look the name up, because a private host is listed, and could not. This is DNS and not policy. |
| `internal_error`, `timeout`, `no_decision` | The service failed, took more than 20 seconds, or no check decided. These are refusals. |

The decision service tags an allowed request with `allowed` or `unknown_allowed`, and a refusal with its code.

## The Hosts of the Agent

Always allowed, because you already named them: the hosts that the agent needs for its
own provider, and the hosts of the remote servers listed in `mcp`. Only Claude Code has
been watched in a real session. Its hosts for the model and the login are
`api.anthropic.com` and `platform.claude.com`. `mcp-proxy.anthropic.com` is added only when
`account_connectors` allows a connector.

Four other hosts that Claude Code contacts are refused. Three are not yet decided
(`downloads.claude.ai`, `raw.githubusercontent.com`, `registry.npmjs.org`) and one is telemetry
that is never allowed. They are refused whatever `unknown` is, and `internal/agent/agent.go`
records them. For an undecided host, your own `allow` stands: with `@npm`, `registry.npmjs.org`
is allowed. A telemetry host that you list in `allow` stays denied, and ccodolo prints a
warning. `mcp-proxy.anthropic.com` is refused the same way when no connector is allowed. The other five
agents have not been watched, so ccodolo allows nothing for them and prints a warning.
Add their hosts to `allow` until that is done.

## Merging Global and Project Config

| Key | Strategy |
|-----|----------|
| `unknown`, `purpose`, `proxy_image`, `allow_runtime_socket`, `enabled` | Project overrides global |
| `allow`, `tcp`, `deny` | Union. `deny` always wins. |
| `credentials` | By name. The project's hosts replace the global ones. |
| `url`, `threshold` (in `[network.judge]`) | Project overrides global, each on its own |

Nothing in the repository is read for this. A repository cannot widen its own sandbox.

`deny` always wins. It removes a matching entry of `allow` or `tcp`, a member of a preset,
and a host that the agent or a server in `mcp` needs. When it removes one of the last two,
ccodolo prints a warning that names the host, because the agent will probably not work.
A project can deny what the global file allows, and the other way round. One file cannot
list the same entry in `allow` and `deny`, or an entry in `tcp` that its own `deny` removes.
ccodolo checks each file on its own for that, because merging would hide it.

## Seeing Where a Value Came From

`ccodolo dump --project <name>` prints the merged config. Each `[network]` value and each
entry of `allow`, `tcp` and `deny` says which file it came from, and shows the global
value that a project replaced. An entry that both files list shows as `global`.

## Private Web Hosts

The proxy refuses every private address: your local network, this machine, link local, carrier NAT, multicast and
reserved ranges, and the unique local range for IPv6. A name that resolves to one is refused, whatever the name is.
That stops the agent from reaching your network through a name that you did not list.

To reach a private web host, write its **port** in `allow`:

```toml
[network]
unknown = "deny"
allow = ["git.corp.example:443"]
```

- A name in `allow` with no port that resolves to a private address gives a warning at launch, and cannot be reached.
  Add its port.
- The proxy looks the name up when it starts, and opens that address for the name. A second name that leads to the same
  address is refused with the code `private_address`.
- A name that gives a different answer on each lookup could still reach that one host, by another name, when `unknown`
  is not `deny`. It cannot reach any other private address.
- A private host that you add to `allow` after the session has started needs a new session.
- A private host with a raw connection, such as a database, goes in `tcp` instead.

## Other Ports

`api.example.com:8443` passes inspected HTTPS on that port. The proxy keeps the port: it connects to 8443 and not to 443.
Plain HTTP on another port is not passed. A published port (`ports`) is for traffic coming in to the agent. It grants
nothing going out, and a port that the proxy uses itself is refused.

## Limits

iron-proxy has no setting for how many connections or requests it handles, or for the size of a header. So the proxy
sidecar allows 64 connections at once on its web listeners. Another connection waits two seconds and is then closed.
A connection that sends nothing in 15 seconds is closed. The container has a memory limit. A request body over 8 MiB is
refused to a host that is not in `allow`. To a host in `allow` it is refused too, with the code `body_too_large`,
because the proxy this version runs would otherwise cut it short and say nothing. That will change when iron-proxy
sends the rest. A reply may take up to ten minutes to start.

One `npm install` of 160 packages used at most 15 connections and 422 requests. The 64 is a first guess from that one
measurement. Pip, cargo and a git clone have not been measured.

## What Was Tested

The proxy sidecar program ran against the real iron-proxy, on Linux, with Go test servers. That covers HTTP/1.1, HTTP/2,
WebSocket, redirects, server sent events, a slow reply, large uploads, DNS, the private ranges, a private host and
another name for it, raw TCP to two hosts on one port, a published port, a reload, and a decision service that
refuses, hangs, fails or is killed. A real `npm install` worked through it.

Not tested: a container, a launch from ccodolo, ports 53, 80 and 443 as a user that is not root in any runtime, Apple's
runtime, IPv6, and any agent other than a Go test client. Nothing here limits the agent today.

## Not in This Version

The launch, the credential swap, the bad site lists, the budgets and the judge are not built. A launch with `[network]` on
stops until they are.
