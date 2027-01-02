# Testing

Run `scripts/verify.sh quick` after each change. If it fails, the change is
not done.

## Validate Before Committing

```bash
go vet ./...
go test ./...
golangci-lint run ./...
GOOS=windows go build -o /dev/null ./...   # the binary ships for Windows; catch unix-only imports here

# The same again with the 1Password provider compiled in. Without the tag,
# internal/secrets/onepassword.go is never compiled, tested or linted.
go vet -tags=secrets_1password ./...
go test -tags=secrets_1password ./...
golangci-lint run --build-tags=secrets_1password ./...
```

## `scripts/verify.sh`

`scripts/verify.sh` wraps these checks and prints PASS, FAIL or NOT RUN with a reason for each. It exits nonzero on any FAIL, and NOT RUN is never a pass.

### `quick`

Runs the block above (vet, tests and lint, with and without the tag, and the Windows build). Run it after each change.

`scripts/verify_sh_test.go` is part of it. It checks that every `*_checks` function in `scripts/verify.sh` is called outside a quoted string, and that each `sh -c '...'` body parses with `sh -n`. `bash -n` cannot see a call that was pasted inside a quoted string. `shellcheck` is not run by `quick`.

In Claude Code, a Stop hook (`.claude/hooks/verify.sh`) runs it when Claude stops with uncommitted changes, and sends Claude back once if it fails. It is a reminder, not a gate. Other agents have only the rule in `AGENTS.md`.

### `agents`

`scripts/verify.sh agents` installs the pinned agents from `internal/agent/agent.go` into `~/.cache/ccodolo-verify/agents` (override with `CCODOLO_VERIFY_AGENTS_DIR`) and launches the real Claude Code, Codex, Copilot and OpenCode against dummy MCP servers and a fake model endpoint.

It needs no Docker and no credentials.

Each check runs three ways: baseline (the unwanted servers must start), with ccodolo (the real `extensions.Plan` and `Apply`, through `scripts/verify/plan`), and with the blocking arguments removed (the check must then fail). Claude Code, Codex, Copilot and OpenCode have the last two so far.

The Claude Code scenario `connectors-list` checks the managed allowlist with dummy servers standing in for claude.ai connectors (no login in CI): Claude Code reads managed settings only from `/etc/claude-code`, so the agent starts in a private mount namespace (`unshare -rm`, else `sudo -n unshare -m`; neither works: NOT RUN) whose `/etc` is a copy holding the file that `Plan` and `Apply` wrote, found through the `mounts` the plan helper prints.

Kiro and Antigravity are not covered (they are not pinned and need a login, so the script prints NOT RUN for each; `--allow-not-run=NAME,...` turns every other NOT RUN into a FAIL, which CI uses; the cover is tested with real git in `internal/extensions/cover_git_test.go`, which `quick` runs).

OpenCode installs its plugin package into every `.opencode` directory on its first start, from the npm registry, so the script starts it once with a five minute limit before the checks.

A removal that another mechanism also covers proves nothing, so each scenario separates them (Codex: the `-c` override for repository servers and plugins, and the `config.toml` edit for the agent's own).

The helper maps container paths such as `/home/coder/.claude` to the throwaway HOME, which is also the project directory.

It installs with `npm install --global=false --location=project --prefix <dir>`, because a user npm config with `global=true` would otherwise install into their home directory.

### `container`

Builds an image and runs basic checks inside it. It builds a second image with `[git]` on, from the sidecar images of `scripts/build-sidecars.sh`, and checks that it holds `ccodolo-agent`, that the lifeline holds a connection, that `session.sh` is still PID 1 and that `docker stop` is still fast. It also runs a git session against an sshd container that stands in for the forge: `scripts/verify/gitsession` starts the network and the gateway with the same code a launch uses (the real argv and the real load), and the agent is the project image running `sleep`. It checks that the SSH config is in the image and that `/etc/ssh/ssh_config.d/*.conf` is read (`ssh -G`), a clone, a signed commit and a signed tag that the forge holds, a push to a repository that is only in `fetch` that is refused, a repository that is not listed that is refused, that `docker inspect` of the gateway holds no token or key, that the sidecar is not in the session listing, and that `docker kill` of the agent stops the gateway. `CCODOLO_VERIFY_SLOW=1` adds a pause of 100 seconds, which is longer than the keepalive. It prints NOT RUN when Docker is missing, and **nobody has run it yet**: the checks were written on a machine with no Docker.

It also builds `ccodolo-proxy:dev` and runs it the way a launch will: not root, no capabilities, a read only root file system, a tmpfs, a memory limit, on an internal network, with a held lifeline and an agent container beside it. It checks the label, the licence, the pinned iron-proxy, that the proxy loads its settings and listens on ports 53, 80 and 443 as a user that is not root, that it listens on the inside address and loopback and nowhere else, that the agent cannot reach its metrics or iron-proxy's listeners, that a request for a host that is not allowed is refused with its reason, that `docker inspect` shows no part of the CA key and no mount, and that the proxy stops when the agent's lifeline ends. It then runs the session of a launch with `[network]` (`net_session_checks`, with `scripts/verify/netsession`, which calls the real `StartNetwork`): an image built with the project's CA, the sidecars, an agent that proves its network, the probes of the spike kit (direct TCP, UDP 53 and 443, ICMP, IPv6, cloud metadata, a listener on the host and one in the Docker VM), a request that is refused and one that is allowed, `npm` and git over HTTPS with their presets, a `tcp` session with a holder (an entry by name, an entry by IP address, two on one port, an address that is not listed, the agent unable to add one), a published port from the loopback address and not from another, two sessions at once, the same with `[git]` on, a socket mount refused three ways, and the sidecars stopping when the agent is killed. None of it has run either. None of this has run: the machine it was written on has no Docker. Its checks that need a Mac, and a request that is allowed through a container, print NOT RUN.

### `proxy`

`scripts/verify.sh proxy` downloads the pinned iron-proxy release into `~/.cache/ccodolo-verify/iron-proxy` (Linux only), checks the checksums of the archive and of the program against `internal/ironpin`, and runs the Go tests that need it with `CCODOLO_TEST_IRON_PROXY` set to its path. It needs no Docker. Set `CCODOLO_VERIFY_SLOW=1` for the tests that take a minute (a reply that starts after 60 seconds), and `CCODOLO_VERIFY_NPM=1` for a real `npm install` through the sidecar, which prints the peak connections and the bytes. Without the variable, `go test ./internal/proxysidecar` runs the unit tests and prints NOT RUN for the rest. CI runs this mode as the `proxy` job in `validate.yml`, with the slow tests and the npm measurement as the only results that may be NOT RUN.

A new iron-proxy that behaves differently fails these tests on purpose. `ironpin.ForwardsBodyRemainder` is what a bump has to set when a release sends the rest of a large body.

## Manual Checks

No script starts a real agent session in a container. Before a commit, do
these by hand:

- **Build test**: `go build -o /dev/null .`
- **Runtime test**: Create test project and verify agent launches
- **Multi agent test**: Test with 2+ agents if touching agent selection logic
- **Windows**: CI runs vet/test/lint on `windows-latest` but cannot launch a Linux container there. A change to `exec_windows.go`, the mount argv, TTY detection, or the environment handed to the runtime CLI needs a manual launch on a Windows machine with Docker Desktop — including typing into the agent TUI (the #29 symptom)

```bash
# Quick test flow
go build -o ccodolo .
./ccodolo --project test-changes --agent claude --create-new --tools python,uv
# Verify: project dir, ccodolo.toml, container launches with python+uv
exit
./ccodolo --project test-changes --agent copilot  # Test switching

# Test reconfigure with flags
./ccodolo --project test-changes --reconfigure --agent antigravity --tools python:3.12-slim,nodejs
# Verify: ccodolo.toml updated, diff shown before applying

# Test the MCP and connector flags (non-interactive; each changes only its own key)
./ccodolo --project test-changes --reconfigure --mcps= --connectors HubSpot
# Verify: mcp = [] and account_connectors = ["HubSpot"] saved, nothing else changed

# Test reconfigure interactive (manual)
./ccodolo --project test-changes --reconfigure
# Verify: agent and tools screens, then the MCP configuration screen (boxes, orange global entries,
# loading. while the connectors are fetched, r, Add a server), diff + confirmation before saving.
# With any of --agent, --tools, --mcps, --connectors no screen opens at all
```

### Git Launch Checks for a Person

These need a Mac, a Windows machine or a GitHub account, and have not been run by anyone. Report each as NOT RUN until you have.

**On Docker.** Run `scripts/verify.sh container` and read every line. Then, by hand:

1. Make a throwaway key and add it to a test GitHub account twice, as an authentication key and as a Signing Key. Use an `email` that is verified on the account.
2. Set `[git]` for a test project with that key, `github.com` and a repository you own. Launch it with `ccodolo --project test-git`. Check the launch line and the first launch note.
3. In the agent, make a commit and an annotated tag with `git tag -m msg v0`, and push both. On GitHub, both must show as Verified.
4. Press Ctrl+D. Run `docker ps -a` and `docker network ls`. The gateway must be gone. The network stays until the next launch removes it, after ten minutes.
5. Launch again. Detach with Ctrl+], run `docker ps`, and reattach with the dashboard or `--exec`. Write down what git does after the reattach. The gateway's connection belongs to the agent container, so it is expected to stay open.
6. Pause the agent with `docker pause <name>` for more than 75 seconds (the connection's keepalive is 15 seconds idle, then four probes 15 seconds apart), unpause it, and run `git fetch`. Write down what happens. The kernel answers the probes for a paused container, so the connection is expected to survive. If it does not, the gateway has stopped and git says so.
7. In the agent, run `ssh -G github.com`. The `proxycommand` must be `ccodolo-agent connect`. Run `git clone` of a repository you did not list. It must be refused.
8. Read `~/.ccodolo/projects/test-git/sidecar/logs/git-gateway.log`. On Linux the file may belong to another user id. Write down who owns it.
9. Check `docker inspect` of the gateway while it runs: the token and the key must not be in the output.
10. Check that `--tmpfs /run/ccodolo:rw,noexec,nosuid,size=1m,uid=65532,gid=65532,mode=0700` was accepted: the gateway runs. If Docker refuses the `uid` option, the launch stops with Docker's message.

**On Apple's runtime.** Use `runtime = "apple"`, and build the sidecar images with `scripts/build-sidecars.sh container`. Then do steps 1 to 4 and 7 above with `container` in place of `docker`. Also check what the code could not:

- `container network list --format json` and `container inspect <name>` print the shapes that `internal/docker/testdata/sidecar/apple-*.json` hold. If a field is named differently, `sidecar_parse.go` needs a change.
- The agent reaches the gateway at the address in `CCODOLO_GIT_GATEWAY`, on a network made with `container network create`.
- Whether the gateway can run with `--read-only` and `--tmpfs /run/ccodolo`, and who owns a tmpfs there. Today the code uses neither.
- Which states `container inspect` reports while the gateway starts. The code waits through `unknown` and fails at once on `stopped` and `stopping`, from the enum in Apple's `RuntimeStatus.swift` (unknown, stopped, running, stopping). If a healthy gateway is ever reported as stopped, or a started one never reaches `running`, that is the place to look.
- `container stop` then `container delete --force` leaves nothing behind, and `container network delete` removes the network.

**On Windows.** Launch a project with `[git]` on from Windows Terminal. Type in the agent. Make a commit and push it. Press Ctrl+D, and check that the gateway and the network are gone. Launch again and close the console window: the gateway must stop when the container ends.

### Network Launch Checks for a Person

These need Docker servers that this was never run on, and have not been run by anyone. Report each as NOT RUN until you have. `[network]` works on Docker only, so there is nothing for Apple's runtime.

**On each of OrbStack, Docker Desktop, Colima and Windows with Docker Desktop.** Run `scripts/verify.sh container` and read every line starting with `container/network session`. Then, by hand:

1. Check `docker version --format '{{.Server.Version}}'`. It must be 28.0 or later.
2. Set `[network]` for a throwaway project with `unknown = "deny"` and `allow = ["@npm"]`. Launch it with `ccodolo --project test-net`. Read the launch lines. They must say that `[network]` is experimental.
3. In another terminal, run `docker network inspect ccodolosc-net-<id>-in`. `Internal` must be true, and `Options` must have `com.docker.network.bridge.gateway_mode_ipv4` as `isolated`. The `Containers` must be the proxy only (and the gateway with `[git]`), and none of them at the first address of the subnet.
4. In the agent, run `curl -m 5 https://example.com`. It must be refused. Run `curl -m 5 https://registry.npmjs.org/express`. It must work, and the proxy's log must show it.
5. In the agent, try each of these, and check that none gets out: `curl -m 3 http://1.1.1.1`, `curl -m 3 http://169.254.169.254`, `nc -zv -w 3 <the first address of the subnet> 22`, a UDP packet to port 53 of 8.8.8.8, `ping -c 1 8.8.8.8` and an IPv6 address.
6. On the host and in the Docker VM, start a listener on all addresses (`python3 -m http.server 8000`, and `docker run -d --network host busybox httpd -f -p 8001`). The agent must reach neither one by any address that it can see, including the network's first address and `host.docker.internal`.
7. Add `tcp = ["primary.db.example.com:5432", "10.20.0.15:5432"]` pointing at a database that you control. Launch again. Run `docker ps`: the holder, `ccodolosc-hold-<id>`, must be there and the agent must show `--network container:...`. In the agent, `nc -zv 10.20.0.15 5432` must work, and `nc -zv 10.20.0.16 5432` must not. Try to add an address in the agent with `ip addr add 10.20.0.16/32 dev lo`: it must fail.
8. Add `ports = ["3000"]` and run a server on that port in the agent. `curl http://127.0.0.1:3000` on the host must work, and the same on another address of the host must not. Reattach with the dashboard and with `--exec` while the holder is up: both must find the agent.
9. Run `docker inspect` on the proxy and on the holder. The CA key must not be in the output. Run `docker run --rm -v ~/.ccodolo:/x busybox ls /x` to see that `projects/test-net/sidecar/ca` has the key at mode 0600 and the proxy has no mount of it.
10. In `~/.docker/config.json`, add a `proxies` block with a `default` of `httpProxy` and `httpsProxy` pointing nowhere. Launch. In the agent, `env | grep -i proxy` must show no proxy variable, because the proxy does not need one.
11. Mount the Docker socket as a volume. The launch must stop and say why. With `allow_runtime_socket = true` it must start, and print the warning on every launch. Do this by the real path, by a symbolic link to it, and by its directory.
12. Kill the proxy with `docker rm -f ccodolosc-proxy-<id>`. The agent must keep running with no web access, and the dashboard will not say so. Write down what the agent shows.
13. Press Ctrl+D. Run `docker ps -a` and `docker network ls`. Both sidecars must be gone. Both networks stay until the next launch removes them, after ten minutes. Kill the agent's container with `docker kill` and check the same.
14. Start two sessions of one project at once, in two terminals. Each must have its own pair of networks.
15. Repeat 2 to 5 and 13 with `[git]` on as well. The gateway must be on both networks, and a push must work.

**On Windows.** Launch a project with `[network]` on from Windows Terminal, and do 4, 5 and 13. Docker Desktop on Windows has not been tried, and the named pipe `\\.\pipe\docker_engine` is refused as a volume.

## The Docs Are Tested Too

`quick` runs `internal/doccheck` and `internal/tool/docs_test.go`, which fail
when the docs drift from the code or a link between pages breaks. What they
check is in [Design](../DESIGN.md#the-docs-are-tested).
