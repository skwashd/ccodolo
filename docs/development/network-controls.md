# Network Controls and Git Keys

A design for limiting where a container can connect, and for letting an agent
push and sign with your SSH key without holding it.

**Status: both halves are built, and neither has been run in a real container.** A launch with `[git]` or `[network]` on starts the sidecars and the agent (see [The Launch](#the-launch)). With Apple's runtime a launch with `[network]` on still stops: see [Apple's Runtime](#apples-runtime). [What Was Checked](#what-was-checked) says what has
been tried.

## What the Spike Found

Run on 27 December 2026. Yes means that every check passed.

| Question | OrbStack, Docker 29.8 | Docker Engine 29.10, Linux | Apple `container` 1.8, macOS 27.3 |
|----------|-----|-----|-----|
| Is the sidecar the only route out? | Yes, with the `isolated` gateway mode | Yes, with the `isolated` gateway mode | Yes, once [the agent's routes are removed](#apples-runtime) |
| Can the sidecar publish `ports`? | Yes | Yes | Yes |
| Do streams and WebSockets work? | Yes | Yes | Yes |
| Do the common tools trust the certificate? | Yes, with variables | Yes for those tried | Yes, with variables |
| Does the sidecar stop when the agent does? | Yes | Yes | Yes |

The Linux run was in a cloud workspace with stand-in base images. It did not have
cargo, the AWS CLI or Terraform, and could not reach the Go module proxy.

It changed the design in four ways:

1. A plain internal network is not enough. See [The Network](#the-network).
2. ccodolo does not need to set `HTTPS_PROXY`. Every check that passed with it
   also passed with DNS alone.
3. Some tools need a variable to trust the certificate. See
   [Certificates](#certificates).
4. An agent's own hosts are not all needed. See
   [What an Agent Contacts](#what-an-agent-contacts).

### Still to Test

- Docker Desktop and Colima.
- IPv6. No run had a route to the internet or the host over it, so a block proved
  nothing. On Apple's runtime the agent had only a link-local address.
- Logging in and running a session with Codex, Copilot, OpenCode, Kiro and
  Antigravity. Claude Code passed on OrbStack. The first three start and reach the
  proxy with a fake key.
- A token refresh, for all six.
- Two sidecars at once. The spike had one.

If an agent cannot work through the proxy, setting `[network]` for that agent
stops the launch.

## What It Has to Support

- **Coding.** The hosts are known: a forge, package registries, perhaps a cloud
  account.
- **Research and triage.** The agent searches, reads docs and follows links.
  Nobody can list the hosts in advance.
- **Everything between the two.**

It must work on any Docker server, with no Docker Desktop features. All six
agents get the same treatment.

## The Shape

```mermaid
flowchart LR
  A[Agent container] -->|HTTP and HTTPS| P
  A -->|git over SSH, signing| G
  subgraph S[Proxy sidecar]
    P[iron-proxy] --> D[Decision service]
  end
  subgraph T[Git sidecar]
    G[Git gateway]
  end
  P --> I[Internet]
  G --> F[Your forge]
  D -.->|only when unsure| J[Your judge endpoint]
```

There are two sidecars. They are separate images, and each runs only when its own
section asks for it.

- **The proxy** belongs to `[network]`.
  [iron-proxy](https://github.com/paradigmxyz/iron-proxy) terminates TLS, swaps
  credentials and writes the audit log. It calls our decision service through its
  `grpc` transform for each request.
- **The git gateway** belongs to `[git]`. It is a small program of ours that handles
  SSH and signing. It has nothing from iron-proxy in it.

Keeping them apart means that someone who only wants signed commits does not pull a
proxy, and that your SSH key is never in the container that handles web traffic.

With `[network]`, the agent container is on an internal network. The sidecars are
its only routes out, so a program that tries to go round them gets nowhere.

### When They Run

**Off by default.** Without either section, a launch is what it is today: open
network access, no sidecar, no extra image to pull, no certificate and no change to
the project image.

| Config | Proxy | Git gateway | Network access |
|--------|-------|-------------|----------------|
| Neither section | No | No | Open |
| `[git]` | No | Yes | Open |
| `[network]` | Yes | No | Limited by the rules. SSH is refused. |
| Both | Yes | Yes | Limited by the rules |

`unknown` turns `[network]` on, and `key` turns `[git]` on. A section with only an
image in it turns nothing on, so a company can set its image sources once in the
global config without limiting every project. Any other setting without its switch,
such as `allow` without `unknown`, stops the launch, so nobody thinks they are
protected when they are not.

A switch in the global config applies to every project. A project can leave with
`enabled = false` in its own section.

### Where the Images Come From

Both images are on Docker Hub, for `linux/amd64` and `linux/arm64`, and each ccodolo
release uses its own version of them. Each has a key to get it from somewhere else,
such as an internal Artifactory:

```text
[network]
proxy_image = "artifactory.example.com/docker-remote/skwashd/ccodolo-proxy"

[git]
gateway_image = "artifactory.example.com/docker-remote/skwashd/ccodolo-git-gateway"
```

- **No tag or digest:** ccodolo adds the tag for its own version. A release checks
  the digest that it was built with, and a mirror that copies images keeps the
  digest, so this proves that it is the same image. A build with no digest, such
  as a `go install` build, uses the version tag and says once that it did not
  check. A build from a checkout, even from a clean tag, or a snapshot, is a
  development build: whatever the key names, it uses `ccodolo-git-gateway:dev` and `ccodolo-proxy:dev` from the local
  image store, never pulls, and names `scripts/build-sidecars.sh` when one is
  missing. The export step runs with no network and no capabilities, because the
  image is not one that ccodolo can check.
- **A tag or digest:** ccodolo uses exactly that. This is for an image that you
  rebuilt or scanned and signed again. ccodolo cannot check its contents, and says
  so at launch. A label on the image has to name an interface version that this
  ccodolo supports, or the launch stops.
- **A failed pull stops the launch.** ccodolo never falls back to Docker Hub when a
  key is set, and never starts without a sidecar that a section needs.
- **Registry logins** belong to the container runtime, through `docker login` or
  `container registry login`. ccodolo does not store them.

The project overrides the global config. A repository cannot set these, which
matters, because the sidecars hold the real credentials.

The programs that run in the agent container, such as `ccodolo-ssh-sign`, are taken
from the sidecar image when the project image is built, and only when a section is
on. So these keys cover them too. ccodolo runs the image once with
`run --rm --entrypoint /ccodolo-agent <image> export`, which works on both runtimes
and through the runtime's own registry login, and keeps the copy by image ID in
`~/.ccodolo/cache/sidecar/`. The copy is staged in the build context, so its contents
change the image tag. With both sections on it comes from the proxy image, and the
two images must have the same `ccodolo.interface` label. The image is not copied with
`COPY --from`, because that needs a builder that can see local images and does not use
the runtime's login. See [Sidecar Images and the Helper](../image-builds.md#sidecar-images-and-the-helper).

They do not cover the project images. Their base, `docker.io/library/debian`, is
fixed, and each tool has its own source image. See
[Pulling from an Internal Registry](../custom-tools.md#pulling-from-an-internal-registry).

Each release publishes its images before it builds the binaries, because the binaries carry the digests. The release job pushes each image under the version tag only when that tag does not exist yet, takes the digest of the multi platform index, attests it, and passes it to goreleaser. A second run of the same tag finds the images and uses their digests, and a version tag is never moved to a different digest. A check at the end runs the released binary (`ccodolo version` prints the image references) and compares its digests with the registry. Only a tag of the form `vX.Y.Z` publishes images, because ccodolo treats any other version as a development build. See [CI and Releases](ci.md#sidecar-images).

### The Network

Docker gives the host an address on every bridge, including an `--internal` one.
So the agent could reach any service that the host, or the VM that Docker runs in,
offers on all addresses. ccodolo creates the network with
`com.docker.network.bridge.gateway_mode_ipv4=isolated`, which leaves the host off
it, and the same for IPv6. On OrbStack and on Linux, that closed the gap.

That mode [came in Docker 28.0](https://docs.docker.com/engine/release-notes/28/).
On an older server, `[network]` stops the launch.

Names need no proxy settings. The proxy is the container's DNS server and
answers every name with its own address. With a holder, the agent has no `--dns` of its own,
because Docker refuses it with `--network container:<name>`. The holder has it, and a container that
joins another takes its `resolv.conf` from it (moby, `initializeNetworkingPaths`).

A port cannot be published from a container that is only on an internal Docker
network, so the proxy sidecar publishes `ports` and forwards them. With `[git]` alone,
the agent container publishes its own, as it does today.

**How the launch makes it.** `docker.Backend.StartNetwork` (task 11, Docker only) does these in order, and removes
everything it made on a failure and on Ctrl+C. Each flag, option and field is confirmed from Docker's own documentation, and
the URL is in a comment beside the builder (`internal/docker/net_argv.go`).

1. **The server's version.** `docker version --format '{{.Server.Version}}'` is the server's, and not the client's.
   Below 28.0, or a version that cannot be read, the launch stops with both versions named, before anything is made.
2. **The outside network, then the subnet.** The outside network is made first, because a network with no `--subnet` takes one from Docker's default
   address pools (a /16 of 172.17.0.0/12 in order, then /20 blocks of 192.168.0.0/16: [Subnet allocation](https://docs.docker.com/engine/network/#subnet-allocation)), and one that was chosen
   before it existed could be inside it. Then every network is read, one at a time (a network that is gone between the listing and the reading, "network X not found", is skipped, and any other error
   stops the launch), and the agent's subnet is a `/24` from 172.16.0.0/12, then 192.168.0.0/16, then 10.0.0.0/8, starting at a point that
   depends on the session id, that holds none of the IP addresses in `tcp` and overlaps no subnet that was read. Docker's refusal
   "Pool overlaps with other one on this address space" (another launch took it) chooses again, five times at most. A listed address inside the agent's own subnet would be a neighbour and not a host
   that the holder stands in for. `docker.ChooseInsideSubnet` is a pure function, with tests for an address in each
   private range.
3. **Two networks.** The outside one, `ccodolosc-net-<id>`, is an ordinary bridge, as it is with `[git]` alone. The inside
   one, `ccodolosc-net-<id>-in`, is `--internal --subnet <the /24> --ipv6=false` with `gateway_mode_ipv4` and `gateway_mode_ipv6` both
   `isolated`. `--ipv6=false` is there so that a server that turns IPv6 on for new bridge networks does not give it an IPv6 subnet. Both carry the labels that the stale network cleanup uses, so an old inside network goes with the others.
4. **The read back.** `docker network inspect` is read, and the launch stops unless the driver is `bridge`, `Internal` is
   true, `Options` has `gateway_mode_ipv4` as `isolated`, `EnableIPv6` is false, `gateway_mode_ipv6` is `isolated` if the server echoes it (it may not when IPv6 is off), and
   the one subnet is the one that was asked for. A network that is only internal is never accepted. Every message says what was asked for, what Docker made (every field read) and the
   difference. Two readings are not confirmed by any run: whether `gateway_mode_ipv6` is echoed, and what a server does about IPv6 by default. Their messages are written so one run says what to change.
5. **The proxy** runs on the outside network with `--user 65532:65532 --cap-drop ALL --security-opt no-new-privileges
   --read-only --pids-limit 4096 --memory <the proxy's memory>`, the tmpfs at `/run/ccodolo` with no size,
   `--sysctl net.ipv4.ip_unprivileged_port_start=0`, `--publish 127.0.0.1:<host>:<container>` for each of `ports`, and
   `sidecar/logs` as its only mount. `network connect --ip <second address>` joins it to the inside network, and its two
   addresses go into the `load` document as `inside_ip` and `outside_ip`. The address is given by hand because the first
   address is kept for the proof. The plan is one place, `insideAddresses`: .1 nothing, .2 the proxy, .3 the holder, .4 the gateway, .5 the agent when it has no holder. Docker gives the lowest free address to a container that is given none, so a container left to it could take another's place. When everything is up, the network is read back again,
   and the launch stops if a container holds the first address.
6. **The gateway**, with `[git]`, runs on the outside network, so it reaches the forge, and `network connect` joins it to the
   inside network, so the agent reaches it. It is on both. The agent's lifeline list names the proxy, the gateway and the
   holder, in that order, separated by spaces.
7. **The agent** has `--network <inside> --dns <the proxy's inside address>` and no `--publish`, and with a holder
   `--network container:<holder>` and none of those. `CCODOLO_NET_PROOF` is the first address.

**The proof.** `ccodolo-agent hold` (`internal/netproof`) runs three checks at once, each limited to 1.5 seconds, so the
proof takes under two: a direct connection to 1.1.1.1:443 and 8.8.8.8:443 fails, a connection to the first address on 22,
80, 443 and 2375 fails, and a `POST` with a body for `probe.ccodolo.invalid` (the name of the proxy's watchdog), by name
and so through DNS, gets a 403 with `X-Ccodolo-Denied`. The public targets come from the launch (`CCODOLO_NET_PROOF_TARGETS`, from `netproof.PublicTargets`), which leaves out every IP address of `tcp`, because the holder puts those on `lo` and a connection to one would work from inside. The variable's presence turns the proof on, a value that is not an
address fails it, and it runs in `ccodolo-startup`, before `session.sh` and so before the agent exists, in the first
process of the container, which replaces itself with the command only when the proof has passed. The host's read back
and the container's proof are separate on purpose: a failed connection alone proves little, because an address may just
be down.

**Other containers.** `docker.Lookup` and image builds stay on the open network, and the user docs say so (a test
checks that `lookupArgs` is unchanged). Nothing restarts the proxy if it stops, and nothing moves the agent to another
network: the session goes on with no web access. The dashboard has no way to show a stopped proxy yet. Task 14 reworks
the dashboard for `[network]`, and adds it.

iron-proxy waits 30 seconds for response headers by default. A slow model reply
can take longer, so ccodolo raises `upstream_response_header_timeout`. Ten minutes
worked in the spike. A test with the real binary shows the default cutting off a reply
that starts after 40 seconds (a 502 at 30 seconds), and ten minutes carrying one that
starts after 60.

#### What the Proxy Sidecar Runs

`ccodolo-proxy serve` is the entrypoint. `ccodolo-proxy load` sends it one JSON document
(`proxywire.LoadRequest`) on standard input, and `reload` sends a new policy
(`proxywire.ReloadRequest`). Both go to the same Unix socket design as the git gateway, and each
command refuses a document of the other kind.

| Port | On | What |
|------|----|------|
| 53, UDP | The inside address | iron-proxy's DNS. It answers every name with the inside address and forwards nothing. UDP only: iron-proxy has no TCP DNS listener. |
| 80 and 443 | The inside address | ccodolo-proxy's own listeners. They pass to iron-proxy, which listens only on loopback (7080 and 7443). |
| Each other port in `allow` | The inside address | The same, to iron-proxy's HTTPS listener. iron-proxy takes the upstream port from the `Host` header, so it connects to `host:8443` and not to 443. Tested. Plain HTTP on another port is not supported. |
| 7000 | The inside address | The lifeline (see [The Sidecars Are Targets](#the-sidecars-are-targets)). The first connection is held. Its source address is the agent's, and a published port goes there. |
| 7001 | The inside address | [Raw TCP](#raw-tcp), by entry number. |
| Each published port | The outside address (every address if none is given) | Passed to the same port of the agent. Refused if the proxy uses the port, and before the lifeline has come there is no agent address, so a connection is closed. |
| 9090, TCP | Loopback | iron-proxy's metrics. By default it would listen on every address, so the config sets this. |
| none | | The management API is off: no `management` block. |

A test lists the sockets of a real iron-proxy from `/proc` and finds exactly the DNS port, the
two loopback listeners and the metrics. The agent cannot reach loopback in another container.
The decision service is a Unix socket in a tmpfs that no other container has.

The program starts iron-proxy as a child with an environment that holds nothing but one `CCODOLO_CRED_<n>` for each credential,
and one argument,
`-config`. If the child stops, the sidecar stops. Every five seconds it sends iron-proxy a
`POST` with a body, to plain HTTP on loopback, that the decision service refuses whatever the
policy is (plain HTTP with more than a bare `GET` or `HEAD` is refused before `allow` and
`unknown`). It must come back as a 403 with `X-Ccodolo-Denied`. After three that do not, the
sidecar stops. That catches a service that hangs, a service that is dead, and a service that
allows everything, and a test does each of them. It goes to iron-proxy and not to the proxy's own
listener, so a sidecar that is busy with every slot taken is not taken for a broken one.

#### The Limits

iron-proxy has no setting for the number of connections, the number of requests in flight,
the size of a header or the size of an unpacked body. Its header limit is Go's default of 1 MiB,
and HTTP/2 allows 250 requests at once on one connection. What ccodolo does:

- 64 connections at once through the proxy's own listeners, or the number that `[network] max_connections`
  gives (8 to 128). The host sends it in the load document (`LoadRequest.MaxConnections`, 0 for none, which is what a
  document from before the key says), `proxywire.CheckLoad` refuses a number out of range on both sides, and
  `Proxy.listen` makes the slots of the inspected listeners and of the published ports from it. Nothing else derives from it:
  iron-proxy's config does not mention connections, and the unpacking limit (`MaxUnpacking`, 4) is a constant of its own. A
  reload does not change it, because the listeners are made at load. A connection that finds no
  slot waits two seconds and is closed. A connection to an inspected port has 15 seconds to send
  its first byte. The container needs a memory limit, which a launch sets:
  see [The Proxy's Memory](#the-proxys-memory). HTTP/2 puts
  many requests on one connection, and nothing limits that.
- A real `npm install` of express, eslint and typescript (160 packages) through the sidecar:
  at most 15 connections open at once, 422 requests inspected, 181 KB sent and 7.5 MB
  received, in 17 seconds. The numbers are for that one install. Pip, cargo and a git clone
  have not been measured, so 64 is provisional.
- The size of an unpacked body is not limited. iron-proxy has no setting for it, and what it does with a
  compressed response was not tested.

#### The Proxy's Memory

The limit is `docker.ProxyMemory(proxy_memory, max_connections)`: `[network] proxy_memory` when it is set, and else
`proxymem.MiBFor(proxymem.Conns(max_connections))`, which is `proxymem.DefaultMiB()` with neither key set. The parts and
the formula are constants in `internal/proxymem`, which the number of connections (`DefaultConns`, `MinConns` and `MaxConnsLimit` are the default and the
range that `max_connections` may have) and the body limit
(`netpolicy.DefaultBodyLimit`, `decisiond.MaxRequestBodyBytes`) feed, so a change to either moves the
default. `internal/proxymem` tests the sum (from the connections, the body limit and `BodyCopies`) and that [the user page](../network.md#the-proxys-memory)
states it, and reads back the table of worked examples there, so a number in the docs that the code does not give fails a test.
The range is 8 to 128: under 8 a session stalls, and over 128 half of the connections carrying a body is more than 7.5 GiB over the baseline. The maintainer chose 128 as enough for an agent.
Where each part of the baseline comes from, with the arithmetic that used to be a comment on
a constant:

- **The search for secrets, 131 MiB at the most** (`netpolicy`, `decide_secrets.go`, `stream.go`). It holds a
  chunk of 64 KiB at a time and never a whole body, so it does not grow with a body. Per request, on the body
  that is already held: 4 streams (the body and its three percent decodings), each with a work buffer and an
  output buffer of about one chunk, 4 x 2 x 64 KiB = 0.5 MiB, and a `seen` slice of one byte for each pattern
  (at most 64 values x about 130 patterns = 8 KiB). 64 requests in flight = 32 MiB. Unpacking gzip or deflate:
  at most 4 at once (`netpolicy.MaxUnpacking`), each a decompressor of about 0.2 MiB, a read buffer of 64 KiB
  and its streams, 0.7 MiB: 4 x 0.7 = 3 MiB. The unpacked body, up to 32 MiB, is not held. Before this was
  bounded, a request held its unpacked body and up to three more copies from decoding, so 64 requests could
  hold 8 GiB. The table: at most `netpolicy.MaxTableBytes` = 96 MiB, and about 0.3 MiB for each window of 64
  bytes, whatever the length of the value. Measured: 22 MiB for 20 credentials (84 windows with their
  placeholders) and 44 values of 50 KB. Total, worst case: 32 + 3 + 96 = 131 MiB.
- **The lists, 310 MiB at a swap.** The most that they accept is `MaxEntries` = 1,000,000 entries, counted as
  they are read. Measured on Linux arm64 with the most the limits allow (`internal/blocklist`,
  `memory_test.go`, with the default collector and the heap sampled every millisecond, garbage included):
  the set of 1,000,000 entries holds 92 MiB. A refresh, above the set that it already holds, peaks at 205 to
  220 MiB: the parsed lists while they are written (the copy that is there is checked as a stream) and then the
  new set, made from the file as a stream, with a collection between them. So 92 + 220 = about 310 MiB at the
  moment of a swap. The limit was 2,000,000 entries before this was measured, which scales to about 620 MiB,
  and was lowered because that did not leave room. The first load, at launch, from a fetch, is 155 MiB at the
  peak, on the host, which has no limit. The first load in the proxy reads the copy as a stream into the maps,
  and is under the refresh (not measured apart). The git gateway, which has 128 MiB, reads the same copy as a
  stream and keeps the repositories: 3 MiB at the peak for 500,000 hosts and 100,000 URLs.
- **The budget, 10 MiB.** Counts for each registered domain and a hash for each header value that was sent,
  and each costs at least a byte of a budget of 64 KB in all, so at most about 64,000 entries of under 100
  bytes. **Estimated, not measured.**
- **The programs at rest, 50 MiB.** The proxy program 17 MiB and iron-proxy 30 MiB, read from `/proc` after a
  collection (`TestMeasure_BodyMemory`). That test also holds its own server, so the 17 MiB is a little high.

One body in flight costs 7.3 times its size. `TestMeasure_BodyMemory` sends uploads just under the
body limit through the whole sidecar and a real iron-proxy, and samples the resident memory of both every
2 ms. At the old limit of 8 MiB: 16 at once cost 920 to 940 MiB (57.5 to 58.7 MiB for each) and 32 at once cost 1520 to 1760 MiB
(47 to 55 MiB for each). One alone cost 65 to 90 MiB, because the collector has not caught up. A body of
exactly 8 MiB is refused with `body_too_large` after it has been read, and costs the same.
At the limit of 16 MiB (28 December 2026, 4 GiB machine, 3.6 GiB available): 1 upload cost 170 MiB, 4 at once 572 MiB
(143 each), and 8 at once 1039 MiB (130 each). From 4 to 8 uploads each extra body cost 117 MiB, which is 7.3 times
its size. The rounds of 16 and 32 uploads need 1.9 and 3.8 GiB, more than half of what the machine had, so the test
skipped them. **The 7.5 times was measured at 8 MiB for 16 and 32 uploads, and at 16 MiB only up to 8 uploads. It is
assumed to hold at 16 MiB for 16 and 32.** Run the test on a machine with 8 GiB or more to close that.
Linux arm64, Go 1.27, iron-proxy 0.65.0. `BodyCopies` is 7.5, which is 120 MiB for 16 MiB. The figure comes from one machine (Linux arm64). It is not part of the default run, because it holds up to 4 GiB (32 uploads) and depends on the machine and the collector: run it with `CCODOLO_VERIFY_MEMORY=1 scripts/verify.sh proxy`. It fails only when a body costs over 1.5 times the figure. It should be run again on amd64 and in a real container. The collector's slack is part of
the figure, and no `GOMEMLIMIT` is set, so a proxy under pressure collects sooner and may do better than
this. The test is not a run in a container.

The default is the baseline (501 MiB) plus half of 64 bodies of 120 MiB (3840 MiB): 4341 MiB. This
replaced a fixed 1 GiB that did not cover 64 bodies of 8 MiB at once (about 3.8 GiB at the measured cost, and
the old arithmetic of 40 MiB for each body had not been measured). The maintainer's choice is that half of
the connections carrying a full size body at once is enough: 64 at once is far more than any real session
sends. A proxy with less is allowed down to the baseline, and the launch says how many full size uploads at
once it leaves room for. On Apple's runtime the same value goes to the proxy's virtual machine with
`--memory`, as the agent's container gets its own (`memoryArgs`). No container has run with either.

#### The Pinned iron-proxy

`internal/ironpin` records the release, its commit, the digest of the official image and the
checksums of the archives and programs. The source is `paradigmxyz/iron-proxy` (moved from `ironsh/iron-proxy`, which
redirects). The project still publishes the image on Docker Hub as `ironsh/iron-proxy`, and
no `paradigmxyz` image exists, so the Dockerfile keeps that name and the digest. The Dockerfile names the image by digest and a test
checks that it agrees. `scripts/verify.sh proxy` downloads the release and checks both
checksums. The two programs inside the official image (amd64 and arm64) were compared by hand with the
programs in the release archives, and are the same bytes.

**What was read again at the pinned release.** The earlier notes were made at commit `d115109`,
which is on the main branch a few hours after the release. Against the release:

- The proto has the same SHA-256.
- **A body larger than `max_request_body_bytes` is cut, and the rest is not sent.** The server
  gets the first part (the limit), the client gets a 200, and nothing says so. `d115109` sends the rest
  (pull request 307). `ironpin.ForwardsBodyRemainder` records which, a test fails if the
  binary does the other, and while it is false the proxy refuses an allowed request whose body
  may have been cut (`body_too_large`) and does not cut it.
- A `CONNECT` whose transform failed is a 502 at the release and a 503 with `Retry-After` at
  `d115109`. The proxy has no tunnel listener, so neither is seen.
- Server sent events are flushed in both.

**What iron-proxy does with the service, from a real binary.**

| The service | The client gets | The server gets |
|-------------|-----------------|-----------------|
| Refuses (REJECT) | The refusal, as sent | Nothing |
| Does not answer | Nothing, ever: no time limit (45 seconds was waited) | Nothing |
| Answers with a gRPC error | 502 | Nothing |
| Speaks something else | 502 | Nothing |
| Is killed, or was never there | 502 | Nothing |
| Answers with an empty reply, or an action number that does not exist | **The request passes** | The request |

iron-proxy treats any answer that is not REJECT as "continue". The decision service never sends
an empty reply, and the probe of the watchdog is refused by the service itself, so a service that
began to send one would be stopped within about 15 seconds. It is a weakness of the interface, and
the reason that the probe checks for the refusal header and not only for a status.

A probe that is refused as it must be is not written to the log. It goes every five seconds, so as
refusals the probes would be most of what `net status`, `net log` and the dashboard count and show.
The proxy tells its own probe by a random path that only its process has (`Proxy.ownProbe`), so a request
of the agent for the same name is logged like any other, and so is a probe that was not refused.

A request whose `Host` differs from the server name never reaches the service: iron-proxy answers
400. A connection with no server name is refused in the handshake. A protocol that is not HTTP,
on either listener, gets a 400 or is closed. In none of them did the server see anything.

#### Private Addresses

`upstream_deny_cidrs` is set to every private, loopback, link local, carrier NAT, multicast,
reserved and unique local range for IPv4 and IPv6, plus the NAT64 ranges and 6to4, which carry IPv4
addresses. iron-proxy unmaps an IPv4 mapped address before it compares. It checks the address that
the name resolved to, when it connects, which also stops DNS rebinding. A test with names for
`127.0.0.1`, `10.0.0.1` and `169.254.169.254` shows each refused with `denied by upstream_deny_cidrs`.

A host in `allow` with a port, such as `git.corp.example:443`, may be private. At load, the sidecar resolves each exact
name in `allow`. For a name with a port that gives a refused address, that address is cut out of the
ranges (the ranges around it stay). A name with no port that gives one is a warning in the load reply,
because it cannot be reached. That opens the address for every name, as a test shows: with
`127.0.0.1` cut out, iron-proxy alone connected to it for any name. So the decision service looks up
every other name that `allow` lets through, and refuses it with `private_address` if it gives a cut
out address. With no private host there is no lookup.

What is left is the name that changes between the service's lookup and iron-proxy's own, from a
public address to a cut out one. It reaches that one private host and no other, and only when `unknown`
is not `deny` or a wildcard in `allow` covers the name. A private host needs a new session to
change, because iron-proxy's list is read once. A reload that needs a new one is refused.

### Apple's Runtime

Apple's `--internal` network always gives the Mac an address, and no option takes
it away ([apple/container#1320](https://github.com/apple/container/issues/1320)).
A Mac often has development servers and databases that listen on every address, and
the agent could use them. There is also a report that these networks can reach the
internet when the Mac forwards IP packets
([apple/container#2062](https://github.com/apple/container/issues/2062)). The spike
did not see that, on a Mac with forwarding on.

So ccodolo closes it from inside. Each container has its own VM and its own routes.

**Status.** Task 12 built all of this. A person has run `scripts/verify.sh apple` on a Mac and no check failed, so the
stop that was in front of the launch is gone (`appleNetworkVerified` in `cmd/network.go` is true, pinned by
`TestAppleNetworkStopIsGone`). What ran, and what did not, is in
[The Apple Runtime Checklist](testing.md#the-apple-runtime-checklist).

**The lock.** `embedded/scripts/lock.sh` is in the image only for Apple's runtime with `[network]` on
(`RenderDockerfileWithLock`; the image of Docker is what it was, and a golden file pins it). It is the entrypoint of
the agent's container, which starts as root in `/` with `--cap-drop ALL` and `--cap-add` for `NET_ADMIN`, `SETUID`,
`SETGID` and `SETPCAP`, and `NET_BIND_SERVICE` as well when a `tcp` entry is on a port below 1024
(`lockContainerArgs`). In order, it:

1. Refuses to run with no sidecar address, and refuses an argument that is not what it says: addresses are four numbers
   with no leading zero, so none can be an option of `ip`.
2. Removes every IPv4 route of the main table, and adds one `/32` route to each sidecar on `eth0`.
3. Turns IPv6 off: it writes 1 to `disable_ipv6` for `all` and `default` and reads it back, and where that cannot be done
   it adds `ip -6 rule add pref 1 unreachable`. With no IPv6 in the kernel it does nothing, and says nothing.
4. Adds each IP address of a `tcp` entry to `lo`. It writes no sysctl: `/proc/sys` is read only in every container of
   this runtime, so `ip_unprivileged_port_start` cannot be set.
5. Reads the table back. It must hold the sidecars' routes and no others, and the same number of them.
6. Starts the forwarder of the `tcp` entries, which is `setpriv` itself in the background: `coder` with nothing from its
   first instruction, so no process stays root and nothing is written after the drop. With `--low-ports`, which is for a
   `tcp` entry on a port below 1024, the forwarder keeps one capability, `NET_BIND_SERVICE`, in every set (it is ambient,
   because `coder` is not root), with `no_new_privs`. The container has that capability only then
   (`lockContainerArgs`), and the forwarder is the only process that keeps it: the agent and every exec end with every
   set empty, so `coder` itself cannot listen below 1024, which it can on Docker. The agent cannot take the capability
   from the forwarder, because the kernel lets a process trace only one whose capabilities it holds. It holds the lifeline on
   `127.0.0.1:7000`, which the agent's `hold` connects to before it starts the agent. That is how the agent never starts
   before the forwarder listens, with no sleep, and it is the mechanism of task 11's holder.
7. Becomes `coder` through `setpriv` with every capability set empty and `no_new_privs`, in the project directory, and
   runs `ccodolo-startup`, the agent's entrypoint and the user's arguments.

Any step that fails ends the container, so the agent never starts on a network that is not locked.

**What runs as root takes nothing from the environment.** The inputs are arguments that ccodolo puts after the image
name (`--sidecar`, `--tcp-ip`, `--bind`, `--workdir`, then `--` and the command). `-e` entries come before the image, so
none can shadow them, and the script reads no variable. It finds each program once with a `PATH` of its own, and runs the
ones that run as root with `env -i`. The two lines that name the tool path and `/proc` are the only way a test changes
them: `embedded/lock_test.go` runs a copy with other lines. ccodolo also refuses `LD_*`, `GLIBC_TUNABLES`, `BASH_ENV`
and the like in `[environment]`, `passthrough_vars` and `[secrets]` for this mode, because a value of one could change
what a program does as it starts (`checkLockEnvironment`).

**Every `container exec` ends as `coder` with nothing.** A process that `exec` starts is not a child of PID 1, so with
`--user coder` it would keep the container's capabilities in its bounding set and have no `no_new_privs`. So in a
container that has the lock, `execArgs` in `internal/docker/exec_argv.go` makes every exec root and runs
`/etc/ccodolo/lock.sh --as-coder --workdir <workspace> -- <command>`, which is the same drop as the agent's (one variable
in one script) and a change to the workspace. The lock takes a command with an absolute path only, so a command by name
(`tmux`, `sh`, `ps`) goes through `/usr/bin/env`, which looks it up as `coder`, after the drop. The workspace is an argument that ccodolo builds from a container path
(checked with `path`, and `/` if it is not clean), and the container says that it has the lock with the label
`ccodolo.lock`, which `--exec` reads with `container inspect` and the dashboard reads from its listing (`ExecTarget`).
Without the lock, Apple's runtime gets `--user coder` and Docker gets nothing, as before. `execArgs` is the one function
that builds an exec argv, and `TestEveryExecGoesThroughExecArgs` parses the source and fails if the literal `"exec"` is
anywhere else. The sidecar's `load` names no user. Whether root in an exec has the capabilities that `setpriv` needs is
for `scripts/verify.sh apple` to say.

**The sidecars.** Each is started on the outside network and the agent's network at once, in that order
(`SidecarSpec.Networks`): the source gives the default route to the first interface only
(`IsolatedInterfaceStrategy`). The proxy has `--cap-add NET_BIND_SERVICE`, which on its own is **not enough** for a user that is not root to open ports
53, 80 and 443 there: the runtime sets no ambient capabilities, so the user's program starts without it. The flag keeps
the capability in the bounding set, and `ccodolo-proxy` in the image carries the file capability
`cap_net_bind_service=p`, which is permitted only. The kernel puts the capability in the program's permitted set when
it starts. `ccodolo-proxy serve` then makes it effective, for its own ports 80 and 443 and any other port of `allow`
or `ports`, and ambient, so that `iron-proxy`, its child, has it for port 53 (`raiseBindCapability`). Nothing else in
the container has any capability. The image build sets the attribute with `ccodolo-proxy bind-capability` in a stage
of `sidecar/proxy/Dockerfile`, because an image from scratch has no `setcap`. An earlier form, in which both programs
carried the capability with the effective flag, cannot start on Docker, so it was replaced. A person's run of this one
passed on Apple's runtime and on Docker ([Testing](testing.md#the-apple-runtime-checklist)). The proxy publishes `ports` with `--publish`. A tcp
entry has no holder here: its address goes on `lo` and its forwarder starts in the lock.

**What Apple's runtime does not have, and what the code does.**

| Missing | What the code does | To find out on a Mac |
|---------|--------------------|----------------------|
| `network connect` | Starts each sidecar on both networks. | Whether two `--network` flags give `eth0` the outside network. |
| `--ip` | Reads each address with `container inspect`. No address plan, and no fixed address for the agent. A sidecar at a tcp entry's address stops the launch. A tcp entry at the Mac's address (the network's first), or anywhere in the subnet of the agent's network or of the outside network, stops it too: the lock puts a listed address on `lo`, and the proxy would look for the real host on the network it is on. An address elsewhere is allowed, and whether the proxy reaches it through the outside network's NAT is unknown: the check of it has not run with a receiver that answers. | The shape of `inspect`. Whether a tcp address elsewhere works. |
| A subnet choice | The runtime picks it. A tcp address inside it is not a problem, because an address on `lo` wins. | |
| An isolated mode | The read back checks `mode` (`hostOnly` for the agent's network, `nat` for the other), a subnet and a gateway, from `container network inspect`. The gateway is the Mac, and is the proof's first address. | Whether the proof, which cannot tell "no route" from "nothing listens", passes beside a listener on the Mac. The script has one. |
| `--sysctl` | NET_BIND_SERVICE for the proxy, and the lock's write for `coder`. | Neither works on its own: a capability that is only added does not reach a user that is not root, and `/proc/sys` is read only. For the proxy, ccodolo-proxy carries a file capability in the image, raises it and hands it to iron-proxy. For the lock, the forwarder keeps NET_BIND_SERVICE as an ambient capability instead of the write, Both passed in a person's run. |
| `host.docker.internal` | No `--add-host` there. The user makes the name once with `container system dns create`, and the proxy refuses a name that leads to its address unless `allow` has it. | [Judge Candidates](testing.md#judge-candidates) has what was tried. |

**What the first spike left.** The spike ran one sidecar. The lock takes a list, and the tests run it with one and with
two, but only a Mac can say that two work.

This is weaker than Docker's `isolated` mode. The rule lives in the agent's own VM,
so an agent that became root there with `NET_ADMIN` could undo it. The user
documentation says so ([Security](../SECURITY.md#apples-runtime-and-network)). If Apple adds a way to leave the host
off a network, use that instead.

### Certificates

ccodolo adds the project's CA to the container's system store. Most tools then
work. Some do not read that store, so ccodolo also sets these variables, all to
`/etc/ssl/certs/ca-certificates.crt`:

| Variable | Why |
|----------|-----|
| `AWS_CA_BUNDLE` | Needed. The AWS CLI failed without it on OrbStack and on Apple's runtime. |
| `NODE_EXTRA_CA_CERTS` | Needed by the official Node build, which is the one ccodolo installs. Debian's build passed without it. |
| `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `PIP_CERT`, `REQUESTS_CA_BUNDLE`, `CARGO_HTTP_CAINFO`, `npm_config_cafile` | Not needed by the versions tried. Set because other builds of these tools bring their own list. |

They point at the whole system bundle and not at the CA alone. Most of them
replace a tool's list, so the CA alone would break any host that is not
inspected.

Java has its own store and has not been tested.

**The CA.** `internal/netca` makes one for each project, in `sidecar/ca/` of the project directory
(mode 0700, the key 0600). It is ECDSA on P-256, valid for a year, remade 30 days before it expires, and also when the
files do not belong together or the key can be read by anyone but its owner. It can sign
leaves and nothing below them (path length 0). It has no name constraint, because the proxy
signs for any host the user allows and the hosts are not known until launch. iron-proxy reads
its key as PKCS #8, PKCS #1 or EC, and signs with it a P-256 leaf for each server name, for a day
(`leaf_cert_expiry_hours`), with the name as the only subject name. A test makes a leaf that way and
checks it verifies against the CA for that name only, and not as a CA.

The certificate goes to the image build and nowhere else. iron-proxy reads the key from a **file**, so
`load` writes it to the proxy's tmpfs, and the proxy deletes the file once iron-proxy has started and
read it. No container gets `sidecar/ca/` as a mount. `netca.CertEnv` turns `[environment]` into the nine
variables above: the user's value wins, with a warning that does not repeat it.

The project image gets the certificate through one block of `embedded/Dockerfile.tmpl`, which is there
only when a launch asks (`docker.RenderDockerfileWithHelperAndCA`): it runs as root, copies the staged
file, and runs `update-ca-certificates`. The staged file is hashed into the image tag, so a new CA gives
a new image. `buildProjectImage` calls it when `[network]` is on: it makes the CA, stages only the certificate and wipes the key at once, and `docker.BuildWithHelperAndCA` hashes the certificate into the tag. The launch reads the CA again for the key, and sends it to the proxy with `proxywire.EncodeLoad`, which takes the key as bytes so that they can be cleared. The build also returns the certificate (`buildProjectImageCA`), and `startNetwork` compares it with the CA that it reads. A CA that was renewed between the build and the launch, or made again by another launch of the project, stops the launch with a message that says to launch again, before a sidecar starts. Without the check the agent would distrust the proxy for the whole session.

### Why iron-proxy Is Not Enough on Its Own

Its `judge` transform cannot be limited to unknown hosts, keeps no cache, and
denies with an empty body, so the agent never learns why. Its SSH listener
forwards any command and does not show the command to its authoriser, so it
cannot limit pushes to a repository.

It also has no time limit on the service it calls, treats any answer that is not a
refusal as "continue", has no setting for connections, requests in flight or header size,
lets a private address through when a private host is listed (so the decision service
checks the other names), and, at the pinned release, cuts a large body in silence. Each is
under [What the Proxy Sidecar Runs](#what-the-proxy-sidecar-runs).

## Network Rules

```text
[network]
unknown = "judge"                      # "deny", "judge" or "allow"
allow = ["@github", "@npm", "docs.aws.amazon.com", "api.example.com:8443"]
tcp = ["primary.db.example.com:5432", "10.20.0.15:5432"]
deny = ["gist.github.com"]
focus = "Triage and refine tickets. Reads public docs and issues."

[network.judge]
url = "http://host.docker.internal:8000"
threshold = 0.9
```

`unknown` is required. It says what happens to a host that no rule names:

| Value | Use it for |
|-------|------------|
| `deny` | Coding against known hosts. The strictest. |
| `judge` | Research, triage and mixed work. |
| `allow` | Learning what a project needs. It limits only what the checks below catch. |

`allow` is for web traffic, and all of it is inspected. `tcp` is for anything else, such as a
database. It always needs a port, and nothing sent over it is checked. An IP address goes in
`tcp` and never in `allow`, because iron-proxy cannot inspect HTTPS to one.

There is no setting that turns the network off, because the agent has to reach
its model provider. The nearest thing is an empty `allow` with
`unknown = "deny"`.

Always allowed, because you already named them: the hosts the agent needs for its
own provider, and the hosts of remote servers listed in `mcp`.

A name that starts with `@` is a preset, a list of hosts kept in this
repository. Presets stay narrow. `*.amazonaws.com` is not in one, because
anyone can put a bucket there. A user can write it in `allow`.

### What an Agent Contacts

A login and a short session with Claude Code on OrbStack contacted:

| Host | Requests | For | Allowed |
|------|----------|-----|---------|
| `mcp-proxy.anthropic.com` | 52 | Account connectors | Only when the project allows a connector |
| `api.anthropic.com` | 33 | The model | Always |
| `platform.claude.com` | 8 | Login | Always |
| `downloads.claude.ai` | 2 | Model catalogue and downloads | To decide |
| `registry.npmjs.org` | 2 | Not known | To decide |
| `http-intake.logs.us5.datadoghq.com` | 2 | Telemetry | No |
| `raw.githubusercontent.com` | 1 | Not known | To decide |

A recording of Codex on OrbStack, with a device code login, in two passes of `scripts/verify.sh network-agents`, contacted:

| Host | For | Allowed |
|------|-----|---------|
| `chatgpt.com` | The model, with a stream | Always |
| `auth.openai.com` | Login | Always |
| `ab.chatgpt.com` | Not known, probably experiment flags | To decide |
| `releases.openai.com` | Not known, probably an update check | To decide |
| `files.openai.com` and six hosts under `oaiusercontent.com` | Not known | In no list: refused in the pass with `unknown = "deny"`, and nothing stopped working |

The hosts of GitHub and npm that it also contacted came from the question that the person asked.

The spike runs the agent as it comes, without ccodolo's account connector
settings, and most of its requests were for connectors. With `[network]`, refusing
that host backs up the setting: if an update to the agent ignores it, the
connectors still do not work. Do the same for every agent that has them.

Each agent needs a list like this, from a real session, before its preset is
written. Then test the agent with every "To decide" host refused.

### Entries and the Policy

Task 08 built the config and the rules. They are in `internal/config/network.go` and
`internal/netpolicy`, which imports only the standard library and `golang.org/x/net`, so the
proxy sidecar can use it.

- **One reader for each list.** `netpolicy.ParseAllow`, `ParseDeny`, `ParseTCP` and
  `ParseCredentialHost` read an entry. The decision service calls `netpolicy.NormalizeHost` on
  the host of a request, then `Pattern.Matches` (`allow`, where no port means 443 and 80) or
  `Pattern.MatchesDeny` (`deny`, where no port means every port). A wildcard matches a host at any
  depth below it and never the domain itself.
- **Names are compared in ASCII.** Lower case, no trailing dot, international names as punycode
  through `golang.org/x/net/idna`. A name that a resolver can read as an address is not a name: `netpolicy.AddressLike`, which
  `[[git.hosts]]` uses too. That is one to four parts that are each an `inet_aton` number
  (`127.1`, `2130706433`, `0x7f.1`, `017700000001`), or a last part of all digits. A part that
  merely starts with `0x`, as in `api.0x.org`, is a name.
- **Wildcards.** A wildcard on a public suffix is refused through
  `golang.org/x/net/publicsuffix`. That list does not hold `amazonaws.com`, so
  `netpolicy.SharedHosting` adds the domains where anyone can publish. A wildcard on one of them,
  or below one, is refused. An exact host is not.
- **`deny` takes an IPv4 address.** Task 08 added this to the task file, so that a project can
  remove a global `tcp` entry that has no name. `allow` still refuses an address.
- **`deny` wins over everything the user did not write in `deny`, the agent's hosts and the
  hosts of `mcp` included.** A user who denies `api.anthropic.com` gets it denied, and
  `Build` adds a warning for the launch to print. Task 16 protects the user from a bad blocklist,
  and does not touch the user's own `deny`.
- **The policy.** `netpolicy.Build(Input)` is pure. `(*config.Config).NetworkInput()` fills the
  `Input` from the merged config: the agent's hosts from `agent.Meta.Network`, and the remote
  servers of `mcp` already resolved, with a local server adding nothing. The result is
  `netpolicy.Policy`, JSON with `"version": 1`, sorted, with the reason for each host (`allow`,
  `@npm`, `agent`, `mcp`) and the whole of `deny`. A `deny` that covers a rule removes it from
  `allow` and `tcp`, and the whole of `deny` stays in the policy, so a `deny` of one port or of
  part of a wildcard still takes effect. `Policy.Denied`, `Allowed`, `AllowedTCP` and `AllowsHost`
  are the checks the decision service starts from.
- **The hosts of an agent.** `agent.Meta.Network` has `Always`, `Connectors`, `Undecided`
  and `Never`, and `Observed`. `Build` allows `Always`, and `Connectors` when a connector is on.
  It denies, with the reason `agent` and whatever `unknown` is, `Never`, `Connectors` when no
  connector is on, and `Undecided`. The user's own `allow` or `mcp` host wins for `Undecided`,
  so `@npm` still allows `registry.npmjs.org`. It does not win for `Never`: the host stays
  denied and `Build` warns. Only Claude Code has them. The other five have `Observed = false`
  and no hosts, and `Build` warns that nothing is allowed for them. Task 15 fills them in.
- **A project removes a credential** with an empty list, in `mergeNetwork`, as `push = []` does
  for a git host. `NetworkOrigins.RemovedCredentials` keeps what it removed, for `dump`.
- **A URL in an MCP server that gives no host** is a warning from `Build` and never an error, so
  that `--exec`, `--build-only` and the MCP screen do not stop. `ValidateMerged` runs `Build`
  whenever the section is on.
- **Errors never repeat a value that is not host shaped**: `netpolicy.shown`. The judge URL has no
  user, query or fragment, and `dump` prints a marker for one that has.
- **Credential hosts** must be covered by the policy after `deny`: that is checked in
  `ValidateMerged`, with the same `Build`.
- **The stop.** `cmd/network.go` has `checkNetworkReady`, beside `checkGitReady`. The check that
  each credential has a value, `config.CheckCredentialValues`, takes names and a lookup, and
  returns names. It is not called yet, because secrets are fetched after the stop. The launch that
  starts the proxy calls it.

### Merging Global and Project Config

| Key | Strategy |
|-----|----------|
| `allow`, `tcp`, `deny` | Union. `deny` always wins. |
| `credentials` | By name. The project's hosts replace the global ones. |
| `unknown`, `focus`, `proxy_image`, `proxy_memory`, `allow_runtime_socket`, `enabled` | Project overrides global |
| `judge` | Project overrides global, `url` and `threshold` each on their own |

The focus of a session is not always the merged `focus`. `--focus` gives one run its own
(`Config.ApplyFocus`, in `internal/config/focus.go`), and a judge with neither is given
`config.GenericFocus`. `NetworkConfig.EffectiveFocus` is the one place that picks. The policy marks a
focus from `--focus` (`Policy.FocusFromFlag`), the proxy reports it in `status`, and `policyFor` in
`cmd/net.go` builds a reload with it, because the files do not hold it.

Nothing in the repository is read for this. A repository cannot widen its own
sandbox.

## How a Request Is Decided

In this order. The first rule that decides ends it. `netpolicy.Decide` does this as an
ordered list of named checks, and a request that no check decides is refused.

0. **The request must be readable.** The URL, the `Host` header, the TLS server name and the
   tunnel target are four places for one fact, and the request is refused unless they agree.
   iron-proxy does some of this itself, but the service does not rely on it. A user part, a
   percent escape, a character that is not ASCII, a port that is not 1 to 65535, and a host
   that does not normalise are refused.
1. **Port and protocol.** Anything not allowed below is refused.
2. **An address instead of a name.** Refused, in every form that a resolver reads as an
   address, including `[::1]` and `[::ffff:127.0.0.1]`. This is checked on the request. Private
   addresses (your LAN, loopback and cloud metadata) are refused on the resolved address, unless
   they are listed as `host:port`. `netpolicy.Decide` sees a name and does not resolve it, so that
   belongs to the proxy sidecar: iron-proxy's `upstream_deny_cidrs`, and the lookup in
   `proxysidecar.Guard`, which gives the code `private_address`. See [Private Addresses](#private-addresses).
3. **DNS over HTTPS.** It comes before `allow`, so listing a server does not help.
4. **Known secrets.** The `secrets` check, which is `checkSecrets` in `decide_secrets.go`. Four rules, in this order: the real value of any secret that the proxy holds,
   anywhere, is `secret_leak`; the placeholder of a credential anywhere but a header of a request to one of its hosts over TLS is
   `secret_leak`; the placeholder of any other secret anywhere but a header of a request over TLS to a host that `netpolicy.SwapPatterns` gives is
   `secret_leak` too; and a host that has a credential refuses a
   credential that is not our placeholder (`credential_pinned`). See [Credentials](#credentials).
5. **`deny`**, then the **bad site and repository lists** (`lists`): a host, a URL or a repository that a list names, except the
   agent's own provider hosts. See [Bad Site Lists](#bad-site-lists).
6. **Git over HTTPS.** The repository rules of `[git]`, for a host that `[git]` lists. It runs
   before `allow`, so a preset does not go round it. It only refuses: a request that passes
   goes on to `allow` and `unknown`. See [Git over HTTPS](#git-over-https).
7. **The body limit.** A body that may have been cut is refused for a host that is not in
   `allow`.
8. **`allow`.** The request passes.
9. **`unknown`.** `deny` ends here. `allow` ends here too, after taking from the budget (`checkUnknown`
   calls `checkBudget`, because `allow` is where the order stops). `allow` is for the web ports only. `judge`
   goes on.
10. **Is the agent sending anything?** A plain request for a link that appeared in
    an earlier response passes. The host still counts against its budget. (Task 19, not built.)
11. **Budget.** `checkBudget`, in `budget.go`. Each unknown host can receive only so much text written by the
    agent in a session: 8 KB for a registered domain and 64 KB for all unknown hosts together, both provisional.
    The cost of a request is the path and query as written, the body (the larger of what was seen and what was
    declared), the labels of the host name left of its registered domain, a method that is not standard, every
    header that is not standard in full, and a standard header only when it differs from the last request to the same domain (one line, same value). A request that upgrades or opens a tunnel, or has over 64 header lines or 16 KB of headers, is refused first, with `stream_uncounted` or `headers_excess`.
    The take is one step under one lock, covers both budgets, and gives nothing back. A refusal is `budget_spent`
    with the rule `budget: domain` or `budget: all unknown hosts`, and names `ccodolo net allow`. The reasons for
    each part are in [Budgets for Unknown Hosts](../network.md#budgets-for-unknown-hosts), which is the one home of the rule.
12. **The judge**, for `judge` only. `checkJudge` builds the question and refuses with `judge_unavailable`, with the question attached; `netpolicy.Resolve`, called by the decision
    service, asks, applies the threshold and makes the final decision. A request that is longer than the judge is shown is refused here with `judge_too_long`. See [The Judge](#the-judge).

The names of the checks, in order, are `request`, `port`, `ip_address`, `dns_over_https`,
`secrets`, `deny`, `lists`, `git`, `body_limit`, `allow`, `unknown`, `budget` and `judge`. A test
pins them. A later task puts its check in the place above by name and changes that test.
`judge` makes the question. A host that a list refuses never reaches the budget: `lists` runs before `unknown` and the budget is taken in `unknown` or after it. The budget is `netpolicy.Budget`, held by
`State.Budget`, and the one part of `Decide` that has state: a lock of its own, an injectable start, counts
and hashes of standard header values, and a `String` that prints counts only. Every `State` of a session
shares one, which the decision service makes, so a reload keeps the counts. `Budget.Apply` forgets the domains
of `Change.Hosts`, and `OnReload` gets the same `Change` after it. A nil `State.Budget` enforces nothing: a test
leaves it out, and the probe of `decisiond.Server.Allows` does so on purpose, because it is not the agent's
request. The judge's check goes after `checkBudget` and sees only requests that have paid. A request that
the judge then refuses has paid already, and that is kept. A request that the budget refused is never asked about.

**The leak set takes steps.** A case with `steps` is a list of requests against one budget, with a count, an
optional concurrent run and the number that must pass. The format is at the top of `leak_test.go`. The normal
set is in the same format, in `testdata/leak/normal_standin.json`, with the expectation that every request is
allowed. `scripts/recordnormal` makes it. It is a stand in made with `curl` and `git` against public pages on one
machine, and not a recording of an agent. A real recording is a file in the same format, dropped beside it.

**Port and protocol, in detail.** 22 is refused. A request that is not TLS and not a CONNECT is plain
HTTP, and passes only as a `GET` or `HEAD` with no body and no credential, on any port: a header
whose name has `auth`, `token`, `key`, `secret`, `cookie`, `session` or the like. Plain HTTP to
443 is refused. Port 80 gets the same rule with TLS too. Another port is for an `allow` entry that
names it, and not for `unknown = "allow"`, which is for 443 and 80 only. The CONNECT that opens a
tunnel is not held to the plain HTTP rule, because the request inside it is.

Whether a request is TLS comes from the SNI that iron-proxy sets from the connection it
terminated (`tctx.SNI = r.TLS.ServerName`, `proxy.go` line 492), or an `https` URL. A TLS
connection with no SNI is refused before the pipeline (`no SNI provided`), and an `https` URL with
no SNI, or an `http` URL with one, is a `host_mismatch`. So the agent cannot make TLS look plain or
plain look TLS: it does not write the SNI.

**The body limit.** iron-proxy gives the decision service only the first part of a large body.
The limit is 16 MiB (it was 8 MiB until 28 December 2026), set in iron-proxy's `max_request_body_bytes`, and a body of that length or
longer was probably cut. So it is refused for a host that is not in `allow` (`body_cut`), and
allowed and marked not fully checked for one that is. That is what `Decide` does. What happens
to the rest depends on the iron-proxy: `d115109` sends it on, and the pinned release does
not, and sends the server a shorter body with no error. So `proxysidecar.Review` refuses an
allowed request that was not fully checked when `ironpin.ForwardsBodyRemainder` is false
(`body_too_large`). See [The Pinned iron-proxy](#the-pinned-iron-proxy).

The method does not decide it. `GET https://example.com/?token=<TOKEN>` leaks as
well as a POST does.

### What iron-proxy Does With the Service

Read from its source at commit `d115109`, and read again and run at the pinned release.
Where they differ it says so below, and the table under [The Pinned iron-proxy](#the-pinned-iron-proxy) has what a real binary does.

- The `grpc` transform sends the method, the URL as Go prints it, the `Host` header, every
  header and, with `send_request_body`, the body. The context has the TLS server name and,
  inside a tunnel, the CONNECT target. All three of URL, `Host` and server name are there.
  For a request inside a tunnel the URL is usually only a path.
- iron-proxy itself already refuses a missing `Host`, an invalid port, a name that is not ASCII,
  dot segments in the path, a server name that differs from `Host`, and a `Host` that differs
  from the CONNECT target. The service checks the same, because it must not rely on that.
- It also calls the service for the CONNECT that opens a tunnel, with a made up request. In
  `tunnelTransformCheck` (`internal/proxy/tunnel.go`) it is `Method: http.MethodConnect, Host: target,
  URL: &url.URL{Host: target}`, and the context has `SNI: host`. Go prints that URL as
  `//host:port`, so the service reads `//host:port`, and also `host:port`, for a CONNECT only
  (`url.Parse` cannot read `host:port`: it takes the host for a scheme, or fails for a name that starts
  with a digit). The `Host` is `host:port` and the server name is the host. A refusal
  there is a 403 that many clients do not show. `State.DeferConnect` lets the service answer
  "continue" for a refused CONNECT, so that the refusal comes on the request inside, where the
  agent can read it. It must only be set when the proxy decodes what is inside every tunnel. With
  the SNI only passthrough mode, the CONNECT is the only request there is.
- The transform also calls `TransformResponse` for every response, with the request and its
  body again. The service answers "continue" and does nothing else. The `rules` of the
  transform can only list hosts to match, so the extra call cannot be turned off for a host.
- An error from the service, or no answer, is a 502 for a request and a 503 for a CONNECT. It
  sets no timeout of its own: it uses the context of the request. So the service answers
  within 20 seconds on its own, and turns an error, a panic and a late answer into a refusal.
- A body that reaches the limit is cut without a word. The part that is read is exactly the
  limit long. At `d115109` the rest is still sent. **At the pinned release it is not**: the server
  gets the first 16 MiB, the client gets a 200, and a larger upload is lost without a word. A body
  that is shorter was read whole.
- The refusal is the `response` of a `REJECT` answer: a status (0 becomes 403), headers and a
  body. The service sets 403, `Content-Type: text/plain`, `X-Ccodolo-Denied` and the text.

`proxysidecar.BuildConfig` writes `decisiond.MaxRequestBodyBytes` into iron-proxy's config, and gRPC's receive
limit is `decisiond.MaxReceiveMessageBytes`, which is above it because gRPC's default of 4 MiB is
below it.

### Git over HTTPS

When `[git]` lists a host, its rules apply to HTTPS as well, with `gitrules.Rules.Access`: the
same code and the same comparison of names as the SSH gateway. They travel in the policy as the
optional `git` list. It was added to wire version 1 without a bump: a policy without it parses as
it always did, and an older reader refuses one with it, which fails closed.

A request finds its entry by the host name alone. `gitrules` names an entry by its SSH address,
which is the bare name for port 22 and `host:port` for another port, and an HTTPS request has no
SSH port. So the check looks for every entry with that name, uses each entry's own address for
`Access`, and requires the request to pass all of them. One entry is the usual case.

A path is Git's when a Git marker is in it, in any form that a forge might read: decoded once,
decoded again (up to three times), with dot and empty segments resolved, and with backslashes read
as slashes. The markers are `info/refs`, `git-upload-pack`, `git-receive-pack`, `info/lfs/...`,
`gitlab-lfs/objects/...` and, for dumb HTTP only, `info/packs`, `objects/(info|pack|xx)/...` and a
bare `HEAD`. The dumb ones count only where a dumb server puts them: directly under a name that
ends in `.git`, or directly under `owner/repository`. So `/o/r/tree/HEAD` and `/o/r/commits/HEAD`
are pages. Markers are compared without regard to case.

A path with no marker in any of those forms is not Git, and goes on. That is how the GitLab API's
`team%2Fapp` passes. A path with a marker in any form is held to strict rules: no percent escape,
dot segment, empty segment or backslash, and the tail must be exact (`info/refs/x` is refused).
So an agent cannot hide a Git request in an escape (`info%2Frefs`, `%69nfo`, `info%252Frefs`) or
in dot segments (`info/x/../refs`, `%2e%2e`): each is found and refused as `git_request`. The cost is
that a path that only looks like a marker once decoded is refused too, such as an API call for a file
named `info/refs`.

| Request | Needs |
|---------|-------|
| `info/refs?service=git-upload-pack`, `POST .../git-upload-pack` | Fetch |
| `info/refs?service=git-receive-pack`, `POST .../git-receive-pack` | Push |
| `.../info/lfs/...` | Fetch. A push for an `upload`, for a method other than `GET` and `HEAD` that is not the batch call, or when the body cannot be read or was cut. |
| `.../gitlab-lfs/objects/...` | `PUT` is a push. `GET` and `HEAD` are a fetch. Any other method is refused. |
| `info/refs` with no service, `HEAD`, `objects/...`, `info/packs` | Fetch of a listed repository, by dumb HTTP |

An LFS batch body is a download only when it is one JSON object, with exactly one key that folds to
`operation`, spelled exactly so, whose value is the string `download`, and nothing after it.
`encoding/json` ignores the case of a key and lets the last of two win, while a forge reads only the
exact key, so a duplicate such as `{"operation":"upload","OPERATION":"download"}` is a push.

**Where LFS objects go.** Checked in each forge's source or docs:

- GitLab keeps them on its own host, under the repository: `gitlab-lfs/objects/<oid>` and
  `<oid>/<size>`, from [`config/routes/git_http.rb`](https://gitlab.com/gitlab-org/gitlab/-/blob/master/config/routes/git_http.rb)
  (the "GitLab LFS object storage" scope). Marked.
- Gitea and Forgejo keep them under `info/lfs/objects/...`, from
  [`routers/common/lfs.go`](https://github.com/go-gitea/gitea/blob/main/routers/common/lfs.go) and
  [`routers/web/web.go`](https://codeberg.org/forgejo/forgejo/src/branch/forgejo/routers/web/web.go),
  which `info/lfs` already covers.
- GitHub and Bitbucket: their documentation does not say where transfers go, and I could not find
  it. The Git LFS API lets a server hand out any `href`, such as an S3 URL
  ([basic transfers](https://github.com/git-lfs/git-lfs/blob/main/docs/api/basic-transfers.md)).
  No pattern is added for them. A transfer to a storage host with a signed URL has no repository in
  its path, so nothing can check it by repository: only the batch call, on the forge's host, is
  checked. That host has to be in `allow` for the agent to use it.

With `public = true`, an unlisted repository can be fetched when the request carries no
credential. The forge then refuses a private one itself, so no check is needed. A dumb HTTP
fetch of an unlisted repository is refused.

This covers Git only. The forge's website and API can also read and change a repository. The
token's own limits apply there: see task 13. The user docs say so.

### Denials

The agent gets a 403 with the reason and what to do next, for example:

```text
ccodolo: example.com is not allowed for this project. Do not try another route.
Ask the user to run: ccodolo net allow --project triage example.com
```

The refusal is a 403 with `Content-Type: text/plain`, the header `X-Ccodolo-Denied` set to a
reason code, and that text as the body. `ccodolo net allow` is named only when adding the host to
`allow` would let the request pass, so not for a `deny` rule, an IP address, DNS over HTTPS, a
port, a Git repository or a body that was cut. The text never repeats the request, except the host
name that was checked. The project name comes from the proxy's settings.

The codes are `not_allowed`, `judge_unavailable`, `denied`, `bad_request`, `host_mismatch`,
`port`, `plain_http`, `ip_address`, `dns_over_https`, `git_repository`, `git_request`, `body_cut`, `private_address`, `body_too_large`, `lookup_failed`,
`internal_error`, `timeout` and `no_decision`. An allowed request has `allowed`, `unknown_allowed`
or `connect_deferred`. `netpolicy.Codes` lists them.

The dashboard shows the same denial. A request is never held open for a person
to answer, because clients time out. The proxy lets the `CONNECT` through and
refuses the request inside it, because many clients hide the body of a refused
`CONNECT`. That is `State.DeferConnect`. The proxy sidecar leaves it off: it has no tunnel listener, so there
is no CONNECT to defer.

### Ports and Protocols

| | |
|---|---|
| TCP 443 | Allowed, inspected |
| TCP 80 | `GET` and `HEAD` only, and never with a credential, a cookie or a body |
| TCP 22 | Only through the [git gateway](#git-over-ssh) |
| UDP 443 (QUIC) | Refused. iron-proxy cannot inspect it. Clients fall back to TCP. |
| Another TCP port | Inspected HTTPS for a `host:port` in `allow`, and never for `unknown`. iron-proxy keeps the port: it connects to `host:8443`, and not to 443. Plain HTTP on another port is not passed. Raw for one in `tcp`. |
| Anything else | Refused |

### DNS

iron-proxy answers every name with its own address and forwards nothing, so a
lookup cannot carry data out. The container's `--dns` points at the proxy as
well. Older Docker versions forwarded DNS from internal networks
([CVE-2024-29018](https://nvd.nist.gov/vuln/detail/CVE-2024-29018)).

iron-proxy's DNS server answers over UDP only, and for A queries only: an AAAA, TXT or MX query has an empty answer, and none of them is sent on. A test sends random names and checks that its upstream resolver, which
the proxy uses to connect and not to answer, was asked nothing. Its static `records` answer a name with a
loopback address (see [Raw TCP](#raw-tcp)), and a name that is in both `allow` and `tcp` is refused at load, because its web traffic would go to the agent's own loopback.

DNS over HTTPS is refused by its content type, `application/dns-message`, and by
the `/dns-query` path, as well as by a list of known servers.

### Raw TCP

Every name has the proxy's address, so two databases on port 5432 would look the same. Each
`tcp` host therefore gets a loopback address in the agent container, such as `127.0.1.1`. A
small forwarder there passes the connection to the proxy, which connects to the listed host.

An IP address skips DNS, so it is added to the loopback interface itself. The agent must not have
the right to do that. On Docker, a small container owns the agent's network and gets the address,
and the agent joins it. On Apple's runtime, the script that locks the routes adds it.

**How it is built.** `internal/rawtcp` has both halves and the layout they share.
`rawtcp.LayoutOf` takes the entries of `tcp` in order and gives each name an address in `127.0.1.0/24`
(the same address for each port of a name), each IP address its own, a static DNS record for each name,
and a bind for each entry. The number of an entry is its place in the list, from 1. `ccodolo-agent forward
--proxy <inside address>:7001 <address:port>=<number>...` listens on the binds and, for each connection, opens
one to the proxy, sends three bytes (`0xC7` and the number) and waits for one byte of answer. The proxy
connects to that entry's host and joins the two. It never takes an address. A number that is not an entry, a
connection that sends garbage or nothing, and a name that gives a loopback, link local, unspecified, multicast or
cloud metadata address (any one of its answers) are refused with no connection made. The proxy connects to the address that it
checked, and does not look the name up again. An entry that is an IP address is the user's word and is not
checked. The forwarder fails if any address is taken, and gives back the ones it had, because a forwarder that
covers some of the entries would send a program to the wrong place. A program in the agent container that listens on
every address cannot share a `tcp` port. The log has the host, port, bytes each way and time of each connection, and nothing else.

Tested with real sockets on loopback (Linux binds `127.0.1.1` and `127.0.1.2` with no right): two entries on
one port reach two different receivers, through the real forwarder and the real proxy, by name and by IP address.
Not tested, because they need a container: adding a listed IP address to the loopback interface (`NET_ADMIN`), the
holder container, and no route to an unlisted address. Task 11 built them, and they are checked by `scripts/verify.sh container`, which passed in a person's run.
Task 12 does the same for Apple's runtime, without a holder: the lock adds the addresses and starts the forwarder. The spike's Python forwarder had
worked on Docker 29.10 for Linux and not on Apple's runtime.

**The holder (task 11).** It is a container from the proxy image, started with `--entrypoint /ccodolo-agent` on the inside network at the third address, with
the proxy as its `--dns`, `--sysctl net.ipv4.ip_unprivileged_port_start=0` (an entry can be on a port below 1024) and the usual hardening. It runs
`forward --proxy <inside>:7001 --lifeline 127.0.0.1:7000 --wait 30s <bind>=<n>...`. The container that adds the addresses is
`run --rm --network container:<holder> --user 0:0 --cap-drop ALL --cap-add NET_ADMIN --security-opt no-new-privileges --read-only --entrypoint /ccodolo-agent <image> addr <ip>...`.
`ccodolo-agent addr` adds each address as a /32 to `lo` with netlink, because the image has no shell. It refuses a loopback, link local, multicast, unspecified or
broadcast address, and anything not written in full, before it touches anything. `forward` waits for the addresses to be on the interface, binds every listener,
and only then opens its lifeline, on the holder's loopback, which the agent shares. The agent's `hold` waits for that address, so the agent starts only when the forwarder is
listening, and a forwarder that fails to bind ends the holder. The holder stops when the agent's lifeline closes. The names are `ccodolosc-hold-<id>` and
`ccodolosc-addr-<id>`. Neither contains `ccodolo-`, so the dashboard, `--exec` and the event watcher find the agent and not these. If the holder stops, the agent has no network.


### The Container Runtime's Socket

An agent that can use the Docker socket can start a container with no limits. With `[network]`
on, mounting it stops the launch unless `allow_runtime_socket = true`. Then every launch warns
that the limits can be got round: "The container runtime's socket is mounted. The agent can get round every network limit."

The key only permits a volume that the user already set. ccodolo never adds one. `docker.CheckMounts` checks the working directory and each
volume's host path, with `~` expanded and every symbolic link resolved, so a link, a directory that holds the socket and a renamed
container path make no difference: the source is what counts. A source is refused when it is, or contains, one of the known places (each with
its documentation URL in `internal/docker/runtimesocket.go`): Docker Engine, rootless Docker, Docker Desktop for Mac and Linux, OrbStack, Colima, Rancher Desktop, Podman,
containerd, the Windows named pipes, `DOCKER_HOST`, and the endpoint of the current Docker context (`docker context show`, then `docker context inspect`).
OrbStack's own path is the one that its documentation does not state: it is in the list for the name its context uses, and the context endpoint is the check on a machine that has it.
If the context cannot be read, the check fails closed for what it can see: a source that is a socket, or a directory with a file ending in `.sock`, is refused. A socket under a name that is
not in the list, with the context read, is not found, and the user docs say so.

The check also keeps task 06's rule: a volume that overlaps the project's `sidecar/` directory is refused.

### Bad Site Lists

`[network] blocklists` names HTTPS lists of known bad sites and repositories. The user page is
[Bad Site and Repository Lists](../network.md#bad-site-and-repository-lists). What the design settled, where the
task file left it open:

- **ccodolo ships no list.** Some are under licences that do not fit, and abuse.ch needs a personal key, which has to
  go in the URL. A source with a user name, a query or a fragment is refused, because a key could be in any of them.
- **One package, `internal/blocklist`,** imports only the standard library and `gitrules`, so the host, the proxy and the
  gateway share it. `Parse` finds the format from the first line of data (hosts file, domain, URL) and refuses any line
  that is not that format, with no tolerance: a tolerance would let a page of HTML through, and a list that is read half
  is a limit that is not there. The machine's own lines of a hosts file are skipped, which a real hosts file needs
  (`255.255.255.255 broadcasthost`, `fe80::1%lo0 localhost`); a first version refused them, and a real file found it.
  `Compile` sorts and deduplicates, and gives the result a version: 16 hex digits of a SHA-256 over the lengths and the
  sorted entries.
- **A domain entry matches the name and what is below it,** also in a hosts file, where one name for a line is what the
  format says. That is the safer reading for malware, and it is written in the user page.
- **A URL entry is a key:** `host[:port]/path[?query]`, with the scheme dropped (http and https are one), the default port
  dropped, an escape of an unreserved character decoded, the other escapes in upper case, the fragment gone and an empty
  path `/`. Entry and request both go through `blocklist.KeyOf`, so there is one rule. A request is also tried with its
  slashes collapsed. Anything near is a different URL, and tests say so.
- **A repository is a URL entry that is exactly one.** Two segments on a known forge or a host of `[[git.hosts]]`; two or more
  with no `-` on gitlab.com, where a file or a release is under `/-/`. A port in the entry is ignored for this. The set keeps
  `host/repository`, compared as task 03 does (`gitrules.NormalizeRepository`). The check on the web walks each prefix of the
  path of two or more segments, over every form a forge might read (`pathVariants`, which Git over HTTPS uses), and reads
  `raw.githubusercontent.com`, `codeload.github.com` and `api.github.com/repos` as `github.com`. The entries on a git
  host that are not repositories are the ones that "were not applied to Git", and each sidecar writes them to its log at
  load. The shape cannot tell `github.com/acme/mal.exe` from a repository, so it is one.
- **Memory.** `MaxEntries` is 1,000,000 and is counted as the lists are parsed, across all of them, into one pair of slices that are sorted in place, so the lists are held once. The copy is checked and read as a stream (`scanFile`, with a digest that needs no count up front), so a sidecar builds its set without a list of entries in between, and the gateway keeps only the repositories (`Ref.LoadRepositories`). The proxy's refresh lets the parsed lists go and builds the new set from the file. The peaks are in the tests and in [The Proxy's Memory](#the-proxys-memory).
- **Maps.** `Set` has a map for hosts, one for URL keys and one for repositories, and does not change once built, so the
  decision service swaps the whole set on a refresh (`decisiond.Server.SetLists`). A host is looked up by walking its
  labels. 500,000 hosts and 100,000 URLs take about 30 MiB beside the 38 MiB of strings that the parsed lists hold (the
  maps share them), and `TestReadingALargeCopy` reads such a copy in about 110 ms. `BenchmarkSet` has the cost of a
  request on one machine (Linux, arm64): 13 to 20 ns for a host that is listed or not, 94 ns for a name with seven labels, 32 to
  52 ns for a URL, and 290 ns for a path on a forge that has listed repositories. A request to any other host skips the
  repository search. The repository rule is one function, `Set.RepositoryListed`, which the gateway, the launch warning and the web check (`RepositoryInPath`) all end in: it tries each prefix of two or more segments, so a GitLab group that a list names covers its projects everywhere. `testdata/repositories.json` is one table that each of them is tested with. The URL check tries each form of the path that `pathVariants` gives. The arithmetic for the proxy's memory is in [The Proxy's Memory](#the-proxys-memory).
- **Where the fetch happens.** ccodolo fetches on the host at launch and writes the parsed copy to
  `sidecar/cache/lists-<digest of the sources>-<version>.json`. The control socket takes only 1 MiB, and a real copy is
  well over that, so the load document names the file (`blocklist.Ref`) and the sidecar reads it, checks the version and
  checks the name, which must be exactly that form with no path. The same file is the last good copy: a failed fetch uses the
  copy of the latest good fetch of the same sources, which a small record names (`latest-<digest>.json`, written by rename, with the time of the fetch, so that nothing depends on a file time that another process can change), and else the newest that verifies, with a warning, and with none the launch stops. `Refresh` reads an existing copy of that name and writes it again if it does not verify. The proxy has
  `sidecar/cache` as a writable mount (`-cache-dir`), because it writes the refreshed copy, and the gateway has it read
  only. The directory holds nothing but copies of lists. It is 0777 under `sidecar/` at 0700, as the log directory is, and
  `CheckSidecarMount` already covers it. A launch with no `blocklists` makes no directory, adds no argument and no mount.
- **The refresh** runs in the proxy, every 24 hours, with the HTTP client of its own container: straight to the list's
  server, never through iron-proxy and so never through the decision service, so a list cannot block its own refresh. A
  failure is a line in the log and changes nothing. It is the one thing the proxy fetches itself, from a URL that the user
  wrote, so it is not held to the private address rules of `allow`. The gateway has no refresh: with `[git]` alone a long
  session keeps its copy, and with both the version in the log says which copy refused.
- **The check** is `netpolicy.checkLists`, after `deny` and before `git`. It reads `State.Lists`, a `*blocklist.Set`, and
  refuses with `listed_site` (host or URL) or `listed_repository`. A rule of the policy with the reason `agent` that
  covers the host skips the whole check, so a list cannot end every session. `Decision.Lists` carries the version, and
  `logline.Line.Lists` writes it for a refusal by a list, from the proxy and the gateway alike. `net status` shows what
  each proxy has loaded.
- **`blocklists` does not turn `[network]` on,** and is exempt from the rule that any other key needs `unknown`. With
  `[network]` off and `[git]` on it is for Git alone. With neither section it does nothing, and the launch prints a note and
  fetches nothing. It merges as a union, so a project cannot take a global list away: the other merges, `deny` among them,
  also only add.
- **Lists that exist.** Task 16 asked whether a maintained list of bad repositories exists. None was found in a form
  ccodolo reads: the OpenSSF malicious packages repository and GitHub's advisories are OSV JSON for packages. The user page
  says so and does not suggest that `public = true` is protected.
- Tunnels, webhook catchers, paste sites and dynamic DNS matter as much as command and control servers. A new attacker domain
  is on no list. This is a cheap extra check, not a control to rely on.

## The Judge

A judge is an HTTP endpoint that you choose. ccodolo speaks one protocol, the
`/v1/systemone` API of
[Strands Decider](https://github.com/strands-labs/strands-decider). Run it on
your own machine, on a server, or put another model behind the same API. Speed,
cost and privacy are your choice. The user page is [The Judge](../network.md#the-judge).

The request and the response are those of the README and `src/strands_decider/schema.py`, read at
commit `27a3ddabc496440ed8677b3253e0b5a598d4e640` (22 December 2026). `noul` is the yes or no
question, and its answer is a float. The response also has `model`, `usage` and, in the README's
example, `latency_ms`, and ccodolo ignores them. The files do not say how an error is written, what
range `noul` has, or how to authenticate. So anything that is not a 200 with a document of this
shape is an error, a number outside 0 to 1 is an error, and a key is sent as `Authorization: Bearer`
for a gateway in front of the server, which is ccodolo's choice. The models read 32,768 tokens, and
a question is under 20 KB. The wire types are in `internal/judge/judge.go` with the same note.

- `unknown = "judge"` with no `url` stops the launch, and so does a key
  (`[network.judge] key`, the name of a variable) with no value.
- The proxy asks one test question when it loads its settings. A judge with no useful answer stops
  the launch, with its address and the problem. During a session an error or a timeout is a refusal.
- It sees placeholders, never real credentials: the decision service is before the swap. A remote judge
  does see the URLs and request bodies it is asked about, and the launch says so.
- The judge always has a focus: `--focus`, or `focus` in `[network]`, or the generic one. The proxy cannot
  see the conversation, so the judge has nothing else to compare a request with.

**Where it sits.** `Decide` is pure, and a call to a judge is not, so the judge is not a check that
runs the call. `checkJudge` is the last check. It builds an `Ask` and returns a refusal, `judge_unavailable`, that
carries it. `netpolicy.Resolve` takes that decision and an `Asker`, applies the threshold and gives the final
one. The decision service calls it inside its 20 second limit, before `Review`. A decision with no `Ask`
is returned as it is, so the judge can only allow what every earlier check passed and the budget has charged. A caller
that has no `Asker` refuses. The `Asker` of the proxy sidecar is `internal/judge.Client`, which is the only code that
links an HTTP client for the judge. `go list -deps .` still shows no gRPC, and the fuzz test and the leak set run with a fake.

**The question.** The agent writes the request, and may write text that is meant to persuade the judge. The focus
comes first. The request follows between two marker lines that hold a code made for each question. The agent's
text is escaped (line breaks, control characters, characters that do not print and the backslash), so it cannot begin a line. Every part has a cap: 2 KB of URL, 16 headers
of 200 bytes, 4 KB of body. A request over a cap is refused with `judge_too_long` and never cut. A header that looks like a credential is shown by name only. `BuildJudgeState` is the one
place the text is put in, and has the table test.

**What the judge is shown of the headers and body.** Every header that is not standard, and the standard header lines that the budget charged this request for (`Call.charged`, from the one `Budget.take` in the same `Decide`), so the judge and the budget agree on what was new. A
body in gzip or deflate is unpacked by `unpackReader`, the function that the secret search uses, and the cap is on the unpacked size. `CheckJudgeSizes` is the pure size check that `Decide` makes. The code of the marker lines is chosen by the
sidecar for each question, with a bounded number of tries if the agent's text holds it (`ErrNonceInText`), and a request is never refused for that. The memory keeps which standard lines were shown with each answer.
Ports are as for `allow`: a host that no rule names is asked about on 443 and 80 only. The test question at launch has 5 seconds. The client of the control socket waits 30 seconds for the reply (`ctlsock.ReplyTimeout`), which covers the whole load: the lookups, the question and the start of iron-proxy, each with its own limit.

**Limits.** Allow at a score of at least `threshold`. 10 seconds for a question. After 5 failures in a row, 30
seconds with no question, and then one failure reopens it. A failure is an error, a timeout, a status that is not 200 or an
answer that cannot be used, and a low score is not one. Four questions at once, and the rest wait for the
20 second limit. A redirect is never followed.

**Memory.** An answer is remembered for ten minutes for the exact request: method, whole URL, focus and the
headers that the judge saw, and never a body, so a request with a body is always asked. The key is an HMAC with a
key made for the session, so the table holds no URL. 1000 entries, and the oldest goes first. A reload drops all of it. A low score is remembered too: a
refusal that is kept saves a question and cannot leak. A failure is not. One approved page does not open the
rest of its host.

**The address.** `https` can go anywhere. Plain `http` goes only to an address that is private or
loopback, checked at launch on the host and in the sidecar, and again at each connection. `localhost` and `host.docker.internal` are private by
name. A name that cannot be looked up is refused over plain `http`. On Docker the proxy, and only the proxy, gets
`--add-host host.docker.internal=host-gateway` when the judge's URL has that name. The decision service calls the judge directly. The agent is on the isolated network and has no
route to the host.

**The log** has `judged`, `judge_score`, `judge_ms`, `has_query`, `has_body` and `url_mac` for a request that went to the judge. `url_mac` is an HMAC of the whole
URL with a key that is never written down, cut to 8 bytes, so a repeated URL can be counted within a session. That is the measure that the link origin investigation asks for.

ccodolo does not bundle a model. Strands Decider's published figures for its 2B
model on an M3 Pro are 3.3 seconds and 8.3 GB on the CPU, and 0.3 seconds on the
GPU. A container on a Mac cannot use the GPU, so it belongs on the host. Those are its figures and not ours: nothing has been
measured here, and `scripts/verify.sh judge` is how it will be.

## Credentials

The agent gets a placeholder, and the proxy holds the real value. iron-proxy swaps it in, and only
where it belongs. The maintainer decided, on
27 December 2026, that **every value that `[secrets]` fetches is held by the proxy**, whether or not it is
in `[network.credentials]`. The page says what is built now.

The user names a credential with its hosts:

```text
[network.credentials]
GH_TOKEN = ["github.com", "api.github.com"]
```

| Where the value comes from | In the container | The proxy |
|----------------------------|------------------|-----------|
| A name in `[network.credentials]`: from `[secrets]`, or else the host's environment | A placeholder | Swaps it at the listed hosts, pins them, refuses it elsewhere |
| Any other variable of `[secrets]` | A replacement token, which this page also calls a placeholder | Swaps it at `netpolicy.SwapPatterns` of the policy, pins nothing, refuses it elsewhere |
| `passthrough_vars` | The real value | Given none and searches for none |
| `[environment]` | The literal text | Nothing |

ccodolo never decides by
itself that a variable is a credential, and there is no list of well known names: only the
prefixes of tokens, for the shape of a placeholder. A name in `passthrough_vars` that `[secrets]` also fetches stops the
launch, and so does one in `[network.credentials]`, because one asks for the real value and the other for a placeholder. `secrets.CheckConflicts` stops the first
(it always did, with or without `[network]`), and `config.validateCredentialClashes` the second.

- A leaked placeholder is worth nothing.
- A placeholder sent to the wrong host is a near certain sign of a leak. It is
  refused and shown in the dashboard. The same is said for a placeholder where it is not swapped, which is harmless
  in itself and means that the request will not work.
- The real value of a secret that the proxy holds, seen in a request, got out some other way: `secret_leak` anywhere.

### What the Launch Decides

`netcred.Collect` takes the fetched secrets, the credentials and `passthrough_vars`, and returns the bundle, or an error that names variables and never a value. Decisions, each with a reason:

- **A short value stops the launch.** Under 8 characters, a token that is safe to search for cannot be made, and the alternative, to hand the agent the real value with a warning, hides the most
  important property (the agent never holds a fetched secret) in a line of output. A short secret from a provider is plausible (a region, a port), and the message says to move it to `[environment]`.
- **The AWS key pair is held and signed with, and the session token stops the launch.** `config.AWSSigningVars` is the one list of the three names that AWS tools sign with (from the AWS CLI's page on environment variables). `[network.credentials]` refuses all three, because a credential is swapped and the tools do not send these. In `[secrets]`, `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` together are held with shaped placeholders and signed with by iron-proxy (see [AWS Signing](#aws-signing)). One of them alone stops the launch and names the missing one. `AWS_SESSION_TOKEN` stops it, because `aws_auth`'s static keys have no session token. Another `AWS_` name is treated like any other secret: a first version stopped every `AWS_` name, which sent the owner of `AWS_BEARER_TOKEN_BEDROCK`, a key that is sent as a bearer token, to `passthrough_vars` and the real key in the container. The session token's message names `passthrough_vars`, which is the honest cost: the real values in the container, with no protection. A session token in `passthrough_vars` next to a held pair stops the launch too, because it would go with a placeholder key.
- **A value that is an empty string is left alone.** There is nothing to hold.
- **A credential and any other variable with the same value stop the launch.** A credential is swapped only at its hosts, and another name for the same value would be swapped at every allowed host.
  A `passthrough_vars` value that equals a held value would hand the agent the real one.
- **More than `MaxSecrets` (64) secrets stop the launch.** `netpolicy.NewSecretSet` runs on the host before any container, as it does in the proxy, and names the secrets over the limit.
- **Hosts of a secret with no list.** The user's own rules, which the policy records as the reasons `allow` and `@preset` of each rule, and the agent's own `always` hosts: the rules that have the reason `agent` and not `connector` (`Hosts.Always`; the connector host gets both reasons, because it relays to servers that the user never listed). A host that a name in `[network.credentials]` owns is left out too (`Policy.pinnedRule`): it is pinned, and a held secret must not be swapped there. Those of `mcp` servers are left out unless the user also wrote them. `netpolicy.SwapPatternsBySource` keeps the two apart, for the launch line, and `SwapPatterns` is both. A key for the
  agent's own provider in `[secrets]` is therefore swapped at the provider with no entry in `allow` (maintainer decision, 28 December 2026). The cost is that any held secret sent in a header to an agent host is swapped there, telemetry and update hosts included, if the list has them. A name in `[network.credentials]` keeps its own hosts only. An agent with no list, or one that nobody has watched, adds nothing. A rule with port 80 is plain HTTP: the user's is named as unswappable, and an agent's is skipped without a word.
  The patterns are fixed at load, as the credentials are: a reload does not change them.
- **Startup hooks** (`StartupHook` and `StartupHookVars` in `internal/tool/tool.go`) get the variables of the container, which hold the tokens. One catalog tool has a hook that uses a secret: `acli`, which logs in to Jira with `JIRA_TOKEN`. The
  hook stores the token, and later requests carry it in an HTTP Basic header, which the swap decodes. Not run against a real Jira.

### Where Each Piece Is

| Piece | Where |
|-------|-------|
| The placeholder, the choice of values, the launch lines | `internal/netcred`. Pure, with an injectable source of randomness. |
| The value of each name, and the list that the agent gets | `cmd/netlaunch.go`. `startNetwork` calls `netcred.Collect`, and `runWithNetwork` gives the agent `nl.agentVars`, which is `Bundle.AgentVars` of the fetched secrets: each is a token. |
| The hosts of a secret with no list of its own | `netpolicy.SwapPatterns` and `SecretSet.swapsAt`, in `swaphosts.go`. `proxysidecar.planSwaps` gives the same patterns to iron-proxy as rules with `ports`. |
| The wire | `proxywire.SecretValue` in `LoadRequest.Secrets`, made by `EncodeLoadSecrets`. `CheckSecrets` is the check of names that both sides run. |
| The set that is searched | `netpolicy.SecretSet`, a field of `State`. It lives in the proxy sidecar's memory and is built from the load document. `decisiond.Config.Secrets` carries it. |
| The check | `checkSecrets` in `internal/netpolicy/decide_secrets.go`, in the place that task 09 left for it, before `deny`. |
| The swap | iron-proxy's `secrets` transform, written by `proxysidecar.BuildConfig` from `Swap`s, after the `grpc` transform. |

### What the Secrets Transform Does

Read in `internal/transform/secrets/secrets.go` and `internal/hostmatch/rule.go` at the pinned tag, and then run
by the tests in `internal/proxysidecar/iron_secrets_test.go` against the real binary.

| Question | Answer |
|----------|--------|
| What does `replace` match? | The text `proxy_value`, in every header when `match_headers` is empty. `match_path`, `match_query` and `match_body` are off by default, and ccodolo leaves them off. |
| Does it decode HTTP Basic? | Yes, for the `Authorization` header only: when the value starts with exactly `Basic ` and the rest decodes as standard padded base64, it decodes it, replaces in the text, and encodes it again. An unpadded value, or Basic in another header, is not decoded, so a placeholder inside it is not found and not swapped. |
| Can it be limited to hosts? | Yes, with `rules`: a `host` (a glob, matched without the port and ignoring case), `require_tls` and `ports`. A credential's rule sets no `ports`, so a host matches on any port that the proxy accepts. The rule of a secret with no list of its own sets the port of the entry of `allow`. |
| Does a glob match a wildcard of `allow`? | `*.example.com` matches any subdomain at any depth **and `example.com`**, which an entry of `allow` does not. The decision service refuses the placeholder at a host that no entry names, before iron-proxy sees it, so the extra reach is closed there. `TestIron_HeldSwapGlobReachesTheApexToo` pins what iron-proxy does. Every form of `allow` can be written as a rule, except an entry with port 80, which is plain HTTP and is named at launch. |
| Does it act on plain HTTP? | Not with `require_tls: true`, which ccodolo sets on every rule. A test sends the placeholder over plain HTTP and the server gets it unchanged. |
| Where is the real value read from? | A `source` of type `env` (a variable of iron-proxy's own environment) or `file`. Both are read lazily, at the first request that needs the value, and kept: a file cannot be deleted at a time that is known. |
| What if no placeholder is there? | Nothing happens when `require` is off, and ccodolo leaves it off, because a public request with no credential has to pass. |

What was surprising: iron-proxy calls the decision service once more for each response, with the request as it is by then, which is after the swap. The
service answers it and keeps nothing, and the log has no header. But the real value is in the sidecar's memory in that message. The test
`TestIron_ServiceSeesThePlaceholder` records it.

**The order.** The `grpc` transform comes first and `secrets` second, so the decision service and the judge see
the placeholder, and a refusal ends the request before a swap. A test shows that the service saw the placeholder
before the server saw the real value.

### How the Real Value Reaches iron-proxy

In iron-proxy's environment, as `CCODOLO_CRED_<n>`, and not in a file. The name is not the user's: it could be `PATH` or `SSL_CERT_FILE`, which iron-proxy
reads. Why not a file: the `file` source is read at the first use and not at start, so there is no moment at which the file can be removed,
and a file in the tmpfs would be there for as long as the session is. The environment is not in `inspect`, in argv or in the image. It is in the
child's `/proc/PID/environ`, and in its memory.

What a process with the same user in the sidecar can read: the environment of iron-proxy, and, unless the kernel refuses it, its memory. The container is a scratch
image with `ccodolo-proxy` and `iron-proxy` and nothing else, and no container can reach it except the agent through its ports.
A person who can run `docker exec` into it is the user.

What ccodolo did:

- `RLIMIT_CORE` is 0 for `ccodolo-proxy`, set before it starts the child, so the child has it too. The test reads `/proc/PID/limits` of the real child.
  Also, `ccodolo-proxy serve` calls `prctl(PR_SET_DUMPABLE, 0)` on Linux, so a process of the same user cannot attach to it or read its memory. The kernel
  sets the flag again at `exec`, so this does not reach iron-proxy. That is why iron-proxy's environment is still readable by the same user.
- The value is in the load document in base64, built from byte slices that the host clears, and the proxy clears the decoded bytes and the buffers
  that the child's environment strings point to. Go keeps other copies (the `fork` and `exec` code copies the environment, and
  the JSON decoder has its buffers), which cannot be cleared from here.
- The strings that `[secrets]` and the host's environment hold are Go strings, and no more cleared than they ever were.
- The config file of iron-proxy has the placeholder, which is not secret.

### The Matcher

`netpolicy.SecretSet`. One Aho-Corasick automaton for all the patterns, about 150 lines in `ahocorasick.go`, written for this and with no dependency.
It is a complete DFA over byte classes: the bytes that no pattern has share one class, so the table is a fraction of 256 wide.
The search is one pass over each place, not one for each value or form.

The forms of a value (`secret_forms.go`), with duplicates removed: the value as it is; URL encoded (the escape of a query and of a path, every byte as `%XX`,
each with the hex digits in either case); base64 in the standard and the URL alphabet, at three alignments; and hex in either case. The base64
construction, for a value of `n` bytes that starts `k` bytes into a group of three:

1. Put `k` filler bytes in front of the value, encode the whole with no padding.
2. Keep the characters that are made of bits of the value alone. Character `i` holds bits `6i` to `6i+5`, and the filler is `8k` bits, so the first
   character to keep is `ceil(8k/6)`. The known bits end at `8(k+n)`, so the last whole character is the one before `floor(8(k+n)/6)`.

The characters cut off at each end depend on the neighbours of the value and are different every time. What is kept is the same wherever the value is. For `n` of 8 or
more, at least 10 characters are kept at every alignment, so a form is rarely found by chance (about 2^-60 for each position). The test encodes values of seven lengths at
every offset from 0 to 11 inside random bytes, in four encodings (standard and URL, with and without padding), and finds each one. Other mixes of escaped and plain bytes
are found by decoding the percent escapes of the request, up to three times, and searching each result.

Places: the host, the SNI, the CONNECT target, the URL as written, the decoded path and query, each header name as it was written, each header value, and the body.
The search reads a chunk of 64 KiB at a time and holds no more, whatever the size of a body: the DFA's state is carried from one chunk to the next, so a secret that
straddles the edge of two chunks is found, and a test places a secret at every offset of the edge in six forms. The percent decoding is a stream too (`pctStage`), which holds back a `%` in the last two bytes of a chunk
until the next one. A body is four streams: itself and three decodings. While no `%` has been seen they are one stream, and a decoding that changes nothing is not scanned twice.
A gzip or deflate body is unpacked a chunk at a time up to `MaxUnpackedBody` (32 MiB), at most `MaxUnpacking` (4) bodies at once. A request that has no place waits two seconds and is refused as
`timeout`. The memory arithmetic is in [The Proxy's Memory](#the-proxys-memory).

A body that the search cannot read is not a body that was cut. These set `Unreadable` on the call, and not `Truncated`: a coding other than gzip or deflate (brotli, zstd, a name that is not known), two codings, a gzip stream that fails or
a body that unpacks to more than the limit. The body is searched as far as it can be: what a stream unpacked before it failed, and then the compressed bytes too. An allowed host gets the request, and the decision has `Unreadable`, which the
log writes as `not_fully_checked` and `body_unreadable`. A host that is not in `allow` is refused with `body_unreadable`. `proxysidecar.Review` refuses an allowed request for `NotFullyChecked`, which is a cut body, and not for this. Decoding
brotli or zstd would need a package: the standard library has neither and no dependency of ccodolo does, so none is added.

**The size of the search table.** It was about 23 pattern bytes for each byte of a value, with a full row of the table for each. A credential of 1 KB (and a placeholder as long) needed 10 MB, 10 KB needed 106 MB, and 50 KB needed 530 MB, which killed the proxy during `load`.
Now a value of more than `WindowBytes` (64) is searched for by a window of 64 bytes from its middle, in every form, so the table is about 0.5 MB whatever the length (0.56, 0.52 and 0.62 MB for the same three). Every form of a value
contains the same form of a window of it, so a request with the whole value, in any form, has the window and is found: the forms are made a byte at a time (escapes, hex), or for base64 at all three alignments with the edge characters dropped. A request with only the window is
found too, which is a leak of a part. The middle is used because the start and end of a key file are the same in every key. At most `MaxSecrets` (64) secrets are held, each searched for as its value and as its placeholder, and
more is an error that names the ones over: a secret that is left out could be sent anywhere, or have a placeholder that nothing refuses. 64 secrets of 50 KB each need a table of 23 MiB, and the set is refused if it needs
more than `MaxTableBytes` (96 MiB). The launch builds the same set on the host, before any container, and names each shortened variable.


Performance, in `BenchmarkSearch5MB` and `BenchmarkDecide5MBBody`, on one Linux arm64 machine with 8 secrets (4 credentials, with a placeholder each, and 4 more):
about 12 ms to search 5 MiB of random bytes (450 MB a second), and about 25 ms for `Decide` of a request with that body, which is under the 100 ms in the task.
The test `TestSearchOf5MBBody` has a bound of 500 ms, because a test machine is not quiet.

The same set is how task 14 redacts text. `SecretSet.Redact(b)` returns `b` with every form of every secret replaced by `[redacted NAME]`, and `Find(b)`
returns the variable and the place of each match. Both take the set that the proxy sidecar already has.

### The Four Rules

In `checkSecrets`, in this order. A real value is checked before a placeholder, so the code is the most serious.

1. The real value of any secret that the proxy holds, a credential or not, anywhere: `secret_leak`. The agent never has it.
2. A placeholder of a credential: passes when every place it was found is a header value, the host is one of its own, and the request is over TLS. Otherwise `secret_leak`. A
   placeholder in a header in a form that iron-proxy does not swap (base64 of it, outside Basic) passes too, because it is in a header at its own host and harmless.
3. A placeholder of any other secret: the same, with `swapsAt(host, port)` in place of the credential's own host. Not pinned. There is no code for a value that was passed in: the agent has no real value to send
   anywhere, and `passthrough_vars` is not searched for, so no case needs one. A request over plain HTTP is refused by the port check before this rule, as `plain_http`, so the rule never sees it.
4. Pinning, for a host that is in the hosts of any credential. Headers: `authorization`, `proxy-authorization`, `x-api-key`, `private-token` and `cookie`, from the
   task, and `x-goog-api-key`, `api-key`, `x-auth-token` and `x-access-token`, which a provider reads in the same way. Each non empty value must contain a placeholder of the
   host, and what is left after taking the placeholder out must be nothing, a word such as `Bearer`, for HTTP Basic a user name of up to 64 plain characters with an
   optional colon, and for a cookie its name. Query keys, after decoding, in a list of 19 names (`access_token`, `api_key`, `apikey`, `key`, `token`, `auth` and others) refuse the request,
   because our placeholder is never swapped in a query. A request with no credential passes.

A reload may not change the credentials: the swap in iron-proxy and the set were made from them at load. An attempt is refused, and the proxy keeps what it has.
The hosts of a secret with no list of its own are fixed at load too, from the policy of the load document. A reload that adds a host to `allow` is accepted, and the host
is allowed, but a token sent there is refused as `secret_leak`, because iron-proxy was not set up to swap there. The docs tell the user to start a session.
A reload that takes a host away must not leave the secret wider than the saved rules, and iron-proxy's rule for it stays until the session ends. So `checkSecrets` also asks the
policy in force now: a held token needs `Policy.swapCovers(host, port)` (the user's rules and the agent's, minus deny) as well as the set from load, and a credential's token needs `Policy.Allowed(host, port)`
as well as its own hosts. A token at a host that fails either is `secret_leak`, which comes before every check that could allow the request, so iron-proxy never sees it. This is also what makes a `net deny` of a credential's host refuse the token there with this code. Tested in `TestReloadOnlyEverNarrowsWhereATokenGoes` and, with the real iron-proxy, `TestSidecar_AReloadNeverLeavesASecretWiderThanTheRules`.
A policy that lists a credential for a host and a `State` that has no set refuses the requests to that host with `internal_error`, so a bug cannot turn pinning off.

### AWS Signing

Decided on 28 December 2026. `aws_auth` is a transform of iron-proxy at the pinned version (`internal/transform/awsauth`, read at that version). The container's SDK signs with placeholder keys. The transform reads the region and the service from the credential scope in the `Authorization` header, deletes `Authorization`, `X-Amz-Date`, `X-Amz-Security-Token` and `X-Amz-Content-Sha256`, hashes the body and signs again with the real pair.

**The pieces.** `netcred.Collect` marks the pair as `Signing` and makes its placeholders (`netcred.NewAWSKeyID`: `AKIA` and 16 upper case letters and digits, `NewAWSSecretKey`: 40 characters of the base64 alphabet, random for each launch, kept distinct from every value by `Distinct`). The pair goes to the proxy in the same load document as any held secret, with no new field: `netpolicy.NewSecretSet` and `proxysidecar.planSwaps` know the pair by its two names (`netpolicy.AWSAccessKeyIDName` and `AWSSecretAccessKeyName`), and each refuses one without the other. `planSwaps` puts both values in `CCODOLO_CRED_<n>` variables as for any held secret, gives them no swap, and `BuildConfig` writes an `aws_auth` transform that reads them with `{type: env}`.

**The order is `grpc`, `secrets`, `aws_auth`.** The decision service goes first, as it always did, and sees the request as the container sent it, with the placeholder signature, so the host policy decides before anything is signed. `secrets` goes before `aws_auth` because a header that it swaps must be in place when the signature is made: after it, the signature would cover the placeholder. `aws_auth` replaces `Authorization`, which the swap does not write unless a held placeholder is in it, and then `aws_auth` takes the header off and signs anyway. `TestIron_AWSServiceDecidesBeforeSigning` runs this against the real iron-proxy: the service's call comes before the server's, a refusal by the service leaves nothing for the server, and a swapped header is signed with its real value.

**The hosts.** The proxy signs only at hosts that are both AWS names (`netpolicy.IsAWSSigningHost`: at or under `amazonaws.com` or `amazonaws.com.cn`, or under `api.aws` and not `api.aws` itself) and entries of `allow` that the user wrote (`netpolicy.SigningPatterns`: port 443 when the entry has none, never port 80). An entry is an exact name, or a wildcard on an AWS domain, which the maintainer chose to accept because AWS has too many service hosts to list. A code review found that the first version signed at every AWS name, and many are run by customers (EC2 public DNS, load balancers, `execute-api`, S3 website endpoints, any bucket): with `unknown = "allow"` or a judge pass, the agent could send a placeholder signed request to one, and iron-proxy would sign it and hand that server the real key ID, which it can echo back. So the `aws_auth` rules are the user's entries, each with its port and `require_tls`. A wildcard of `allow` on an AWS domain never names a host that a customer runs (`netpolicy.AWSCustomerRun`: a label that is `compute`, `compute-1`, `elb`, `execute-api`, `appsync-api` or `appsync-realtime-api`, or that starts with `s3-website`), in `Pattern.Matches` for `allow` and so in `signsAt` and `signCovers`, and `ParseAllow` refuses a wildcard on one. The list is not complete. iron-proxy's own `*.name` rule is wider (it matches the name itself and the customers' hosts), which is safe because the decision service refuses the placeholder first: it is asked before `aws_auth` runs. `deny` still matches every host under its wildcard. The list is fixed at load, like the swap hosts, and `SecretSet.signsAt` holds it. A reload checks `Policy.signCovers`, as `swapCovers` does for a swap: a host that left `allow` or is denied is refused, and one that a reload adds is not signed for. With the pair held and no such host, `planSwaps` gives iron-proxy no transform and no values, the placeholders are still refused, and the launch warns by name. `TestIron_AWSSigningHostsAreOnlyTheOnesListed` runs a table of hosts and ports through the real iron-proxy, and `TestIron_AWSWildcardRuleIsSignedFor` a wildcard rule. `TestWildcardOnAWS` has the hosts that a wildcard does and does not name.

**The decision service.** `kindSigningID` is the placeholder key ID: it passes only in the `Authorization` header, over TLS, at a host in the signing list that the policy in force still names. There must be one `Authorization` value, a SigV4 header that has the raw placeholder once, at the start of the credential scope, and what is left when that text is taken out is searched again, so no encoded form (base64, hex, escapes) of the placeholder may be there. Anywhere else (another header, a second `Authorization` value, the path, the query, which is what a presigned URL has, the body, a header name, another host, plain HTTP) it is `secret_leak`. `kindSigningSecret` is refused everywhere. The two real values are `kindValue` entries as for every held secret. `NewSecretSet` and `proxywire.CheckSecrets` refuse a load document that marks `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` or `AWS_SESSION_TOKEN` as a credential, and a policy that lists one. This check does not allow the host: `checkAllow` and the rest run after it as always.

**A reload.** Nothing in a reload reaches the signing: the pair, the hosts and the rule are fixed at load, and the credentials check already refuses a changed credential list. A host that leaves `allow` or enters `deny` is refused, because `signCovers` no longer names it. A host that a reload adds to `allow` is allowed by the policy and is not signed for: the placeholder is refused there. `TestSidecar_AWSReloadOnlyNarrows` runs these.

**What the tests showed about iron-proxy at the pinned version.**

- The body limit: iron-proxy shows the decision service only the first `decisiond.MaxRequestBodyBytes` of a body, and the service refuses a body at or over that as `body_too_large` before `aws_auth` runs. `aws_auth` would refuse it too (413, `body_truncated`).
- A request with no length, which is chunked on HTTP/1.1, is refused by default (400, `chunked_body_not_allowed`). `allow_chunked_body` and `unsigned_payload` exist and are not used: the first signs a body that may be cut, and the second needs S3 to accept `UNSIGNED-PAYLOAD`, which this did not test.
- S3's `aws-chunked` upload passes through with its content hash marker replaced by the hash of the framed body, so S3 would not read it. Recorded, and not tried against S3.
- A request to a listed host with no `AWS4-HMAC-SHA256` `Authorization` header is refused (400, `missing_sigv4`), with an unsigned GET or a bearer token. That is a regression for an unsigned download from a listed host and for `AWS_BEARER_TOKEN_BEDROCK` while the pair is held. Rules of `aws_auth` match on host, method, path and port, not on headers, so there is no rule that skips them. With the rules limited to the listed hosts, an unsigned request to any other host passes through `aws_auth` untouched (the table test shows the server receives it with no 400), so public downloads from hosts outside the list work.
- `aws_auth` signs every header that the request has, and iron-proxy deletes the hop by hop headers (`Connection`, `Keep-Alive`, `Te`, `Upgrade` and what `Connection` names) later, when it builds the upstream request (`sanitizeUpstreamHeaders`). A client that sends `Connection: keep-alive` gets a signature over a header that AWS never sees, and AWS refuses it. `TestSidecar_AWSHopByHopHeadersBreakTheSignature` shows it with a test server. Whether a real SDK sends one is not known: Node does. The decision service could fix it, because the `grpc` transform may return a modified request, and a version that strips those headers for signing hosts is small, but it makes the service change a request, which it has never done, and it was not decided.
- The signature that `aws_auth` makes is checked by `verifySigV4` in `internal/proxysidecar/sigv4_test.go`, written from the specification and checked against the published `get-vanilla` vector. ccodolo's `go.mod` has no AWS SDK, and the binary must not get one.

**Not tested.** Real AWS, any real SDK, S3 multipart, `aws-chunked`, a region or service that the test did not use (the tests sign for `s3` in `us-east-1`), and a `Host` header that iron-proxy rewrites.


### Gaps

- The part of a body over the limit, and later WebSocket messages, are not searched. A `tcp` connection is not read.
- A secret that the agent splits or encrypts is not found. `secrets_rules.json` has two cases that are written down as known gaps and a test fails if one is closed without the docs.
- A user name in Basic is not checked for a second credential.
- Response bodies are not read. A service that echoes headers hands the agent the real value. The launch check uses one (httpbin) to see the swap.
- base64 that is wrapped in lines is not found.
- A value that the agent can read from somewhere else in the container, such as a file you mounted, is still the agent's.

This works for keys and tokens that are listed. It does not yet work for
a browser login: see [Open Questions](#open-questions).

## Git over SSH

SSH is encrypted, so a proxy that allows `github.com` cannot see which repository
or whose key is in use. The gateway ends the agent's connection and starts its
own.

1. ccodolo makes a random token for each session. It opens the gateway and
   nothing else. It does the job of a throwaway key, with no key file in the
   container.
2. The agent runs git as usual. A system SSH config sends every connection to
   the gateway, with the host and port the agent asked for.
3. The gateway reads the git command, which names the repository and says
   whether it is a fetch or a push.
4. If it is allowed, the gateway connects to the forge with your key, and checks
   the forge's host key.

```text
[git]
name = "Dave Example"
email = "dave@example.com"
key = "op://Private/GitHub/private key"    # or "~/.ssh/id_ed25519"
sign = true

[[git.hosts]]
host = "github.com"
push = ["skwashd/ccodolo"]
fetch = ["skwashd/shared-library"]
public = false

[[git.hosts]]
host = "git.example.com"
port = 2222
host_key = "ssh-ed25519 AAAA..."
```

- **Fetch:** only the repositories in `push` and `fetch`. One key often covers several clients,
  so being able to read a repository is not enough. Private submodules and dependencies have to
  be listed. `public = true` adds any public repository. The check for "public" is remembered for ten minutes (a no for one), so a repository made private can still be fetched with your key for up to ten minutes. The gateway image carries a CA bundle, copied from a stage whose base image is pinned by digest (Dependabot's `docker` ecosystem keeps the digest current), so the check can reach `https://`. An image without a bundle makes it fail closed.
- **Push:** only the repositories in `push`. Setup suggests the current remote and
  you confirm it.
- **Global and project:** a host is its name and port. For a host in both files, each field
  the project sets replaces the global one, and a field it leaves out keeps the global
  value, as does a host it does not mention. A project's `push`, `fetch` and `public` are not
  a union, unlike `allow`. A repository that is still wanted has to be listed again, and
  `push = []` means none.
- **Repository names** are compared by `config.NormalizeRepository`, with `config.KnownForge` saying which rule applies. Gateway and decision service call them and do not copy the rule. On github.com, gitlab.com, bitbucket.org and codeberg.org at port 22: drop one leading `/` and a trailing `.git`, and ignore ASCII case. On any other host, or another port: drop only a trailing `.git` and compare exactly. A request that is not a valid repository name is refused.
- **Config is checked per file** by `config.ValidateGitFiles`, which `Load` and `dump` call before merging, because the merge folds a host that one file lists twice. Errors about `key` and `signing_key` never show the value.
- **The rule for a repository** is one function, `(*GitConfig).Access`, used for SSH by the
  gateway and for HTTPS by the decision service. A repository in `push` can be fetched and
  pushed. One only in `fetch` can be fetched. Any other can be fetched only if the host
  has `public = true` and the repository is public, which the caller checks. Nothing else
  is allowed.
- **Switches:** `key` is a 1Password reference or a path that is absolute or starts with
  `~/`. `enabled = false` turns a global section off for one project. `signing_key` takes
  the same forms, and `key` signs when it is not set. `sign` defaults to true.
- **Checked when config loads:** `name` and `email` are required and cannot hold a newline,
  `<` or `>`. A host is a plain name or IP address, and a `host_key` looks like
  `<type> <base64>`. A repository is `owner/repository`, with more levels for GitLab groups,
  and never has `..`, a wildcard, a leading `/` or a trailing `.git`. One file cannot list a
  host and port twice. A section that is on with no `[[git.hosts]]` and `sign = false`
  would do nothing, so it stops. A `host_key` that is missing for a host not in the list
  of known forges is checked later, where that list is used.
- **Refused:** shells, other commands, port forwarding, agent forwarding and
  SFTP. Git LFS over SSH is refused as well at first, because it hands the agent an
  HTTPS token that skips the repository rules. LFS over HTTPS is not affected.
- **Host keys** for the large public forges ship with ccodolo. Any other host
  needs `host_key`. The gateway never trusts a key on first use.
- **The GitHub API** is not covered. `gh` can do whatever its token allows, so use a token
  limited to the project's repositories.
- **HTTPS remotes** get the same rules when `[network]` is on too. The decision
  service applies it, and otherwise the agent could change protocol to get round it.

### The Gateway Program

The program is `sidecar/git-gateway`, and the logic is in `internal/gitgateway`. Its pieces:

- **Start.** `ccodolo-git-gateway serve` opens the control socket at `/run/ccodolo/gateway.sock` and listens on nothing else. `load` reads one JSON document from standard input (`gitwire.LoadRequest`) and prints the reply (`gitwire.LoadReply`). The socket takes one document: a second is refused, and a document that is refused stops the gateway. Then it listens on 2222 (SSH) and 7000 (the lifeline). The socket code is `internal/ctlsock`, with nothing in it about git, so the proxy sidecar can use it.
- **Two waits.** Without settings, the gateway stops after two minutes. After them, it stops after two minutes without a lifeline, and when the first lifeline closes. A second lifeline connection is closed at once.
- **The token line** is `<token> <host> <port>\n`, at most 512 bytes in five seconds, read a byte at a time so nothing of the handshake is taken. A bad line or token closes the connection at once, both ways. The host `ccodolo-sign.invalid` takes the one command `ccodolo-sign`, see [What the Gateway Checks](#what-the-gateway-checks).
- **The command** is parsed by `gitgateway.ParseCommand`, which takes only the exact forms git writes, and is fuzzed. The gateway sends the forge a command that `UpstreamCommand` builds from the parsed parts, and never the client's string.
- **Host keys.** A host that has `host_key` is checked against it alone. A known forge without one is checked against `internal/gitgateway/known_hosts.txt`, which says where each key came from. The shared rule is in `internal/gitrules`, which `internal/config` also calls. A test checks that the forges in the file are the ones `config.KnownForge` names.
- **Names on other hosts.** A host that is not a known forge compares the path exactly, so `ssh://git@host/owner/repo` (a leading slash) does not match `owner/repo`. Use the `git@host:owner/repo` form for such a host.

With `[network]`, an SSH config that skips the gateway has no route out, so it fails.

The base image has no SSH client, so ccodolo adds `openssh-client` when `[git]` is on.

Without `[network]`, the lists limit what your key can do and nothing more.
The agent could still reach the forge directly with a key that someone gave it.
ccodolo says so at launch.

### The Launch

The order is in `cmd/gitlaunch.go` and `docs/git-keys.md#what-a-launch-does`. Where it differs from the design above, this is what the code does:

- **Names and labels.** `ccodolosc-git-<id>` and `ccodolosc-net-<id>`, with `ccodolo.role` and `ccodolo.session`. `<id>` is 8 hex digits from `crypto/rand`. No name contains `ccodolo-`.
- **The network** is an ordinary bridge made with `network create --label ...`. It is not `--internal`: the agent keeps its open network access and its own `ports`. The agent is given the gateway's address from `inspect`, never a name.
- **The gateway container** is `run -d --rm` with `--cap-drop ALL` on both runtimes. Docker also gets `no-new-privileges`, the process limit of the agent, `--memory 128m`, `--read-only` and `--tmpfs /run/ccodolo:rw,noexec,nosuid,size=1m,uid=65532,gid=65532,mode=0700`. Apple's runtime gets none of those four, because its reference does not say who owns a tmpfs and the gateway is not root: the image makes `/run/ccodolo` owned by that user. The one mount is `sidecar/logs/`, which is made world writable below a directory that only the person can open, so the gateway's user can write to it. On Linux that leaves `git-gateway.log` owned by that user.
- **Load.** `exec -i <gateway> /usr/local/bin/ccodolo-git-gateway load`, with the document on standard input. While the gateway starts, a failed load is tried again every quarter of a second for up to 30 seconds, as long as the container runs. A refusal stops the gateway, so it is not tried again, and its first message is the one shown.
- **The agent container** gets `--network`, `CCODOLO_LIFELINE`, `CCODOLO_GIT_GATEWAY` (address and port), `CCODOLO_GIT_HOST` and git's settings as `-e` entries, and `CCODOLO_GIT_SESSION` as a bare `-e NAME`. `runArgs` takes a `*RunExtras`, and with nil the argv is unchanged.
- **Cleanup.** The gateway stops through the lifeline. A failure before the agent starts, and Ctrl+C, stop it and remove the network on a context of their own. The next launch removes networks with our label, no containers and more than ten minutes of age (`docker.Backend.CleanStaleNetworks`, which takes the clock). On Windows `execCLIAfter` also stops the session when the CLI ends.
- **The SSH config** is `/etc/ssh/ssh_config.d/00-ccodolo.conf`, written when the image is built with `[git]` on, with `openssh-client`. `ccodolo-agent connect` sends the token line and joins the streams, and `known-hosts` prints `ccodolo-gateway <public key>`. A user's own `~/.ssh/config` can override it, and the launch says that the lists limit the key only when `[network]` is off.
- **A host with no `host_key`** that is not a known forge stops the launch before the build, with the `ssh-keyscan` command.
- **The first launch** with a key is remembered in `sidecar/git-key-noted`, by fingerprint.
- **Apple's runtime** uses only the flags in Apple's command reference and the JSON of its Codable types at the tags 1.2.0 to 1.8.0. None of it has run on a Mac.

## Signing Commits

**One key does both jobs.** The key that authenticates to the forge also signs,
and the agent holds neither. Nobody has to manage a second key or set up GPG.

Git can hand SSH signing to another program, through `gpg.ssh.program`. ccodolo
puts a small one in the image, `ccodolo-ssh-sign`:

1. Git calls it with the text of the commit or tag.
2. It sends the text to the gateway over the same SSH connection type, with the
   same session token.
3. The gateway checks the text, signs it with your key and returns the
   signature.
4. Git stores an ordinary SSH signature. The forge and other people verify it as
   they verify any other.

The signature comes from your real key, so the forge can show it as Verified. The session
token only opens the gateway and never signs.

Anything that is not signing, such as `git log --show-signature`, goes to the
normal `ssh-keygen`.

### What the Gateway Checks

The command is `ccodolo-sign`, on the host `ccodolo-sign.invalid` only, and only when
`sign` is true in the loaded settings. `internal/gitgateway/sign.go` serves it. Nothing
else runs on that host, and the command runs on no other host. It makes no outgoing
connection, so it works with no `[[git.hosts]]`.

The gateway reads at most 10 MB from standard input, in 30 seconds, and refuses unless
`ParseSignable` accepts the text:

- **No NUL byte, and a blank line ends the headers.** A carriage return or any other control
  character in a header is refused. In the message only NUL is, because the message is not parsed.
- **UTF-8 is required of the committer or tagger line only.** Git keeps the author bytes of
  a commit recoded from a legacy encoding, and records an `encoding` header after the
  committer, so a cherry pick of one has to be signable. Tested with real git, which also
  writes `mergetag` and `encoding` after the committer; they are accepted.
- **A commit** starts with `tree`, then any number of `parent`, then one `author`, then
  one `committer`, in that order. Ids are 40 or 64 lowercase hex digits. **A tag** starts
  with `object`, then `type`, `tag`, and one `tagger`. Headers after those may be any
  `name value` line, and a line that starts with a space continues the one before it
  (`mergetag`). A second `committer` or `tagger`, a repeated `tree`, `parent` or
  `author`, and an existing `gpgsig` are refused. A push certificate or plain text
  fails at the first line.
- **The committer or tagger address is `email`, byte for byte.** The header is
  `name <address> seconds zone` with no other `<` or `>`, and what is between them
  must equal `email`. Git and forges treat the domain as not case sensitive, but a local
  part can be case sensitive and the gateway does not decide which. Byte equality is the
  safe choice, so `Dave@example.com` does not match `dave@example.com`. The launch sets
  `user.email` from the same string, so ordinary commits match.
- **The author can differ.** Rebase and cherry pick need that.
- **The namespace is `git`, the hash is `sha512`.** An RSA key signs with `rsa-sha2-512`.
  The signature is made with the real key, `signing_key` or else `key`. The session
  token and the gateway's host key for the session never sign. A test checks that the
  public key inside the signature is the user's.

`sign = true` with an `email` that is empty or that git would write differently is refused when
the settings load, and `[git]` validation refuses it too. Real git (2.47) strips from both
ends any byte of 32 or less and any of `, : ; < > " \ '`, and removes `<` and `>` inside.
A dot, a hyphen, `+`, `!`, `(`, `=`, `/` and non ASCII are kept. `gitrules.GitEmail` does this, and
a test compares it with real git. It is an error, not a trim, so the user sees the address
they wrote is not the one on the commit.

The log line for a signature has the key's fingerprint, the kind, the SHA256 of the text
that was signed (`payload_sha256`), and the subject with control characters removed and
cut to 80 characters. The id of a signed commit holds the signature, which the gateway
has not seen, and the id of the unsigned text is not in the repository, so the log does
not offer an object id. It never holds the text. A refusal is logged too, with a reason
and no text.

`ParseSignable` is fuzzed (`FuzzParseSignable`). The test asserts what the gateway
promises of every text it accepts.

This is why the design does not forward an SSH agent. An agent sees only a hash,
so it cannot tell a commit from anything else.

### Git Settings

`internal/gitenv` builds the settings: `gpg.format`, `gpg.ssh.program`, `user.signingkey`
(`key::<public key>`, from the gateway's reply), `commit.gpgsign`, `tag.gpgsign`,
`user.name` and `user.email`, through `GIT_CONFIG_COUNT`. With `sign = false` only the
last two are set. These override `.git/config`, which a test shows with real git. That
matters, because a host set up for 1Password can name a signing program there that does
not exist in the container.

**One list for the launch.** The entries that cover a repository file (Kiro and
Antigravity) and these come from different places, and two counts would make git read
one set and drop the other with no error. `gitenv.Env` takes the covered entries, the
[`environment`] table and the settings and returns one set under one count: covered
entries first, then these, after any `GIT_CONFIG_COUNT` the user's `[environment]` sets.
`Launch.GitEntries` keeps the covered entries, and `Launch.SetGitSettings` rebuilds the
variables with the settings added. The launch calls it once it has the signing public
key.

**The signing program.** `ccodolo-ssh-sign` is `ccodolo-agent` under another name, linked
in the image only when `[git]` is on, and it tells itself apart by `argv[0]`. Git calls it
with `-Y sign -n git -f <key file> -U <buffer file>` (a test records this from the git on
the machine and pins it). It does not read the key file, and takes the buffer file as the
last argument. It runs `/usr/bin/ssh -T -o BatchMode=yes -l git ccodolo-sign.invalid
ccodolo-sign` with the buffer on standard input, which the system SSH config sends to the
gateway with the session token. The reply goes to `<buffer>.sig`. On a refusal it prints
the gateway's message, leaves no `.sig` file and exits 1. Any other `-Y` goes to
`ssh-keygen` by exec, with the same arguments.

`ssh` gets 60 seconds, and after the kill the helper waits 3 more for a child that holds the pipes (a ProxyCommand), so a hung one cannot keep `git commit` waiting. If `ssh` cannot be started the message says so and names the missing SSH client, since the gateway was never asked. A session variable that is present but empty is filled from `/proc/1/environ` like a missing one. The tests that run git through the real helper are Linux only (`sign_git_linux_test.go`), because `ccodolo-agent` is built for Linux only. Other systems get one test that skips with NOT RUN.

The path to `ssh` is a constant. A build with the tag `ccodolotest`, which only the tests
use, reads it from `CCODOLO_TEST_SSH`. The agent can already run anything, so the point
is only that a release build has no way to redirect it with a variable.

**The launch stops** when `[environment]`, `passthrough_vars` or a secret sets
`GIT_COMMITTER_EMAIL` to an address other than `email`, with signing on. The task file also
names `EMAIL`. Real git shows it does nothing here: it is read only when `user.email` is not
set, and the launch always sets that through `GIT_CONFIG_*`, whereas `GIT_COMMITTER_EMAIL`
wins over it (`TestRealGitEmailVariables`). So `EMAIL` is left out, and a launch is not
stopped for a variable git would never use.
`gitenv.CheckEnvironment` runs before the build on `[environment]`.
`gitenv.CheckNames` takes names and a callback that compares a value and says only yes or
no, and runs after the secrets fetch, so no value is read where it could be printed. Both
are in `cmd/git.go`, which `runRoot` calls: the first before the build, the second after the secrets are fetched.

### Agents That Filter Variables

Codex can drop variables whose names contain `KEY`, `SECRET` or `TOKEN` from the commands
it runs, and `GIT_CONFIG_KEY_0` matches. With the count left and the keys gone, git stops
with an error on every command. Sources disagree about whether this is on by default.

- ccodolo's own variables avoid those words: `CCODOLO_GIT_GATEWAY`, `CCODOLO_GIT_SESSION`
  and `CCODOLO_GIT_HOST`.
- When one of them is missing from `ccodolo-agent`'s environment, it reads it from
  `/proc/1/environ`, which belongs to the same user (`withSessionVars`, tested).
- `scripts/verify.sh agents` starts each pinned agent with a fake model that makes it run
  one shell command (`scripts/verify/shell-model.js`: the wire format of each of the
  four, and the shell tool found in the request). The command is `git config --get` for
  a setting that only `GIT_CONFIG_*` holds, and a listing of the names of the six
  variables. The check is `agents/<name>/git-vars`. All four agents pass: Claude Code
  (`Bash`), Codex (`exec_command`), Copilot (`bash`) and OpenCode (`bash`) show all six
  variables, and git reads its setting.
- A control, `agents/codex/git-vars-control`, gives Codex `shell_environment_policy.inherit =
  "core"`. Then all six are dropped, which shows the check can tell. An `exclude` of
  `*KEY*` did not drop `GIT_CONFIG_KEY_0` in the same run, and that is not explained: the
  default of the pinned version passes the variables, but the claim about the default
  filter in other sources is not settled by it. A user who sets a policy of their own in
  Codex's config can still lose `GIT_CONFIG_*`, which ccodolo cannot repair from the
  outside. The launch does not change any agent's own setting, because none of the four
  needs it by default. A `CCODOLO_GIT_*` variable that is missing is read from PID 1, but
  `GIT_CONFIG_*` has no such fallback.
- Kiro and Antigravity are not pinned and need a login. `scripts/verify.sh agents` prints
  NOT RUN for each, with the steps.

### Setting Up the Forge

Once per account. Use the public key you already have. `email` also has to be a verified
address on the forge account, or the commit shows as Unverified.

| Forge | What to do |
|-------|------------|
| GitHub | Add the same key a second time, with the type "Signing Key" |
| GitLab | Set the key's usage type to "Authentication & Signing" |
| Bitbucket Cloud | Nothing more. The same key does both. |

### What a Signature Means

It says the commit was made in a session you started, with your key. It does not
say that you read it. The agent can have any commit signed that passes the
checks, without asking.

If that is not enough, set `signing_key` to a different key. Then agent commits
can be told apart from yours, at the cost of the second key. It is optional and
not the default.

The agent can also turn signing off for a commit. To refuse unsigned commits,
use the forge's branch rules.

### Where the Key Comes From

- `op://...` needs the 1Password build. 1Password asks for approval at launch, as
  it does for `[secrets]`.
- A path is read on the host, and a path that ends in `.pub` is refused. If the key has a
  passphrase, ccodolo asks for it without echo, three times at most, and stops when it
  has no terminal or on Ctrl+C. Only a wrong passphrase is tried again. The gateway gets the key with the passphrase removed.
- Any of OpenSSH, PKCS#1, SEC1 and PKCS#8 text is read. `internal/gitkey` turns it into one
  format, an unencrypted OpenSSH private key, so the gateway reads only that one. Ed25519,
  ECDSA and RSA work. A PKCS#8 key with a passphrase is refused. 1Password gives PKCS#8
  unless the reference ends in `?ssh-format=openssh`, and either works.
- A hardware key, such as a `sk-` key or one in the Secure Enclave, cannot be
  exported. It stops the launch with a message that says so.

ccodolo passes the key to the running gateway on standard input. It is not in an
argument, a file, or the output of `docker inspect`. The gateway keeps it in
memory.

## The Sidecars Are Targets

- **The lifeline port has no token.** The first connection to port 7000 is the lifeline. The helper makes it at container start, before any agent code runs, and the proxy shares that code. The agent already holds the session token, so a token on this port would not keep it out. Anything on the session network that connected first could hold the gateway open, or end it by closing. Ending it only removes access: it fails closed. A second connection is closed at once.
- The CA key, the config, the audit log and the values in `[network.credentials]` are never in
  the agent container.
- Each sidecar gets only its own secrets. The proxy never has the SSH key, and the
  gateway never has an API key.
- The agent can reach the proxy, DNS and gateway ports. It cannot reach
  iron-proxy's metrics, which are on loopback in the proxy's container, or the decision service, which is a
  Unix socket in a tmpfs that nothing else mounts. The proxy has no management API: the config has no
  `management` block. The proxy's own listeners are on the inside address only, and iron-proxy's are on
  loopback. A published port is the one listener that is not, and it is refused if the proxy uses the port.
- **The proxy's container**: not root (65532), `--cap-drop ALL`, a read only root file system, a tmpfs at
  `/run/ccodolo` (the sockets and the files of iron-proxy, owned by the user, mode 0700) and a memory limit.
  Ports 53, 80 and 443 need the right to open a low port with no capability: on Docker, the sysctl
  `net.ipv4.ip_unprivileged_port_start=0`, which a container with a network of its own has by default and a
  launch sets again. A capability added to a user that is not root does not help on Docker (Docker sets no
  ambient capabilities). On Apple's runtime it does not help either: with `NET_BIND_SERVICE` added, iron-proxy was refused
  port 53, and the proxy cannot write the sysctl as root because `/proc/sys` is read only. So `ccodolo-proxy` in the
  image carries the file capability `cap_net_bind_service=p`. The kernel puts that one capability in the program's
  permitted set when it starts, if the capability is in the container's bounding set and `no_new_privs` is off. That is
  so on Apple's runtime, where the proxy has `--cap-add NET_BIND_SERVICE`. There `ccodolo-proxy serve` makes it
  effective and ambient, and holds it for as long as it runs, and iron-proxy, its child, has it too: each can open a
  low port in its own container, and no more. On Docker the capability is not in the bounding set, so the program starts
  with nothing, with or without `no-new-privileges`, and neither program holds any capability at all.

  The capability has no effective flag, and that matters. With the flag, the kernel refuses to start a program whose
  capability is not in the bounding set, and `no-new-privileges` does not change that: an earlier form of the image
  had the flag on both programs, and a person's run of `scripts/verify.sh container` stopped with
  `exec: "/usr/local/bin/ccodolo-proxy": operation not permitted`. The present form passed a person's runs on both
  runtimes.
- The proxy's log goes to its standard output, or to `proxy.log` in the directory given with `-log-dir`. Each
  line is JSON with a `kind`: `decision` (host, port, method, code, rule, time in milliseconds, and
  `not_fully_checked`), `tcp` (entry, host, port, result, bytes each way, time), `upstream_error` (host, status and the
  error, from iron-proxy, when a request failed on its way out, such as a refusal by the ranges), `proxy` (its own events)
  and `iron-proxy` (its own messages). iron-proxy's log is read and the lines about requests are dropped, because
  they have full URLs. Errors have every URL replaced. No line has a path, a query, a header or a body. A test
  checks this.
- The CA is made for each project and trusted only inside its container. It is
  never added to the host.
- Both run with the same hardening as the agent container.
- If the proxy stops, the agent has no web access. If the gateway stops, it has no
  git over SSH and cannot sign.

ccodolo hands the terminal to Docker and is gone, so it cannot clean up. The
agent container holds a connection to each sidecar, and a sidecar exits when its
connection closes. The next launch removes any network left behind.

## Logs

Each request and signature is logged under the project directory, outside
anything the agent can read, in one format that both sidecars write (`internal/logline`), in a directory for
each session: `sidecar/logs/<session>/proxy.log` and `git-gateway.log`. Each line has the time, the session,
the digest of the policy that was loaded, whether the request was inspected in full, in part or not at all, the
action, host, port, method, path, decision, reason code and bytes sent. The path is kept only for a host in
`allow`, with every query value dropped, known secrets in any form replaced, and control characters and
escape sequences removed (the agent chooses this text, and a terminal shows it). Refusals that repeat within a
minute are joined into one line with a count. A file stops at 50 MB with one line that says so, and the
launch keeps the newest 30 sessions. [The Log](../network.md#the-log) says it for a user.

```bash
ccodolo net log --project triage
ccodolo net allow --project triage docs.example.com
```

`net allow` edits the project's `ccodolo.toml` and reloads the proxy of each running session of the project. The
config file stays the truth. Task 14 built it: the notes on what it does with open connections, with a tcp
entry and with a deny that would still win are in [Changing the Rules While a Session
Runs](../network.md#changing-the-rules-while-a-session-runs). iron-proxy 0.65 has `/v1/reload` and
`/v1/status` in its management API, and nothing that closes a connection: its WebSocket relay decides
nothing after the 101. So the proxy sidecar closes the connections itself, at its front, by the server name in the TLS
handshake.

## Your Own Proxy

Two ways to replace parts, so the interfaces should be kept clean from the start:

- **The whole proxy.** ccodolo provides the network, the certificate and the
  environment. It can promise that your proxy is the only way out. It makes no
  claim about what the proxy allows.
- **The decision service only.** It is a gRPC service with one job.

Behind a corporate proxy, the proxy sidecar connects through it. The git gateway
cannot, unless that proxy allows SSH. iron-proxy then checks
private addresses against the corporate proxy and not the final target, so rule 2
above needs its own check.

Neither is in the first release.

## What It Does Not Stop

- **A slow leak.** An allowed host can receive data in requests that look
  ordinary. The budget limits unknown hosts only.
- **Raw TCP.** Nothing in a `tcp` connection is checked.
- **Search run by the provider.** Some agents search the web from the vendor's
  servers. The proxy never sees those requests. Check each agent and document it.
- **WebSocket messages.** Only the opening request is checked.
- **Bad instructions in a page.** It limits what an agent can do about them.
- **Image builds.** Build steps run with normal network access.
- **A wrong judge.** It will allow things it should not, and refuse things it
  should allow.

## Build Order

1. **Git keys.** The gateway and signing. It needs none of the network parts.
2. **Known hosts.** The proxy, both runtimes, credentials, logs, and all six agents.
3. **Research and triage.** Bad site lists, budgets and the judge.
4. **Later.** Link origin, and repository rules for the GitHub API.

Call `[network]` experimental until 2 is done.

## Tests

- **A leak set.** Each trick is a case that must be refused: a token in a query,
  encoded forms, a host name that carries data, DNS, DNS over HTTPS, QUIC, an IP
  address, a redirect, an attacker's API key, an attacker's SSH key, a push to
  another repository over SSH and over HTTPS.
- **A normal set.** Recorded coding and triage sessions that must pass.
- Publish both rates for each judge that is tried. This is also how to compare
  them.
- An empty `allow` must mean nothing is allowed.
- With neither section, or with only an image set, the build and run commands must be
  the same as before this feature.
- With an image key set and unreachable, the launch stops and Docker Hub is not
  contacted.
- A service on the host that listens on all addresses must be out of reach.
- On Apple's runtime, every way of running a command in the container must run it as
  `coder`.
- CI runs all of it on Docker on Linux. Everything else is marked untested until
  someone runs it.

## What Was Checked

**Tried.** A prototype of the gateway ran on Linux with git 2.43 and OpenSSH 9.6,
against a real `sshd` standing in for a forge. It was Python, on one machine,
with no containers.

| Tried | Result |
|-------|--------|
| Commit, tag and rebase, signed through the gateway | Verified by git |
| Push with the same key | Worked |
| `gpg.ssh.program` set to a missing program in `.git/config` | Overridden, signing worked |
| Push to a repository not in the list, with and without an attacker's key | Refused |
| A host not in the list, a shell, a second command, `..` in a path | Refused |
| Signing as another committer, or signing text that is not a commit | Refused |

Five signed commits took 0.4 seconds in total.

**Tried for task 04.** The gateway, the real `ccodolo-ssh-sign` and real git (2.47.3 here)
run together in `internal/gitgateway`, with the test binary standing in for `ssh`: a commit,
an amend, a merge, a rebase of three commits by another author, a cherry pick of another
author's commit and an annotated tag, each with Ed25519, ECDSA and RSA. This machine has
no `ssh`, `ssh-keygen` or `sshd`, so a Go verifier written from `PROTOCOL.sshsig` checks every
signature (magic, version, namespace `git`, hash `sha512`, `rsa-sha2-512` for RSA, and the
public key inside is the user's). It stands in for `ssh-keygen -Y verify` and is not that.
**Not run:** `git verify-commit`, `git verify-tag` and `ssh-keygen -Y verify` (the tests skip
and say so), and the path through OpenSSH's `ssh`. `FuzzParseSignable` ran for 60 seconds
(4.3 million executions) with no failure.

That run used a throwaway key. A second one used the session token instead: a fetch
worked, and a wrong token, a wrong gateway host key and an unlisted push were
refused. With the wrong token, git waited until it was killed, so the gateway has to
close the connection.

**Tried for task 06.** The launch steps run against a fake runtime for both Docker and Apple's `container`: the order of the steps, a failure at each step, Ctrl+C at each point, the token and the key in no argv, environment or file, the key cleared after load, the launch lines, and the stale network rule on recorded listings. Real git also runs through the built `ccodolo-agent connect` as the transport, against the gateway in the test. **Not run:** any container, the path through OpenSSH and the SSH config (`scripts/verify.sh container` has the checks), a signature shown as Verified on a real forge, Apple's runtime, and Windows.

**Tried for task 10.** The pinned iron-proxy release ran as a process on Linux (arm64), with the decision service and
the proxy sidecar program, against Go test servers on loopback and a Go DNS stub. `scripts/verify.sh proxy` runs it.
HTTP/1.1, HTTP/2, a WebSocket upgrade, a redirect, server sent events, a reply that starts after 60 seconds, plain
HTTP, no server name, a different `Host`, a protocol that is not HTTP, HTTPS on another port, a service that refuses,
hangs, errs, speaks nonsense, is killed or is missing, uploads over 16 MiB, DNS, the refused ranges and a carved out
address, the listeners, the watchdog, a reload, the log, the secrets, raw TCP through the real forwarder, a published
port and a real `npm install`. The decision service saw each request before the server did. The detail is in the
[proxy sidecar section](#what-the-proxy-sidecar-runs). The Go tests are in `internal/proxysidecar`.

**Not run for task 10**: the image build and every container check (`scripts/verify.sh container` has them, and this
machine has no Docker), ports below 1024 as a user that is not root on any runtime, adding an address to the loopback
interface, Apple's runtime, IPv6, and an `npm install` through containers.

**Read, not run.** The statements about iron-proxy that the tests do not cover come from its source and
README. The Strands Decider figures are the project's own.

**Not checked.** What is listed under [Still to Test](#still-to-test), signature
badges on a real forge, and reading a key through the 1Password SDK. The spike's
sidecar allowed every host, so no rule in this design has been tested.

**Tried for AWS signing.** The pinned iron-proxy, the whole proxy sidecar and a test server that checks the SigV4 signature against the real secret (`internal/proxysidecar/iron_aws_test.go`, with a verifier that matches the published `get-vanilla` test vector): a request signed with placeholders arrives signed with the real pair, over HTTP/1.1 and HTTP/2, with the placeholder key ID and signature nowhere in it; a host that `allow` does not name, and a host that is not AWS, never get a signature; a presigned URL, the placeholders anywhere else and the real values are refused as `secret_leak`; the decision service is asked before anything is signed; a body at the limit, a chunked body, an unsigned request and a bearer token are refused; and a request with a `Connection` header gets a signature that the server refuses. **Not run:** real AWS, a real SDK, S3 multipart and `aws-chunked`, and any region or service but `s3` in `us-east-1`.

## Open Questions

- **Browser logins.** The agent holds that token and it changes on refresh, so it
  can be neither swapped nor pinned in the same way. Until this is solved, the
  provider remains a way out for those projects, and ccodolo has to say so at
  launch. Refusing the provider's file upload paths may help.
- **Link origin.** Finding links means reading responses, and that must not delay
  a stream. It may have to be limited to HTML and JSON from unknown hosts.
  iron-proxy cannot express that today: its host rules can only include, and the
  response body setting covers a whole transform.
- **A mirror for every image.** Someone who cannot reach Docker Hub can move the
  sidecars and each tool, but not the Debian base. Should one key cover them all?
- **The budget.** The right size has to come from recorded sessions. The proxy logs what each domain used and
  `scripts/budgetreport` prints the spread. Until real sessions are in it, the 8 KB and 64 KB are provisional.
- **Signing with nothing to push.** Does `sign = true` need a `[[git.hosts]]`
  entry? It does not in this design.
