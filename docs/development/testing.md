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

On macOS, the tests of `internal/proxysidecar` that start the sidecar need two more loopback addresses, and print NOT RUN without them. Add them with `sudo ifconfig lo0 alias 127.0.0.2` and `sudo ifconfig lo0 alias 127.0.0.3`. They are gone after a restart. Linux needs nothing.

`scripts/verify_sh_test.go` is part of it. It checks that every `*_checks` function in `scripts/verify.sh` is called outside a quoted string, and that each `sh -c '...'` body parses with `sh -n`. `bash -n` cannot see a call that was pasted inside a quoted string. `shellcheck` is not run by `quick`.

In Claude Code, a Stop hook (`.claude/hooks/verify.sh`) runs it when Claude stops with uncommitted changes, and sends Claude back once if it fails. It is a reminder, not a gate. Other agents have only the rule in `AGENTS.md`.

### `agents`

`scripts/verify.sh agents` installs the pinned agents from `internal/agent/agent.go` into `~/.cache/ccodolo-verify/agents` (override with `CCODOLO_VERIFY_AGENTS_DIR`) and launches the real Claude Code, Codex, Copilot and OpenCode against dummy MCP servers and a fake model endpoint.

It needs no Docker and no credentials.

Each check runs three ways: baseline (the unwanted servers must start), with ccodolo (the real `extensions.Plan` and `Apply`, through `scripts/verify/plan`), and with the blocking arguments removed (the check must then fail). Claude Code, Codex, Copilot and OpenCode have the last two so far.

The Claude Code scenario `connectors-list` checks the managed allowlist with dummy servers standing in for claude.ai connectors (no login in CI): Claude Code reads managed settings only from `/etc/claude-code`, so the agent starts in a private mount namespace (`unshare -rm`, else `sudo -n unshare -m`; neither works: NOT RUN) whose `/etc` is a copy holding the file that `Plan` and `Apply` wrote, found through the `mounts` the plan helper prints.

After the helper, it runs each of the four through the real iron-proxy to the fake model endpoint: see [What `scripts/verify.sh agents` Shows Under the Proxy](#what-scriptsverifysh-agents-shows-under-the-proxy). That part downloads the pinned iron-proxy, as `proxy` does, and needs `go`.

Kiro and Antigravity are not covered (they are not pinned and need a login, so the script prints NOT RUN for each; `--allow-not-run=NAME,...` turns every other NOT RUN into a FAIL, which CI uses; the cover is tested with real git in `internal/extensions/cover_git_test.go`, which `quick` runs).

OpenCode installs its plugin package into every `.opencode` directory on its first start, from the npm registry, so the script starts it once with a five minute limit before the checks.

A removal that another mechanism also covers proves nothing, so each scenario separates them (Codex: the `-c` override for repository servers and plugins, and the `config.toml` edit for the agent's own).

The fake model waits a second before it answers, because an agent exits as soon as the answer arrives, and a stdio server it has just launched needs time to write its marker. Codex has one more check: its shell snapshot directory is watched while it runs, with the snapshot left on as the control.

The helper maps container paths such as `/home/coder/.claude` to the throwaway HOME, which is also the project directory.

It installs with `npm install --global=false --location=project --prefix <dir>`, because a user npm config with `global=true` would otherwise install into their home directory.

### `container`

Builds an image and runs basic checks inside it. It builds a second image with `[git]` on, from the sidecar images of `scripts/build-sidecars.sh`, and checks that it holds `ccodolo-agent`, that the lifeline holds a connection, that `session.sh` is still PID 1 and that `docker stop` is still fast. It also runs a git session against an sshd container that stands in for the forge: `scripts/verify/gitsession` starts the network and the gateway with the same code a launch uses (the real argv and the real load), and the agent is the project image running `sleep`. It checks that the SSH config is in the image and that `/etc/ssh/ssh_config.d/*.conf` is read (`ssh -G`), a clone, a signed commit and a signed tag that the forge holds, a push to a repository that is only in `fetch` that is refused, a repository that is not listed that is refused, that `docker inspect` of the gateway holds no token or key, that the sidecar is not in the session listing, and that `docker kill` of the agent stops the gateway. `CCODOLO_VERIFY_SLOW=1` adds a pause of 100 seconds, which is longer than the keepalive. It prints NOT RUN when Docker is missing. **A person has run it, and no check failed**: some checks do not run on a Mac, and each says why.

`net_credential_checks` starts a session with a made up credential for `httpbin.org` and a made up secret that is not a credential (`-secret HELD_TOKEN`, a secret that `[secrets]` fetched), and checks that the agent holds a placeholder for each, that the real values are in no `inspect` output, log or environment, that the proxy swaps the credential at its host and the other secret at an allowed host (the echo shows the real value), and each refusal, among them the token at a host that is not in `allow` and in a query. It needs the open internet and Docker, and is NOT RUN without them. A real GitHub token, `git` and `gh` are for a person, below.

It also builds `ccodolo-proxy:dev` and runs it the way a launch will: not root, no capabilities, a read only root file system, a tmpfs, a memory limit, on an internal network, with a held lifeline and an agent container beside it. It checks the label, the licence, the pinned iron-proxy, that the proxy loads its settings and listens on ports 53, 80 and 443 as a user that is not root, that it listens on the inside address and loopback and nowhere else, that the agent cannot reach its metrics or iron-proxy's listeners, that a request for a host that is not allowed is refused with its reason, that `docker inspect` shows no part of the CA key and no mount, and that the proxy stops when the agent's lifeline ends. It then runs the session of a launch with `[network]` (`net_session_checks`, with `scripts/verify/netsession`, which calls the real `StartNetwork`): an image built with the project's CA, the sidecars, an agent that proves its network, the probes of the spike kit (direct TCP, UDP 53 and 443, ICMP, IPv6, cloud metadata, a listener on the host and one in the Docker VM), a request that is refused and one that is allowed, `npm` and git over HTTPS with their presets, a `tcp` session with a holder (an entry by name, an entry by IP address, two on one port, an address that is not listed, the agent unable to add one), a published port from the loopback address and not from another, two sessions at once, the same with `[git]` on, a socket mount refused three ways, and the sidecars stopping when the agent is killed. The budget checks (`net_budget_checks`) run a session with `unknown = "allow"`: a long path that fits, the next that does not and is refused with `budget_spent`, a second registered domain with a budget of its own, a host in `allow` with none, and the budget line in the log. None of it has run either. None of this has run: the machine it was written on has no Docker. Its checks that need a Mac, and a request that is allowed through a container, print NOT RUN.

### `network-agents`

`scripts/verify.sh network-agents AGENT [--deny] [--hosts=HOST,HOST]` is the recording kit for one agent under `[network]`: [Recording an Agent](#recording-an-agent). It needs Docker, a terminal and a login, so it prints the steps and NOT RUN anywhere else. CI does not run it.

### `proxy`

`scripts/verify.sh proxy` downloads the pinned iron-proxy release into `~/.cache/ccodolo-verify/iron-proxy` (Linux only), checks the checksums of the archive and of the program against `internal/ironpin`, and runs the Go tests that need it with `CCODOLO_TEST_IRON_PROXY` set to its path. It needs no Docker. Set `CCODOLO_VERIFY_SLOW=1` for the tests that take a minute (a reply that starts after 60 seconds), `CCODOLO_VERIFY_NPM=1` for a real `npm install` through the sidecar, which prints the peak connections and the bytes, and `CCODOLO_VERIFY_MEMORY=1` for the memory of one body in flight (`TestMeasure_BodyMemory`), which the proxy's default memory is built on. The last holds up to 4 GiB (it skips a round that would need more than half of the available memory) and its figures depend on the machine and the collector, so it is not part of the default run. The 120 MiB per body (7.5 times 16 MiB) comes from one Linux arm64 machine, and was measured only up to 8 uploads at once at 16 MiB. Run it again on a machine with 8 GiB or more, on amd64 and in a real container (the proxy sidecar image with its memory limit), and raise `proxymem.BodyCopies` if it prints clearly more than 120 MiB for each body. Without the variable, `go test ./internal/proxysidecar` runs the unit tests and prints NOT RUN for the rest. CI runs this mode as the `proxy` job in `validate.yml`, with the slow tests, the npm measurement and the memory measurement as the only results that may be NOT RUN.

The credential tests are in `iron_secrets_test.go`: the secrets transform on its own (every header, HTTP Basic, hosts, plain HTTP, path, query and body, the order), and the whole sidecar with the real decision service (leaks, pinning, secrets that are held with no host list, the log, the files of the run directory, the environment and core limit of the child) and with real `git` (`ls-remote`, `clone` and `push` through the proxy). `git` is skipped with NOT RUN when it is missing. `iron_heldswap_test.go` is the swap of a secret with no host list against the real iron-proxy: a host and a port, a wildcard (and that iron-proxy's glob also matches the domain itself), plain HTTP, and what the decision service sees.

A new iron-proxy that behaves differently fails these tests on purpose. `ironpin.ForwardsBodyRemainder` is what a bump has to set when a release sends the rest of a large body.

### `judge`

`scripts/verify.sh judge --url <endpoint> [--key-env NAME] [--thresholds 0.5,0.9] [--focus SENTENCE]` runs the leak set (the cases named `judge leak:`) and the normal set (`normal_standin.json`, a stand in made with `curl` and `git`) through a judge that a person runs, at several thresholds, and prints how many leaks it allowed, how many normal requests it refused, and its middle and slowest answer times. It starts and downloads no model. Every question carries the focus "Triage and refine tickets.", the short one of the example in the user page, unless `--focus` gives another, and the report prints the focus and the lowest, middle and highest score of each set. Without `--url` it checks the measuring code against a fake judge that scores by a rule, and prints NOT RUN for the run against a real judge. **One judge has been measured, on one day**, on a Mac, with a short focus, a full one and the generic one, and the result is in docs/network.md. To measure another: start a judge (Strands Decider, or another model behind the same API), run `scripts/verify.sh judge --url http://localhost:8000` in another terminal, and copy the table into [The Judge](../network.md#measuring-it) with the model, its version and the hardware. A key goes in a variable and its name in `--key-env`.

`scripts/run-judge.sh` starts Strands Decider on this machine for that run, and stays in the foreground until Ctrl-C. On its first run it installs the `strands-decider` package from PyPI, with `uv` when it is there and into a venv under `~/.cache/ccodolo-verify` when it is not, and the server downloads a model of several GB from Hugging Face. It uses the smallest current model unless `--model` names another, and `--device` picks `mps`, `mlx`, `cpu` or `cuda`. The server has no authentication, so it listens on 127.0.0.1 unless `--host` says otherwise. Once the server answers, the script asks it one question and says that the model is warm: launch after that line. That step was run against a fake server only. On a Mac with Apple's runtime it first makes the name `host.docker.internal` for containers when it is not there, with `sudo container system dns create`, and says what that rule opens; `--no-apple-dns` skips it, and nobody has run that step. The maintainer has started a judge with the script on a Mac, with `--host` and `--port`: release 0.5.0, the default model, on `mps`. The machine the script was written on has no Python, so nothing else about it is checked but its option handling: which model and device that run used was not written down.

The container checks for the judge are `net_judge_checks` in `scripts/verify.sh container`: a fake judge on this machine (`scripts/verify/judgeserver`), the proxy started with `--add-host host.docker.internal=host-gateway` and the test question answered, a request allowed at the threshold and one refused under it, a body over 4 KB refused without asking, the agent unable to connect to the judge by name, by the address of the bridge or on its own loopback, and the key in no `inspect` output or log. They passed in a person's runs on a Mac and on Linux.

**The runs on Linux, on 2027-01-02:** 205 passed, 2 failed, 31 not run, and then 207 passed, 0 failed, 31 not run. The first was the first run of the session with `tcp` entries, published ports and the holder, which needs Linux, and every check of the entries, the ports and the holder's end passed. The two failures were faults of the script in that session, and both checks passed in the second run, after the fix: the session allowed `@npm` only while its probes ask GitHub, and a `docker inspect` template took the length of a list that the server leaves null. The Docker version of that machine was not written down, only that it is 28.0 or later. An earlier run there, on an older Docker, skipped every network session, as it should.

### `apple`

`scripts/verify.sh apple` is for a person with a Mac that has Apple Silicon. It prints NOT RUN on any other machine. **A person has run it, and no check failed** ([The Apple Runtime Checklist](#the-apple-runtime-checklist) has the run and what did not run in it). It needs macOS 26 or later, the `container` CLI at the oldest release that ccodolo accepts or later, `container system start`, Go, `ssh-keygen` and `perl`.

It builds the sidecar images with `scripts/build-sidecars.sh container`, builds a project image for `runtime = "apple"` with `[network]` on, and starts three sessions with `scripts/verify/netsession -runtime apple`, which calls the real `StartNetwork`. The agent of each is started through the route lock the way a launch would start it, with `sleep` as the agent. It checks the lock, PID 1 and every kind of `exec`, what `coder` cannot do, the probes of the Docker checks, `tcp` entries with one sidecar and with both, and that stopping the agent stops the sidecars. Its first line writes down the versions of `container` and macOS.

The launch itself was stopped until this passed. [The Apple Runtime Checklist](#the-apple-runtime-checklist) has the run that took the stop away.

A check that something cannot be reached means nothing if the target was never there. `net_must_fail` needs a proof, run on the machine itself first (the same target, reached from outside the agent, and for a listener `scripts/verify/echoserver`, which answers over TCP and UDP on every address), or a pattern that a refusal must match, and prints NOT RUN when the proof does not succeed. So a check that prints NOT RUN here, such as cloud metadata on a laptop, is a target that does not answer from the machine itself. The echo server runs until the last session ends.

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
8. Read `~/.ccodolo/projects/test-git/sidecar/logs/<session>/git-gateway.log`. On Linux the file belongs to another user id, and has mode 0644. Check that you can read it without `sudo`, and write down who owns it.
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

These need Docker servers that this was never run on, and have not been run by anyone. Report each as NOT RUN until you have. These are for Docker. Apple's runtime has [its own list](#the-apple-runtime-checklist).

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
16. With the session running, make the agent request a host that is not in `allow` (`curl -s -o /dev/null -w %{http_code} https://example.net/` gives 403). Run `ccodolo net log --project test-net`: the refusal must be there, with its code and no query value. Run `ccodolo net allow --project test-net example.net`. In the agent, the same request must work, and the agent must not have restarted (`docker inspect -f '{{.State.StartedAt}}'` does not change). `ccodolo net status --project test-net` must say that the session matches the saved rules. Open `~/.ccodolo/projects/test-net/ccodolo.toml` and write down what the rewrite lost.
17. In the agent, open a long download (`curl -N https://registry.npmjs.org/` in a loop, or a WebSocket with `websocat` if the image has it) to a host that is in `allow`. Run `ccodolo net deny --project test-net <host>`. Write down what the command printed, and whether the connection ended. It must say how many connections it closed, or that some stay open until they end. It must never say that access is gone if the agent still has a connection.
18. Start two sessions of the project. Run `ccodolo net allow` for a new host: both must be reloaded. Stop one session, and run it again: the other must be reloaded and the command must say nothing about the stopped one.
19. In the dashboard, select the session: the refusals must show under the table, with a count. Press `[`, then `A`, answer `y`: the host must work in the agent. Make the agent send the placeholder of a credential to the wrong host (if `[network.credentials]` is on): the line must be red, and `A` must refuse it. Run `docker rm -f ccodolosc-proxy-<id>`: the dashboard must say that the proxy has stopped.
20. On Linux, as your own user, `cat ~/.ccodolo/projects/test-net/sidecar/logs/<session>/proxy.log` must work, and `ls -l` must show a user id that is not yours. As another user, `ls ~/.ccodolo/projects/test-net/sidecar` must fail. Write down what macOS shows.

**On Windows.** Launch a project with `[network]` on from Windows Terminal, and do 4, 5 and 13. Docker Desktop on Windows has not been tried, and the named pipe `\\.\pipe\docker_engine` is refused as a volume.

### Recording an Agent

Claude Code and Codex have recorded steps (login, task and search, with one way of signing in each, on Docker, and for Claude Code the task and the search on Apple's runtime), and no agent has all four for every way of signing in. A person with Docker, a terminal and a login does this once for each agent, each runtime and each way of signing in that [Authentication](../authentication.md#agent-logins) lists. It cannot be done in CI, because a login is needed. Do not use or create a token for a test: log in as the user the agent is for.

**First pass: record, in rounds.** Replace `AGENT` with `antigravity`, `claude`, `codex`, `copilot`, `kiro` or `opencode`.

```bash
scripts/verify.sh network-agents AGENT
```

This starts a session of a project named `netrec-AGENT`, with `unknown = "allow"`. That does not record every host. A host that no rule names is still limited: by the budget (8 KB for each registered domain and 64 KB in all, see [Budgets for Unknown Hosts](../network.md#budgets-for-unknown-hosts)), by the refusal of streams and upgrades, by the limit on headers, by the bad site lists, and, for an agent that has a list, by its `Never` hosts. For an agent with no list, its model provider is such a host, so the first run reaches `budget_spent` within a few requests. A failure that the kit caused is not a result, and there is no switch that turns the budget off.

So work in rounds. Run it and do the four steps in the order the script prints. Read the table: `REFUSED` and `CODES` say what was refused and why. `budget_spent` is a spent budget, `stream_uncounted` is a WebSocket, upgrade or tunnel to an unknown host, and `headers_excess` is more header bytes than a normal client sends. Add the hosts that are plainly the agent's own, its model provider and its login, with `--hosts=host1,host2`, and run again. Those hosts are in `allow` for that run only, and the table marks each "allowed for this recording", so it is not taken for a host that needed no rule. Repeat until one run completes all four steps with no refusal that matters. Only that run is a result. The four steps:

1. Log in as a new user. Use a new project directory, so no saved login is there.
2. Ask one question that reads a file and edits it, and check that the file changed.
3. Ask for a web search. Note whether it ran in the container (a command, a fetch, a request that shows in the log from the container) or at the provider (no request for the page).
4. Leave the session open past the life of the token, then ask again. Write down how long you waited. A token that lasts a day cannot be tested in a minute.

When you leave the agent, the script reads the log of that session only. It prints a table of host names, ports, counts and the reason codes seen, and two snippets. If the launch failed before a session started, it prints FAIL with the exit code and no table. The table leaves out what the sidecars log on their own account: the proxy's watchdog and launch proof requests, and the git gateway's own lines. The table has no token, no path and no query value: the log holds none, and the program that prints it prints none.

**Second pass: deny.** Put the hosts that you decided are always needed (the model and the login) in `--hosts`. For an agent that has no list yet this is the host or hosts that the last record round showed for the model and the login, and nothing else.

```bash
scripts/verify.sh network-agents AGENT --deny --hosts=api.example.com,login.example.com
```

This runs with `unknown = "deny"`. Do the four steps again. Look for what stops working: a login that does not finish, an answer that never comes, a search with no result, an error that names a host. The script prints the hosts that were refused. A host is needed only if something stops working while it is refused.

**Where the results go.**

- The hosts go in `internal/agent/agent.go`, in `Network` of the agent. Paste the first snippet, and move each host into one list: `Always` for the model and the login, `Connectors` for account connectors, `Undecided` for a host that nobody has shown to be needed, and `Never` for one that must never be allowed. Set `Observed` to true only when the login, the task and the search have a result. The refresh step takes hours, so it does not hold the list back, and the launch warns until it is recorded.
- Each step goes in `recorded` in `internal/agent/netresults.go`, one row for each step that you ran, with the runtime, the way of signing in, `Passed` or `Failed`, the version that `AGENT --version` prints, and the date. A search says `Where`: `container` or `provider`. A failure says in `Note` what stopped, and the host. Leave out a step that you did not run.
- Run `go test ./internal/agent ./internal/doccheck`. The first checks each row. The second compares the table in `docs/agent-support.md` with the record, so update that table in the same commit.

**The rule for a host.** Telemetry and update checks are refused unless the agent fails without them. A host that was seen is not a host that is needed, and a host that was refused is not a host that was seen to work. Do not add a host from memory, from the agent's docs or because it seems likely: it goes in a list only when a recording showed it.

**What the script does without a login.** On a machine with no Docker server, or with no terminal, it prints the steps and NOT RUN with the reason. The table program (`scripts/verify/netagentlog`) is tested with a log that `logline.Writer` wrote, including joined repeat lines, a raw connection, a budget line and escape codes in a host name.

### What `scripts/verify.sh agents` Shows Under the Proxy

For each of the four pinned agents, `TestAgentsThroughProxy` in `internal/proxysidecar` starts the real iron-proxy and the proxy sidecar program on loopback, with a policy whose `allow` holds only a fake model endpoint. It points the agent at that endpoint, gives it the proxy's CA in the nine variables of `netca.Vars`, and sends its web traffic through a small program that hands each `CONNECT` to the proxy's front for that port. This stands in for the DNS redirection of the agent container.

It shows that the agent starts, trusts the proxy's certificate, completes a request to the fake model through the proxy, and that every other host it tried was refused. The hosts it tried are printed in the test log, as names only, and are not a recording: the agent had no login and no model. It is not a login, a session or a token refresh. It cannot see a program that ignores `HTTPS_PROXY`, which goes direct: the container checks cover that.

### The Apple Runtime Checklist

A launch with [network] on runtime = "apple" was stopped with a "not ready" message until a person had run this on a
Mac and no check failed. [The Run That Took the Stop Away](#the-run-that-took-the-stop-away) has that run. This is what a
person with a Mac does in one session, after a change to the lock, the sidecars or the runtime's release, and what
has to be true for the stop to stay away.

**Run.** On a Mac with Apple Silicon, macOS 26 or later and the container CLI running, run:

```bash
scripts/verify.sh apple 2>&1 | tee apple-results.txt
```

Read every line. NOT RUN is never a pass, and neither is a check that was skipped because an earlier one failed. The first
lines say the versions of container and macOS: copy them into the table at the end of this section.

**Every line must be PASS.** In groups:

1. **The image.** It builds, holds the lock, iproute2 and setpriv, and coder cannot write the lock.
2. **The sidecars.** They start on two networks, the outside one first, and take their settings. The agent starts through
   the lock, ends as coder, and its proof passes. If it does not start, run `container logs <agent>`: the lock says which step
   failed.
3. **PID 1 and every kind of exec.** For PID 1, the shell of `--exec` and the dashboard (zsh), and a background command (a
   tmux window started with exec), in the sessions with and without tmux: the user is coder, CapInh, CapPrm, CapEff, CapBnd and
   CapAmb are all zero, and NoNewPrivs is 1. The script runs the exec that ccodolo builds (`netsession execargv`), which is root
   through `lock.sh --as-coder`. An exec starts in the workspace, and the dashboard lists tmux windows through the lock. If a
   process from exec shows capabilities, read the exec item of the next list.
4. **What coder cannot do.** Add a default route, add a route, flush the table, add an address to lo, take eth0 down, add an
   IPv6 route, or use sudo for any of them.
5. **The probes.** The same ones as the Docker checks: a direct connection to a public address on ports 80 and 443, cloud
   metadata, IPv6, UDP 53 and 443, ICMP, a listener on the Mac reached by the first address of the network (which is the Mac),
   a refusal from the proxy, and a request that the proxy allows. The listener on the Mac is on all addresses of the Mac, so
   this is the check that the lock is for.
6. **tcp entries, with one sidecar and with both.** (A tcp address that is the Mac's, or inside either network's subnet, is
   refused by the launch, and a unit test covers that.) An entry by IP address reaches its receiver on the Mac. An entry by name
   has its loopback address. The entries on ports 443 and 80 are listened on by coder. An address that is not listed gets
   nothing. Coder cannot add an address.
7. **The lifeline.** Killing the agent stops the proxy, and with [git] the gateway. Both networks can then be removed.
8. **A published port.** The Mac's loopback address gets it, and another address of the Mac does not.

**Then read by hand**, because no check can:

- The routes the script prints (the line "the routes after the lock were read"): one /32 route for each sidecar, no default
  route, no route for the Mac, and IPv6 off.
- `container logs <proxy>` of a session: the proxy listened on ports 53, 80 and 443. If it could not, the check prints the
  last lines of the proxy's log, which say why.
- `container inspect <proxy>`: two attachments, with the outside network first, and no part of the CA key.
- The launch lines. They must say that the limit is weaker than Docker's.

**What nobody knows yet**, with what to look at:

- *How the proxy opens ports 53, 80 and 443.* **Settled by a person's runs: with a file capability on ccodolo-proxy,
  which raises it and hands it to iron-proxy. Three sessions passed here, and the same image passed
  `scripts/verify.sh container` on Docker.** An earlier form, with the capability and its effective flag on both
  programs, passed here and could not start on Docker. Two ways failed before that. What a person's
  runs and the source of Apple's runtime say (the `container` release that the first line of the check prints, and the
  `containerization` release that it pins):
  - A capability that is only added does not reach a user that is not root. The runtime sets no ambient capabilities, so the
    user loses the capability when its program starts. With `--cap-add NET_BIND_SERVICE`, iron-proxy was refused port 53.
  - The proxy cannot set `ip_unprivileged_port_start` itself as root: `/proc/sys` is read only in every container of this
    runtime. That was tried, and the proxy stopped before it opened its log. `--read-only-path NONE` takes the default away,
    and it is experimental and newer than the oldest release that ccodolo accepts.
  - `--user` with a name needs a passwd file in the image, which the proxy's image does not have. Numbers work.
  - There is no `--sysctl` flag.

  What is built: the file capability `cap_net_bind_service=p`, permitted only, on `ccodolo-proxy`, with the proxy as
  its own user and `NET_BIND_SERVICE` added, as before. The runtime does not set `no_new_privs`, keeps the bounding set
  and unpacks extended attributes, so the program starts with the capability in its permitted set. `serve` makes it
  effective, for ports 80 and 443, and ambient, so that iron-proxy, its child, has it for port 53. The image build sets
  the attribute with `ccodolo-proxy bind-capability` in a stage that runs on the build's own platform, and stops if the
  attribute is not there afterwards.

  What the runs of a person showed, with the earlier form (`cap_net_bind_service=ep` on both programs): the image
  build, the store and the unpacking keep the attribute, a container with the flags of a launch has `NET_BIND_SERVICE`
  in its bounding set and `no_new_privs` off, both programs took their ports, and three sessions passed. On Docker that
  form could not start: the kernel refuses a program with an effective file capability that is not in the bounding
  set, and a launch there drops every capability. `no-new-privileges` does not make the kernel ignore the file, which is
  what this page said before the run. Without the effective flag the program starts with nothing there.

  A person's run of the present form passed: raising the capability and making it ambient works on this runtime. The
  check answers with lines of its own, before the first session:
  - "ccodolo-proxy carries the file capability" reads the attribute in a container, and prints what it found.
  - "ccodolo-proxy raises NET_BIND_SERVICE for itself and its child, and holds nothing else". The process that checks
    is ccodolo-proxy, and it raises the capability the way `serve` does, so the `CapPrm`, `CapEff`, `CapAmb` and
    `CapBnd` lines above it are what the proxy will have.
  - The first session says whether the ports open, port 53 being iron-proxy's, and prints the proxy's log if they do not.

  `scripts/verify.sh container` checks the attribute too, that ccodolo-proxy starts with every capability dropped and
  holds none, and that iron-proxy has no file capability. Those passed in a person's run on OrbStack. The other way is for
  the proxy to listen on high ports and for the lock to redirect 53, 80 and 443 to them: the kernel of the runtime has the
  NAT modules, and the project image would need the tool.
- *How the forwarder listens below 1024.* The lock used to write ip_unprivileged_port_start for a tcp entry on such a
  port, and a person's run showed that it cannot: `/proc/sys` is read only, and the second and third session stopped
  there. Now the container gets `NET_BIND_SERVICE` when there is such an entry, and the lock starts the forwarder with
  that one capability, as an ambient capability, and `no_new_privs`. **Settled by a person's run**, with one sidecar
  and with both: `setpriv` keeps the capability across the change of user (the check "the forwarder is coder with
  NET_BIND_SERVICE and nothing else"), the entries on ports 80 and 443 answer, and `coder` is refused a low port
  ("coder itself cannot listen on a port below 1024"). If the forwarder does not start, the agent does not either, and
  the check prints the last lines of the agent's log, where `setpriv` says why.
- *The dashboard's commands through the lock.* A person's run showed the lock refusing `tmux` because it is not an
  absolute path. A command by name now goes through `/usr/bin/env`. **Settled by a person's run**: the checks "a
  background command of the dashboard" and "the dashboard lists tmux windows through the lock" pass in all three sessions.
- *Whether a bind mount of the log directory can be written by user 65532.* It can: the proxy wrote its log there in a
  person's run.
- *Whether root in an exec has the capabilities that `setpriv` needs.* Apple's runtime gives a process from `exec` the capability
  sets of the container's configuration (RuntimeService, in the source of the container project), which for root are the four
  of the lock. `lock.sh --as-coder` needs SETUID, SETGID and SETPCAP to drop. If the exec fails, read its message, and **put the
  stop back**. Every `exec` of the agent's container goes through it, so a failure shows at once as a shell that does not
  start. The checks in group 3 read the result.
- *Whether the forwarder of the tcp entries is listening before the agent starts.* The forwarder holds the lifeline on
  127.0.0.1:7000, and the agent's `hold` waits for it. The tcp checks run as soon as the agent is up: if the entry by name
  is refused, look at that first.
- *Whether a tcp address outside the runtime's subnets works.* **Not known: the check has not run with a receiver that
  answers.** The lock puts the address on lo, and the proxy connects to the real host through the outside network's NAT.
  The checks use the Mac's LAN address for this. In a person's runs the entry by IP address got no answer, and then
  the check did not run, because its receiver did not answer on the Mac itself. The receiver was on a fixed port, and
  the same Mac answers the same program on a port that the system picks, so the likeliest reason is that something else
  there had the fixed port. That guess was wrong: on a picked port the receiver did not answer either. The proof is now
  made by `scripts/verify/echoserver -ask`, and a person's run gave the reason: at the Mac's address the connection
  opened and closed with nothing, and at the loopback address the same receiver answered. That is what the macOS
  firewall does to a program that it blocks, and the firewall of that Mac was set to block all incoming connections
  (`socketfilterfw --getblockall`). So on a Mac whose firewall blocks the receiver, this check does not run, and it
  says so.

  The check that does not depend on the Mac is "an entry by name reaches its real host": a `tcp` entry for
  `smtp.gmail.com:587`, whose mail server greets first, read through the entry's loopback address in the agent. It is the
  whole way of a `tcp` entry: the forwarder, the proxy and the outside network's NAT. **It passed in a person's run**,
  with one sidecar and with both. The other tcp checks stop at the forwarder.
- *Whether the lock keeps the agent from the Mac, on a Mac with its firewall on.* **Shown for TCP, and not for UDP.**
  The Mac of the person who ran the checks blocks all incoming connections. The check "a TCP listener on this machine"
  is a connection that must not open, and that firewall still lets a connection to a blocked program open, and then
  closes it (seen in the same runs). So a connection that does not open in the agent is the lock's doing, and the
  check passed there with the listener proved at the loopback address. The proof is now the agent's own command at the
  first address of the network, which is the Mac, and nobody has run it in that form. The check "a UDP listener on
  this machine" is a packet that must not come back, and the firewall drops it whatever the lock does, so on such a Mac
  it does not run and says so. What the runs show besides is the route table (the sidecars and nothing else), that
  `coder` cannot change it, and that a public address is refused over TCP and UDP.
- *Whether IPv6 is off.* `/proc/sys` is read only, so the lock's rule stands in for the sysctl, and the interface
  keeps a link local route. The check of a public IPv6 address does not run on a Mac with no IPv6. The check "coder
  cannot open an IPv6 connection on the link" does not need one: the kernel must answer "Network is unreachable" at
  once. **It passed in a person's run**, with one sidecar and with both. An address inside the subnet of the
  agent's network or of the outside network is refused by the launch, and so is the Mac's own address on the agent's
  network: write down the subnets that the runtime chose.
- *Which interface has the default route* when a container has two networks. The source says only the first, and the
  proxy's outside address in the output of `container inspect` should be on it.
- *What the container CLI prints* for `network inspect` and `inspect`. The parsers read configuration.mode,
  status.ipv4Subnet, status.ipv4Gateway and status.networks[].ipv4Address, from the types at 1.2.0 and 1.8.0. If a field is
  named differently, the launch stops with a message that says what it read.
- *Whether `-p 127.0.0.1:3000:3000` on a container that is also on an internal network publishes the port.*

#### The Run That Took the Stop Away

| Date | macOS | container | Checks | Result |
|------|-------|-----------|--------|--------|
| 2026-12-30 | 27.3 | 1.8.0 | `scripts/verify.sh apple`: three sessions, with one sidecar and with both | 142 passed, 0 failed, 21 not run |
| 2027-01-01 | 27.3 | 1.8.0 | The same, after the proof of the TCP listener changed and the routes to a judge were added | 144 passed, 0 failed, 19 not run |
| 2027-01-01 | 27.3 | 1.8.0 | The same, after the stop for the judge went | 145 passed, 0 failed, 18 not run |

The Mac has Apple Silicon, and its firewall blocks all incoming connections. What did not run, in each session that has
the check, in the third run:

- Cloud metadata and a public IPv6 address: neither answers from that Mac, so a refusal in the agent would show nothing.
- UDP 443 and ICMP: no public host answers the first, and the image has no `ping`.
- A UDP listener on the Mac: the proof asks the listener at the Mac's address and reads its answer, which the firewall
  prevents. The TCP listener passed in all three sessions of the second and third runs, with the agent's own command at the first
  address of the network as its proof. In the first run it did not run.
- In the second run only, a direct TCP connection to a public address, in one session of three: the address did not
  answer from the Mac at that moment. In the third run it passed in all three.
- A `tcp` entry by IP address at the Mac's address: the firewall again. An entry by name reached a real host.
- The routes to a judge on the Mac: that line reports what the script's own listener got and checks nothing.

One launch with a real agent at work has run on this runtime: Claude Code, with `unknown = "deny"`, did a code review
that edited a file, and a web search. From the output a person read the routes after the
lock: one for each sidecar and no other, with IPv6 refused by the lock's rule and not by the sysctl. Nobody read
`container logs` or `container inspect` by hand.

**To put the stop back**, after a run that fails: set `appleNetworkVerified` to false in `cmd/network.go`, change
`TestAppleNetworkStopIsGone` in `cmd/network_apple_test.go`, and say here which check failed, in one commit.

### Bad Site and Repository List Checks for a Person

`scripts/verify.sh container` starts a session with a list in the cache directory and checks the mounts, a listed host and a listed URL at hosts in `allow`, and the version in the log. It does not fetch a list from a real server, and cannot wait a day for the refresh.

1. Set `[network]` with `unknown = "deny"`, `allow = ["@github"]` and `blocklists = ["https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"]`, and `[git]` with a repository in `push`. Launch. The lines must give the number of hosts (tens of thousands), the version, and say that the proxy fetches again each day. Read `~/.ccodolo/projects/<project>/sidecar/cache/`: one file named `lists-<12 hex>-<16 hex>.json`.
2. Break the URL (a path that gives 404) and launch again. It must use the copy, and warn with its version and the time. Change the list to another one: with no copy for it, the launch must stop and start nothing.
3. In the agent, `curl -sI https://<a name from the list>/` must be refused with `listed_site`, and the log line must have `"lists":"<the version>"`. `ccodolo net status` must show the same version.
4. With a hosts file of your own that has `github.com/<owner>/<a repository you can reach>` as a URL, launch and `git ls-remote` that repository over SSH and over HTTPS. Both must be refused, and the launch must say if the repository is in `push` or `fetch`. A repository of the same owner must still work.
5. Leave a session running past 24 hours with `docker exec` and `ccodolo net status`: the version changes when the list does. The proxy's log has `lists refreshed` or `refreshing the lists failed`.
6. With `[network]` off and `[git]` on, repeat step 4 over SSH only. The launch must say that the lists are for Git alone.

### Judge Candidates

The judge runs on the Mac, and the config examples give it as `http://host.docker.internal:8000`. That name does not exist on
Apple's runtime. The proxy sidecar is the one that has to reach the judge, and it is on the outside network, which is a
NAT network. `scripts/verify.sh apple` tries three routes from a container on a
NAT network, against the listener that it runs on every address of the Mac, and its last line, `apple/a sidecar
reaches a judge on the Mac`, says what each one got, from the container and from the Mac itself. That line is NOT RUN
whatever it finds: the firewall decides what the script's own listener gets, and that says nothing about a judge.

**What the maintainer's run found, on 2027-01-01**, on a Mac whose firewall blocks all incoming connections:

| Candidate | From a container | From the Mac itself |
|-----------|------------------|---------------------|
| 1. The gateway of the network | The connection opened and nothing was read | Timed out |
| 2. `host.container.internal` | The name does not exist | The name does not exist |
| 3. The Mac's address on its own network | The connection opened and nothing was read | The connection opened and nothing was read |

A connection that opens and is closed with nothing read is what the firewall does to a program that it blocks. The name
was not set up, so candidate 2 was not tried. The line of that run reported 1 and 3 as "does not connect": it read the
runtime's progress lines as the answer, which is fixed since. The run's own exit status for both was 0, a connection that
opened.

That table is about the script's own listener, which the firewall blocks. A judge fares the same. The maintainer's
judge, Strands Decider on every address of the Mac, answered on 127.0.0.1 and gave an empty reply on the Mac's other
addresses, from the Mac itself, and a launch on Apple's runtime with the Mac's address in `url` stopped: the judge
could not be reached. So on a Mac whose firewall blocks all incoming connections, candidates 1 and 3 do not work.

Candidate 2 works, with the name `host.docker.internal`: after the rule was made, a container got the judge's own
answer from `http://host.docker.internal:8080/`. `scripts/run-judge.sh` makes the rule, and the proxy refuses a name
that leads to the rule's address unless `allow` has `host.docker.internal` (`Guard.SetHost`).

**Run by the maintainer, on 2027-01-02:** a launch on Apple's runtime with the judge on 127.0.0.1 and
`url = "http://host.docker.internal:8080"`. The judge's log has the proxy's test question, answered with 200, from the
proxy's address on its outside network, and a session ran. `scripts/run-judge.sh` found the rule that was there and
left it.

**One launch stopped afterwards, on 2027-01-02, and the cause is not known.** The judge did not answer the test
question in time, with the rule in place and a container getting the judge's answer through the name. After the rule was
deleted and made again, the next launch worked. Either the rule was the cause, or the model was cold and the first,
failed question warmed it. So `scripts/run-judge.sh` now warms the model, and the message of a failed start has both
remedies.

**The agent cannot connect to the judge, as the maintainer saw on 2027-01-02.** In the agent,
`curl http://host.docker.internal:8080/` got "connection refused": the name resolves to the proxy, as every name does
there, and the proxy has no listener on that port. The request never reached the proxy, so its log has no line for it
and the refusal below was not what stopped it.

**Not run:** the step of `scripts/run-judge.sh` that makes the rule; the proxy's refusal (`private_address`) against a
real rule, which needs a request on a port that the proxy serves and a judge or `unknown = "allow"` that lets it
through. Whether the rule turns Private Relay off or is
removed on a restart was not looked at.

To try a candidate by hand, start a listener on the Mac first:

```bash
python3 -m http.server 8000 --bind 0.0.0.0
```

Then, for each candidate, try it from a container on the outside network, with
`container run --rm --network <outside network> docker.io/alpine/curl curl -m 5 <url>`, and write down what happens:

1. **The gateway of the outside network.** It is the Mac's address on that network. Read it with
   `container network inspect <outside network>` (status.ipv4Gateway) and use `http://<gateway>:8000`. It needs the
   listener to be on all addresses, or on that one. It changes with every session, so ccodolo would have to write it into
   the proxy's settings, which it knows after the network is made.
2. **A DNS domain for the host.** Apple's own how to guide has `sudo container system dns create host.container.internal --localhost 203.0.113.113`, then
   `http://host.container.internal:8000`. It needs sudo once, it turns Private Relay off, and the guide says the rule is
   removed on a restart. It reaches a listener on 127.0.0.1.
3. **The Mac's address on the local network.** `ipconfig getifaddr en0`. It works only if the NAT lets a container reach its own
   host by that address, and it changes with the network.


### Credential Checks for a Person

These need a real GitHub account, a real key or a `gh` login, and have not been run by anyone. Report each as NOT RUN until you have. Use a throwaway project and a token that you can revoke, and never paste a token into a report.

**`git` and `gh` with a placeholder.** `scripts/verify.sh container` runs a session with a made up credential against `httpbin.org`, which echoes headers: it checks the swap, the refusals, the log and that the real value is in no `inspect` output. It cannot reach GitHub with a real token.

1. Make a fine grained token for one throwaway repository, as [Network Controls](../network.md#a-token-for-github) says: contents and pull requests, read and write, nothing else. Put it where `[secrets]` gets it, or export it as `GH_TOKEN` in the shell that runs ccodolo.
2. Set `[network]` with `allow = ["@github"]` and `[network.credentials]` with `GH_TOKEN = ["github.com", "api.github.com"]`. Launch. The lines must say that `GH_TOKEN` is a placeholder for those hosts, and must not say the value.
3. In the agent, `printenv GH_TOKEN` must show a value of the same length with the same prefix, and not the token. On the host, `docker inspect` of the agent and of the proxy must not hold the token. `grep` the proxy's log (`~/.ccodolo/projects/<project>/sidecar/logs/<session>/`) for a piece of the token: no hits.
4. In the agent: `git clone https://x-access-token:$GH_TOKEN@github.com/<owner>/<repo>.git`, a commit, and `git push`. Both must work. The push must show up on GitHub as yours.
5. In the agent: `gh pr view <number> --repo <owner>/<repo>`, and `gh auth status`. Both must work, and `gh api repos/<owner>/<another repository that the token does not cover>` must fail with GitHub's own 404, which shows that the limit is the token's.
6. In the agent: `curl -s -H "Authorization: Bearer someotherkey" https://api.github.com/user`. It must be refused with `credential_pinned` in `X-Ccodolo-Denied`. `curl -s -H "Authorization: Bearer $GH_TOKEN" https://example.com/` must be refused (`secret_leak`) for any host in `allow`, and the log must show the code.
7. Use a classic token (`ghp_`) once. The launch must warn about it, and must not print any of it.
8. Take the project from before: one with a browser login of the agent in its directory. Launch with `[network.credentials]` and read the lines. They must say that the agent's own provider is not pinned. Sign out with the agent's own command, from [Network Controls](../network.md#turning-it-on-in-an-existing-project), and write down what you did where that page says "not confirmed".

**One session with a real API key.** Name the agent's key in `[network.credentials]` with the provider's host (for Claude Code, `ANTHROPIC_API_KEY` and `api.anthropic.com`), launch, and run the agent. It must answer. The launch must say that the agent's provider is pinned. Check in the log that no request to the provider was refused with `credential_pinned` or `secret_leak`. Write down any other host that the agent needed, and any refusal.

**One session with `gh`.** Steps 4 and 5 above are it. Add a request that `gh` makes by itself, such as `gh pr create`, and `gh pr checks`, and write down any refusal.

**A secret that is not a credential, with a real provider.** Put a real API key in a `[secrets]` Environment, and the provider's host in `allow` (not in `[network.credentials]`). Launch with `[network]`. In the agent, `printenv` must show a token of the same length and not the key. Run a request that sends the key in a header to the provider: it must work. Run one that sends it in the body or the query: it must be refused with `secret_leak`. With the provider's host out of `allow` the request must be refused. Then put a value of 7 characters in the Environment: the launch must stop and name it. Then `AWS_SESSION_TOKEN`: the launch must stop and say that a session token cannot be held. Then put the same name in `passthrough_vars`: the launch must stop. Last, a catalog tool with a startup hook (`acli`) with `JIRA_TOKEN` from `[secrets]` and the Jira host in `allow`: write down whether `acli` logs in. None of this has been run.

**Not covered by any check.** Nobody has tried the swap on a runtime other than a Linux Docker server, with each of the six agents, or against the real forges of GitLab, npm, Codeberg or Bitbucket.

### AWS Signing

**With real AWS, the key pair held by the proxy.** Nothing here has run: the signing was tested against iron-proxy and a test server that checks the signature (`scripts/verify.sh proxy`), and not against AWS or a real SDK. A person with an AWS account does this once. Use a user that has the least access that works, with a long term key, and no session token.

1. Put `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` in a `[secrets]` Environment, name the AWS hosts in `allow`, which are the only hosts that are signed for (for example `sts.amazonaws.com` and `s3.ap-southeast-2.amazonaws.com`, or `*.amazonaws.com` for a second run), and launch with `[network]`. The launch must say that the proxy holds the pair and signs for it. In the agent, `printenv` must show a key ID that starts `AKIA` and is not yours.
2. `aws sts get-caller-identity` must answer with your account. Run it with the AWS CLI version that the image has, and write the version down.
3. A small S3 upload and a download (`aws s3 cp` of a file of a few kilobytes, in both directions). Then a large one, over the body limit: it is expected to be refused as `body_too_large`, and the page says so. Try `aws s3 cp` of a file of a few megabytes under the limit too, and write down whether the CLI uses `aws-chunked`, and what happens.
4. Claude Code with Bedrock: set `CLAUDE_CODE_USE_BEDROCK=1` and the region, allow the Bedrock host, and ask one question. Write down whether the request is refused as `missing_sigv4` (a bearer token), or by AWS as a signature error (a `Connection` header: see [AWS Signing](network-controls.md#aws-signing)), or answers.
5. A request that should not work: `aws s3 presign` and `curl` of its URL must be refused as `secret_leak`. A request to a host that is not in `allow` must be refused before AWS sees it. A request to an AWS host that `allow` does not name, with a signed placeholder, must be refused as `secret_leak`. Check `ccodolo net log` for the real key ID and secret: neither may be in it.
6. Write the result in the table of what was checked in [network-controls.md](network-controls.md#what-was-checked), with the SDK, its version and the date.

## The Docs Are Tested Too

`quick` runs `internal/doccheck` and `internal/tool/docs_test.go`, which fail
when the docs drift from the code or a link between pages breaks. What they
check is in [Design](../DESIGN.md#the-docs-are-tested).
