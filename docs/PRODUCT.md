# Product Principles

What ccodolo is for, and the calls I have made about how it behaves. If a
change fights one of these, either the change is wrong or the principle is.
Work out which before you write code.

## Who It Is For

One developer, on their own machine, who wants to run a coding agent with the
permission prompts off and not regret it.

It is not a multitenant platform. It is not a hardened jail either:
[Security](SECURITY.md) says where the line is.

## The Principles

### The Sandbox Is the Product

YOLO mode is only sane inside a box. A container holds the working directory,
the tools the project picked, and nothing else from the host. Anything that
widens the box is opt in and written down in `ccodolo.toml`.

### Nothing Gets in Unless You Name It

Host environment variables are not forwarded. Account connectors do not load.
You turn each one on by name, in the config file, where you can see it later.

`mcp` and `plugins` are the exception, on purpose: leave them unset and the
agent loads what it always did. A limit is a choice, so nothing changes until
you make it.

### Never Fake a Limit

When the config asks for a limit the agent cannot enforce, ccodolo stops the
launch and says why. Where it cannot stop, it prints a notice. It never stays
quiet. A launch that silently ignores `plugins = []` is worse than no launch.

A notice is short: what is in effect, and the page that explains it. The
explanation is in the docs once, and is not printed again at every launch.

### The Repository Is Read, Never Edited

ccodolo reads the agent config files in your repository. It does not change
them. What it has to change goes in the agent's arguments, in the project
directory under `~/.ccodolo`, or in a mount over the file.

There is one exception. ccodolo creates `.git/hooks`, empty, when a repository
has none, so there is something to mount read only: see
[What the Agent Can Leave Behind](git-safety.md).

### Say What Is Tested

The agents release often enough that a job checks for new versions every
day. The docs mark each behaviour as tested, documented
but not tested, or untested, and they mean it. Pinned agents run in CI against
the real binary. Agents that are not pinned are documented from the vendor's
docs and labelled that way.

"Should work" is not a status.

### One Config File Is the Truth

A project is one `ccodolo.toml`, on top of one global file. Flags either
change that file (`--reconfigure`) or override it for a single run
(`--secrets`, `--agent`). In the agent config files, ccodolo
rewrites the keys it manages from that file at every launch. Hand edits to
those keys are replaced.

### One Screen, with Checkboxes

A setup screen shows its settings as checkboxes on one screen. Detail appears
in place when a box is ticked. The screen loads the data it needs by itself
and has a key to refresh it. No menu that asks what you would like to do
before it lets you do it.

With a flag, ccodolo makes the change and shows no screen at all.

### Correct and Clear Beats Fast

A launch is a rounding error next to the length of a coding session. Do not
add a cache or a second data structure to save a few loops over six agents.
Spend the effort on correctness, error messages and the screens.

The dashboard is the one place that has to be cheap, because it refreshes
every second: see [Design](DESIGN.md#the-dashboard).

## What It Will Not Do

- Hide a value from the agent once it is in the container.
- Install plugins for you.
- Ship a secrets provider whose licence does not allow it. That is why there
  is no Bitwarden provider: see
  [Secrets](secrets.md#bitwarden-is-not-supported).
