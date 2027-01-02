# A Covered Repository File

Kiro reads `.kiro/settings/mcp.json` and Antigravity reads
`.agents/mcp_config.json` in the working directory, and neither has an option
to ignore it. When `mcp` is set and the repository has that file, ccodolo
mounts an empty server list over it, read only. Only the project's own list
counts: the repository's is not merged.

Without a guard, `git add -A` in the container would commit the empty list.
So when the working directory has a `.git`, ccodolo also sets a git clean
filter for that one path, with `GIT_CONFIG_*` variables in the container. The
filter prints the real file, so git records the real content, for a tracked
file and for an untracked one. The file's directory is mounted read only at
`/etc/ccodolo/covers/original/`, and not the file itself: a mount of one file
keeps the file it had at launch, and `git pull` on the host replaces the file.
The filter acts only in the covered working tree. In a linked worktree, a
submodule or another clone in the container, it passes its input through, so a
commit there records what you changed (tested with real git, including
commits from a subdirectory, `git commit -a` and `git -C`). The filter is `required`: if it
fails, the commit fails and does not record the empty list. If you already set
`GIT_CONFIG_COUNT` in `[environment]`, ccodolo adds its entries after yours. A
count that is not a number is an error. A secret or `passthrough_vars` entry
named `GIT_CONFIG_*` is an error while the cover is on.

**If the host replaces the file during a session, the cover is lost.** A `git
pull` or a branch switch on the host does this. The container then sees the
new file at the covered path, with its servers, until you launch again. This
cannot be prevented with a file mount. It was tested with a Linux bind
mount, not in a container. The launch notice says so.

Two small files, an empty list and a git attributes file, go in
`covers/<agent>/` in the project directory. ccodolo writes them just before
the launch. They never change, so they get no backup.

The launch stops, before the image build, when:

- The file, or a directory on the way to it, is a symbolic link. Git does not
  filter a symbolic link, and the mount would land on the file it points to.
- The path is not a regular file.
- The repository sets a git `filter` attribute for the path, in
  `.gitattributes` or `.git/info/attributes`: `filter=x`, `-filter` or a bare
  `filter`. Each would make git commit the empty list. The error names the
  path. ccodolo asks git on the host, leaving out your own global and system
  git config and attributes, since the container does not have them. The
  question runs no program the repository configures (`core.fsmonitor` is
  turned off on the command line: git 2.47.3 ran it for `git check-attr`), and
  it names the working directory in `safe.directory`, so a checkout that
  another user owns, such as a shared one, still launches. Git honours
  `safe.directory` on the command line from 2.35.2, where it was added.
  Untested with a real repository of another owner.
- The working directory has a `.git`, and git cannot run on the host.

A working directory without `.git` gets the cover only. Git in the container
sees a repository only when `.git` is inside the working directory, so a
working directory inside a bigger repository is treated as no repository.

What git does, with real git and the exact values ccodolo sets (the
read only mount is stood in for by directory permissions, not a container):

- **Commits** keep the original content. A commit made while the file is
  covered records what is in your working copy on the host.
- **`git status`** lists a tracked file as ` M` although its content is the
  same, because git compares sizes first. `git add <file>` clears it. This
  can show on the host too, after the session. `git diff` shows nothing.
- **`git stash`** and `git stash pop` leave the file alone.
- **Switching to a branch, or pulling a commit, that changes the file**
  fails. While `git status` lists the file as modified, git refuses with
  "Your local changes ... would be overwritten". After `git add` clears the
  status line, git moves the branch, prints `unable to unlink old` and leaves
  the covered file as it was. A later commit then records your host's copy of
  the file, not the branch's.
  Some versions of git skip the refusal and do the second of these at once.
- If you change the file on the host during a session, the container sees
  the change through the directory mount, and a commit records it, also when
  the host replaces the file.

To recover from a half done switch, run on the host
`git checkout HEAD -- <file>`, then check `git status`.

The filter is set only while the mount is there. Otherwise real edits to the
file would be ignored.
