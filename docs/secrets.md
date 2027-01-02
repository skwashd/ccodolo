# Secrets

ccodolo can fetch environment variables from a secrets source when it
launches a container, and set them in the container's environment. The
values are fetched on the host each time a container starts. They are never
written to `ccodolo.toml` or to any other file.

The one source so far is a
[1Password Environment](https://developer.1password.com/docs/sdks/environments),
read through the 1Password desktop app. It needs the `ccodolo-1password`
build (see [The 1Password build](install.md#the-1password-build)). 1Password's
Environments API is in beta.

```toml
[secrets]
1password = "my.1password.com/<env-id>"
```

Every variable in the Environment becomes an environment variable in the
container, under the same name.

## Set Up the 1Password App

Install the 1Password desktop app and sign in.
In Settings → Developer, turn on "Integrate with 1Password SDKs". When ccodolo
asks for the Environment, the app asks you to approve it, for example with
Touch ID. ccodolo fetches after the image build, so the prompt appears just
before the container starts. If the prompt is not answered within two
minutes, ccodolo stops. Ctrl+C stops it at once.

## Find the Environment ID

In the 1Password app, go to Developer → View
Environments, open the Environment, open the ⋮ menu, and choose "Copy
environment ID".

## Choose the Account

A ref is `<account>/<env-id>`. The account is the
name shown at the top of the sidebar in the 1Password app, or the account
UUID. You can leave the account out and write only `<env-id>`; ccodolo then
reads the account from the `OP_ACCOUNT` variable in your shell, which is the
variable the `op` CLI uses. If the ref has no account and `OP_ACCOUNT` is
not set, ccodolo stops and shows both forms.

## Use Several Environments

Give a list. ccodolo fetches them in order.

```toml
[secrets]
1password = ["my.1password.com/<shared-env-id>", "my.1password.com/<project-env-id>"]
```

`[secrets]` works in the global and the project config. ccodolo fetches the
global sources and then the project sources. If a project source and a
global source set the same variable, the project value is used; see
[Merge semantics](configuration.md#merge-semantics-global--project).

## Use a Different Source for One Run

`--secrets <provider>:<ref>`
replaces every source in `[secrets]` for that run. Repeat the flag for
several sources. It is never saved.

```bash
ccodolo --project my-app --secrets 1password:my.1password.com/<env-id>
```

## Turn Secrets Off

`--no-secrets` skips the configured sources for one
run. To turn off a global source for one project, give that project an empty
list:

```toml
[secrets]
1password = []
```

## Name Conflicts Stop the Launch

A secret may not have the same name as:

- a key in `[environment]`, in the global or the project config;
- an entry in `passthrough_vars`;
- a variable from another secrets source in the same config file, or from
  another `--secrets` source.

The error names each secret, the source it came from, and what it conflicts
with. Rename or remove one of the two. A secret that has the same name as a
host variable which is *not* in `passthrough_vars` is fine: the container
gets the secret.

## A Secret That the Agent Does Not Get

With [`[network]`](network.md) on, a name in [`[network.credentials]`](network.md#credentials) changes what the
container receives. The container gets a placeholder under that name, and not the value that the source fetched. The
real value goes to the proxy sidecar and nowhere else, and the proxy swaps it in at the hosts you list.
A secret that is not in `[network.credentials]` is set in the container as above.

The value of a credential comes from `[secrets]` first, and then from the environment of the shell that runs ccodolo.
A credential with no value, or one under 8 characters, stops the launch and names the variable. With `[network]` on, the proxy
also looks for every other secret, and every `passthrough_vars` value, in the traffic. It refuses them at a host that is not in
`allow`. Values under 8 characters are skipped, and the launch says which.

## Some Names Are Not Allowed

ccodolo hands the secrets to the `docker` or
`container` CLI through that CLI's environment, so a secret may not be a
name that changes how the CLI itself runs. These are:

- where the CLI finds programs and files: `PATH`, `HOME`, `TMPDIR`,
  `XDG_CONFIG_HOME`, `XDG_RUNTIME_DIR`, and on Windows `USERPROFILE`,
  `APPDATA`, `LOCALAPPDATA`, `SystemRoot` and similar;
- how the CLI reaches the daemon: `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`,
  `ALL_PROXY` (in either case), `SSL_CERT_FILE`, `SSL_CERT_DIR`,
  `SSH_AUTH_SOCK`;
- docker CLI settings, for example `DOCKER_HOST`, `DOCKER_CONFIG` and
  `DOCKER_CONTEXT`, and any name that starts with `DOCKER_CLI_`;
- Go runtime settings, for example `GODEBUG`;
- any name that starts with `LD_` or `DYLD_`.

Other `DOCKER_` names, for example `DOCKER_USERNAME` and `DOCKER_PASSWORD`,
are allowed. The full list is in `internal/secrets/inject.go`. Names that
start with `CCODOLO_` are reserved for ccodolo. A name must also be a valid variable name (letters,
digits and `_`, not starting with a digit). If an Environment contains one
of these, ccodolo stops and names it. Rename the variable in 1Password. To
set a variable such as `PATH` inside the container, use `[environment]`.

## Variables ccodolo Sets

With `mcp`, `plugins` or a covered repository file
(see [MCP servers](mcp-servers.md)), ccodolo sets a few container variables
itself. A secret, a `passthrough_vars` entry or an `[environment]` key with one
of these names is an error. ccodolo checks `[environment]` and
`passthrough_vars` before the image build, and the names of fetched secrets
after the fetch, never their values.

| Variable | Set when |
|----------|----------|
| `OPENCODE_CONFIG_CONTENT` | The agent is `opencode` and `mcp` is set |
| `COPILOT_PLUGIN_DIR_ONLY` | The agent is `copilot` and `plugins` is set |
| `GIT_CONFIG_COUNT` and every `GIT_CONFIG_KEY_*` and `GIT_CONFIG_VALUE_*` | The agent is `kiro` or `antigravity` and a repository file is covered. An `[environment]` key is allowed: ccodolo adds its entries after yours. |

## Any Failure Stops the Launch

If a source cannot be fetched, ccodolo
does not start the container with some of its secrets missing.

## The Default Build Has No Providers

If you ask the default `ccodolo`
build to launch with secrets, from `--secrets` or from `[secrets]`, it stops
before the image build and tells you to install `ccodolo-1password`.
`--no-secrets` lets it launch without them. `--exec` and `--build-only`
never use secrets, so they work in any build with any config.

## Things to Know

- Secrets are set when the container starts. They are not available during
  the image build, so `custom_steps` and `root_steps` cannot use them.
- A [startup hook](dev-tools.md#startup-hooks) that waits for a variable runs when a
  secret supplies it.
- An `--exec` shell and a [dashboard](sessions.md#dashboard) shell see the same
  variables as the agent.
- Linux: the Flatpak and Snap installs of 1Password are not supported. They
  sandbox the app, and ccodolo may not find its library. Use the `.deb`,
  `.rpm` or tarball install.
- macOS: ccodolo checks the signature of the 1Password app's library before
  it loads it, and stops if the library is not signed by AgileBits. See
  [The 1Password build](install.md#the-1password-build) for why the release build
  needs this. If the library does not load, see
  [Troubleshooting](troubleshooting.md#the-1password-apps-sdk-library-could-not-be-loaded).
- Intel Macs: the macOS binary is universal and includes an Intel build, but
  nobody has tested it on an Intel Mac.

## Share an Agent Login Between Projects

Agent logins are a good use of
secrets. Put each token in a 1Password Environment, list that Environment in
the global `~/.ccodolo/ccodolo.toml`, and every project gets the login without
a browser sign in. The variable names are in
[Authentication](authentication.md#agent-logins). A project can use another account by
listing its own Environment in its `[secrets]`: a project value overrides a
global one of the same name. This needs the `ccodolo-1password` build.
Untested: no real 1Password app was used with an agent's token.

## Bitwarden Is Not Supported

The Bitwarden Secrets Manager SDK is not
open source. Its
[licence](https://github.com/bitwarden/sdk-sm/blob/main/LICENSE) does not
let the SDK be redistributed, or let an application built with it be offered
to others. A ccodolo release that included it would break those terms, so
there is no Bitwarden provider. You can still use Bitwarden secrets: run
ccodolo under the `bws` CLI, for example
`bws run --project-id <project-id> -- ccodolo --project my-app`, and list
the variable names in `passthrough_vars`.
