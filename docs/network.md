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
out the full list of rules for a launch. The tests cover that. They do not cover a
launch, a proxy, a certificate or a connection.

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

## Not in This Version

The proxy, the decision service, the certificate, the ports, the credential swap and the
judge are not built. A launch with `[network]` on stops until they are.
