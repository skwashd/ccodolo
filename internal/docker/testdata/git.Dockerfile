# ── Build stage ──────────────────────────────────────
FROM docker.io/library/debian:trixie-slim AS base

ARG CCODOLO_AGENT

ENV DEBIAN_FRONTEND=noninteractive

RUN apt update && apt upgrade -y \
  && apt install -y --no-install-recommends \
    adduser \
    ca-certificates \
    curl \
    fzf \
    git \
    gpg \
    jq \
    libatomic1 \
    less \
    locales \
    man \
    openssh-client \
    procps \
    sudo \
    tmux \
    unzip \
    vim \
    xxd \
    xz-utils \
    zsh \
  && apt-get clean && rm -rf /var/lib/apt/lists/* \
  && sed -i -e 's/# en_US.UTF-8 UTF-8/en_US.UTF-8 UTF-8/' /etc/locale.gen \
  && echo 'LANG="en_US.UTF-8"' > /etc/default/locale \
  && dpkg-reconfigure locales \
  && update-locale LANG=en_US.UTF-8 \
  && adduser coder --shell /bin/zsh --disabled-password \
  && mkdir -p /workspace /home/coder/.local/bin /home/coder/.local/share /commandhistory \
  && touch /commandhistory/.bash_history /commandhistory/.zsh_history \
  && chown -R coder:coder /workspace /home/coder /commandhistory
# ~/.local/share must exist and belong to coder: a bind mount below it (OpenCode's
# data directory) would otherwise make Docker create the parents as root.

# Bind-mounted files can arrive owned by a uid other than coder's — on
# Docker Desktop for Windows in particular — and git then refuses to touch
# the repository ("dubious ownership"). Inside a throwaway sandbox the check
# buys nothing, and without this both the agent's git calls and the startup
# worktree hygiene (which exits quietly when git rev-parse fails) break.
RUN git config --system --add safe.directory '*'

# Terminal types Debian's ncurses lacks (Ghostty's xterm-ghostty). TERM is
# forwarded from the host, and tmux refuses to start or attach for a terminal
# it has no entry for.
COPY terminfo/ /tmp/ccodolo-terminfo/
RUN for f in /tmp/ccodolo-terminfo/*.terminfo; do tic -x -o /usr/share/terminfo "$f"; done \
  && rm -rf /tmp/ccodolo-terminfo

# ── Root setup steps ─────────────────────────────────


USER coder
WORKDIR /workspace

COPY dotfiles/.bashrc dotfiles/.inputrc dotfiles/.zshrc.local /home/coder/

# oh-my-zsh with the default powerlevel10k theme
ARG ZSH_IN_DOCKER_VERSION=1.2.1
RUN sh -c "$(curl -fsSL https://github.com/deluan/zsh-in-docker/releases/download/v${ZSH_IN_DOCKER_VERSION}/zsh-in-docker.sh)" -- \
    -p git -p fzf -x \
    && sed -i '/export TERM=xterm/d' "$HOME/.zshrc" \
    && printf '\n[ -f "$HOME/.zshrc.local" ] && source "$HOME/.zshrc.local"\n' >> "$HOME/.zshrc"

# ── Bundled dev tools ────────────────────────────────
USER root

# Tool: nodejs (0.0.1-slim)

COPY --from=registry.invalid/node:0.0.1-slim /usr/local/bin/node /usr/local/bin/node



# Tool: exampletool (0.0.2)

RUN echo install exampletool 0.0.2




# ── Custom build steps ───────────────────────────────


# ── Startup runner & hooks ───────────────────────────
# git hygiene runs with inherited stdout/stderr — its output is benign and
# should be visible at launch. Tool hooks stay redirected to the log file
# because they may echo secrets.
COPY --chmod=0755 scripts/git-hygiene.sh scripts/session.sh /etc/ccodolo/
COPY --chmod=0644 scripts/tmux.conf /etc/ccodolo/tmux.conf
COPY --chmod=0755 ccodolo-sidecar/ccodolo-agent /usr/local/bin/ccodolo-agent
# git runs this as gpg.ssh.program. The helper tells itself apart by its name.
RUN ln -s ccodolo-agent /usr/local/bin/ccodolo-ssh-sign
# Send every SSH connection to the git gateway, and trust the session's host
# key for every host. A user's own ssh config can still override this, and
# docs/git-keys.md says what that means.
RUN mkdir -p /etc/ssh/ssh_config.d \
 && printf '%s\n' \
    'Host *' \
    '  ProxyCommand /usr/local/bin/ccodolo-agent connect %h %p' \
    '  HostKeyAlias ccodolo-gateway' \
    '  KnownHostsCommand /usr/local/bin/ccodolo-agent known-hosts' \
    '  UserKnownHostsFile /dev/null' \
    '  GlobalKnownHostsFile /dev/null' \
    '  StrictHostKeyChecking yes' \
    '  IdentityFile none' \
    '  IdentityAgent none' \
    '  ControlMaster no' \
    '  LogLevel ERROR' \
    > /etc/ssh/ssh_config.d/00-ccodolo.conf \
 && chmod 0644 /etc/ssh/ssh_config.d/00-ccodolo.conf
RUN printf '%s\n' \
    '#!/bin/sh' \
    '# Hold the lifeline to each sidecar, before anything uses the network.' \
    'if [ -n "${CCODOLO_LIFELINE:-}" ] && [ -z "${CCODOLO_HELD:-}" ]; then' \
    '    export CCODOLO_HELD=1' \
    '    exec ccodolo-agent hold $CCODOLO_LIFELINE -- "$0" "$@"' \
    'fi' \
    '# ccodolo startup runner: git hygiene, tool hooks, then the agent session.' \
    'sh /etc/ccodolo/git-hygiene.sh || echo "Warning: git worktree hygiene failed" >&2' \
    'CCODOLO_HOOK_LOG=/tmp/ccodolo-startup.log' \
    'for hook in /etc/ccodolo/startup.d/*.sh; do' \
    '    [ -f "$hook" ] || continue' \
    '    if ! sh "$hook" >>"$CCODOLO_HOOK_LOG" 2>&1; then' \
    '        echo "Warning: startup hook $(basename "$hook") failed; see $CCODOLO_HOOK_LOG" >&2' \
    '    fi' \
    'done' \
    'exec sh /etc/ccodolo/session.sh "$@"' \
    > /usr/local/bin/ccodolo-startup \
 && chmod 0755 /usr/local/bin/ccodolo-startup

# Startup hook: exampletool (0.0.2)
RUN mkdir -p /etc/ccodolo/startup.d \
 && printf '%s\n' \
    '# ccodolo startup hook: exampletool' \
    'for __v in EXAMPLE_TOKEN; do' \
    '    eval "__val=\${$__v:-}"' \
    '    [ -n "$__val" ] || { echo "skipping exampletool hook: $__v not set"; exit 0; }' \
    'done' \
    'printf '\''%s\n'\'' "$EXAMPLE_TOKEN" | exampletool login' \
    > /etc/ccodolo/startup.d/01-exampletool.sh \
 && chmod 0755 /etc/ccodolo/startup.d/01-exampletool.sh


# ── npm config & agent installation ─────────────────
USER coder

# npm global config
RUN printf 'prefix=/home/coder/.local/\ncache=/home/coder/.npm\nglobal=true\n' > ~/.npmrc

RUN npm install -g example-agent@0.0.1

# ── Squash into single layer ─────────────────────────
FROM scratch
COPY --from=base / /

ENV SHELL=/bin/zsh
ENV EDITOR=vim
ENV VISUAL=vim
ENV HISTFILE=/commandhistory/.zsh_history
ENV HISTSIZE=100000
ENV SAVEHIST=100000
ENV LANG=en_US.UTF-8
ENV LANGUAGE=en_US:en

ENV EXAMPLE_TOOL_HOME="/opt/exampletool"

ENV PATH="/usr/local/node/bin:/home/coder/.local/bin:$PATH"

ENV EXAMPLE_FLAG=1

ENV EXAMPLE_HOME=/home/coder/.example


USER coder
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/ccodolo-startup","example-agent","--yes"]
