# Security

ccodolo is a sandbox for an agent you chose to run with the permission
prompts off. This page is the threat model: what the sandbox is for, what it
is not for, and the rules the code keeps so it stays that way.

The short version: the container keeps the agent away from your machine. It
does not keep anything in the container away from the agent.

## What It Protects

- **The rest of your machine.** The container gets the working directory you
  launched from, the parts of the project directory under `~/.ccodolo` that
  the session needs (the agent's config, `common/` and the shell history),
  and the `[[volumes]]` you list. Nothing else from the host is mounted.
- **Your environment.** Host environment variables are not forwarded. A
  variable gets in only when you name it in `passthrough_vars`, set it in
  `[environment]`, or fetch it with `[secrets]`.
- **Other projects.** Each project has its own agent config, logins and shell
  history. One project does not see another's.
- **Git's own hooks and config.** `.git/hooks` and `.git/config` are read
  only, because git on your host runs commands from them: see
  [What the Agent Can Leave Behind](git-safety.md).
- **Your account's integrations.** Account connectors are off until you turn
  them on: see [Account Connectors](account-connectors.md).
- **Your SSH key, with `[git]` on.** The agent container never holds it. A gateway
  in a container of its own does, and the agent holds a random token for the
  session that opens the gateway and signs nothing. The gateway lets the agent
  fetch and push only the repositories you list, and signs only commits and tags
  for your address. See [Git Keys](git-keys.md). This is new, and no launch has
  been run on a real forge, on Apple's runtime or on Windows yet.

## What It Does Not Protect

- **Anything you put in the container.** The agent can read every file you
  mount and every variable you pass. The next section has the detail.
- **The working directory.** It is mounted writable. That is the point. Your
  host can later run what the agent wrote there, through git, your editor or
  your CI service: see [What the Agent Can Leave Behind](git-safety.md).
- **Against a container escape.** The boundary is the container runtime's.
  [Container Hardening](#container-hardening) lists what ccodolo adds.
- **The network, unless `[network]` is on.** The container can reach anything your host can. `[git]` limits
  what your key can do, and not where the agent can connect: with `[network]` off,
  a key that someone gives the agent, or an SSH config that skips the gateway,
  still works, and the launch says so. The agent can also sign any commit that
  passes the gateway's checks, without asking you, and can turn signing off for a
  commit.
- **Against the agent ignoring its limits.** `mcp`, `plugins` and
  `account_connectors` shape what the agent loads. They are not a wall.

## What `[network]` Protects

`[network]` is experimental. It works on Docker and on Apple's runtime. The checks that need a real runtime have each
passed in a person's run, and a person has worked with a real agent on both in a few sessions. [Network
Controls](network.md#what-was-tested) lists what was tested.

What it protects, when the launch works:

- **Where the agent connects.** The agent's container is on an internal Docker network that has the host off it
  (`gateway_mode_ipv4` and `gateway_mode_ipv6` both `isolated`, which needs Docker 28.0). Its only routes are the proxy
  sidecar, the git gateway if `[git]` is on, and the holder if a `tcp` entry is. The proxy refuses a host that no rule
  names, with `unknown = "deny"`.
- **It checks itself.** The launch reads the network back from Docker and stops if it is not internal and isolated.
  `ccodolo-agent hold` then proves it from inside before any agent code runs: a direct connection to a public address
  fails, a connection to the network's first address fails, and a request through DNS and the proxy gets the decision
  service's refusal. If any one is wrong the container ends. No step falls back to the open network.
- **The real value of a fetched secret.** Every variable that `[secrets]` fetches reaches the agent as a replacement token, and so does a name in
  `[network.credentials]` whose value came from your shell. The real value goes to the proxy on standard input, and iron-proxy reads it from its own environment. It
  is not in the agent's environment, in `inspect`, in the image, in the proxy's log, in a refusal or in any file. For a name in `[network.credentials]` the proxy swaps the token for the real value
  at the hosts you list, over TLS, in a header, and refuses the token anywhere else, and a key that is not yours at those hosts. For any other secret it swaps at the hosts that you
  listed in `allow` and at the agent's own hosts when it has a list of them (not the connector host, a host that a credential owns, or `mcp` servers, unless you listed them), over TLS, in a header, and refuses the token anywhere else. The price is that a secret that the agent uses for
  anything but a header sent to one of those hosts stops working: [What Stops Working](network.md#what-stops-working).
  The AWS key pair is the one exception to the swap: the proxy signs requests to AWS with it, and the container has placeholders. See [AWS Keys](network.md#aws-keys) for the limits.
- **The CA's key.** It goes to the proxy on standard input and is wiped. No container has `sidecar/ca/` as a mount, and
  the agent gets the certificate only.
- **The agent never holds `NET_ADMIN`.** A container that has it runs once, to add the listed IP addresses, and exits.

What it does not protect:

- **The connector lookup and image builds are on the open network.** The agent is not running in either, but a build
  step that you wrote can reach anything the builder can.
- **A runtime socket.** A volume that mounts the Docker socket gives the agent a container with no limits. `[network]`
  refuses one that it knows, unless `allow_runtime_socket = true`, and a socket under a name it does not know is not found.
- **A `tcp` entry is not inspected.** Only the listed host and port can be reached, and nothing sent there is read.
- **A wrong judge will allow some leaks.** With `unknown = "judge"`, a model that you run decides whether each request to an unknown host fits the focus. It guesses, the agent writes the
  request and can write text meant to persuade it, and one small model has been measured once, on two small sets. ccodolo builds the question so that the agent's text cannot start a line of its own, caps every part, and refuses
  without asking what is longer than the judge is shown, and the judge can only allow what every earlier check passed. It cannot undo a refusal. A remote judge sees the URLs and bodies that it is
  asked about. The judge's own key goes to the proxy sidecar only, never to the agent. See [The Judge](network.md#the-judge).
- **A host in `allow` can receive anything.** The limit is where, not what. A host that no rule names, with `unknown = "judge"` or `"allow"`,
  has a budget on the text the agent writes (see [Budgets for Unknown Hosts](network.md#budgets-for-unknown-hosts)). The budget is a ceiling and not a detector, its
  sizes are provisional, and it never applies to a host in `allow` or `tcp`.
- **Apple's runtime is weaker.** A launch there stops until the checks have run on a Mac. When it works, the limit is
  weaker than Docker's: see [Apple's Runtime and `[network]`](#apples-runtime-and-network).
- **Values you pass through.** A value in `passthrough_vars` or `[environment]` is the real one, and the agent holds it, as it does without `[network]`. The proxy does not look
  for it, so nothing stops the agent sending it to a host that the policy lets through. A value that you fetch with `[secrets]` is not in this group when `[network]` is on, but one that
  you put in `passthrough_vars` for a tool that signs requests with temporary AWS credentials (a session token cannot be held), or a program that needs it as it is, is. A session that signed in through a browser holds a
  token that the proxy cannot pin to a host, so the provider stays a way out unless you give the agent an API key and list it in
  `[network.credentials]`. A server that echoes a request's headers back hands a swapped credential to the agent, because the proxy
  reads requests and not responses. See [Credentials](network.md#credentials) for the list of what is not covered.
- **The proxy can stop.** The session then goes on with no web access. Nothing restarts it.
- **Docker itself.** An older server, or one that does not make the network that it was asked for, is caught by the
  version check, the read back and the proof. A flaw in the isolation of a Docker server is not.

## Apple's Runtime and [network]

On Docker, the agent's network leaves the host off it. Apple's runtime has no way to do that: a network made with
`--internal` still gives the Mac an address, and an agent could use any service that listens on it.

So ccodolo closes it from inside the agent's own VM. The container starts as root, with only four capabilities, and a
script removes every route except one for each sidecar and turns IPv6 off. Then it becomes `coder` with no
capabilities and no new privileges, and starts the agent. If any step fails, the container stops.

What this means:

- **It is weaker than Docker's limit.** The rule lives in the agent's own VM. An agent that became root there with
  the right to change routes could undo it. On Docker, the rule is in the host's network, which the agent cannot touch.
- **Every command that ccodolo starts in the container ends as `coder` with nothing.** The runtime's `exec` is root unless
  told otherwise, and a process that it starts is not a child of PID 1, so it would keep the container's capabilities and
  have no new privileges. So every `exec` is root for a moment, through a root owned script in the image that gives it the
  same drop as the agent, and then `coder`. One function builds every `exec`, and a test fails if one is built anywhere
  else. A root process with four capabilities exists for each `exec` until it has dropped them.
  `scripts/verify.sh apple` reads the capability sets of each kind of `exec`.
- **A `tcp` entry cannot list the Mac's address, or an address in the subnets that the runtime chose.** The launch stops
  and says so.
- **Two programs hold one capability each, to open a port below 1024.** The runtime has no setting that lets a user
  that is not root do it. The proxy holds `NET_BIND_SERVICE` for ports 53, 80 and 443, in its own container. With a
  `tcp` entry on a port below 1024, the forwarder of the entries holds it in the agent's container, and the agent and
  every `exec` do not. Neither can do more with it than listen.
- **A person has run the checks on a Mac, and no check failed.** `scripts/verify.sh apple` starts three sessions the way
  a launch does. Some checks did not run there, and nobody has checked UDP from the agent to the Mac on a Mac with
  its firewall off: see [Testing](development/testing.md#the-apple-runtime-checklist).
- **The lock refuses variables that change how a program starts.** `LD_PRELOAD` and the like, in `[environment]`,
  `passthrough_vars` or `[secrets]`, stop the launch, because a value of one could change what runs as root.

## Container Hardening

Every container starts with these. You can change the CPU and memory limits,
and nothing else.

| | Docker | Apple runtime |
|---|---|---|
| All Linux capabilities dropped (`--cap-drop ALL`) | Yes | Yes |
| No new privileges, so setuid programs gain nothing | Yes | No such option |
| Process and thread limit | 4096 | No such option |
| CPU limit ([`cpus`](configuration.md#container-cpu)) | 2 cores | 2 cores |
| Memory limit ([`memory`](configuration.md#container-memory)) | None unless set | 4 GB |

The agent runs as `coder`, not root. It holds no capabilities to begin with,
so the first two rows close the ways to gain some. One effect: `sudo` does not
work in a running container, even if a build step sets it up. Install what you
need in [build steps](image-builds.md#custom-build-steps).

The Apple runtime gives each container its own VM. A fork bomb there ends the
session, not your Mac. On macOS and Windows, Docker also runs in a VM, but all
your containers share it.

The Docker column is tested on Linux. The Apple column comes from the
documentation and source of its CLI, and is untested.

### The Oldest Apple CLI

With the Apple runtime, ccodolo refuses to launch when the `container` CLI is
older than 1.2.0. That release fixed three faults in parts of the CLI that
ccodolo uses:

- **Environment variables**
  ([CVE-2026-64786](https://github.com/apple/container/security/advisories/GHSA-xwgf-4rc5-p4m4)).
  An older CLI copies a host variable into the container when the image names
  it without a value. ccodolo starts the CLI with your whole environment, and
  with the values of `[secrets]`. The image that ccodolo builds names no
  variable that way, and it keeps nothing that a base image declares. With an
  older CLI, that would be the only thing between your environment and the
  container.
- **Published ports**
  ([CVE-2026-64773](https://github.com/apple/container/security/advisories/GHSA-wg28-286f-56v6)).
  An older CLI keeps, without limit, what a client sends to a published port
  before the container accepts the connection. [`ports`](configuration.md#ports)
  listens on localhost only, which narrows who can send it.
- **Image builds**
  ([CVE-2026-64777](https://github.com/apple/container/security/advisories/GHSA-2v2q-4q35-h585)).
  An older CLI can give a builder that was replaced or compromised a host file
  from outside the build context.

None of the three was tested against ccodolo. The minimum is there so that
ccodolo's own care is not the only layer.

The CLI has had `--cap-drop`, which every launch passes, since 0.12.0.

The check reads what `container --version` prints. It has unit tests, and has
not run on a Mac.

## What This Does and Does Not Protect

This applies to `[environment]`, `passthrough_vars` and `[secrets]` alike.
All three put values in the container's environment.

- Every process in the container can read them. That includes the agent,
  and anything the agent runs.
- On the host, anyone who can use the Docker socket can read them with
  `docker inspect`. With the Apple runtime, the same goes for anyone who
  can run `container inspect`.

So, without `[network]`, none of the three hides a value from the agent. (With [`[network]`](network.md#credentials) on, `[secrets]` is the exception: the agent gets a replacement
token for each variable, and the real value stays with the proxy. `passthrough_vars` and `[environment]` are as they were.) Give the container only
credentials you are willing to let the agent use, and prefer ones with a
narrow scope and a short life.

What differs is where else the value appears on the host:

| | In `ccodolo.toml` | In the runtime CLI's arguments (visible in `ps`) |
|---|---|---|
| `[environment]` | Yes | Yes |
| `passthrough_vars` | No | No |
| `[secrets]` | No | No |

A value from `passthrough_vars` or `[secrets]` is passed to the runtime CLI
in its environment, not in its arguments, and is never written to a file.

That is what ccodolo does. An agent can still write its own environment to
its config directory, which is on the host. Codex does so by default: its
shell snapshot holds every variable with its value while a session runs.
ccodolo starts Codex with the snapshot off, and `scripts/verify.sh agents`
checks that no snapshot is written. The other agents were not checked for
files they delete again before they exit.

The `mcp`, `plugins` and `account_connectors` settings are not a security
boundary either. The agent runs with a shell, so it can start another copy of
itself without the limits. This holds for a list of connectors too: Claude
Code's allowlist sits in a read only managed file, but it limits only Claude
Code, and the agent can run anything else the container has. Access control
belongs in the credentials and volumes you give the container.

## What ccodolo Does Not Trust

The repository you point it at. Its files are input, and some of that input
is written by people who are not you.

- A repository cannot widen a limit. Claude Code's allowlist is a managed
  file because a repository's `.claude/settings.json` can widen one passed in
  `--settings`. Codex gets its limits as arguments because a trusted
  repository's config layers over the project's.
- A name read from a repository file is quoted, or passed as one token,
  before it reaches an argument.
- A file that ccodolo and the agent could read differently stops the launch,
  and the error names the file without quoting it.
- When ccodolo asks git about a repository, git runs no program the
  repository configures.

The mechanisms are in
[MCP Servers, Plugins and Account Connectors](development/extensions.md).

## Rules the Code Keeps

These are for anyone changing ccodolo, person or agent. Breaking one is a
security bug, not a style issue.

- **Names, never values.** `Plan`, `Apply` and `runArgs` are given variable
  names. A secret's value reaches the container one way only, through the
  environment of the runtime CLI. Do not `os.Setenv` it, write it to a file,
  put it in argv, or print it in an error.
- **Nothing secret in messages.** Keep literals that may hold a secret out of
  error, notice and warning text. From a credentials file, read only what
  the check needs, and pass no value or parser message on.
- **A failed fetch stops the launch.** The container never starts with some
  of its secrets missing.
- **The key and the session token travel on standard input or by name.** The key
  goes to the gateway on the standard input of `exec -i <gateway> ccodolo-git-gateway load`,
  built from byte slices that are cleared afterwards, and is in no argument, file,
  environment or error. The token goes to the gateway the same way, and to the
  agent as a bare `-e NAME` with the value in the environment of the runtime CLI,
  as `[secrets]` do. A test records every runtime call and looks for both.
- **The values of every secret that `[secrets]` fetched, credential or not, travel on standard input, in the same document as the CA key.** The document is built from byte slices that
  are cleared afterwards, with each value in base64, and a value is in no argument, file, environment, error or log. The agent gets a replacement token for each, and never the
  real value, with or without a host list; the values of `passthrough_vars` do not go to the proxy at all. A function that is
  not the one that builds the document gets names, never values. The proxy gives iron-proxy a value in its environment, as
  `CCODOLO_CRED_<n>` and not under your name. A process of the same user inside the proxy container can read that environment,
  and the container holds only `ccodolo-proxy` and `iron-proxy`. Core dumps are off for both, and `ccodolo-proxy` is not dumpable. A test records every runtime call and looks for each value.
- **The CA key and the proxy's settings travel on standard input.** The key goes to the proxy on the standard input of
  `exec -i <proxy> ccodolo-proxy load`, in a document built from byte slices that are cleared afterwards, and is in no
  argument, file, environment or error. A test records every runtime call and looks for it.
- **The judge's key travels the same way, and the question is built from the agent's text with care.** The key is named in
  `[network.judge] key`, is read from `[secrets]` or the shell, is taken out of what the agent receives, and goes to the proxy in the load
  document. It is sent only in the `Authorization` header to the judge, and is in no argument, file, log or error. The question goes through
  `netpolicy.BuildJudgeState` and nothing else: every line break, control character and backslash of the agent's text is an escape, every part has a cap, a
  longer request is refused and never cut, and the judge is asked only about a request that every earlier check passed. A test builds the question from text that claims to be the
  focus, text that claims the request has ended and text that copies the marker.
- **A session never starts without its sidecar.** A failure after the session
  network exists, and Ctrl+C, stop the gateway and remove the network. The sidecar
  also stops when the agent container's connection to it closes. The agent never
  falls back to a direct SSH connection. The sidecar's directory,
  `~/.ccodolo/projects/<project>/sidecar/`, is never mounted into the agent: the
  launch refuses a volume that contains it, is inside it, or links to it.
  Its `cache/` directory, which holds only copies of the bad site and repository lists, is mounted into the proxy (writable) and the gateway (read only) when `blocklists` is set, and into nothing else. A sidecar refuses a load whose list file has a path in its name or is not the version that was sent, and the host never sends a list URL with a user name, a query or a fragment, so a key is not in one.
  The same holds with `[network]`: a failure after the first of its two networks exists, and Ctrl+C, remove the proxy, the
  gateway, the holder and both networks, and the agent never falls back to the open network. A launch whose agent
  cannot prove its network ends the container before the agent starts.
- **The log is text that the agent chose.** What the proxy and the git gateway write holds a host, a method and a
  path from the agent, and is read in a terminal. Every line is redacted (known secrets, every query value, the path of a
  host that is not in `allow`) and stripped of escape sequences and control characters before it is written,
  and again by `net log`, `net status` and the dashboard. A new field of text goes through `logline.Line.Sanitize`.
  Each sidecar gets only its own session's log directory, and the agent never has any of it.
- **`net allow` and `net deny` never say that access is gone while it may not be.** After a deny, the command says
  how many open connections the proxy closed and how many it could not match to a host, which stay open until they end or
  the session restarts. It never prints a secret, and the policy goes to the proxy on standard input.
- **A secret cannot steer the runtime CLI.** Names that change how `docker`
  or `container` runs are refused: see
  [Secrets](secrets.md#some-names-are-not-allowed).
- **Repository files are never edited.**
- **Backups are exact copies.** A backup keeps any token the original file
  had, and ccodolo never deletes one.
- **The signed macOS 1Password build has exactly one entitlement,** and the
  library check that makes up for it fails closed. No second entitlement, no
  switch to skip the check. The reasons are in
  [Secrets Providers and the 1Password Build](development/secrets.md#the-one-entitlement).
