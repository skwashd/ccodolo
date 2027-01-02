# Code Map

Where things live. One line per file that is not obvious from its name.

```
ccodolo/
├── .github/
│   ├── dependabot.yml               # Daily updates for github-actions (workflows and .github/actions/*), gomod and docker (sidecar base images)
│   ├── zizmor.yml                   # zizmor security scanner config
│   ├── actions/publish-sidecar/     # Composite action: publish one sidecar image once, take the index digest, attest it (used by release.yml)
│   └── workflows/
│       ├── release.yml              # images job (sidecar images, Docker Hub), goreleaser (triggered by v* tags), then the macOS signing and image digest checks
│       ├── updates.yml              # daily agent + tool version bumps (opens PRs)
│       ├── validate.yml             # go vet, go test, golangci-lint (default and secrets_1password, plus a macOS secrets_1password leg), cross-platform build, ccodolo-1password snapshot build, real-agents job (`scripts/verify.sh agents`), sidecar images job (both platforms, no push, `scripts/verify.sh container`), docker image smoke test
│       ├── verify-macos-signing.yml # codesign checks of the released darwin_all binaries (called by release.yml, or run by hand for a tag)
│       └── zizmor.yml               # GitHub Actions security scanning
├── .golangci.yml                    # Default linters + gofmt as a formatter check
├── .goreleaser.yml                  # Cross-platform binaries (ccodolo and ccodolo-1password) + checksums + build attestation
├── go.mod / go.sum
├── main.go                          # Entrypoint → cmd.Execute()
├── cmd/
│   ├── root.go                      # cobra root command, flags, main run() logic, secrets fetch, TUI
│   ├── dashboard.go                 # dashboard subcommand; deprecated --dashboard flag warning
│   ├── connectorlookup.go           # dockerLookup seam, lookupFor (per-agent lookup), prepareLookup (checks, image build) and lookupRun.run (lookup, parse, save the table)
│   ├── dump.go                      # dump subcommand: print a project's merged config as TOML
│   ├── net.go                       # `ccodolo net`: allow and deny (the entry checks, the change to ccodolo.toml through config.ProjectFile, the reload of each running proxy of the project, what is said about open connections) and the sessions of a project (running proxies with a directory in its logs). Seam: gitBackend
│   ├── netlog.go                    # net log (refusals, --all, --follow) and net status
│   ├── git.go                       # checkGitIdentityEnvironment and checkGitIdentityVars: the committer address checks
│   ├── gitlaunch.go                 # The launch with [git] on: early checks (host keys, op:// build, reserved names), startGit (keys, session id and token, load document, StartGit), runWithGit (git settings, Apply, launch lines, run), the first launch marker, ensureSidecarDirs. Seams: gitBackend, gitKeyLoad, dockerRunWith, gitNow, gitRandom, gitContext
│   ├── blocklists.go                # `[network] blocklists` on the host: prepareBlocklists (fetch, keep the copy in sidecar/cache, fall back to the last good one, stop with none), the launch lines, the repositories in fetch or push that a list names, the note when nothing would use the lists. Seam: blockFetcher
│   ├── netlaunch.go                 # The launch with [network] on (Docker): reserved names, container ports, startNetwork (policy, the values of [network.credentials], CA, git key, the two load documents, StartNetwork), checkNetworkCredentialValues, runWithNetwork (files, launch lines, startAgent), networkLaunchLines. Shares gitlaunch.go's seams and startAgent
│   ├── sidecar.go                   # buildProjectImage: with a sidecar section on, gets ccodolo-agent from the sidecar image (seams for the runtime) and builds with it; with none, dockerBuild
│   ├── netjudge.go                  # The parts of a launch that are about the judge: the address rule (checkJudgeAddress, seam judgeResolver), the key by name (checkNetworkJudgeKey, takeJudgeKey, which keeps it from the agent) and the launch lines. Nothing runs without unknown = "judge"
│   ├── network.go                   # checkNetworkReady: what still stops a launch with [network] on: Apple's runtime (appleNetworkVerified, one variable)
│   ├── extconfig.go                 # the MCP configuration screen: one bubbletea model (rows, keys, fetch and dots messages, inline add-a-server, result); runExtConfig starts the program
│   ├── extconfig_test.go            # the model driven by key messages: saved result per cell, identity, global rows, loading, add-a-server, scrolling
│   ├── extflags_test.go             # --mcps/--connectors through runRoot, and which flags show the screens (fake terminal seams)
│   ├── extflow_test.go              # the flow around the screen with a fake screen, and the lookup with fake dockerBuild/dockerLookup
│   ├── extscreens.go                # extFlow: flags, then the screen (extScreen seam); builds the image before it and runs the lookup behind it
│   ├── extselect.go                 # pure logic: flag parsing, projectList (global rules), add-a-server, summary lines
│   ├── extselect_test.go
│   ├── repair.go                    # repair-worktrees subcommand (host-side git worktree repair)
│   ├── secrets_test.go              # --secrets/--no-secrets and launch ordering, through the runRoot seams
│   └── version.go                   # version subcommand (also lists compiled-in secrets providers)
├── internal/
│   ├── agent/
│   │   ├── agent.go                 # Agent enum, metadata registry
│   │   ├── netresults.go            # what was run for each agent behind [network], and the verdict that a launch reads
│   │   └── agent_test.go
│   ├── config/
│   │   ├── config.go                # TOML struct, Load/Save, merge, validate
│   │   ├── config_test.go
│   │   ├── mcp.go                   # MCPServer, list/server merge, ValidateMerged
│   │   ├── git.go                   # [git]: types, merge, validation, Access (repository rules)
│   │   ├── focus.go                 # The focus of one session: --focus (ApplyFocus), then focus in [network], then GenericFocus (EffectiveFocus)
│   │   ├── network.go               # [network]: types, merge, validation, the Input for netpolicy.Build, credential value check
│   │   ├── projectfile.go           # ProjectFile: a project's ccodolo.toml as read, and Save, which writes by rename and stops if the file changed. Save itself writes by rename too
│   │   ├── ports.go                 # Port parsing, validation and merge
│   │   ├── migrate.go               # ccodolo.config → ccodolo.toml migration
│   │   └── migrate_test.go
│   ├── sidecar/
│   │   ├── resolve.go               # Resolve: which sidecar image a launch uses (release, go install, development build)
│   │   ├── goreleaser_test.go       # Every ldflags list of .goreleaser.yml that stamps main.version also stamps both image digests
│   │   └── image.go                 # Pull, label check and helper export through the Exec seam, argv in pure functions; the cache by image ID
│   ├── ctlsock/                     # Control socket of a sidecar: Serve takes one JSON document, Send is the `load` client. Knows nothing of what the document means
│   ├── dashboard/                   # `ccodolo dashboard` TUI (bubbletea)
│   │   ├── dashboard.go             # Run(), backend detection
│   │   ├── sources.go               # Stats/events feeds per backend, pause while attached
│   │   ├── model.go                 # State, keys, actions
│   │   ├── view.go                  # Rendering
│   │   └── model_test.go
│   ├── docker/
│   │   ├── actions.go               # Dashboard action argv (attach, shells, tasks, stop) for both backends
│   │   ├── exec_argv.go             # execArgs, the one function that builds an `exec` argv, and ExecTarget (Docker: nothing named; Apple's runtime: coder, or with the lock root through lock.sh --as-coder in the workspace, read from the label ccodolo.lock). A test parses the source and fails on any other "exec"
│   │   ├── actions_test.go
│   │   ├── build.go                 # Image build orchestration, build-context staging
│   │   ├── build_test.go
│   │   ├── dockerfile.go            # Dockerfile template rendering
│   │   ├── golden_test.go           # Golden Dockerfile and tag with no section on (testdata/), and the helper variant
│   │   ├── standin_test.go          # Made up agent and tools that the goldens render from, so a catalog bump does not change them
│   │   ├── dockerfile_test.go
│   │   ├── exec_unix.go             # execCLI: replace the process via execve (see Architecture Notes). execCLIAfter ignores its callback
│   │   ├── exec_windows.go          # execCLI: child process with inherited console (no execve on Windows). execCLIAfter runs the callback when the CLI ends: it stops the sidecars
│   │   ├── gitsession.go            # Backend.StartGit: network, gateway, address, load; Stop; RunExtras (what the agent container gets). The model for the proxy sidecar
│   │   ├── gitguard.go              # Read only mounts of .git/hooks and .git/config, notice about hooks the agent can change
│   │   ├── hash.go                  # SHA-256 image tag computation
│   │   ├── hash_test.go
│   │   ├── hooks.go                 # Host-side startup-hook pre-flight warning
│   │   ├── hooks_test.go
│   │   ├── sidecar_names.go         # ccodolosc- names (no "ccodolo-"), the ccodolo.role and ccodolo.session labels, NewSessionID
│   │   ├── sidecar_argv.go          # Pure argv for every sidecar runtime call, both backends: network create/remove, the sidecar run, inspect, load, remove, network listing
│   │   ├── sidecar_parse.go         # Pure readers of each runtime's inspect and network output, and staleNetworks (the cleanup rule, with a clock)
│   │   ├── sidecar_backend.go       # The seam (CLI, Invocation, OSExec), Backend: CreateNetwork, StartSidecar, SidecarAddress, Load (retry while it starts), CleanStaleNetworks
│   │   ├── sidecarmount.go          # The sidecar directory of a project, and the refusal of a volume that contains, is inside or links to it
│   │   ├── runtimesocket.go         # The refusal of a volume that is, or holds, a container runtime socket with [network] on (known places with their URLs, DOCKER_HOST, the Docker context), and the warning when allow_runtime_socket permits one
│   │   ├── net_argv.go              # Pure argv and parsers for the launch with [network] on Docker: the server version check, the inside network (--internal, isolated), connect, the read back of `network inspect`, the holder and the address container. Each flag has its documentation URL beside it
│   │   ├── subnet.go                # ChooseInsideSubnet: a /24 with no listed tcp address in it and no overlap with a network Docker has. The first, second and third addresses are kept
│   │   ├── netsession.go            # Backend.StartNetwork: version, subnet, two networks, read back, proxy (published ports, load), gateway on both networks, holder and address container, read back again; Stop; NetSession.RunExtras
│   │   ├── net_apple.go             # [network] on Apple's runtime: startNetworkApple (two networks, sidecars started on both, no holder, no fixed address), LockSpec and its arguments, the refusal of variables that change how root starts, the container flags of the lock. The header lists each Apple flag with its source and each gap
│   │   ├── netfake_test.go          # A fake Docker that keeps state and refuses what Docker refuses: the model for the tests of the session
│   │   ├── netsession_test.go       # StartNetwork: order, argv, the CA key on standard input only, the version table, the read back, a failure and Ctrl+C at every call, the holder, both sections
│   │   ├── netapple_fake_test.go    # A fake `container` CLI that keeps state and refuses an option that Apple's reference does not list, `network connect`, and a network that has a container on it
│   │   ├── netapple_test.go         # The Apple session: order, argv, the read back, a clash of addresses, a failure and Ctrl+C at every call, the agent's argv, the refused variables
│   │   ├── lockimage_test.go        # The goldens for the image of Docker with [network] and of Apple with the lock, and that only Apple gets it
│   │   ├── netrun_test.go           # The agent's argv for neither section, [git] alone, [network] alone, both and a tcp entry; lookupArgs unchanged; sessions ignore the holder and the proxy
│   │   ├── sidecar_test.go          # The fake CLI tests: order, one failure per step, Ctrl+C, secrets, stale networks, runArgs with and without extras, lookupArgs unchanged
│   │   ├── gitssh_test.go           # The Dockerfile with [git] on: openssh-client and the SSH config. testdata/git.Dockerfile is the golden; testdata/sidecar/ holds the recorded runtime output
│   │   ├── limits.go                # Hardening flags, CPU limit, published ports
│   │   ├── lookup.go                # Lookup: one non-interactive run of the project's image (argv, stdin kept open until answered, timeout)
│   │   ├── lookup_test.go
│   │   ├── run.go                   # docker run / docker exec argv (--mount binds, env, secrets, TERM defaults), mergeEnv
│   │   ├── run_test.go
│   │   ├── runtime.go               # Runtime enum (docker/apple), host checks
│   │   ├── runtime_test.go
│   │   ├── sessions.go              # Session discovery: labels, inspect, legacy fallback, docker events
│   │   ├── sessions_test.go
│   │   ├── stats.go                 # docker stats stream, apple stats poll, size parsing
│   │   └── stats_test.go
│   ├── extensions/                  # mcp, plugins and account_connectors → per-agent files, args, env
│   │   ├── extensions.go            # Launch, Plan, Apply, CheckVars, CheckUserArgs, Configure
│   │   ├── jsonfile.go              # Parsed-value compare, one-section edit, JSON number fidelity
│   │   ├── tomlfile.go              # Same for TOML (Codex): parsed-value compare, tomlString for -c overrides
│   │   ├── jsonc.go                 # stripJSONC: comments and trailing commas, for Copilot (and OpenCode) files
│   │   ├── claude.go                # one file per agent
│   │   ├── claudelist.go            # account_connectors as a list (Claude Code): saved-table lookup, managed settings file with the allowlist
│   │   ├── connectors.go            # connectors.json table (per project, per agent), ParseClaudeMCPList
│   │   ├── codexapps.go             # account_connectors as a list (Codex): saved-table lookup, one -c apps override
│   │   ├── codexlist.go             # Codex app lookup: codex app-server argv and stdin, the request for each further page, ParseCodexAppList
│   │   ├── copilot.go               # mcpServers in mcp-config.json, --disable-mcp-server for repository servers, --plugin-dir
│   │   ├── opencode.go              # mcp in .opencode/opencode.json[c], OPENCODE_CONFIG_CONTENT for repository servers, --pure
│   │   ├── kiro.go                  # mcpServers in .kiro/settings/mcp.json, ${NAME} credentials, repository checks; plugins stops the launch
│   │   ├── antigravity.go           # mcpServers in .gemini/config/mcp_config.json; a server that needs a variable, or plugins, stops the launch
│   │   ├── cover.go                 # empty read-only mount over a repository file + git clean filter via GIT_CONFIG_* (Kiro, Antigravity). Launch.SetGitSettings adds the [git] entries to the same list
│   │   ├── opencodetext.go          # Raw-text rules for OpenCode config files: {env:} and {file:} substitution
│   │   ├── codex.go                 # mcp_servers and plugins in config.toml, -c overrides for repository servers and plugins
│   │   └── testdata/                # Golden files: args and file contents per case
│   ├── gitgateway/                  # The git gateway: token line, SSH server, command parser (fuzzed), repository rules, upstream relay, public check, lifeline, log. known_hosts.txt holds the shipped forge keys and where each came from. sign.go: the ccodolo-sign command, ParseSignable (fuzzed) and the SSH signature. Tests use an in process forge and real git; sshsig_verify_test.go checks signatures without ssh-keygen
│   ├── gitenv/                      # The git settings of [git] as GIT_CONFIG_* entries, one list with the covered file entries (Env), and the check for a committer address that signing would refuse
│   ├── gitrules/                    # Standard library only: Access, KnownForge, NormalizeRepository, CheckRepository. internal/config and the gateway both call it
│   ├── blocklist/                   # Bad site and repository lists, standard library and gitrules only. parse.go (the three formats, strict), url.go (the URL key, one rule for entries and requests), lists.go (Compile, the version, the cache file, Ref), set.go (the maps, domain and repository matching, RepositoryOf), fetch.go (HTTPS fetch with the cap while reading, Resolve, the last good copy). bench_test.go has the 500,000 host benchmark
│   ├── judge/                       # The judge client, in the proxy sidecar and nowhere else: judge.go (Strands Decider's /v1/systemone, the time limit, four at once, the breaker, the memory, the keyed hash of a URL, Probe for the launch) and addr.go (CheckURL: https anywhere, plain http only to a private or loopback address; the transport that checks the address at connection time). The question is built by netpolicy.BuildJudgeState, and Resolve applies the threshold
│   ├── decisiond/                   # The gRPC decision service for iron-proxy (task 10 imports it, ccodolo does not, so gRPC stays out of its binary). server.go holds the limits, the time limit and the refusal on any error. proto/ is iron-proxy's proto, byte for byte, with its commit, hash and licence. transformv1/ is generated: `go generate ./internal/decisiond`
│   ├── gitwire/                     # Standard library only: the `load` document and reply, ports, the socket path, the token line format
│   ├── proxywire/                   # The proxy sidecar's `load`, `reload` and `status` documents and replies, ports, paths. No gRPC: the host side builds them
│   ├── logline/                     # The one format of the log that both sidecars write and net log, net status and the dashboard read. Nothing heavy. line.go (Line, Sanitize), clean.go (escape sequences and control characters), path.go (RedactPath), writer.go (joined repeats, the 50 MB limit), read.go (sessions, Follower, Prune, Summarizer), format.go (Describe, Row), open.go (the file mode)
│   ├── proxysidecar/                # The proxy sidecar program: iron-proxy as a child, its config from Go structs (config.go, golden files in testdata/), the refused ranges and the carve out (denycidrs.go), the lookup that guards a private host (guard.go), the limit on connections and the connections that a reload closes (front.go, conns.go: the TLS server name of each open connection), the log and the filter of iron-proxy's own (logging.go), the watchdog. The tests that need the real iron-proxy are gated on CCODOLO_TEST_IRON_PROXY (`scripts/verify.sh proxy`): iron_*_test.go runs it alone, sidecar_*_test.go runs the whole program, measure_test.go is the npm measurement and the memory of one body in flight (TestMeasure_BodyMemory, which sizes the proxy's memory)
│   ├── proxymem/                    # The proxy sidecar's memory: the baseline and its parts, the cost of one body, `DefaultMiB` and `MiBFor` (baseline + (connections x body) / 2, connections being `max_connections`) and `RoomForBodies`. Nothing heavy, because the ccodolo program uses it. `MaxConns` lives here and `proxysidecar.MaxConns` is it. docs/development/network-controls.md#the-proxys-memory has the sources of each part.
│   ├── ironpin/                     # The one place that says which iron-proxy the sidecar carries: version, commit, image digest, checksums, and whether it forwards the rest of a large body
│   ├── rawtcp/                      # Raw TCP of `tcp` entries: the layout, the proxy's half (by entry number) and the agent's half (forward). Standard library only
│   ├── netca/                       # The proxy's CA for a project (made, kept, renewed 30 days before it expires) and the nine certificate variables
│   ├── netcred/                     # The host side of [network.credentials]: the placeholder (prefix, length, alphabet, injectable randomness), which values go to the proxy and what the agent gets in their place (Collect, AgentVars), the launch lines
│   ├── netproof/                   # The proof that ccodolo-agent hold makes before the agent's command starts with [network] on: no direct route, nothing at the first address, the proxy's refusal. Standard library only, dialers injected
│   ├── lifeline/                    # The lifeline of a sidecar: holds the first connection to port 7000, shared by the gateway and the proxy
│   ├── fsutil/
│   │   ├── copy.go                  # CopyDir/CopyFile, mode-preserving
│   │   ├── copy_test.go
│   │   └── replace.go               # BackupAndReplace: .bak.<UTC time> beside the file, atomic write
│   ├── netpolicy/                  # The rules of [network]: entries, presets, the Policy for the proxy sidecar, the decision checks (decide*.go) and the SecretSet that decide_secrets.go searches with (secret_set.go, secret_forms.go, swaphosts.go for the hosts a secret with no host list is swapped at, ahocorasick.go), and the budget for unknown hosts (budget.go: the counter, the key, the cost and checkBudget), and the judge's side that is pure (judge.go: checkJudge builds an Ask, BuildJudgeState writes the question with the agent's text escaped and capped, Resolve gives the final decision from a Verdict; leak_judge_test.go runs the leak set through a judge that says yes, leak_judge_measure_test.go is the measuring mode of `scripts/verify.sh judge`). Imports nothing heavy
│   │   ├── entry.go                 # ParseAllow, ParseDeny, ParseTCP, NormalizeHost, AddressLike, Pattern matching
│   │   ├── presets.go               # @github, @npm and the rest, each host with how it was found
│   │   ├── policy.go                # Input, Build, Policy (the JSON wire format), Denied, Allowed
│   │   ├── decide.go                # Decide, Request, State, Decision, the reason codes and the ordered list of checks. Pure
│   │   ├── decide_host.go           # The host and port a request reaches, and the check that the URL, Host, server name and tunnel target agree
│   │   ├── decide_checks.go         # Port and protocol, addresses, DNS over HTTPS, deny, the body limit, allow, unknown, and the no op places for tasks 17 and 18
│   │   ├── decide_git.go            # Git over HTTPS against the repository rules, with gitrules
│   │   ├── decide_lists.go          # checkLists: the bad site and repository lists, after deny. The agent's own hosts are skipped. pathVariants (decide_git.go) gives the forms of a path
│   │   ├── decide_message.go        # The text of a refusal, the header and the status
│   │   ├── leak_test.go             # Loads testdata/leak/*.json: the leak set, one table test. The format is in the comment at its top
│   │   ├── decide_fuzz_test.go      # FuzzDecide against a simple oracle
│   │   └── testdata/                # Golden policies, and leak/ (the leak set: requests, policy, expected decision and code)
│   ├── project/
│   │   ├── project.go               # Dir creation, template copying
│   │   ├── project_test.go
│   │   ├── setup.go                 # Agent-specific JSON config (copilot/kiro)
│   │   └── setup_test.go
│   ├── doccheck/                   # Tests only: config keys, toml blocks, links between pages, and the merge, agent support and account connector tables of the docs against the code
│   ├── gitkey/
│   │   ├── key.go                   # Key: a private key in memory that prints only its fingerprint
│   │   ├── load.go                  # Load (file or op://, passphrase, one normalised format), CheckBuild
│   │   ├── prompt.go                # TerminalPrompt: passphrase without echo, stops when there is no terminal
│   │   └── *_test.go                # Test keys are made in the tests; nothing is kept in testdata
│   ├── secrets/
│   │   ├── secrets.go               # Provider interface, registry, known providers, spec parsing
│   │   ├── secret.go                # SecretResolver (optional) and ResolveSecret: read one op:// secret, with the same timeout and Ctrl+C wait
│   │   ├── secret_test.go
│   │   ├── secrets_test.go
│   │   ├── inject.go                # Resolve (fetch with timeout/cancel), name and conflict checks
│   │   ├── inject_test.go
│   │   ├── onepassword.go           # 1Password provider; only built with -tags secrets_1password
│   │   ├── onepassword_test.go      # same tag; no live SDK call
│   │   ├── onepassword_library_darwin.go  # macOS: verify the app's SDK library (path, modes, codesign) before the SDK loads it
│   │   ├── onepassword_library_darwin_test.go
│   │   ├── onepassword_library_other.go   # no-op counterpart for other targets
│   │   └── onepassword_dlprobe*_darwin.go # cgo dlopen probe: recovers the dlerror text the SDK discards
│   ├── tool/
│   │   ├── custom_tools_test.go
│   │   ├── docs_test.go             # Fails when the Dev Tools table in docs/dev-tools.md drifts from the catalog
│   │   ├── tool.go                  # Tool catalog, dependency resolution
│   │   └── tool_test.go
│   └── updater/                     # Automated tool-version bumper (not in released binary)
│       ├── main.go                  # Flags: -check, -json, -write, -only, -timeout, -allow-unverified
│       ├── version.go               # Numeric-tuple version parse/compare
│       ├── plan.go                  # Candidate selection, bump classification
│       ├── source.go                # Fetcher interface + registry dispatch
│       ├── fetch_docker.go          # Docker Hub API
│       ├── fetch_github.go          # GitHub Releases API
│       ├── fetch_npm.go             # npm registry API
│       ├── fetch_pypi.go            # PyPI JSON API
│       ├── fetch_quay.go            # quay.io API
│       ├── rewrite.go               # Anchored-regex file rewriters
│       ├── git.go                   # exec-based git helpers
│       ├── version_test.go
│       └── rewrite_test.go
├── sidecar/
│   └── git-gateway/main.go          # ccodolo-git-gateway: `serve` and `load`. The logic is in internal/gitgateway
│   └── proxy/main.go                # ccodolo-proxy: `serve`, `load` and `reload`. The logic is in internal/proxysidecar. bindcap*.go is `bind-capability`, which the image build runs to put the file capability for low ports on ccodolo-proxy, and the code that raises it in `serve`
├── embedded/
│   ├── embed.go                     # go:embed directives
│   ├── Dockerfile.tmpl              # Templatized Dockerfile
│   ├── dotfiles/                    # Shell configurations (.bashrc, .zshrc.local, .inputrc)
│   ├── scripts/                     # Container scripts: git worktree hygiene, session.sh (PID 1, agent in tmux), tmux.conf, and lock.sh (the route lock of Apple's runtime with [network] on, in that image only; lock_test.go runs it against stand ins for ip and setpriv)
│   └── terminfo/                    # Terminfo sources Debian lacks (xterm-ghostty), compiled into the image with tic
├── docs/                            # User docs, one topic per page (index: docs/README.md)
│   ├── PRODUCT.md, DESIGN.md, SECURITY.md  # Principles: read before changing behaviour
│   └── development/                 # For people changing the code: testing, CI, this map, subsystem notes
├── sidecar/
│   ├── agent-helper/                # ccodolo-agent: version, export, hold, forward (raw tcp entries by number), addr (adds IPv4 addresses to lo with netlink, addr_linux.go; the holder's partner), forward (with --lifeline and --wait, which make it the holder), hold (also runs the network proof when CCODOLO_NET_PROOF is set, proof.go), connect (the image's ProxyCommand: sends the token line, joins the streams) and known-hosts (the gateway's host key under the alias ccodolo-gateway), in connect_linux.go. Linux only. Included in both sidecar images. Called as ccodolo-ssh-sign (a link, only when [git] is on) it is git's gpg.ssh.program: sign_linux.go, sign_args.go; the ssh it runs is fixed unless built with the ccodolotest tag
│   ├── git-gateway/                 # Dockerfile of the git gateway image: the helper, the gateway and a pinned CA bundle stage
│   └── proxy/                       # ccodolo-proxy and its Dockerfile: iron-proxy and its CA bundle from the official image by digest, the licence, the helper
├── scripts/
│   ├── verify.sh                    # Self-verification: quick, agents, container, proxy and apple modes (see Go Code Validation). apple is for a Mac and prints NOT RUN elsewhere
│   ├── build-sidecars.sh            # Builds the development sidecar images (ccodolo-git-gateway:dev, ccodolo-proxy:dev), or stages the build contexts of both architectures for the release (`stage`)
│   ├── run-judge.sh                 # Starts Strands Decider on this machine, as a judge for a person's run of `scripts/verify.sh judge`, and makes the name host.docker.internal on Apple's runtime
│   ├── sidecar-release.sh           # The registry side of a release: lookup of a version tag (index digest), and the check of a released binary against the registry
│   ├── budgetreport/                # Go program: reads the log of a session and prints what the budget counted for each domain and the spread across sessions, to set the two limits from real use
│   ├── recordnormal/                # Go program: makes testdata/leak/normal_standin.json with curl and git against public pages. A stand in, not a recording of an agent
│   └── verify/                      # Node helpers for verify.sh agents: dummy MCP servers, fake model, per-agent launch recipes, shell-model.js (a fake model that makes an agent run a shell command). `netagentlog/` turns a session's log into the table of hosts for `verify.sh network-agents`
│       ├── plan/                    # Go helper: runs the real extensions.Plan and Apply, prints args as JSON
│       ├── lifeline/                # Go helper: a stand in for a sidecar port 7000, for verify.sh container
│       ├── gitsession/              # Go helper: keygen, and start (the real StartGit with the real runtime), for the git session checks of verify.sh container
│       ├── netsession/              # Go helper: starts the sidecars of a session with [network] with the real StartNetwork, for Docker or (-runtime apple) Apple's runtime, and writes what the agent needs; `execargv` prints the exec that ccodolo builds for a kind of command
│       ├── echoserver/              # Go helper: a listener on every address that answers over TCP and UDP, the proof that a check of a block is not a check of nothing there. With `-say` it is the receiver of a tcp entry, and with `-ask` the client that proves the receiver answers
│       └── proxycheck/              # Go helper: the load document, the pinned iron-proxy, and the check of the proxy's listeners, for verify.sh proxy and container
├── release/
│   ├── macos-entitlements/          # ccodolo-1password.plist: the one entitlement (disable-library-validation) for the signed macOS 1Password build
│   └── macos-frameworks/            # Link-time CoreFoundation stub for the darwin/arm64 ccodolo-1password cross-compile
└── template.example/                # Example project templates
```

Projects are stored in `~/.ccodolo/projects/<name>/` (gitignored).
