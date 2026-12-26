# Git Worktrees

Only your working directory is mounted into the container, and the mount
path (`/workspace/<project>/<dirname>`) differs from the host path. That
has two consequences for `git worktree`:

- A worktree created as a **sibling** of the mounted directory (for example
  `git worktree add ../feature`) lives in the container's ephemeral
  filesystem and is **lost when the container exits**.
- Worktree links record absolute paths, so a worktree that works in the
  container looks broken on the host, and vice versa.

The supported convention is to create worktrees **inside** the repository,
under `.worktrees/`:

```bash
git worktree add .worktrees/feature -b feature
```

These live on the mount, so they survive container exits. At container
start, ccodolo runs a hygiene step that keeps `.worktrees/` and
`.claude/worktrees/` (where Claude Code's worktree isolation puts its
worktrees) out of `git status` via `.git/info/exclude`, repairs the worktree
links under both, and rewrites each worktree's `.git` file to a relative
path so git commands run *inside* a worktree also work on the host with no
extra steps.

The hygiene step runs **at container start**, so it covers worktrees that
already exist then. A worktree the agent creates *during* a session is
handled at the next container start, or immediately by running
`ccodolo repair-worktrees` on the host. (Repos with a separate git dir —
`git clone --separate-git-dir`, or a submodule checkout — skip the relative
rewrite and say so: the git dir is at no fixed offset from the worktrees,
and usually outside the mount altogether.)

If agents in your projects create worktrees themselves, add a line like
this to your repository's `CLAUDE.md` or `AGENTS.md`:

```
Create git worktrees under .worktrees/ (e.g. git worktree add .worktrees/<name>).
```

**Host side commands from the main repository** (`git worktree list`,
`remove`, `prune`) still see container paths until you repair them:

```bash
ccodolo repair-worktrees
```

Run it from anywhere in the repository (or point `--workdir` at one). It
covers both convention directories, skips anything under them that is not a
linked worktree, and restores the relative `.git` pointer that
`git worktree repair` on its own replaces with a host absolute path.

Do **not** run `git worktree prune` on the host before repairing — git
would treat the worktrees that hold container paths as missing and discard their
metadata. Files under `.worktrees/` are never deleted by any of this.

**Be careful with git in a worktree the agent used.** ccodolo protects the main
repository's config and hooks, but the agent can change where a worktree's
`.git` file points: see [What the Agent Can Leave Behind](git-safety.md).
