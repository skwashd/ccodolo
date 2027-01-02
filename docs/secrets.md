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
with. Rename or remove one of the two. With [`[network]`](network.md) on, the message for `passthrough_vars` also says what each one asks for.
A secret that has the same name as a
host variable which is *not* in `passthrough_vars` is fine: the container
gets the secret, or a replacement token for it when `[network]` is on.

## With `[network]` On, the Agent Does Not Get the Value

With [`[network]`](network.md) on, **no variable from `[secrets]` reaches the container with its real value.** The container gets a replacement
token under the same name, and the real value goes to the proxy sidecar and nowhere else. The proxy swaps the real value in, in a request header, over HTTPS:

- for a name in [`[network.credentials]`](network.md#credentials), at the hosts that you list for it, and those hosts are pinned to it;
- for every other variable, at the hosts that you listed in `allow` (an entry or a preset) and, for an agent that has a list of its own hosts ([Agent Support](agent-support.md#under-network) says which), at those hosts, and nowhere else. The hosts of `mcp` servers, the agent's connector host and a host that a credential owns are not among them unless you listed them. With a list, a key for the agent's provider that you fetch here is swapped at the provider with no entry in `allow`, and any secret sent in a header to those hosts is swapped there too. Name a key in `[network.credentials]` to limit it to its own hosts. For an agent with no list, add the provider's host to `allow`, or name the key in `[network.credentials]`.

`passthrough_vars` and `[environment]` are not changed by `[network]`: the container gets the real value, and the proxy does not look for it.

Because the container holds a token, a secret that the agent uses for anything but a header sent to an allowed host stops working: a value in a request body or query, a
database password on a `tcp` entry, a key that a program signs requests with (other than the AWS key pair, below), an SSH key, a value that a program reads and does not send. [What Stops Working](network.md#what-stops-working)
has the list and what to do. In short, a value that is not a secret goes in `[environment]`, and a value that the agent must hold for real goes in `passthrough_vars`, and not in `[secrets]`.

**AWS keys are signed by the proxy.** When `[secrets]` fetches both `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, the proxy holds them and signs requests to AWS with them, at the exact AWS hosts that you name in `allow`. The container gets placeholders that an AWS SDK accepts, and they are not swapped. The limits are in [AWS Keys](network.md#aws-keys): static keys only, no presigned URLs made in the container, and the whole body is held. Nothing has been run against real AWS.

**A setting is not a secret, and ccodolo does not guess which is which.** Every variable that `[secrets]` fetches is held and searched for at every host, so a setting in the secrets environment, such as `NODE_ENV=production`, gets a token in the container, and a request that contains the word anywhere is refused as `secret_leak`. The launch lists every held variable by name, and the refusal names it. Put settings in `[environment]`: see [A Setting Is Not a Secret](network.md#a-setting-is-not-a-secret).

The launch stops, before any container starts, and names the variable, when:

- a variable from `[secrets]` has a value under 8 characters. It cannot be given a token that no other text could be mistaken for, and the agent must not get the real value quietly. Move a setting such as a port to `[environment]`;
- a variable from `[secrets]` is `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` is not there, or the other way round. The proxy signs with the two together. Add the other one, or move this one to `passthrough_vars` and take it out of the source;
- a variable from `[secrets]` is `AWS_SESSION_TOKEN`. The proxy's signing has no session token, so temporary credentials (SSO, an assumed role) cannot be held. Put all three AWS names in `passthrough_vars` and take them out of the source: the container then holds the real values. Another `AWS_` name, such as `AWS_BEARER_TOKEN_BEDROCK`, is an ordinary secret;
- the same name is a secret and in `passthrough_vars` (this stops the launch without `[network]` too): one asks for the real value and the other for a token;
- there are more than 64 secrets, which is as many as the proxy holds.

The value of a credential comes from `[secrets]` first, and then from the environment of the shell that runs ccodolo.
A credential with no value, or one under 8 characters, stops the launch and names the variable. A variable that has an empty value is left as it is.
A value that lives only in your secrets provider and that the agent has to hold as it is has no way in with `[network]` on: [What Stops Working](network.md#what-stops-working) says what to do instead.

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

With [`[network]`](network.md) on, the agent holds a token and not the login, and the proxy swaps the login in at the hosts that you listed in `allow`, and at the agent's own hosts for an agent that has a list of them ([Agent Support](agent-support.md#under-network)). For an agent with no list, add the provider's host to `allow`, or name the variable in `[network.credentials]` with the provider's host, which also pins it. An agent that has only a browser login keeps that token in the container, where the proxy cannot hold it: see [Do Not Log In Inside the Container](network.md#do-not-log-in-inside-the-container). Untested with a real login.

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
