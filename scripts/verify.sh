#!/usr/bin/env bash
# Self-verification for CCoDoLo. See AGENTS.md ("scripts/verify.sh").
#
#   scripts/verify.sh quick      vet, tests and lint with and without secrets_1password, Windows build
#   scripts/verify.sh agents     real pinned agents against dummy MCP servers (no Docker, no credentials)
#                                --allow-not-run=NAME[,NAME...] makes every other NOT RUN a FAIL (for CI)
#   scripts/verify.sh container  build an image and run basic checks inside it, with and without a sidecar section,
#                                and a git session against an sshd container (needs Docker; CCODOLO_VERIFY_SLOW=1 adds the pause check)
#
# Every check prints PASS, FAIL or NOT RUN with a reason. The exit status is
# non-zero if any check FAILs. NOT RUN is never counted as a pass.
#
# Environment:
#   CCODOLO_VERIFY_AGENTS_DIR  where the agents are installed (default ~/.cache/ccodolo-verify/agents)
#   CCODOLO_VERIFY_WORK        scratch directory for agent runs (default ~/.cache/ccodolo-verify/work;
#                              keep it outside the system temp directory, Codex warns about that)
#   CCODOLO_VERIFY_ONLY        comma-separated agents to run in the agents mode, e.g. claude,codex
set -u

# With --allow-not-run, a NOT RUN whose name is not in the list is a FAIL.
# A listed NAME also covers every NAME/... below it.
strict=0
allowed=""

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/ccodolo-verify
LOG=$(mktemp)
trap 'rm -f "$LOG"' EXIT

fails=0
notrun=0
passes=0

pass()    { printf 'PASS    %s\n' "$1"; passes=$((passes + 1)); }
fail()    { printf 'FAIL    %s%s\n' "$1" "${2:+ - $2}"; fails=$((fails + 1)); }
not_run() {
  if [ "$strict" -eq 1 ] && ! is_allowed "$1"; then
    fail "$1" "NOT RUN is not allowed here: $2"
    return
  fi
  printf 'NOT RUN %s - %s\n' "$1" "$2"
  notrun=$((notrun + 1))
}

is_allowed() {
  local a
  for a in ${allowed//,/ }; do
    [ "$1" = "$a" ] && return 0
    case "$1" in "$a"/*) return 0 ;; esac
  done
  return 1
}

# check NAME CMD...: run CMD, PASS on success, FAIL (with the tail of its output) otherwise.
check() {
  local name=$1
  shift
  if "$@" >"$LOG" 2>&1; then
    pass "$name"
  else
    fail "$name" "exit $?"
    tail -n 20 "$LOG" | sed 's/^/        /'
  fi
}

# limit SECONDS CMD...: run CMD with a time limit. macOS has no timeout command
# (Homebrew's coreutils adds gtimeout); without one, CMD runs with no limit.
limit() {
  if command -v timeout >/dev/null 2>&1; then
    timeout "$@"
  elif command -v gtimeout >/dev/null 2>&1; then
    gtimeout "$@"
  else
    shift
    "$@"
  fi
}

summary() {
  printf '\n%d passed, %d failed, %d not run\n' "$passes" "$fails" "$notrun"
  [ "$fails" -eq 0 ]
}

mode_quick() {
  cd "$ROOT" || exit 2
  local tags
  for tags in "" "secrets_1password"; do
    local label=${tags:-default}
    local tagflag=()
    [ -n "$tags" ] && tagflag=(-tags="$tags")
    check "quick/go vet ($label)" go vet ${tagflag[@]+"${tagflag[@]}"} ./...
    check "quick/go test ($label)" go test ${tagflag[@]+"${tagflag[@]}"} ./...
    if command -v golangci-lint >/dev/null 2>&1; then
      local lintflag=()
      [ -n "$tags" ] && lintflag=(--build-tags="$tags")
      check "quick/golangci-lint ($label)" golangci-lint run ${lintflag[@]+"${lintflag[@]}"} ./...
    else
      not_run "quick/golangci-lint ($label)" "golangci-lint is not installed"
    fi
  done
  check "quick/windows build" env GOOS=windows go build -o /dev/null ./...
}

# pin PACKAGE: the version agent.go installs, without the leading v.
pin() {
  grep -oE "npm install -g ${1//\//\\/}@v?[0-9][^ ]*" "$ROOT/internal/agent/agent.go" | head -n1 | sed -E 's/.*@v?//'
}

# installed PACKAGE DIR: the installed version, or nothing.
installed() {
  node -p "require('$2/node_modules/$1/package.json').version" 2>/dev/null
}

mode_agents() {
  if ! command -v node >/dev/null 2>&1 || ! command -v npm >/dev/null 2>&1; then
    not_run "agents" "node and npm are needed to install and run the agents"
    return
  fi
  local dir=${CCODOLO_VERIFY_AGENTS_DIR:-$CACHE/agents}
  local work=${CCODOLO_VERIFY_WORK:-$CACHE/work}
  local pkgs=(@anthropic-ai/claude-code @openai/codex @github/copilot opencode-ai)
  local want=()
  local p v
  for p in "${pkgs[@]}"; do
    v=$(pin "$p")
    if [ -z "$v" ]; then
      fail "agents/pins" "no pinned version of $p in internal/agent/agent.go"
      return
    fi
    if [ "$(installed "$p" "$dir")" != "$v" ]; then
      want+=("$p@$v")
    fi
  done

  if [ ${#want[@]} -gt 0 ]; then
    mkdir -p "$dir"
    [ -f "$dir/package.json" ] || echo '{"private":true}' >"$dir/package.json"
    # The user's npm config may set global=true, which would install into their
    # home directory. Force a project install under $dir.
    if ! npm install --global=false --location=project --prefix "$dir" "${want[@]}" >"$LOG" 2>&1; then
      fail "agents/install" "npm install of ${want[*]} failed"
      tail -n 20 "$LOG" | sed 's/^/        /'
      return
    fi
    # Same post-install steps as the Dockerfile; npm may skip install scripts.
    local m="$dir/node_modules"
    [ -f "$m/@anthropic-ai/claude-code/install.cjs" ] && node "$m/@anthropic-ai/claude-code/install.cjs" >>"$LOG" 2>&1
    [ -f "$m/opencode-ai/postinstall.mjs" ] && node "$m/opencode-ai/postinstall.mjs" >>"$LOG" 2>&1
    pass "agents/install (${want[*]})"
  else
    pass "agents/install (pinned versions already in $dir)"
  fi

  local bin
  for bin in claude codex copilot opencode; do
    if ! "$dir/node_modules/.bin/$bin" --version >"$LOG" 2>&1; then
      fail "agents/$bin runs" "--version failed"
      tail -n 5 "$LOG" | sed 's/^/        /'
      return
    fi
  done

  mkdir -p "$work"
  # The helper runs the real extensions.Plan and Apply for the agents.
  local planbin=""
  if command -v go >/dev/null 2>&1 && (cd "$ROOT" && go build -o "$work/ccodolo-plan" ./scripts/verify/plan) >"$LOG" 2>&1; then
    planbin="$work/ccodolo-plan"
  else
    tail -n 10 "$LOG" | sed 's/^/        /'
  fi
  local out status=0
  out=$(node "$ROOT/scripts/verify/agents.js" "$dir/node_modules/.bin" "$work" "$planbin") || status=$?
  printf '%s\n' "$out"
  # Fold the helper's results into the totals. In strict mode a NOT RUN that
  # is not allowed counts as a FAIL.
  passes=$((passes + $(printf '%s\n' "$out" | grep -c '^PASS')))
  fails=$((fails + $(printf '%s\n' "$out" | grep -c '^FAIL')))
  local line name
  while IFS= read -r line; do
    name=${line#NOT RUN }
    name=${name%% *}
    if [ "$strict" -eq 1 ] && ! is_allowed "$name"; then
      printf 'FAIL    %s - NOT RUN is not allowed here: %s\n' "$name" "${line#*" - "}"
      fails=$((fails + 1))
    else
      notrun=$((notrun + 1))
    fi
  done < <(printf '%s\n' "$out" | grep '^NOT RUN ')
  if [ "$status" -ne 0 ] && ! printf '%s\n' "$out" | grep -q '^FAIL'; then
    fail "agents/helper" "scripts/verify/agents.js exited $status without a result"
  fi
  not_run "agents/kiro" "Kiro is not pinned and needs a login: its mcp.json and the cover were checked against its docs and by the git tests, not against the agent. Steps: sign in, set mcp = [] in a project, put a server in the repository's .kiro/settings/mcp.json and in ~/.kiro/settings/mcp.json, run kiro-cli mcp list and /mcp in the session"
  not_run "agents/kiro/git-vars" "Kiro is not pinned and needs a login. Whether its commands get GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0 and CCODOLO_GIT_GATEWAY was not checked. Steps: sign in, then in a shell with GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=a.b GIT_CONFIG_VALUE_0=c CCODOLO_GIT_GATEWAY=x set, start kiro-cli, ask it to run 'git config --get a.b; env | grep -E \"^(GIT_CONFIG_|CCODOLO_GIT_)\"', and expect c and all four names"
  not_run "agents/antigravity" "Antigravity is not pinned and needs a login: its mcp_config.json was checked with 'antigravity mcp list' (no login), but not the cover, which needs a session. Steps: sign in, set mcp = [] in a project, put a server in the repository's .agents/mcp_config.json, run /mcp in the session"
  not_run "agents/antigravity/git-vars" "Antigravity is not pinned and needs a login. Whether its commands get GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0 and CCODOLO_GIT_GATEWAY was not checked. Steps: sign in, then in a shell with GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=a.b GIT_CONFIG_VALUE_0=c CCODOLO_GIT_GATEWAY=x set, start antigravity, ask it to run 'git config --get a.b; env | grep -E \"^(GIT_CONFIG_|CCODOLO_GIT_)\"', and expect c and all four names"
}

# gateway_image_checks: the development gateway image has the interface label,
# runs as a user that is not root, starts and stops when it is given no
# settings, still exports ccodolo-agent the way a launch asks, and has the
# socket directory.
gateway_image_checks() {
  local img=ccodolo-git-gateway:dev
  check "container/gateway image has the interface label" \
    bash -c "test \"\$(docker image inspect -f '{{index .Config.Labels \"ccodolo.interface\"}}' $img)\" = 1"
  check "container/gateway image runs as a user that is not root" \
    bash -c "u=\$(docker image inspect -f '{{.Config.User}}' $img); [ -n \"\$u\" ] && [ \"\${u%%:*}\" != root ] && [ \"\${u%%:*}\" != 0 ]"
  if limit 30 docker run --rm "$img" -load-wait 1s >"$LOG" 2>&1; then
    fail "container/gateway serve stops when it gets no settings" "it exited 0"
  elif grep -q 'no settings arrived' "$LOG"; then
    pass "container/gateway serve stops when it gets no settings"
  else
    fail "container/gateway serve stops when it gets no settings" "unexpected output"
    tail -n 10 "$LOG" | sed 's/^/        /'
  fi
  check "container/gateway image exports ccodolo-agent as a launch asks" \
    bash -c "docker run --rm --cap-drop ALL --pull never --network none --security-opt no-new-privileges --read-only --entrypoint /ccodolo-agent $img export | head -c 4 | grep -q ELF"
}

# sidecar_checks TMP: an image built with [git] on holds ccodolo-agent, the
# lifeline holds a connection, session.sh is still PID 1, and docker stop is
# still fast. It builds the development sidecar image first, which a
# development build of ccodolo uses and never pulls.
sidecar_checks() {
  local tmp=$1
  if ! "$ROOT/scripts/build-sidecars.sh" docker >"$LOG" 2>&1; then
    fail "container/sidecar images build" "scripts/build-sidecars.sh failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "container/sidecar images build"
  gateway_image_checks

  # A project with [git] on. The key is never read: --build-only builds only.
  local home=$tmp/sidecar-home project=verify-sidecar
  mkdir -p "$home"
  if ! DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$home" "$tmp/ccodolo" --project "$project" --create-new --agent opencode --tools nodejs --build-only >"$LOG" 2>&1; then
    fail "container/sidecar image build" "creating the project failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  printf '\n[git]\nkey = "~/.ssh/id_ed25519"\nname = "Verify"\nemail = "verify@example.com"\n' >>"$home/.ccodolo/projects/$project/ccodolo.toml"
  local simage
  simage=$(DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$home" "$tmp/ccodolo" --project "$project" --build-only 2>"$LOG" | tail -n1)
  if [ -z "$simage" ]; then
    fail "container/sidecar image build" "ccodolo --build-only printed no image tag"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "container/image with a section on builds ($simage)"
  check "container/image with a section on holds ccodolo-agent, owned by root, mode 0755" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'test "$(stat -c "%U %a" /usr/local/bin/ccodolo-agent)" = "root 755" && ccodolo-agent version && grep -q CCODOLO_LIFELINE /usr/local/bin/ccodolo-startup'
  check "container/with no lifeline the image runs as before" limit 60 docker run --rm --entrypoint /usr/local/bin/ccodolo-startup "$simage" sh -c 'echo ok'
  git_image_checks "$simage"

  # The lifeline: a listener on the host stands in for a sidecar's port 7000.
  if ! go build -o "$tmp/lifeline" ./scripts/verify/lifeline >"$LOG" 2>&1; then
    fail "container/lifeline listener" "build failed"
    return
  fi
  local events=$tmp/lifeline-events portfile=$tmp/lifeline-port name=ccodolo-verify-lifeline-$$
  : >"$events"
  "$tmp/lifeline" "$events" >"$portfile" &
  local lpid=$! port="" i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    port=$(head -n1 "$portfile")
    [ -n "$port" ] && break
    sleep 0.2
  done
  if [ -z "$port" ]; then
    kill "$lpid" 2>/dev/null
    fail "container/lifeline listener" "it printed no port"
    return
  fi
  # A terminal is what makes session.sh start tmux, so -t. The agent is
  # sleep, because the real agent needs a login.
  if ! docker run -dt --name "$name" --add-host host.docker.internal:host-gateway \
    -e "CCODOLO_LIFELINE=host.docker.internal:$port" \
    --entrypoint /usr/local/bin/ccodolo-startup "$simage" sleep 300 >"$LOG" 2>&1; then
    kill "$lpid" 2>/dev/null
    fail "container/lifeline: start" "docker run failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  sleep 3
  if [ "$(grep -c '^open$' "$events")" -ge 1 ] && [ "$(grep -c '^closed$' "$events")" -eq 0 ]; then
    pass "container/lifeline: the connection is open while the session runs"
  else
    fail "container/lifeline: the connection is open while the session runs" "events: $(tr '\n' ' ' <"$events")"
  fi
  if docker exec "$name" sh -c 'tr "\0" " " </proc/1/cmdline' 2>"$LOG" | grep -q 'session\.sh'; then
    pass "container/session.sh is still PID 1 after the lifeline"
  else
    fail "container/session.sh is still PID 1 after the lifeline" "PID 1 is: $(docker exec "$name" sh -c 'tr "\0" " " </proc/1/cmdline' 2>&1)"
  fi
  local started ended
  started=$(date +%s)
  docker stop "$name" >"$LOG" 2>&1
  ended=$(date +%s)
  if [ $((ended - started)) -le 5 ]; then
    pass "container/docker stop is fast with the lifeline ($((ended - started))s)"
  else
    fail "container/docker stop is fast with the lifeline" "took $((ended - started))s, so SIGTERM did not reach the trap"
  fi
  sleep 1
  if [ "$(grep -c '^closed$' "$events")" -ge 1 ]; then
    pass "container/lifeline: the connection closes when the container ends"
  else
    fail "container/lifeline: the connection closes when the container ends" "events: $(tr '\n' ' ' <"$events")"
  fi
  docker rm -f "$name" >/dev/null 2>&1
  kill "$lpid" 2>/dev/null
  # The same program refuses to start the agent when an address does not answer.
  check "container/lifeline: an address with nothing on it stops the agent" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'out=$(ccodolo-agent hold --wait 2s 127.0.0.1:9 -- echo ran 2>&1); rc=$?; [ $rc -ne 0 ] && echo "$out"   git_session_checks "$tmp" "$simage"
| grep -q "cannot reach" && ! echo "$out" | grep -qx ran'
}

# git_image_checks IMAGE: what [git] adds to the project image: the SSH client,
# the config that sends every connection to the gateway, and a stock
# /etc/ssh/ssh_config that includes it. The last one is the check that the
# config is read at all, so it is made on the image and not taken from the
# Debian sources.
git_image_checks() {
  local simage=$1
  check "container/git image has openssh-client, and the SSH config owned by root, mode 0644" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'test -x /usr/bin/ssh && test "$(stat -c "%U %a" /etc/ssh/ssh_config.d/00-ccodolo.conf)" = "root 644" && grep -q "^  ProxyCommand /usr/local/bin/ccodolo-agent connect %h %p$" /etc/ssh/ssh_config.d/00-ccodolo.conf'
  check "container/git image: /etc/ssh/ssh_config includes ssh_config.d/*.conf" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    "grep -q '^Include /etc/ssh/ssh_config.d/\\*.conf' /etc/ssh/ssh_config"
  # ssh -G prints the options it would use for a host, without connecting.
  check "container/git image: OpenSSH reads our config (ProxyCommand, HostKeyAlias, KnownHostsCommand, StrictHostKeyChecking)" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'out=$(ssh -G forge.example.com) || exit 1
     # Some versions of OpenSSH print the ProxyCommand with %h and %p, and some with the host and port.
     for want in "proxycommand /usr/local/bin/ccodolo-agent connect (%h %p|forge.example.com 22)" "hostkeyalias ccodolo-gateway" "knownhostscommand /usr/local/bin/ccodolo-agent known-hosts.*" "stricthostkeychecking (true|yes)" "controlmaster (false|no)"; do
       echo "$out" | grep -Eqix "$want" && continue
       echo "ssh -G has no line: $want"
       echo "$out" | grep -Ei "^(proxycommand|hostkeyalias|knownhostscommand|stricthostkeychecking|controlmaster) "
       exit 1
     done'
  check "container/git image: ccodolo-ssh-sign is linked, and ssh with no gateway fails closed" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'test -L /usr/local/bin/ccodolo-ssh-sign && ! ssh -o BatchMode=yes -l git ccodolo-sign.invalid ccodolo-sign </dev/null 2>/dev/null'
}

# forge_image TMP: builds an sshd container to be the forge, with one bare
# repository to push to (owner/app) and one to fetch from (owner/lib), and
# prints the image name. Its host key is made in the image, so it is known
# before the gateway is told about it.
forge_image() {
  local dir=$1
  cat >"$dir/Dockerfile" <<'DOCKERFILE'
FROM docker.io/library/debian:trixie-slim
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends openssh-server git \
 && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash git && mkdir -p /run/sshd /home/git/.ssh && ssh-keygen -A \
 && printf 'PasswordAuthentication no\nPubkeyAuthentication yes\nAllowUsers git\n' > /etc/ssh/sshd_config.d/ccodolo-verify.conf
COPY authorized_keys /home/git/.ssh/authorized_keys
RUN chown -R git:git /home/git/.ssh && chmod 700 /home/git/.ssh && chmod 600 /home/git/.ssh/authorized_keys \
 && su git -c 'mkdir -p ~/owner && git init -q --bare -b main ~/owner/app.git && git init -q --bare -b main ~/owner/lib.git && git init -q --bare -b main ~/owner/other.git'
DOCKERFILE
  # A time limit and the full output: a build that stalls then fails, and the
  # log says at which step.
  limit 600 docker build --progress=plain -t ccodolo-verify-forge "$dir" >"$LOG" 2>&1
}

# git_session_checks TMP IMAGE: the session of a launch with [git] on, against
# an sshd container as the forge. gitsession starts the network and the gateway
# with the same code a launch uses, and the agent is the project image running
# sleep, because the real agent needs a login. The checks: a signed commit, a
# push, a refused push, a refused repository, the gateway's inspect output
# holding no secret, the gateway stopping when the agent is killed, and one
# session in the dashboard's listing.
git_session_checks() {
  local tmp=$1 simage=$2
  local dir=$tmp/gitsession-work forge=ccodolo-verify-forge-$$ agent=ccodolo-verify-agent-$$
  mkdir -p "$dir/forge"
  if ! go build -o "$tmp/gitsession" ./scripts/verify/gitsession >"$LOG" 2>&1; then
    fail "container/git session: build the test program" "go build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  "$tmp/gitsession" keygen "$dir" && cp "$dir/key.pub" "$dir/forge/authorized_keys"
  if ! forge_image "$dir/forge"; then
    fail "container/git session: build the forge image" "docker build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  local hostkey
  hostkey=$(docker run --rm --entrypoint cat ccodolo-verify-forge /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $1 " " $2}')
  if ! docker run -d --name "$forge" ccodolo-verify-forge /usr/sbin/sshd -D -e >"$LOG" 2>&1; then
    fail "container/git session: start the forge" "docker run failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  # shellcheck disable=SC2064
  trap "docker rm -f '$agent' '$forge' >/dev/null 2>&1; rm -rf '$tmp' '$LOG'" EXIT
  if ! "$tmp/gitsession" start -runtime docker -image ccodolo-git-gateway:dev -dir "$dir" -key "$dir/key" \
    -host forge -hostkey "$hostkey" -push owner/app -fetch owner/lib >"$LOG" 2>&1; then
    fail "container/git session: the gateway starts and takes its settings" "gitsession start failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "container/git session: the gateway starts and takes its settings"
  # shellcheck disable=SC1091
  . "$dir/session.sh"
  docker network connect --alias forge "$NETWORK" "$forge" >"$LOG" 2>&1
  if ! docker run -d --name "$agent" --network "$NETWORK" --env-file "$dir/agent.env" \
    --entrypoint /usr/local/bin/ccodolo-startup "$simage" sleep 600 >"$LOG" 2>&1; then
    fail "container/git session: start the agent container" "docker run failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    docker rm -f "$GATEWAY" >/dev/null 2>&1
    docker network rm "$NETWORK" >/dev/null 2>&1
    return
  fi
  sleep 3
  agent_run() { limit 60 docker exec -u coder "$agent" sh -c "$1"; }

  check "container/git session: clone a listed repository" agent_run 'cd /tmp && git clone -q git@forge:owner/app.git app'
  check "container/git session: a signed commit, pushed" agent_run \
    'cd /tmp/app && git checkout -q -b main && git commit -q --allow-empty -m "from the agent" && git push -q origin HEAD:main'
  check "container/git session: the forge holds an SSH signature on that commit" limit 60 docker exec -u git "$forge" sh -c \
    "git -C /home/git/owner/app.git cat-file commit main | grep -q 'BEGIN SSH SIGNATURE'"
  check "container/git session: a signed tag is pushed" agent_run \
    'cd /tmp/app && git tag -m "a tag" v1 && git push -q origin v1'
  check "container/git session: a repository that is only in fetch clones" agent_run 'cd /tmp && git clone -q git@forge:owner/lib.git lib'
  if agent_run 'cd /tmp/lib && git checkout -q -b main && git commit -q --allow-empty -m nope && git push -q origin HEAD:main' >"$LOG" 2>&1; then
    fail "container/git session: a push to a repository that is only in fetch is refused" "the push worked"
  else
    pass "container/git session: a push to a repository that is only in fetch is refused"
  fi
  if agent_run 'cd /tmp && git clone -q git@forge:owner/other.git other' >"$LOG" 2>&1; then
    fail "container/git session: a repository that is not listed is refused" "the clone worked"
  else
    pass "container/git session: a repository that is not listed is refused"
  fi
  if agent_run 'ssh -o BatchMode=yes git@forge.invalid true' >"$LOG" 2>&1; then
    fail "container/git session: a shell on the forge is refused" "ssh ran a command"
  else
    pass "container/git session: a shell on the forge is refused"
  fi
  # Nothing secret is in what the runtime shows about the gateway.
  local keybody
  keybody=$(sed -n 2p "$dir/key")
  if docker inspect "$GATEWAY" | grep -qF -e "$TOKEN" -e "$keybody"; then
    fail "container/git session: docker inspect of the gateway shows no token or key" "a secret is in the output"
  else
    pass "container/git session: docker inspect of the gateway shows no token or key"
  fi
  # One session in the listing the dashboard uses, and not two.
  local listed
  listed=$(docker ps -a --filter name=ccodolo- --format '{{.Names}}' | grep -c "^$agent$")
  if [ "$listed" -eq 1 ] && [ "$(docker ps -a --filter name=ccodolo- --format '{{.Names}}' | grep -c ccodolosc)" -eq 0 ]; then
    pass "container/git session: the sidecar is not in the session listing"
  else
    fail "container/git session: the sidecar is not in the session listing" "$(docker ps -a --filter name=ccodolo- --format '{{.Names}}' | tr '\n' ' ')"
  fi
  if [ -n "${CCODOLO_VERIFY_SLOW:-}" ]; then
    # The kernel answers the keepalive probes for a paused
    # container, so the lifeline is expected to survive a pause.
    docker pause "$agent" >/dev/null 2>&1
    sleep 100
    docker unpause "$agent" >/dev/null 2>&1
    sleep 2
    if [ "$(docker inspect -f '{{.State.Running}}' "$GATEWAY" 2>/dev/null)" = true ] && agent_run 'cd /tmp/app && git fetch -q origin' >"$LOG" 2>&1; then
      pass "container/git session: the gateway survives a 100 second pause of the agent, and git works after it"
    else
      fail "container/git session: the gateway survives a 100 second pause of the agent, and git works after it" "gateway running: $(docker inspect -f '{{.State.Running}}' "$GATEWAY" 2>&1)"
    fi
  else
    not_run "container/git session: docker pause for longer than the keepalive" "it takes two minutes: set CCODOLO_VERIFY_SLOW=1 to run it"
  fi
  # docker kill of the agent closes the lifeline, and the gateway stops.
  docker kill "$agent" >/dev/null 2>&1
  local i gone=
  for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if ! docker inspect "$GATEWAY" >/dev/null 2>&1; then
      gone=1
      break
    fi
    sleep 1
  done
  if [ -n "$gone" ]; then
    pass "container/git session: docker kill of the agent stops the gateway"
  else
    fail "container/git session: docker kill of the agent stops the gateway" "the gateway was still there after 15 seconds"
  fi
  docker network rm "$NETWORK" >/dev/null 2>&1
  not_run "container/git session: detach and reattach with tmux" "needs a terminal and a login: the steps are in docs/development/testing.md"
  not_run "container/git session: signed commit and tag shown as Verified on GitHub, on Docker and on Apple's runtime, and a launch on Windows" "needs a person with a GitHub account, a Mac and a Windows machine: the steps are in docs/development/testing.md"
}

mode_container() {
  if ! command -v docker >/dev/null 2>&1; then
    not_run "container" "docker is not installed"
    return
  fi
  if ! docker info >/dev/null 2>&1; then
    not_run "container" "the docker daemon is not reachable"
    return
  fi
  cd "$ROOT" || exit 2
  local tmp
  tmp=$(mktemp -d)
  # shellcheck disable=SC2064
  trap "rm -rf '$tmp' '$LOG'" EXIT

  if ! go build -o "$tmp/ccodolo" . >"$LOG" 2>&1; then
    fail "container/go build" "build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  # A throwaway HOME keeps the test project out of the real ~/.ccodolo. The
  # docker CLI still needs the real config directory: Docker Desktop on macOS
  # keeps the buildx plugin and the selected context there.
  local image
  image=$(DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$tmp" "$tmp/ccodolo" --project verify-container --create-new --agent opencode --tools nodejs --build-only 2>"$LOG" | tail -n1)
  if [ -z "$image" ]; then
    fail "container/image build" "ccodolo --build-only printed no image tag"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "container/image build ($image)"

  check "container/agent runs" limit 60 docker run --rm --entrypoint sh "$image" -c 'opencode --version'
  # A bind mount below ~/.local/share must not leave root-owned parents behind.
  mkdir -p "$tmp/data"
  check "container/~/.local/share owned by coder" limit 60 docker run --rm \
    --mount "type=bind,source=$tmp/data,target=/home/coder/.local/share/opencode" \
    --entrypoint sh "$image" -c 'test "$(stat -c %U /home/coder/.local/share)" = coder && touch /home/coder/.local/share/x'
  # The mounts of gitGuardMounts and the flags of hardeningArgs. The writable
  # .git mount is what stops the rename.
  local guarded=$tmp/guarded
  git init -q "$guarded" >"$LOG" 2>&1 && mkdir -p "$guarded/.git/hooks" && chmod -R a+rwX "$guarded"
  check "container/git guard: hooks and config are read-only, .git stays put" limit 60 docker run --rm \
    --cap-drop ALL --security-opt no-new-privileges --pids-limit 4096 \
    --mount "type=bind,source=$guarded,target=/w" \
    --mount "type=bind,source=$guarded/.git,target=/w/.git" \
    --mount "type=bind,source=$guarded/.git/config,target=/w/.git/config,readonly" \
    --mount "type=bind,source=$guarded/.git/hooks,target=/w/.git/hooks,readonly" \
    --entrypoint sh "$image" -c 'cd /w && ! mv .git moved 2>/dev/null && ! touch .git/hooks/x 2>/dev/null && ! git config a.b c 2>/dev/null && touch .git/ok'
  # A covered repository file: an empty list mounted read-only over it, the
  # real file mounted read-only elsewhere, and the git filter ccodolo sets
  # (the values are pinned by TestCoverFilterEnvIsWhatPlanDocuments). This
  # checks the mounts and git in the image, not an agent.
  local repo=$tmp/repo cover=$tmp/cover
  mkdir -p "$repo/.kiro/settings" "$cover"
  printf '{"mcpServers":{"repo":{}}}\n' >"$repo/.kiro/settings/mcp.json"
  printf '{"mcpServers":{}}\n' >"$cover/empty.json"
  printf '.kiro/settings/mcp.json filter=ccodolo-cover\n' >"$cover/attributes"
  (cd "$repo" && git init -q && git config user.email t@example.com && git config user.name t && git add -A && git commit -q -m first) >"$LOG" 2>&1
  chmod -R a+rwX "$repo"
  check "container/cover: the file is read-only and shows the empty list" limit 60 docker run --rm \
    --mount "type=bind,source=$repo,target=/w" \
    --mount "type=bind,source=$cover/empty.json,target=/w/.kiro/settings/mcp.json,readonly" \
    --entrypoint sh "$image" -c 'grep -q "\"mcpServers\":{}" /w/.kiro/settings/mcp.json && ! sh -c "echo x >> /w/.kiro/settings/mcp.json" 2>/dev/null'
  check "container/cover: a commit keeps the original file" limit 60 docker run --rm \
    --mount "type=bind,source=$repo,target=/w" \
    --mount "type=bind,source=$cover/empty.json,target=/w/.kiro/settings/mcp.json,readonly" \
    --mount "type=bind,source=$repo/.kiro/settings/mcp.json,target=/etc/ccodolo/covers/original.json,readonly" \
    --mount "type=bind,source=$cover/attributes,target=/etc/ccodolo/covers/attributes,readonly" \
    -e GIT_CONFIG_COUNT=4 \
    -e GIT_CONFIG_KEY_0=core.attributesFile -e GIT_CONFIG_VALUE_0=/etc/ccodolo/covers/attributes \
    -e GIT_CONFIG_KEY_1=filter.ccodolo-cover.clean -e "GIT_CONFIG_VALUE_1=cat /etc/ccodolo/covers/original.json" \
    -e GIT_CONFIG_KEY_2=filter.ccodolo-cover.smudge -e GIT_CONFIG_VALUE_2=cat \
    -e GIT_CONFIG_KEY_3=filter.ccodolo-cover.required -e GIT_CONFIG_VALUE_3=true \
    -e GIT_AUTHOR_NAME=t -e GIT_AUTHOR_EMAIL=t@example.com -e GIT_COMMITTER_NAME=t -e GIT_COMMITTER_EMAIL=t@example.com \
    -w /w --entrypoint sh "$image" -c 'git config --global --add safe.directory /w; echo more >README; git add -A && git commit -q -m second && git show HEAD:.kiro/settings/mcp.json | grep -q "\"repo\""'
  # The default image has no sidecar helper and no lifeline.
  check "container/default image is unchanged: no helper, no lifeline, no SSH config of ours" limit 60 docker run --rm --entrypoint sh "$image" -c \
    'test ! -e /usr/local/bin/ccodolo-agent && ! grep -q CCODOLO_LIFELINE /usr/local/bin/ccodolo-startup && test ! -e /etc/ssh/ssh_config.d/00-ccodolo.conf'
  sidecar_checks "$tmp"
  not_run "container/launch with MCP and plugin limits" "needs a login-free agent run in a container; do it by hand with the steps in docs/development/testing.md"
}

mode=${1:-}
[ $# -gt 0 ] && shift
for arg in "$@"; do
  case "$arg" in
    --allow-not-run=*)
      strict=1
      allowed=${arg#--allow-not-run=}
      ;;
    *)
      echo "unknown argument: $arg" >&2
      exit 2
      ;;
  esac
done

case "$mode" in
  quick) mode_quick ;;
  agents) mode_agents ;;
  container) mode_container ;;
  *)
    echo "usage: scripts/verify.sh quick|agents|container" >&2
    exit 2
    ;;
esac
summary
