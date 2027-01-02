# Windows

`ccodolo.exe` is a native Windows binary that drives Docker Desktop. The
image it builds and runs is the same Linux image as on macOS and Linux.

Some of its limits come from Docker Desktop, and ccodolo cannot fix them.
They are listed below.

## Setup

- Docker Desktop with the Hyper-V backend (Windows Pro, Enterprise or
  Education; the installer needs admin rights and adds users to the
  `docker-users` group) or the WSL2 backend.
- Under Settings → Resources → File sharing, both the project working
  directory and `%USERPROFILE%\.ccodolo` must be shareable. If either is
  not, `docker run` fails with a "mounts denied" error from Docker, not
  from ccodolo. Hardened Docker Desktop can lock this list by policy, in
  which case an administrator has to add the directories.
- Run ccodolo from Windows Terminal, PowerShell or `cmd.exe`. Git Bash and
  other MinTTY terminals do not give `docker run -it` a console, so the
  prompts and the agent TUI do not work. ccodolo prints a warning when it
  detects one; prefix the command with `winpty` or switch terminals.
- Windows Terminal sets neither `TERM` nor `COLORTERM`. ccodolo forwards
  `TERM=xterm-256color` and `COLORTERM=truecolor` when it detects Windows
  Terminal (`WT_SESSION`); set either in `[environment]` to override.

## Limitations

- SSH and GPG keys cannot be bind mounted. Docker Desktop shares Windows
  files as mode 0777 and documents this as not configurable, so OpenSSH
  rejects any mounted private key and GnuPG rejects its home directory.
  ccodolo warns when a `[[volumes]]` entry mounts `.ssh` or `.gnupg`, or
  anything inside either, from whichever side of the mount names it. SSH agent
  forwarding from Docker Desktop is only available on macOS and Linux.
- For git over SSH, do not mount a key. Turn on [`[git]`](git-keys.md): the key
  stays in a gateway container and is never mounted, so the file modes do not
  matter, and the agent can fetch, push and sign. This is new and has not been
  run on Windows. HTTPS remotes with a credential helper or a token still work.
  On Windows ccodolo stays alive until the container ends, so it also stops the
  gateway and removes the session network then. If ccodolo is killed, for example
  by closing the console window, the gateway stops by itself when the agent's
  container ends.
- Files shared from Windows may not be owned by the container user. The
  image sets git's `safe.directory` to `*` system wide (on every platform)
  so git does not refuse them with "dubious ownership".
- Bind mounts cross a userspace file sharing layer (gRPC-FUSE). Whole tree
  operations such as `git status`, searches and package installs are slower
  than on Linux. There is no fix on the ccodolo side.
- Release binaries are not code signed. SmartScreen may warn on first run;
  verify the download against `checksums.txt` on the release page.
