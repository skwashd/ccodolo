# Dev Tools

ccodolo installs tools with multistage `COPY --from`, for fast and
reproducible builds. Select tools during project creation in the TUI, with
`--tools`, or later with `--reconfigure`:

| Tool | Category | Description |
|------|----------|-------------|
| `bun` | Language Runtimes | Bun runtime |
| `deno` | Language Runtimes | Deno runtime |
| `dotnet` | Language Runtimes | .NET SDK |
| `golang` | Language Runtimes | Go |
| `java` | Language Runtimes | Java (Eclipse Temurin) JDK |
| `nodejs` | Language Runtimes | Node.js |
| `php` | Language Runtimes | PHP |
| `python` | Language Runtimes | Python |
| `ruby` | Language Runtimes | Ruby |
| `rust` | Language Runtimes | Rust toolchain (includes cargo) |
| `composer` | Package Managers | Composer PHP package manager |
| `gradle` | Package Managers | Gradle build tool |
| `maven` | Package Managers | Apache Maven |
| `pixi` | Package Managers | Conda/PyPI package manager (prefix-dev/pixi) |
| `pnpm` | Package Managers | pnpm package manager |
| `skills` | Package Managers | Vercel skill installer |
| `uv` | Package Managers | Python package manager (astral-sh/uv) |
| `yarn` | Package Managers | Yarn package manager |
| `aws-cdk` | Cloud / IaC | AWS CDK |
| `aws-cli` | Cloud / IaC | AWS CLI v2 |
| `azure-cli` | Cloud / IaC | Azure CLI |
| `cloudflare-cli` | Cloud / IaC | Cloudflare CLI (cf) — Workers, Pages, DNS, D1, R2, KV, and more |
| `gcloud` | Cloud / IaC | Google Cloud CLI |
| `helm` | Cloud / IaC | Helm package manager for Kubernetes |
| `kubectl` | Cloud / IaC | Kubernetes CLI |
| `opentofu` | Cloud / IaC | OpenTofu (open source Terraform fork, tofu CLI) |
| `terraform` | Cloud / IaC | HashiCorp Terraform |
| `terraform-docs` | Cloud / IaC | terraform-docs documentation generator |
| `tflint` | Cloud / IaC | TFLint Terraform linter |
| `wrangler` | Cloud / IaC | Cloudflare Workers CLI |
| `duckdb` | Database Clients | DuckDB analytical database CLI |
| `mysql-client` | Database Clients | MySQL/MariaDB client |
| `postgresql-client` | Database Clients | PostgreSQL client |
| `redis-cli` | Database Clients | Redis CLI client |
| `sqlite` | Database Clients | SQLite database engine |
| `hugo` | Testing | Hugo static site generator (extended) |
| `playwright` | Testing | Playwright browser testing CLI with prebuilt Chromium |
| `playwright-cli` | Testing | Playwright agent CLI with SKILLs (@playwright/cli) |
| `chromium` | Testing | Chromium browser (can run headless, for browser automation/testing) |
| `lighthouse` | Testing | Google Lighthouse web page auditing CLI |
| `obscura` | Testing | Obscura headless browser for AI agents and web scraping |
| `acli` | Utilities | Atlassian CLI |
| `ffmpeg` | Utilities | FFmpeg audio/video toolkit |
| `gh` | Utilities | GitHub CLI |
| `golangci-lint` | Utilities | Go linters aggregator |
| `imagemagick` | Utilities | ImageMagick image processing suite |
| `linear-cli` | Utilities | Linear CLI (unofficial) |
| `lychee` | Utilities | Lychee link checker |
| `make` | Utilities | GNU Make |
| `mermaid-cli` | Utilities | Mermaid diagram renderer CLI (mmdc) |
| `op` | Utilities | 1Password CLI |
| `pinact` | Utilities | Pin GitHub Actions versions |
| `readwise` | Utilities | Readwise Reader CLI |
| `rumdl` | Utilities | Markdown linter |
| `ssh` | Utilities | OpenSSH client |
| `twg` | Utilities | Atlassian Teamwork Graph CLI |
| `wget` | Utilities | GNU Wget |
| `youtube-transcript-api` | Utilities | Python library/CLI to fetch YouTube transcripts |
| `yt-dlp` | Utilities | yt-dlp video downloader |
| `zizmor` | Utilities | GitHub Actions workflow security analyzer |

Default versions are pinned in `internal/tool/tool.go` and are bumped
automatically by the updater. See
[Running the tool updater locally](development/ci.md#running-the-tool-updater-locally)
in `AGENTS.md`.

## Tool Dependencies

These tools install their dependencies automatically:

- `composer` installs `php`
- `gradle` installs `java`
- `maven` installs `java`
- `pnpm` installs `nodejs`
- `skills` installs `nodejs`
- `yarn` installs `nodejs`
- `aws-cdk` installs `nodejs`
- `cloudflare-cli` installs `nodejs`
- `tflint` installs `terraform`
- `hugo` installs `golang`
- `golangci-lint` installs `golang`
- `playwright` installs `nodejs`
- `playwright-cli` installs `playwright`
- `lighthouse` installs `nodejs` and `chromium`
- `mermaid-cli` installs `nodejs` and `chromium`
- `wrangler` installs `nodejs`
- `readwise` installs `nodejs`
- `youtube-transcript-api` installs `python`
- `yt-dlp` installs `python`
- Agents installed with npm (`claude`, `codex`, `copilot`, `opencode`) install `nodejs`

## Base System Tools (Always Installed)

Every container includes these, regardless of tool selection:

- **Shell**: zsh (default), bash
- **Editor**: vim
- **Git**: git
- **Security**: ca-certificates, gpg
- **Utilities**: curl, fzf, jq, less, procps, sudo, tmux, unzip, xxd, xz-utils
- **System**: adduser, libatomic1, locales (locale set to `en_US.UTF-8`)

## Startup Hooks

A tool can declare a `startup_hook`: a shell command run once, inside the
container, before the agent launches — for example, logging a CLI in with a
token. If the tool also declares `startup_hook_vars`, the hook only runs
when every listed environment variable is present *and not empty* in the
container; otherwise the hook is skipped and ccodolo prints a warning before
launching:

```
Warning: skipping startup hook for "acli": JIRA_TOKEN, JIRA_SITE, JIRA_USER not available in container
```

This does not add passthrough, mounts, or any other plumbing — getting the
variables into the container is still up to `passthrough_vars`,
`[environment]` or `[secrets]` (see
[Passthrough env vars](configuration.md#passthrough-env-vars) and [Secrets](secrets.md)). A hook
that exits nonzero logs a one line warning inside the container and the
agent still launches; hook output is written to
`/tmp/ccodolo-startup.log` inside the container.

`acli` ships with a startup hook that logs in to Jira from `JIRA_TOKEN`,
`JIRA_SITE`, and `JIRA_USER`:

```toml
passthrough_vars = ["JIRA_TOKEN", "JIRA_SITE", "JIRA_USER"]

[tools]
acli = ""
```

With [`[network]`](network.md) on, a variable that `[secrets]` fetched holds a replacement token in the container, and the hook gets that. A hook that sends
the token in an HTTP header to a host in `allow` works. A hook that uses it any other way does not: see
[What Stops Working](network.md#what-stops-working). `acli` is the one catalog tool with a hook that uses a secret.

Startup hooks only run on the agent launch path (`ccodolo --project ...`);
they do not run for `--exec` shells attached to an already running
container.

The startup runner is always installed, even when no tool declares a hook —
it also runs the [git worktree hygiene](git-worktrees.md) step before the
agent launches. Hygiene output goes to the terminal, not the log file.

## Custom Tools

You can add tools, override a built in tool, or remove a built in tool.
Create `~/.ccodolo/custom-tools.json`. ccodolo reads this file on every run.
If the file does not exist, nothing happens. If the file exists but fails to
parse, ccodolo prints a warning to stderr, ignores the file, and continues
the build with the built in catalog.

See [docs/custom-tools.md](custom-tools.md) for the file format,
template placeholders, and failure modes.
