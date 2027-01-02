# Configuration

Two TOML files. The global one sets the defaults, and each project overrides
what it needs.

- Global: `~/.ccodolo/ccodolo.toml`
- Project: `~/.ccodolo/projects/<name>/ccodolo.toml`

`ccodolo dump --project <name>` prints the merged result and says which file
each value came from.

## Example Configuration

```toml
agent = "claude"
# runtime = "apple"  # experimental Apple container backend; default is "docker"
# memory = "8g"      # container memory limit; unset means no limit (docker) or 4g (apple)
# cpus = 4           # CPU limit; the default is 2
# tmux = false       # run the agent directly instead of in a detachable tmux session
# protect_git = false  # let the agent change .git/hooks and .git/config
# ports = ["3000", "8081:8080"]  # publish container ports on localhost
passthrough_vars = [
    "GITHUB_TOKEN",
    "AWS_SECRET_ACCESS_KEY",
    "ANTHROPIC_API_KEY",
]
# Which MCP servers and plugins the agent may load. Unset leaves loading
# unchanged; [] allows none. Top-level keys: they must come before any [table].
# mcp = ["github", "aws-docs"]
# plugins = ["terraform@my-marketplace"]
# account_connectors = ["HubSpot"]   # integrations from the agent's signed-in account; off unless set. true is all of them

[tools]
python = ""
uv = ""
nodejs = ""

[build]
root_steps = [
    '''RUN curl -fsSL https://pki.acme.example/root-ca.crt -o /tmp/internal-ca.crt \
     && openssl x509 -in /tmp/internal-ca.crt -noout -fingerprint -sha256 \
        | grep -q 'SHA256 Fingerprint=3A:1B:5C:...:FF' \
     && mv /tmp/internal-ca.crt /usr/local/share/ca-certificates/internal-ca.crt \
     && update-ca-certificates''',
]
custom_steps = [
    'RUN sudo apt-get update && sudo apt-get install -y postgresql-client',
]

[[volumes]]
host = "~/.aws"
container = "/home/coder/.aws"
readonly = true

[environment]
AWS_PROFILE = "dev"

# Needs the ccodolo-1password build. One ref, or a list of refs.
[secrets]
1password = "my.1password.com/<env-id>"

# A catalog of servers. `mcp` picks from it. A server has a command (local)
# or a url (remote). Credential fields hold variable names, never values.
[mcp_servers.github]
url = "https://mcp.example.com/mcp"
bearer_token_env = "GITHUB_TOKEN"

[mcp_servers.aws-docs]
command = "uvx"
args = ["example-aws-docs-server"]
env_vars = ["AWS_PROFILE"]
```

If a config file does not parse, has a value of the wrong type, or has a key
ccodolo does not know (for example `[secret]` for `[secrets]`), ccodolo stops
and names the file.

## Where Each Key Is Documented

- `agent`: [Agent Support](agent-support.md) and [Authentication](authentication.md)
- `[tools]`: [Dev Tools](dev-tools.md)
- `[build]`: [Image Builds](image-builds.md#custom-build-steps)
- `passthrough_vars`, `[environment]`, `[[volumes]]`, `ports`, `memory`, `cpus`, `runtime`: this page
- `protect_git`: [What the Agent Can Leave Behind](git-safety.md)
- `tmux`: [Sessions and Dashboard](sessions.md)
- `[secrets]`: [Secrets](secrets.md)
- `mcp`, `[mcp_servers]`: [MCP Servers](mcp-servers.md)
- `plugins`: [Plugins](plugins.md)
- `account_connectors`: [Account Connectors](account-connectors.md)
- `[git]`: [Git Keys](git-keys.md)
- `[network]`: [Network Controls](network.md)

## Merge Semantics (Global + Project)

| Field | Strategy |
|-------|----------|
| `agent` | Project overrides global |
| `runtime` | Project overrides global |
| `memory` | Project overrides global |
| `cpus` | Project overrides global |
| `protect_git` | Project overrides global |
| `ports` | Union, global entries first. A project entry replaces a global one with the same host or container port. A project list that is present but empty (`ports = []`) turns the global entries off. |
| `tmux` | Project overrides global |
| `tools` | Union, deduplicated by name. Project version overrides. |
| `build.root_steps` | Concatenated (global first, then project) |
| `build.custom_steps` | Concatenated (global first, then project) |
| `volumes` | Union (project overrides if same container path) |
| `environment` | Merged (project keys override global) |
| `passthrough_vars` | Union, deduplicated, order preserved. Global entries first. |
| `mcp`, `plugins` | Union, deduplicated, global entries first. A project list that is present but empty (`mcp = []`) turns everything off, including global entries. An empty global list with no project list stays empty. |
| `account_connectors` | Project not set: the global value. Project `false` or `[]`: none. Project `true`: all. Names in both: union, global names first. Project names with a global `true`, `false` or nothing: the project's names. |
| `mcp_servers` | Union by name. A server defined in both files merges field by field, as the next rows say. |
| `command`, `args`, `url`, `bearer_token_env` (in a server) | Project overrides global |
| `env`, `headers`, `env_headers` (in a server) | Merged by key; project keys override global. Header names compare case insensitively. |
| `env_vars` (in a server) | Union |
| Changing `command` or `url` | The project server starts afresh: nothing is inherited from the global entry, so a global credential is never sent to a different server. Restating the same `command` or `url` is not a change. |
| A header or variable set in one field | Replaces the same name from any other global field of that server. For example, a project `env_headers` entry for `Authorization` replaces a global `bearer_token_env`, and a project `env` key replaces a global `env_vars` entry of the same name. |
| `secrets` | Per provider key, global refs then project refs; a ref in both is fetched once. A project secret overrides a global secret of the same name. A project key with an empty list (`1password = []`) turns that provider off, including its global refs. |
| `key`, `signing_key`, `name`, `email`, `sign`, `gateway_image`, `enabled` (in `[git]`) | Project overrides global. `enabled = false` in a project turns a global `[git]` off. See [Git Keys](git-keys.md). |
| `hosts` (in `[git]`) | Union by host and port. For a host in both files, each field the project sets replaces the global one, and a field it leaves out keeps the global value. |
| `push`, `fetch`, `public` (in a host) | The project value replaces the global one for that host. It is not a union, unlike `ports` and `mcp`. A repository that is still wanted has to be listed again. `push = []` means none. |
| `unknown`, `purpose`, `proxy_image`, `proxy_memory`, `max_connections`, `allow_runtime_socket`, `enabled` (in `[network]`) | Project overrides global. `enabled = false` in a project turns a global `[network]` off. See [Network Controls](network.md). |
| `allow`, `tcp`, `deny` (in `[network]`) | Union, global entries first. `deny` always wins, whichever file it is in. |
| `blocklists` (in `[network]`) | Union, global entries first. A project cannot remove a global list: the merge only adds, which is the safe side. |
| `credentials` (in `[network]`) | By name. The project's hosts for a name replace the global ones. |
| `url`, `threshold`, `key` (in `[network.judge]`) | Project overrides global, each on its own. |

## Passthrough Env Vars

`passthrough_vars` lists host environment variable names to forward into
the container at run time. ccodolo reads each value from the shell that
invokes it. Use this for secrets, for example API keys and tokens. Do not
commit these values to `ccodolo.toml`. To fetch the values from a secrets
manager instead of your shell, see [Secrets](secrets.md). For who can read a
forwarded value, see
[What this does and does not protect](SECURITY.md#what-this-does-and-does-not-protect).

The host name is reused as the container name. If a listed variable is not
set on the host, ccodolo prints a warning to stderr and omits the variable.
The container still starts.

`passthrough_vars` is a top level key. Like `agent` and `tools`, it must
appear *before* any `[table]` header (`[environment]`, `[build]`,
`[[volumes]]`), or TOML scopes it inside that table instead.

Some tools use a passed through variable to authenticate automatically at
container start — see [Startup hooks](dev-tools.md#startup-hooks).

## Volumes

`[[volumes]]` mounts a host path in the container, for example `~/.aws`. Each
entry has a `host` path, a `container` path and an optional `readonly`.

A `[[volumes]]` host path must already exist; ccodolo does not create an
empty directory for it. With the Docker runtime neither path may contain a
comma or a double quote, which the `--mount` syntax cannot express. ccodolo
checks both before it builds the image.

## Ports

`ports` publishes container ports on the host, so you can open the agent's
dev server in your browser:

```toml
ports = ["1234", "1235:1234"]
```

- `"1234"` makes port 1234 in the container answer on `127.0.0.1:1234`.
- `"1235:1234"` makes the same container port answer on `127.0.0.1:1235`. The
  host port comes first, as in Docker.

Ports are TCP, and always bound to `127.0.0.1`. An entry cannot name another
address, so nothing else on your network can connect. There is one exception:
Docker Engine on Linux before 28.0.0 lets hosts on the same network segment
reach ports published to localhost. Upgrade if you use one on a shared
network.

The server in the container must listen on `0.0.0.0`, not on `localhost`. Many
dev servers listen on `localhost` by default and need a flag, for example
`vite --host 0.0.0.0`.

Two containers cannot use the same host port. A second session of the same
project fails to start with "port is already allocated". Ports are set when a
container starts, so a change needs a new session.

With [`[network]`](network.md#ports) on, the proxy sidecar publishes the ports instead, on the same address, and passes each to the same
port of the agent. A container port that the proxy uses itself stops the launch.

`ports` is a top level key. It must appear *before* any `[table]` header, or
TOML scopes it inside that table.

## Container Memory

`memory` sets the container's memory limit, passed to the backend as
`--memory`:

```toml
memory = "8g"
```

The value is a number with a `k`, `m`, or `g` suffix (a trailing `b` is
also accepted, e.g. `"8gb"`).

When `memory` is unset, the behaviour depends on the backend. Docker
containers share host memory with no limit. The Apple runtime boots each
container in its own VM, whose CLI default of 1GB is too small for an
agent plus its toolchain — ccodolo defaults it to `4g` instead.

`memory` is a top level key. Like `agent` and `passthrough_vars`, it must
appear *before* any `[table]` header, or TOML scopes it inside that table.

## Container CPU

`cpus` limits how many cores the container can use, passed to the backend as
`--cpus`:

```toml
cpus = 4
```

The value is a whole number, because the Apple runtime takes nothing else. The
default is 2 on both runtimes. The limit does not apply to image builds.

With Docker, the limit is a share of CPU time. Tools in the container still
see every core, so `make -j$(nproc)` starts more jobs than can run at once.
With the Apple runtime, the VM has that many cores.

The default never stops a launch. On an engine with one core it is 1. On an
engine that cannot limit CPU, such as rootless Docker without the `cpu` cgroup
controller, ccodolo prints a warning and sets no limit. A `cpus` value the
engine cannot give does stop the launch: Docker Desktop and Colima have only
the cores you gave their VM.

`cpus` is a top level key. It must appear *before* any `[table]` header, or
TOML scopes it inside that table.

## Container Runtime (Experimental)

`runtime` selects the container backend: `"docker"` (the default) or
`"apple"` for [Apple's native container CLI](https://github.com/apple/container),
which runs each container in its own lightweight VM for stronger isolation
and a smaller memory footprint than Docker Desktop.

```toml
runtime = "apple"
```

The Apple runtime requires macOS 26 on Apple Silicon, with version 1.2.0 or
later of the container CLI installed and its service running:

```bash
brew install --cask container
container system start
```

If the host cannot run the Apple runtime, ccodolo refuses to launch with an
error explaining what is missing. A container CLI older than 1.2.0 is one
such case. Older releases have security faults in how they pass environment
variables, publish ports and build images: see
[The Oldest Apple CLI](SECURITY.md#the-oldest-apple-cli).

To go back to Docker, remove the `runtime` key (or set it to `"docker"`).

Each container VM gets 4GB of memory by default — see
[Container memory](#container-memory) to change it.

`runtime` is a top level key. Like `agent` and `passthrough_vars`, it must
appear *before* any `[table]` header, or TOML scopes it inside that table.
A `runtime` set in the global config is copied into each new project's
`ccodolo.toml` when the project is created, the same as `agent`.

This feature is experimental and has no CI coverage (the Apple runtime
cannot run on CI hosts). Single file mounts (such as claude's
`.claude.json`) and `readonly` volumes are the areas most likely to differ
from Docker — please report issues.

Bind mounts are passed as `-v host:container` on this runtime, where Docker
gets `--mount`. The container CLI's `--mount` parser rejects a `=` anywhere
in a path, and there is no drive letter ambiguity on macOS to justify the
switch. The comma and double quote restriction on volume paths (see
[Authentication](authentication.md)) therefore does not apply here.

## Migration from ccodolo.config

If you have an existing `ccodolo.config`, ccodolo migrates it to
`ccodolo.toml` automatically on first run. ccodolo renames the old file to
`ccodolo.config.bak`.
