# What the Agent Can Leave Behind

The container ends. The files it wrote in your working directory stay, and
some of them are programs that something else runs later: git on your host,
your editor, your CI service. An agent that was fed a bad instruction can use
those to get out of the sandbox after the session is over.

ccodolo blocks the two that are easy to hit. The rest you have to watch.

## What ccodolo Protects

When the working directory has a `.git`, ccodolo mounts these read only:

- `.git/hooks`: git runs these on commit, checkout, push and more.
- `.git/config`: some keys here, such as `core.fsmonitor`, name a command that
  a plain `git status` runs.
- `.git/config.worktree`, when it exists. A sparse checkout has one.
- `.git` itself, when it is a file. A linked worktree and a submodule have
  one.

It also mounts the `.git` directory on itself, still writable, so the agent
cannot rename it and put another in its place.

If the repository has no `.git/hooks`, ccodolo creates the empty directory. If
one of these is a symbolic link, or `.git/commondir` exists in a main
repository, the launch stops and says why.

Tested with Docker on Linux and real git. The mounts are the same on Docker
Desktop, OrbStack, Colima and the Apple runtime, but untested there.

## What Changes for the Agent

Commits, branches, merges, rebases, fetches, pushes and worktrees work. A
command that writes to `.git/config` does not:

| Command | What happens |
|---------|--------------|
| `git push -u origin feature` | The push works. The upstream is not saved, so a later plain `git push` fails. Use `git push origin feature`. |
| `git switch feature` for a remote branch | The branch is created and checked out. The upstream is not saved. |
| `git branch -D feature` | The branch is deleted, with a warning. |
| `git remote add`, `git config user.name` | Fails. Run it on the host before you launch. |
| `git init` in the same directory | Fails. |
| Installing hooks, for example with pre-commit or Lefthook | Fails. Install them on the host. |

Git prints `could not write config file .git/config: Device or resource busy`
each time, even when the rest of the command worked.

To turn the protection off for a project:

```toml
protect_git = false
```

## What It Does Not Cover

This stops the obvious routes. It is not a wall. The agent can still write the
rest of `.git` and the whole working tree, and git trusts more than two files.
Each of these ran a command on the host in a test, with the protection on:

- **`.git/commondir`.** Git writes this file only for linked worktrees. In a
  main repository it makes git read its config from another directory. ccodolo
  cannot block a file that does not exist, but the next launch stops if it
  finds one.
- **A repository inside your repository.** If the agent creates one and adds
  it to the index, `git status` and `git diff` in the parent run the nested
  repository's `core.fsmonitor`. Entering the directory and running git there
  does too. Many shell prompts run git for you.
- **Linked worktrees**, such as those under `.worktrees/`. The agent can point
  their `.git` file somewhere else.
- **Hooks in the working tree.** If `core.hooksPath` names a directory in the
  repository, as Husky does, the agent can edit those hooks. ccodolo prints a
  note at launch when it finds this.

There are four more gaps:

- **A hook that is a symbolic link.** If a file in `.git/hooks` links to a file
  in the repository, the agent can edit that file. ccodolo prints a note at
  launch that names each such hook. It reads the link itself, and does not
  follow a chain of links. The note has unit tests only.
- **Hook managers.** pre-commit, Lefthook and tools like them install an
  ordinary hook that reads its config from the working tree, for example
  `.pre-commit-config.yaml` or `lefthook.yml`. The agent can edit that config.
  ccodolo does not look for these tools and prints no note. If you use one,
  read the changes to its config, and to the scripts it names, before you
  commit on the host.
- **No repository yet.** If the working directory has no `.git`, the agent can
  create one with any config it likes.
- **A change on the host during a session.** On Linux, a host command that
  rewrites `.git/config`, for example `git remote add` or `git push -u`,
  removes the protection from that file until the next launch. Make such
  changes between sessions.

This setting on the host stops `git status` and `git diff` from entering
nested repositories. You then no longer see uncommitted changes in your
submodules from the parent:

```bash
git config --global diff.ignoreSubmodules dirty
```

If you do not trust what the agent was working on, do not run git on the host
in that directory. Push from the container, and fetch into another clone.

## CI Pipelines

The agent can edit your pipeline files, on purpose. Fixing CI is ordinary
work, and ccodolo does not know which forge you use or where it keeps its
pipelines.

A pipeline runs with whatever your forge gives it: deploy keys, cloud roles,
package tokens. So a changed pipeline can reach things that the container
never could. If the agent has a token that can push, the pipeline can run
before you have read it.

- Read every change to pipeline files, and to the scripts they call, before
  it is pushed. `.github/`, `.gitlab-ci.yml`, `.circleci/`,
  `bitbucket-pipelines.yml`, `Jenkinsfile` and `buildspec.yml` are the usual
  places.
- Give the agent a token that cannot change pipelines, if your forge has one.
  A GitHub token without the workflow permission cannot push a change to
  `.github/workflows/`.
- Protect your main branch, and require a review for pipeline files.
- Keep deploy credentials behind an approval step or a protected environment,
  so a pipeline on a branch cannot use them.

## Editor and Project Files

Your editor and your shell also run things they find in the working
directory. The agent can edit all of these:

- `.vscode/tasks.json` can hold a task that runs when the folder opens.
  `.vscode/settings.json` can name the programs that extensions start.
- `.idea/` holds run configurations.
- `.devcontainer/` holds commands that run on your host before the container
  starts (`initializeCommand`).
- `.envrc` and `mise.toml` run or set things when you enter the directory.
- `package.json` scripts, a `Makefile` and a `conftest.py` run when you
  install, build or test on the host.

What helps:

- Leave your editor's workspace trust feature on, and open an agent's work in
  restricted mode until you have read the changes.
- Build and test in the container, not on the host.
- Read the changes to these files first:

```bash
git diff -- .vscode .idea .devcontainer .envrc mise.toml package.json Makefile
git status --short --ignored
```

The second command matters. An ignored or untracked file is in no diff.
