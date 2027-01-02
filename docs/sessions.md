# Sessions and Dashboard

Closing a terminal window should not kill an hour of agent work. So the
agent runs in tmux inside the container, and the dashboard gets you back to
it.

## Agent Sessions

The agent runs inside a tmux session in the container. ccodolo configures
tmux to stay out of the way: there is no status bar and no prefix key.

- **Ctrl+]** detaches. With Docker you get your host shell back, and the
  agent keeps working. With the Apple runtime, tmux detaches and the
  launch terminal prints a reminder; close the window.
- **Closing the terminal window** also leaves the session running.
- **Reattach** from `ccodolo dashboard`.
- **The session ends** when the agent exits, or when you stop it from the
  dashboard. The container is removed as before.

### Scrollback

Your terminal's own scrollback cannot see output inside
tmux. Scroll with the mouse wheel instead (this enters tmux copy mode;
press `q` to leave it). To select text with the terminal rather than tmux,
hold Shift while dragging in most terminals. Copying from tmux reaches your
clipboard through OSC 52 where the terminal supports it.

To run the agent directly instead, set the top level key `tmux = false`.
This brings back the old behaviour: closing the window ends the session.
You do not need to rebuild. The first launch after upgrading rebuilds every
project's image once, to add tmux.

## Dashboard

```bash
ccodolo dashboard
```

The dashboard lists every ccodolo session from every installed backend
(Docker, and the Apple runtime where it is available). Each row shows:

- project
- agent
- runtime
- uptime
- CPU (100% is one core)
- memory (used, limit, and percent)
- network and block I/O
- process count
- host working directory

Stats refresh every second. With container CLI versions whose `container stats`
call itself takes 2 seconds, Apple runtime stats refresh every 2 seconds.

| Key | Action |
|-----|--------|
| `enter` / `a` | Attach to the agent. **Ctrl+]** returns to the dashboard; the agent keeps running. |
| `s` | Open a new shell in the container. Ctrl+] returns, and the shell keeps running. |
| `S` | List the open shells and reattach one. |
| `b` | Run a command in the background. |
| `t` | List background commands: view output (`enter`), attach (`a`), dismiss finished ones (`d`). |
| `r` | Review the agent's scrollback. `/` searches, `n`/`N` step through matches. |
| `[` / `]` | With `[network]` on: choose an older or newer one of the refusals shown under the table. |
| `A` | With `[network]` on: allow the host of the chosen refusal, after a confirmation. It runs `ccodolo net allow`. |
| `x` | Stop the session, or every marked session, after a confirmation. |
| `space` | Mark a session. |
| `c` | Remove stopped ccodolo containers. |
| `o` / `O` | Change the sort column (session, uptime, CPU, memory) / reverse the order. |
| `/` | Filter by project, agent, or path. |
| `?` | Help. |
| `q` | Quit. Sessions keep running. |

Background commands run in the container's working directory. Their output
is also written to
`~/.ccodolo/projects/<project>/common/.ccodolo/tasks/<task>.log` on the host,
so it is still there after the container exits.

The dashboard keeps its load on the host low:

- Docker uses one `docker stats` stream and one `docker events` stream,
  instead of starting a new process every second.
- The Apple runtime has no event or stats stream, so it runs one
  `container ls` and one `container stats` per second.
- Each container's tmux sessions are read when you select it.
- Both streams pause while you are attached.

### Network

A session with `[network]` on has a few more lines under the table. They show how many requests its proxy
refused, how many of those were a likely leak of a secret, and the last five refusals, newest last. The
file is read when you select the session and every five seconds while it stays selected, and not for
the other sessions:

```text
Network: 3 refused, 1 likely leak   proxy running
  12:03:41  GET docs.example.com:443/x  refused  not_allowed
> 12:04:02  GET api.other.com:443  refused  not_allowed  x4 more
  12:04:09  LEAK POST evil.example.com:443  refused  secret_leak  (GH_TOKEN)
  [ ] choose a refusal · A allow its host (a likely leak has no key that allows it)
```

- `[` and `]` move the `>` to an older or a newer refusal.
- `A` asks, then runs `ccodolo net allow` for its host and every running session of the project: see
  [Changing the Rules While a Session Runs](network.md#changing-the-rules-while-a-session-runs). It is the
  same command, so the same refusals apply, and its answer is shown at the bottom.
- A likely leak is in red, and no key allows it. It is a secret that went where it does not belong, and
  allowing the host would not fix that.
- Only a refusal that allowing the host would let through can be allowed. A host in `deny`, a port, an
  address, a Git repository and the like are told so.
- If the proxy of the session has stopped, the lines say so: the session has no web access, and a new
  session is needed. The dashboard reads the proxy's state with the log, for the selected session only.
- When the log reaches 50 MB it says so. Requests are decided as before.

The keys `enter` and `a` still attach to the agent. `A` is a capital. A session started before this view
existed, and a session on Apple's runtime (which has no `[network]` yet), has no lines.

### Limits

- Review shows tmux's history: the last 50,000 lines. Agents that draw a
  full screen interface, such as OpenCode, leave no history behind, so
  review shows only their current screen.
- Sessions with `tmux = false`, and containers started before this
  version, show stats and can be stopped. `s` opens a plain shell in them;
  type `exit` to return. Attach, background commands, and review need tmux.
