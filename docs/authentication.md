# Authentication

Every agent has to log in inside the container. Each agent keeps its
credentials in its own directory in the project, so one agent's login is not
another's, and one project's login is not another's.

By default, ccodolo does not forward host environment variables into the
container. To forward specific variables, for example API keys, add them to
`passthrough_vars` (see [Passthrough env vars](configuration.md#passthrough-env-vars)), or
fetch them from a secrets manager with `[secrets]` (see
[Secrets](secrets.md)). To mount credential files, for example `~/.aws`, use `[[volumes]]` instead.

## Agent Logins

Where an agent accepts a token, prefer it to a browser login. Pass it with
`passthrough_vars` or `[secrets]`, which also lets projects share it (see
[Secrets](secrets.md)). With [`[network]`](network.md) on, a token from `[secrets]` is a replacement token in the container,
and the proxy swaps the real one in only in a header, over HTTPS, at the hosts that you list in `allow` and, for an agent that has a list of its own hosts ([Agent Support](agent-support.md#under-network)), at those: see
[the end of Secrets](secrets.md#share-an-agent-login-between-projects). A token in `passthrough_vars` is the real one, as before.

**With `[network]` on, do not log in inside the container, where the agent takes a token.** Give the agent its key through `[secrets]`, from the table below. A login (Claude Code's `/login`, or any agent's browser or
device login) stores a real token in the project directory. The proxy does not hold it, so it cannot swap it or pin it, and the agent can read it and send it. An agent that has only a browser login
(the Kiro row says to use it for normal sessions) has no other way: its login token lives in the container and the proxy cannot hold it. If the project already
holds a login from before, see [Turning It On in an Existing Project](network.md#turning-it-on-in-an-existing-project). The reasons are in
[Do Not Log In Inside the Container](network.md#do-not-log-in-inside-the-container).

| Agent | Variable | Notes |
|-------|----------|-------|
| `claude` | `CLAUDE_CODE_OAUTH_TOKEN`, from `claude setup-token` | Uses your subscription. Claude Code's docs say it cannot fetch claude.ai connectors, so it is the surest way to keep them out. No Remote Control. |
| `copilot` | `COPILOT_GITHUB_TOKEN` | A fine grained token with the "Copilot Requests" permission |
| `codex` | `CODEX_ACCESS_TOKEN` | For Business and Enterprise workspaces. Otherwise `OPENAI_API_KEY`, at API prices. |
| `kiro` | `KIRO_API_KEY` | For noninteractive runs on paid plans. Use the browser login for normal sessions. |
| `antigravity` | `GEMINI_API_KEY` | Also needs a provider setting |
| `opencode` | The model provider's own key | Not confirmed |

The names come from the agents' docs. The strings `CLAUDE_CODE_OAUTH_TOKEN`,
`CODEX_ACCESS_TOKEN`, `COPILOT_GITHUB_TOKEN` and `OPENAI_API_KEY` are in the
pinned Claude Code, Codex, Copilot and OpenCode. No login with any of these
tokens was tried, so each row is untested.

ccodolo warns when it finds a saved Claude Code login in the project, because
that login can reach your claude.ai connectors.

**The `gh` token and Copilot.** Copilot also logs in with `GH_TOKEN` or
`GITHUB_TOKEN`, in that order of precedence (from its README at the pinned version). A
token you pass in for the `gh` tool therefore becomes Copilot's login too,
unless `COPILOT_GITHUB_TOKEN` is set. Untested: which of them wins when both
are set.

## Claude Code

- **Config directory**: `.claude/`
- **Setup**: Automatically prompted on first run
- **Token (recommended)**: see [Agent logins](#agent-logins). A browser login saved in the project can reach claude.ai connectors.
- **Documentation**: https://claude.ai

## GitHub Copilot

- **Config directory**: `.copilot/`
- **Setup**: Run `gh auth login` inside the container on first use
- **Requirements**: GitHub account with Copilot subscription
- **Documentation**: https://github.com/github/copilot-cli

## OpenAI Codex

- **Config directory**: `.codex/`
- **Setup**: Authenticate within the container on first run, with the browser link or a device code
- **Requirements**: ChatGPT Plus, Pro, Team, Edu, or Enterprise account
- **Documentation**: https://openai.com/codex

## Google Antigravity

- **Config directory**: `.gemini/` (Antigravity reuses Gemini's settings tree at `~/.gemini/antigravity-cli/settings.json`)
- **Setup**: Authenticate within the container on first run
- **Documentation**: https://antigravity.google/docs
- **Version**: the image installs the latest release, so behaviour can change between builds

## Kiro

- **Config directory**: `.kiro/`
- **Setup**: Uses device flow authentication on first launch (no browser required)
- **Documentation**: https://kiro.dev/docs/cli/
- **Version**: the image installs the latest release, so behaviour can change between builds

## OpenCode AI

- **Config directory**: `.opencode/`
- **Data directory**: `.local/share/opencode/`
- **Setup**: Authenticate within the container on first run. The sign in is
  stored in the project's `.local/share/opencode/auth.json`, so it should survive
  the container (untested in a container). Projects created before this
  change sign in once more.
- **Documentation**: https://opencode.ai
