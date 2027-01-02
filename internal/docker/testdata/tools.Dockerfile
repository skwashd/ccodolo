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

RUN echo root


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

# Tool: nodejs (26-slim)

COPY --from=docker.io/library/node:26-slim /usr/local/bin/node /usr/local/bin/node

COPY --from=docker.io/library/node:26-slim /usr/local/lib/node_modules /usr/local/lib/node_modules

RUN ln -sf /usr/local/lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
  && ln -sf /usr/local/lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx



# Tool: python (3.15-slim)

COPY --from=docker.io/library/python:3.15-slim /usr/local/lib/python3.15 /usr/local/lib/python3.15

COPY --from=docker.io/library/python:3.15-slim /usr/local/lib/libpython3.15.so* /usr/local/lib/

COPY --from=docker.io/library/python:3.15-slim /usr/local/bin/python3* /usr/local/bin/

COPY --from=docker.io/library/python:3.15-slim /usr/local/bin/pip* /usr/local/bin/

RUN ln -sf /usr/local/bin/python3 /usr/local/bin/python && ldconfig



# Tool: uv (0.14.0-trixie)

COPY --from=ghcr.io/astral-sh/uv:0.14.0-trixie /usr/local/bin/uv /usr/local/bin/uvx /usr/local/bin/




# ── Custom build steps ───────────────────────────────

RUN echo custom


# ── Startup runner & hooks ───────────────────────────
# git hygiene runs with inherited stdout/stderr — its output is benign and
# should be visible at launch. Tool hooks stay redirected to the log file
# because they may echo secrets.
COPY --chmod=0755 scripts/git-hygiene.sh scripts/session.sh /etc/ccodolo/
COPY --chmod=0644 scripts/tmux.conf /etc/ccodolo/tmux.conf
RUN printf '%s\n' \
    '#!/bin/sh' \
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


# ── npm config & agent installation ─────────────────
USER coder

# npm global config
RUN printf 'prefix=/home/coder/.local/\ncache=/home/coder/.npm\nglobal=true\n' > ~/.npmrc

RUN npm install -g opencode-ai@v1.19.6 && node "$(npm root -g)/opencode-ai/postinstall.mjs" && "$(npm root -g)/opencode-ai/bin/opencode.exe" --version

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

ENV PATH="/home/coder/.local/bin:$PATH"


USER coder
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/ccodolo-startup","opencode","--yolo"]
