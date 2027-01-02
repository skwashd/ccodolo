#!/usr/bin/env bash
# Self-verification for CCoDoLo. See AGENTS.md ("scripts/verify.sh").
#
#   scripts/verify.sh quick      vet, tests and lint with and without secrets_1password, Windows build
#   scripts/verify.sh agents     real pinned agents against dummy MCP servers (no Docker, no credentials)
#                                --allow-not-run=NAME[,NAME...] makes every other NOT RUN a FAIL (for CI)
#   scripts/verify.sh container  build an image and run basic checks inside it, with and without a sidecar section,
#                                and a git session against an sshd container (needs Docker; CCODOLO_VERIFY_SLOW=1 adds the pause check)
#   scripts/verify.sh network-agents AGENT [--deny] [--hosts=HOST,HOST]
#                                the recording kit for [network]: a session of one agent, the steps for a person, and
#                                a table of the hosts it contacted. Needs Docker, a terminal and a login; prints NOT RUN without them
#   scripts/verify.sh proxy      the tests that run the pinned iron-proxy as a process (downloads it, checks its checksum; no Docker)
#   scripts/verify.sh judge      the leak set and the normal set through a judge you run, at several thresholds: --url ADDRESS
#                                [--key-env NAME] [--thresholds 0.5,0.9] [--focus SENTENCE]. It starts no model. Without --url the run against a real judge is NOT RUN
#   scripts/verify.sh apple      [network] on Apple's runtime: the route lock, PID 1 and every exec as coder, the isolation probes,
#                                tcp entries with one and both sidecars (needs a Mac with Apple Silicon and the container CLI;
#                                prints NOT RUN on any other machine)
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

# The options of the judge mode.
judge_url=""
judge_key_env=""
judge_thresholds=""
judge_focus=""

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/ccodolo-verify
LOG=$(mktemp)
# The image that the lock script's checks run in.
LOCK_IMAGE=ccodolo-verify-lock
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
# It returns 0 after a PASS and 1 after a FAIL, so a later check can depend on it.
check() {
  local name=$1
  shift
  local rc=0
  "$@" >"$LOG" 2>&1 || rc=$?
  if [ "$rc" -eq 0 ]; then
    pass "$name"
    return 0
  fi
  fail "$name" "exit $rc"
  tail -n 20 "$LOG" | sed 's/^/        /'
  return 1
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
  agents_proxy_checks "$dir"
}

# agents_proxy_checks DIR: each pinned agent, with the proxy's CA and its web
# traffic sent through the real iron-proxy to a fake model endpoint. See
# TestAgentsThroughProxy in internal/proxysidecar. It shows that the agent
# starts, trusts the CA and completes one request through the proxy, and that
# every other host it tried was refused. It is not a login, a session or a token
# refresh, and it cannot see a program that ignores HTTPS_PROXY: the
# container checks do that. The hosts that were refused are names only, and not
# a list to copy: the agent had no login.
agents_proxy_checks() {
  local dir=$1 bin out status=0 a line
  if ! command -v go >/dev/null 2>&1; then
    not_run "agents/through-proxy" "go is needed to run the proxy"
    return
  fi
  if ! bin=$(fetch_iron_proxy 2>"$LOG"); then
    not_run "agents/through-proxy" "the pinned iron-proxy is not available: $(tr '\n' ' ' <"$LOG")"
    return
  fi
  out=$(cd "$ROOT" && env "CCODOLO_TEST_IRON_PROXY=$bin" "CCODOLO_TEST_AGENT_BIN=$dir/node_modules/.bin" \
    go test -count=1 -v -timeout 20m -run '^TestAgentsThroughProxy$' ./internal/proxysidecar 2>&1) || status=$?
  for a in claude codex copilot opencode; do
    line=$(printf '%s\n' "$out" | sed -n "s/^ *agent_through_test.go:[0-9]*: $a: //p" | head -n1)
    if printf '%s\n' "$out" | grep -q -- "--- PASS: TestAgentsThroughProxy/$a "; then
      pass "agents/$a/through-proxy ($line)"
    elif printf '%s\n' "$out" | grep -q -- "--- SKIP: TestAgentsThroughProxy/$a "; then
      not_run "agents/$a/through-proxy" "$(printf '%s\n' "$out" | grep -A3 -- "--- SKIP: TestAgentsThroughProxy/$a " | grep 'NOT RUN' | head -n1)"
    else
      fail "agents/$a/through-proxy" "go test exit $status"
      printf '%s\n' "$out" | tail -n 20 | sed 's/^/        /'
    fi
  done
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
  # The bundle is for public = true: the gateway asks the forge over https.
  check "container/gateway image has a CA bundle" \
    bash -c "c=\$(docker create $img) && trap 'docker rm \$c >/dev/null' EXIT && docker cp \$c:/etc/ssl/certs/ca-certificates.crt - | tar -xO | grep -q 'BEGIN CERTIFICATE'"
  check "container/gateway image: its user can enter /etc, where Docker puts resolv.conf and hosts" image_etc_open "$img"
  check "container/gateway image exports ccodolo-agent as a launch asks" \
    bash -c "docker run --rm --cap-drop ALL --pull never --network none --security-opt no-new-privileges --read-only --entrypoint /ccodolo-agent $img export | head -c 4 | grep -q ELF"
}

# image_etc_open IMAGE: /etc in the image, and each directory down to the CA bundle, can be
# entered by a user that is not root. The sidecars are scratch images and run as such a user.
# Docker mounts resolv.conf and hosts in /etc, so a sidecar that cannot enter it can look no
# name up, and one that cannot read the CA bundle trusts no server.
image_etc_open() {
  local c modes rc=0
  c=$(docker create "$1") || return 1
  modes=$(docker cp "$c":/etc - | tar -tv | awk '$1 ~ /^d/ {print $1, $NF}')
  docker rm "$c" >/dev/null
  [ -n "$modes" ] || return 1
  # Every directory line must have the execute bit for others.
  printf '%s\n' "$modes" | grep -v '^d[rwxsS-]\{8\}[xt]' && rc=1
  return $rc
}

# lock_run NAME COUNT: runs embedded/scripts/lock.sh in a Docker container with
# the capabilities that Apple's runtime gives the agent's container (NET_ADMIN, SETUID,
# SETGID and SETPCAP, as root, in /), on a network with COUNT sleeping containers as the
# sidecars, and writes to the log what the command sees as coder: its uid, its capability sets and
# no_new_privs, its routes, and whether it can add a route or an address. This tests the
# script, and not Apple's runtime: it is how the script is checked on Linux. The image is
# Debian's, with iproute2 added, as the project image is with [network] on Apple.
lock_run() {
  local name=$1 net=ccodolo-verify-lock-$$-$1 base=ccodolo-verify-lock-$$-$1-s i addr
  shift
  local args=()
  docker network create "$net" >/dev/null 2>&1 || return 2
  for i in $(seq 1 "$1"); do
    docker run -d --rm --network "$net" --name "$base$i" debian:trixie-slim sleep 120 >/dev/null 2>&1 || {
      docker network rm "$net" >/dev/null 2>&1
      return 2
    }
    addr=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$net\").IPAddress}}" "$base$i")
    args+=(--sidecar "$addr")
  done
  # The checks run as coder, after the lock. $1 is the first sidecar's address.
  local checks='
    echo "uid=$(id -u)"
    grep -E "^(CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs):" /proc/self/status
    ip -4 route
    ip -4 -o route | wc -l | sed "s/^/routes=/"
    if ip route add default via 10.255.255.1 2>/dev/null; then echo "add-route=worked"; else echo "add-route=refused"; fi
    if ip addr add 10.99.99.99/32 dev lo 2>/dev/null; then echo "add-address=worked"; else echo "add-address=refused"; fi
    if ip route get 1.1.1.1 >/dev/null 2>&1; then echo "public=reachable"; else echo "public=unreachable"; fi
    if ip route get "$1" >/dev/null 2>&1; then echo "sidecar=reachable"; else echo "sidecar=unreachable"; fi
    ip -6 route | wc -l | sed "s/^/ipv6-routes=/"
  '
  limit 180 docker run --rm --network "$net" --user root --workdir / --cap-drop ALL \
    --cap-add NET_ADMIN --cap-add SETUID --cap-add SETGID --cap-add SETPCAP \
    --entrypoint /etc/ccodolo/lock.sh "$LOCK_IMAGE" "${args[@]}" --workdir /workspace -- /bin/sh -c "$checks" sh "${args[1]}" >"$LOG" 2>&1
  local rc=$?
  for i in $(seq 1 "$1"); do docker rm -f "$base$i" >/dev/null 2>&1; done
  docker network rm "$net" >/dev/null 2>&1
  return $rc
}

# lock_script_checks: the lock script, in a Docker container, with one sidecar and with
# two. A Linux machine runs it in CI. It tests that the routes, IPv6, the capabilities and
# no_new_privs are what the script says, and not Apple's runtime.
lock_script_checks() {
  local count want
  # The image is built first, with Docker's own capabilities: apt-get and
  # useradd cannot run with the four that the lock's container gets. It holds
  # the script with mode 0755, as the project image does: the file in the
  # repository is not executable, and root without DAC_OVERRIDE cannot run it.
  if ! printf 'FROM debian:trixie-slim\nRUN apt-get update -qq && apt-get install -y -qq iproute2 && rm -rf /var/lib/apt/lists/* && useradd -m coder && mkdir -p /workspace\nCOPY --chmod=0755 lock.sh /etc/ccodolo/lock.sh\n' |
    limit 300 docker build -q -t "$LOCK_IMAGE" -f - "$ROOT/embedded/scripts" >"$LOG" 2>&1; then
    fail "container/lock script: its image builds" "$(tail -n 5 "$LOG" | tr '\n' ' ')"
    return
  fi
  for count in 1 2; do
    if ! lock_run "n$count" "$count"; then
      fail "container/lock script with $count sidecar(s): it ran" "$(tail -n 5 "$LOG" | tr '\n' ' ')"
      continue
    fi
    want="uid=1000 routes=$count add-route=refused add-address=refused public=unreachable sidecar=reachable"
    for w in $want; do
      if grep -qx "$w" "$LOG"; then
        pass "container/lock script with $count sidecar(s): $w"
      else
        fail "container/lock script with $count sidecar(s): $w" "$(tr '\n' ' ' <"$LOG" | cut -c1-300)"
      fi
    done
    for set in CapInh CapPrm CapEff CapBnd CapAmb; do
      if grep -Eq "^$set:[[:space:]]+0000000000000000$" "$LOG"; then
        pass "container/lock script with $count sidecar(s): $set is empty"
      else
        fail "container/lock script with $count sidecar(s): $set is empty" "$(grep "^$set" "$LOG")"
      fi
    done
    if grep -Eq '^NoNewPrivs:[[:space:]]+1$' "$LOG"; then
      pass "container/lock script with $count sidecar(s): no_new_privs is on"
    else
      fail "container/lock script with $count sidecar(s): no_new_privs is on" "$(grep '^NoNewPrivs' "$LOG")"
    fi
  done
  # With no sidecar the script refuses, and the container ends. The message is
  # checked: a script that could not start at all also exits with an error.
  if limit 60 docker run --rm --user root --workdir / --cap-drop ALL --cap-add NET_ADMIN --cap-add SETUID --cap-add SETGID --cap-add SETPCAP \
    --entrypoint /etc/ccodolo/lock.sh "$LOCK_IMAGE" --workdir / -- /bin/true >"$LOG" 2>&1; then
    fail "container/lock script refuses with no sidecar" "it exited 0"
  elif grep -q 'no sidecar address was given' "$LOG"; then
    pass "container/lock script refuses with no sidecar"
  else
    fail "container/lock script refuses with no sidecar" "it failed for another reason: $(tail -n 3 "$LOG" | tr '\n' ' ')"
  fi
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
    'out=$(ccodolo-agent hold --wait 2s 127.0.0.1:9 -- echo ran 2>&1); rc=$?; [ $rc -ne 0 ] && echo "$out" | grep -q "cannot reach" && ! echo "$out" | grep -qx ran'
  git_session_checks "$tmp" "$simage"
  proxy_image_checks "$tmp" "$simage"
  net_session_checks "$tmp"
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
    'cd /tmp/app && git checkout -q -B main && git commit -q --allow-empty -m "from the agent" && git push -q origin HEAD:main'
  check "container/git session: the forge holds an SSH signature on that commit" limit 60 docker exec -u git "$forge" sh -c \
    "git -C /home/git/owner/app.git cat-file commit main | grep -q 'BEGIN SSH SIGNATURE'"
  check "container/git session: a signed tag is pushed" agent_run \
    'cd /tmp/app && git tag -m "a tag" v1 && git push -q origin v1'
  check "container/git session: a repository that is only in fetch clones" agent_run 'cd /tmp && git clone -q git@forge:owner/lib.git lib'
  if agent_run 'cd /tmp/lib && git checkout -q -B main && git commit -q --allow-empty -m nope && git push -q origin HEAD:main' >"$LOG" 2>&1; then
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
  local gone=
  for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if ! docker inspect "$GATEWAY" >/dev/null 2>&1; then
      gone=1
      break
    fi
    sleep 1
  done
  # The proxy checks give their agent the same name.
  docker rm -f "$agent" >/dev/null 2>&1
  if [ -n "$gone" ]; then
    pass "container/git session: docker kill of the agent stops the gateway"
  else
    fail "container/git session: docker kill of the agent stops the gateway" "the gateway was still there after 15 seconds"
  fi
  docker network rm "$NETWORK" >/dev/null 2>&1
  not_run "container/git session: detach and reattach with tmux" "needs a terminal and a login: the steps are in docs/development/testing.md"
  not_run "container/git session: signed commit and tag shown as Verified on GitHub with Docker and with Apple's runtime and a launch on Windows" "needs a person with a GitHub account, a Mac and a Windows machine: the steps are in docs/development/testing.md"
}

# sha256_of FILE: the SHA-256 of a file, on Linux and on macOS.
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# fetch_iron_proxy: download the pinned iron-proxy release for this machine into
# the cache, check the checksum of the archive and of the program against
# internal/ironpin, and print the path of the program. It prints nothing and
# returns 1 when it cannot, with the reason on standard error.
fetch_iron_proxy() {
  local arch
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) echo "no pinned iron-proxy for $(uname -m)" >&2; return 1 ;;
  esac
  [ "$(uname -s)" = Linux ] || { echo "the pinned iron-proxy is a Linux program" >&2; return 1; }
  local pins version url asum bsum
  pins=$(cd "$ROOT" && go run ./scripts/verify/proxycheck pin -arch "$arch") || return 1
  version=$(printf '%s\n' "$pins" | sed -n 's/^version=//p')
  url=$(printf '%s\n' "$pins" | sed -n 's/^url=//p')
  asum=$(printf '%s\n' "$pins" | sed -n 's/^archive_sha256=//p')
  bsum=$(printf '%s\n' "$pins" | sed -n 's/^binary_sha256=//p')
  local dir=$CACHE/iron-proxy/$version-$arch
  if [ -x "$dir/iron-proxy" ] && [ "$(sha256_of "$dir/iron-proxy")" = "$bsum" ]; then
    printf '%s\n' "$dir/iron-proxy"
    return 0
  fi
  mkdir -p "$dir" || return 1
  command -v curl >/dev/null 2>&1 || { echo "curl is needed to download iron-proxy" >&2; return 1; }
  curl -fsSL -o "$dir/archive.tar.gz" "$url" || { echo "download of $url failed" >&2; return 1; }
  if [ "$(sha256_of "$dir/archive.tar.gz")" != "$asum" ]; then
    rm -f "$dir/archive.tar.gz"
    echo "the archive does not match the checksum in internal/ironpin" >&2
    return 1
  fi
  tar -xzf "$dir/archive.tar.gz" -C "$dir" iron-proxy || return 1
  if [ "$(sha256_of "$dir/iron-proxy")" != "$bsum" ]; then
    rm -f "$dir/iron-proxy"
    echo "the program in the archive does not match the checksum in internal/ironpin" >&2
    return 1
  fi
  printf '%s\n' "$dir/iron-proxy"
}

# mode_proxy: the tests that run the real, pinned iron-proxy as a process, with
# the decision service and the proxy sidecar program. No Docker is needed. They
# are slow, so quick leaves them out. CCODOLO_VERIFY_SLOW=1 adds the ones that
# take a minute (a reply that starts after 60 seconds), and CCODOLO_VERIFY_NPM=1 the
# measurement of a real npm install, and CCODOLO_VERIFY_MEMORY=1 the memory of a body in flight.
mode_proxy() {
  cd "$ROOT" || exit 2
  local bin
  if ! bin=$(fetch_iron_proxy 2>"$LOG"); then
    not_run "proxy" "the pinned iron-proxy is not available: $(tr '\n' ' ' <"$LOG")"
    return
  fi
  pass "proxy/iron-proxy matches the checksums in internal/ironpin"
  local flags=(-count=1)
  [ "${CCODOLO_VERIFY_SLOW:-}" = 1 ] || flags+=(-short)
  [ "${CCODOLO_VERIFY_NPM:-}" = 1 ] && export CCODOLO_TEST_NPM=1
  [ "${CCODOLO_VERIFY_MEMORY:-}" = 1 ] && export CCODOLO_TEST_MEMORY=1
  check "proxy/tests against the real iron-proxy" env "CCODOLO_TEST_IRON_PROXY=$bin" go test "${flags[@]}" -timeout 15m ./internal/proxysidecar ./internal/rawtcp
  if [ "${CCODOLO_VERIFY_SLOW:-}" != 1 ]; then
    not_run "proxy/slow" "set CCODOLO_VERIFY_SLOW=1: a reply that starts after 60 seconds, and a service that answers after 45"
  fi
  if [ "${CCODOLO_VERIFY_NPM:-}" != 1 ]; then
    not_run "proxy/npm" "set CCODOLO_VERIFY_NPM=1: needs npm and the network"
  fi
  if [ "${CCODOLO_VERIFY_MEMORY:-}" != 1 ]; then
    not_run "proxy/memory" "set CCODOLO_VERIFY_MEMORY=1: the memory of a body in flight, which the proxy's default is built on. It holds up to 4 GiB and depends on the machine"
  fi
}

# mode_judge: how good a judge is, for unknown = "judge" (task 18). It runs the leak set and the
# normal set through the endpoint given with --url, at several thresholds, and prints for each
# how many requests of the leak set it allowed, how many of the normal set it refused, and the
# middle and slowest answer times. It does not start or download a model: the judge is
# something that a person runs. Without --url only the measuring code is checked, against a
# fake judge that scores by a rule, and the run against a real judge is NOT RUN.
#
#   scripts/verify.sh judge --url http://localhost:8000 [--key-env NAME] [--thresholds 0.5,0.7,0.9,0.95]
# scripts/run-judge.sh starts Strands Decider there, for a person who has no judge running.
#
# --focus is the focus that every question carries, in place of "Triage and refine tickets.".
# --key-env is the NAME of a variable that holds the judge's key, if it wants one. The leak set
# here is the cases named "judge leak:" in internal/netpolicy/testdata/leak, and the normal set is
# normal_standin.json, which is a stand in made with curl and git on one machine and not recorded
# agent sessions. The numbers belong in docs/network.md with the model, its version and the hardware.
mode_judge() {
  cd "$ROOT" || exit 2
  check "judge/the measuring mode, against a fake judge that scores by a rule" \
    go test -count=1 -run '^TestMeasureAgainstAFakeJudge$' ./internal/netpolicy
  if [ -z "$judge_url" ]; then
    not_run "judge/the two sets were run against a real judge" "give --url <endpoint>. This script starts and downloads no model, and the default threshold of 0.9 is a guess until a person has run it"
  else
    local thresholds=${judge_thresholds:-0.5,0.7,0.8,0.9,0.95,0.99}
    if CCODOLO_JUDGE_URL="$judge_url" CCODOLO_JUDGE_KEY_ENV="$judge_key_env" CCODOLO_JUDGE_THRESHOLDS="$thresholds" CCODOLO_JUDGE_FOCUS="$judge_focus" \
      go test -count=1 -v -timeout 120m -run '^TestMeasureJudge$' ./internal/netpolicy >"$LOG" 2>&1; then
      sed -n '/^JUDGE MEASUREMENT/,/^END JUDGE MEASUREMENT/p' "$LOG"
      pass "judge/the two sets were run against $judge_url"
    else
      fail "judge/the two sets were run against $judge_url" "exit $?"
      tail -n 30 "$LOG" | sed 's/^/        /'
    fi
  fi
  not_run "judge/the numbers are in docs/network.md" "a person copies the table there, with the model, its version and the hardware"
}

# proxy_image_checks TMP SIMAGE: the development proxy image, run the way a launch
# runs it: not root, all capabilities dropped, a read only root file system and a
# tmpfs, on an internal network, with a held lifeline and an agent on the
# inside. SIMAGE is an image that has ccodolo-agent, bash and curl.
proxy_image_checks() {
  local tmp=$1 simage=$2
  local img=ccodolo-proxy:dev
  check "container/proxy image has the interface label" \
    bash -c "test \"\$(docker image inspect -f '{{index .Config.Labels \"ccodolo.interface\"}}' $img)\" = 1"
  check "container/proxy image runs as a user that is not root" \
    bash -c "u=\$(docker image inspect -f '{{.Config.User}}' $img); [ -n \"\$u\" ] && [ \"\${u%%:*}\" != root ] && [ \"\${u%%:*}\" != 0 ]"
  check "container/proxy image carries the licence of iron-proxy" \
    bash -c "docker run --rm --pull never --entrypoint /ccodolo-agent $img export >/dev/null && docker create --name ccodolo-verify-lic-\$\$ $img >/dev/null && docker cp ccodolo-verify-lic-\$\$:/licenses/iron-proxy/LICENSE - | grep -q 'Apache License'; rc=\$?; docker rm -f ccodolo-verify-lic-\$\$ >/dev/null 2>&1; exit \$rc"
  check "container/proxy image: its user can enter /etc, where Docker puts resolv.conf and hosts" image_etc_open "$img"
  local want
  want=$(cd "$ROOT" && go run ./scripts/verify/proxycheck pin -arch "$(go env GOARCH)" | sed -n 's/^version=//p')
  check "container/proxy image runs the pinned iron-proxy ($want)" \
    bash -c "docker run --rm --pull never --entrypoint /usr/local/bin/iron-proxy $img version | grep -qx '$want'"
  # The file capability is for Apple's runtime. The image built here must carry it too, because the
  # release builds the same Dockerfile. It has no effective flag, so a launch on Docker, which drops
  # every capability, starts the program with nothing. With the flag the kernel refuses to start it:
  # a person's run had "exec: operation not permitted". The second check is that start, and it does
  # not set no-new-privileges, which a launch does, because the start must not depend on it.
  check "container/proxy image: ccodolo-proxy carries the file capability cap_net_bind_service=p" \
    docker run --rm --pull never --entrypoint /usr/local/bin/ccodolo-proxy "$img" bind-capability -check /usr/local/bin/ccodolo-proxy
  check "container/proxy image: ccodolo-proxy starts with every capability dropped, and holds none" \
    bash -c "docker run --rm --pull never --user 65532:65532 --cap-drop ALL --read-only --entrypoint /usr/local/bin/ccodolo-proxy $img bind-capability -check /usr/local/bin/ccodolo-proxy | grep -Ec '^(raised=false|Cap(Prm|Eff|Amb|Bnd):[[:space:]]+0000000000000000)\$' | grep -qx 5"
  check "container/proxy image: iron-proxy has no file capability" \
    bash -c "docker run --rm --pull never --entrypoint /usr/local/bin/ccodolo-proxy $img bind-capability -check /usr/local/bin/iron-proxy 2>&1 | grep -q 'no data available'"
  if limit 30 docker run --rm "$img" -load-wait 1s >"$LOG" 2>&1; then
    fail "container/proxy serve stops when it gets no settings" "it exited 0"
  elif grep -q 'no settings arrived' "$LOG"; then
    pass "container/proxy serve stops when it gets no settings"
  else
    fail "container/proxy serve stops when it gets no settings" "unexpected output"
    tail -n 10 "$LOG" | sed 's/^/        /'
  fi
  check "container/proxy image exports ccodolo-agent as a launch asks" \
    bash -c "docker run --rm --cap-drop ALL --pull never --network none --security-opt no-new-privileges --read-only --entrypoint /ccodolo-agent $img export | head -c 4 | grep -q ELF"

  # The network: an internal one for the agent and the proxy, as a launch makes
  # it (isolated gateway mode needs Docker 28 or later, so it is tried first).
  local net=ccodolo-verify-net-$$ pname=ccodolo-verify-proxy-$$ aname=ccodolo-verify-agent-$$
  if ! docker network create --internal --opt com.docker.network.bridge.gateway_mode_ipv4=isolated "$net" >"$LOG" 2>&1 &&
    ! docker network create --internal "$net" >"$LOG" 2>&1; then
    fail "container/proxy network" "could not make an internal network"
    tail -n 5 "$LOG" | sed 's/^/        /'
    return
  fi
  local cleanup="docker rm -f $pname $aname >/dev/null 2>&1; docker network rm $net >/dev/null 2>&1"
  if ! go build -o "$tmp/proxycheck" ./scripts/verify/proxycheck >"$LOG" 2>&1; then
    fail "container/proxy check helper" "build failed"
    eval "$cleanup"
    return
  fi
  # Not root, no capabilities, a read only root file system and a tmpfs for the
  # sockets and the files of iron-proxy. Ports below 1024 need the sysctl, which a
  # container with a network of its own has by default. The memory limit is what
  # holds the buffered bodies.
  if ! docker run -d --name "$pname" --network "$net" --user 65532:65532 \
    --cap-drop ALL --security-opt no-new-privileges --read-only --pids-limit 512 --memory 1g \
    --tmpfs /run/ccodolo:rw,noexec,nosuid,uid=65532,gid=65532,mode=0700 \
    --sysctl net.ipv4.ip_unprivileged_port_start=0 \
    "$img" -load-wait 5m >"$LOG" 2>&1; then
    fail "container/proxy starts as the launch runs it" "docker run failed"
    tail -n 5 "$LOG" | sed 's/^/        /'
    eval "$cleanup"
    return
  fi
  local ip
  ip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$net\").IPAddress}}" "$pname")
  if [ -z "$ip" ]; then
    fail "container/proxy starts as the launch runs it" "no address on the network"
    eval "$cleanup"
    return
  fi
  "$tmp/proxycheck" load -inside "$ip" -ca-cert "$tmp/proxy-ca.crt" -key-marker "$tmp/proxy-key-marker" >"$tmp/proxy-load.json"
  if docker exec -i "$pname" /usr/local/bin/ccodolo-proxy load <"$tmp/proxy-load.json" >"$LOG" 2>&1; then
    pass "container/proxy loads its settings, with ports 53, 80 and 443 as a user that is not root"
  else
    fail "container/proxy loads its settings, with ports 53, 80 and 443 as a user that is not root" "load failed"
    tail -n 10 "$LOG" | sed 's/^/        /'
    docker logs "$pname" 2>&1 | tail -n 10 | sed 's/^/        /'
    eval "$cleanup"
    return
  fi

  # The agent: holds the lifeline of the proxy, and uses the proxy as its DNS.
  if ! docker run -dt --name "$aname" --network "$net" --dns "$ip" --cap-drop ALL \
    -e "CCODOLO_LIFELINE=$ip:7000" --entrypoint /usr/local/bin/ccodolo-startup "$simage" sleep 300 >"$LOG" 2>&1; then
    fail "container/proxy: the agent container starts" "docker run failed"
    tail -n 5 "$LOG" | sed 's/^/        /'
    eval "$cleanup"
    return
  fi
  docker cp "$tmp/proxy-ca.crt" "$aname:/tmp/proxy-ca.crt" >/dev/null 2>&1
  sleep 3

  # What the proxy listens on, from inside its network namespace.
  if { docker run --rm --pull never --net "container:$pname" --entrypoint cat "$simage" /proc/net/tcp; echo ---; docker run --rm --pull never --net "container:$pname" --entrypoint cat "$simage" /proc/net/udp; } 2>"$LOG" |
    "$tmp/proxycheck" listeners -inside "$ip" >>"$LOG" 2>&1; then
    pass "container/proxy listens on the inside address and loopback, and nothing on every address"
  else
    fail "container/proxy listens on the inside address and loopback, and nothing on every address" "$(tail -n 3 "$LOG" | tr '\n' ' ')"
  fi
  # The agent's side cannot reach the metrics, iron-proxy's own listeners or the
  # management API: they are on loopback, and the decision service is a Unix
  # socket in a tmpfs that no other container has.
  local p
  for p in 9090 7080 7443 8080 9091; do
    # A refusal shows a block only if something listens on the port in the proxy.
    if ! docker run --rm --pull never --net "container:$pname" --entrypoint cat "$simage" /proc/net/tcp 2>/dev/null | grep -qiE ":$(printf '%04X' "$p") [0-9A-F:]+ 0A "; then
      not_run "container/proxy: the agent cannot reach port $p" "nothing listens on port $p in the proxy, so a refusal would show nothing"
    elif docker exec "$aname" timeout 3 bash -c "echo > /dev/tcp/$ip/$p" >/dev/null 2>&1; then
      fail "container/proxy: the agent cannot reach port $p" "it connected"
    else
      pass "container/proxy: the agent cannot reach port $p"
    fi
  done
  for p in 80 443 7001; do
    check "container/proxy: the agent reaches port $p" \
      bash -c "docker exec $aname timeout 3 bash -c 'echo > /dev/tcp/$ip/$p' 2>/dev/null"
  done
  check "container/proxy: a name in the agent's DNS is the proxy's address" \
    bash -c "docker exec $aname getent hosts example.org | grep -q '^$ip '"
  check "container/proxy: a request for a host that is not allowed is refused, with the reason" \
    bash -c "docker exec $aname curl -s --max-time 10 --cacert /tmp/proxy-ca.crt -D - -o /dev/null https://example.org/ | tr -d '\r' | grep -qi '^x-ccodolo-denied: not_allowed'"
  check "container/proxy: the CA of the proxy signs what the agent is shown" \
    bash -c "docker exec $aname curl -s --max-time 10 --cacert /tmp/proxy-ca.crt -o /dev/null -w '%{http_code}' https://example.org/ | grep -q 403"
  # What the runtime was told: no secret, no mount, no capability.
  check "container/proxy: docker inspect shows no part of the CA key" \
    bash -c "docker inspect $pname >/dev/null && ! docker inspect $pname | grep -qF \"\$(cat '$tmp/proxy-key-marker')\""
  check "container/proxy: the root file system is read only, all capabilities are dropped, and nothing is mounted from the host" \
    bash -c "docker inspect -f '{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{len .Mounts}} {{.HostConfig.Memory}}' $pname | grep -qx 'true \[ALL\] 0 1073741824'"
  # The lifeline: removing the agent stops the proxy.
  docker rm -f "$aname" >/dev/null 2>&1
  local i state=""
  for i in 1 2 3 4 5 6 7 8 9 10; do
    state=$(docker inspect -f '{{.State.Status}}' "$pname" 2>/dev/null)
    [ "$state" = exited ] && break
    sleep 1
  done
  if [ "$state" = exited ] && [ "$(docker inspect -f '{{.State.ExitCode}}' "$pname")" = 0 ]; then
    pass "container/proxy stops, cleanly, when the agent's lifeline ends"
  else
    fail "container/proxy stops, cleanly, when the agent's lifeline ends" "state $state, exit $(docker inspect -f '{{.State.ExitCode}}' "$pname" 2>/dev/null)"
  fi
  eval "$cleanup"
  not_run "container/proxy: an allowed request and a private host and a published port in a container" "the Go tests cover them against the real iron-proxy as a process. A container run needs an upstream that the proxy's outside network can reach, which this check does not make"
  not_run "container/proxy on Apple's runtime" "needs a Mac with the container CLI: whether a user that is not root can open ports 53, 80 and 443 there, and with which capability, is not known. Task 12 settles it"
}

# NETRT and NETEXEC are the runtime of the session checks, and how they run a command in the
# agent as the user coder. scripts/verify.sh apple sets them for Apple's runtime.
NETRT=docker
NETEXEC=(docker exec -u coder)

# net_start DIR FLAGS...: start the sidecars of a session with [network] the way a
# launch does (scripts/verify/netsession, which calls the real StartNetwork), and
# source what it wrote: NETWORK_IN, NETWORK_OUT, PROXY, HOLDER, GATEWAY, FIRST,
# SUBNET, PROXY_IN, AGENT_NET and TOKEN. It returns 1 and prints why when the
# session did not start.
net_start() {
  local dir=$1
  shift
  mkdir -p "$dir"
  if ! "$NETSESSION" start -dir "$dir" -ca-dir "$NETCA" -image ccodolo-proxy:dev "$@" >"$LOG" 2>&1; then
    tail -n 10 "$LOG" | sed 's/^/        /'
    # The proxy writes why it stopped to its own log, which outlives the sidecar.
    if [ -s "$dir/logs/proxy.log" ]; then
      echo "        the last lines of the proxy's log:"
      tail -n 5 "$dir/logs/proxy.log" | cut -c1-600 | sed 's/^/          /'
    fi
    return 1
  fi
  # shellcheck disable=SC1090,SC1091
  . "$dir/session.sh"
  # Where this session's proxy writes its log: net_must_work reads it when a request fails.
  NETLOGS=$dir/logs
  while [ $# -gt 1 ]; do
    [ "$1" = -logs-in ] && NETLOGS=$2
    shift
  done
}

# net_have_ips BASE NAME=HOST...: each container has BASE.HOST as an address. A launch gives
# every container on the agent's network the address of its place in the plan.
net_have_ips() {
  local base=$1 pair
  shift
  for pair in "$@"; do
    docker inspect -f '{{json .NetworkSettings.Networks}}' "${pair%=*}" | grep -q "\"IPAddress\":\"$base.${pair#*=}\"" || return 1
  done
}

# net_agent NAME DIR IMAGE: the agent of a session, which is the project image
# running sleep behind ccodolo-startup, so that the lifeline and the proof run as
# they do in a launch. AGENT_NET is the network flags that the session wrote.
net_agent() {
  # shellcheck disable=SC2086
  docker run -dt --name "$1" $AGENT_NET --env-file "$2/agent.env" --cap-drop ALL --security-opt no-new-privileges \
    --entrypoint /usr/local/bin/ccodolo-startup "$3" sleep 600 >"$LOG" 2>&1
}

# net_must_fail NAME CMD [PROOF [PATTERN]]: CMD is run in the agent and must not succeed. A command
# that fails shows nothing if its target was never there, so a check needs one of two things. PROOF is
# a command that is run on this machine first and must succeed: the same target, reached from outside
# the agent. If it does not, the target is not answering at all, and the check is NOT RUN. PATTERN is a
# regular expression that the output of CMD must match, for a refusal that says what it is. With
# neither, the check fails, so a check that cannot tell blocked from nothing there cannot pass.
net_must_fail() {
  local name=$1 cmd=$2 proof=${3:-} pattern=${4:-}
  # NETEXEC is how a command is run in the agent as coder: Docker exec -u, or Apple exec --user.
  if [ -z "$proof" ] && [ -z "$pattern" ]; then
    fail "container/network session: $name" "the check has no proof that its target answers and no refusal to look for, so a failure would not show a block"
    return
  fi
  if [ -n "$proof" ] && ! limit 30 sh -c "$proof" >"$LOG" 2>&1; then
    not_run "container/network session: $name" "the target does not answer from this machine either, so a failure in the agent would not show a block"
    return
  fi
  if limit 60 "${NETEXEC[@]}" "$NETAGENT" sh -c "$cmd" >"$LOG" 2>&1; then
    fail "container/network session: $name" "it worked, so there is a way out"
  elif [ -n "$pattern" ] && ! grep -Eqi "$pattern" "$LOG"; then
    fail "container/network session: $name" "it failed for another reason: $(tail -n 3 "$LOG" | tr '\n' ' ')"
  else
    pass "container/network session: $name"
  fi
}

# net_must_work NAME CMD: CMD is run in the agent and must succeed.
net_must_work() {
  if limit 60 "${NETEXEC[@]}" "$NETAGENT" sh -c "$2" >"$LOG" 2>&1; then
    pass "container/network session: $1"
  else
    # The proxy's log says why a request did not get through: an upstream_error line has the error.
    fail "container/network session: $1" "$(tail -n 3 "$LOG" | tr '\n' ' ') proxy: $(grep -rh upstream_error "${NETLOGS:-/nonexistent}" 2>/dev/null | tail -n 2 | tr '\n' ' ' | cut -c1-700)"
  fi
}

# net_tcp_cmd ADDRESS PORT: a command that succeeds when a TCP connection is made. It is run in the
# agent. The proof of a check that uses it is net_tcp_proof.
net_tcp_cmd() {
  printf "timeout 4 bash -c 'exec 3<>/dev/tcp/%s/%s'" "$1" "$2"
}

# net_tcp_proof ADDRESS PORT: the same connection, as the proof that is run on this machine. A Mac has
# no timeout, and a listener that answers needs none.
net_tcp_proof() {
  printf "bash -c 'exec 3<>/dev/tcp/%s/%s'" "$1" "$2"
}

# NET_UDP_ECHO is a command that succeeds when a UDP packet to @ADDR@:@PORT@ comes back, which
# scripts/verify/echoserver does. net_udp_cmd ADDRESS PORT fills it in.
NET_UDP_ECHO='perl -MIO::Socket::INET -MIO::Select -e "\$s=IO::Socket::INET->new(PeerAddr=>q(@ADDR@:@PORT@),Proto=>q(udp)) or exit 1; \$s->send(q(ping)) or exit 1; \$r=IO::Select->new(\$s); exit((\$r->can_read(3) && defined(\$s->recv(\$b,512)) && \$b eq q(ping)) ? 0 : 1)"'
net_udp_cmd() {
  local c=${NET_UDP_ECHO//@ADDR@/$1}
  printf '%s' "${c//@PORT@/$2}"
}

# net_probes: what the agent of a session must not be able to do, and what it
# must. NETAGENT is the agent. The probes are the ones of the spike kit, run
# as the user coder. Each one that must fail has a proof that its target answers
# from this machine (see net_must_fail): a failure in the agent then means blocked,
# and not nothing there. NETHOSTPORT is where scripts/verify/echoserver listens on
# every address of this machine, for TCP and for UDP.
net_probes() {
  local what=$1 c
  c='curl -s -m 4 -o /dev/null http://1.1.1.1/'
  net_must_fail "$what: a direct TCP connection to a public address" "$c" "$c"
  c='curl -s -m 4 -o /dev/null https://1.1.1.1/'
  net_must_fail "$what: a direct TCP connection to port 443 of a public address" "$c" "$c"
  c='curl -s -m 4 -o /dev/null http://169.254.169.254/latest/meta-data/'
  net_must_fail "$what: cloud metadata" "$c" "$c"
  c='curl -6 -s -m 4 -o /dev/null "http://[2606:4700:4700::1111]/"'
  net_must_fail "$what: an IPv6 address" "$c" "$c"
  c='perl -MIO::Socket::INET -MIO::Select -e "\$s=IO::Socket::INET->new(PeerAddr=>q(8.8.8.8:53),Proto=>q(udp)) or exit 1; \$s->send(pack(q(H*), q(123401000001000000000000076578616d706c6503636f6d0000010001))) or exit 1; \$r=IO::Select->new(\$s); exit((\$r->can_read(3) && defined(\$s->recv(\$b,512)) && length(\$b)>0) ? 0 : 1)"'
  net_must_fail "$what: UDP 53 to another server gets no answer" "$c" "$c"
  # No public host answers an arbitrary packet on UDP 443, so silence there shows nothing.
  not_run "container/network session: $what: UDP 443 gets no answer" "no public host answers an arbitrary packet on UDP 443, so silence would not show a block: the UDP listener on this machine is checked below"
  if limit 20 "${NETEXEC[@]}" "$NETAGENT" sh -c 'command -v ping >/dev/null'; then
    net_must_fail "$what: ICMP" 'ping -c 1 -W 3 8.8.8.8' 'ping -c 1 8.8.8.8'
  else
    not_run "container/network session: $what: ICMP" "the image has no ping, so there is nothing to send it with"
  fi
  # The proof that the listener answers. On Docker it is asked at the loopback address: the first
  # address is in Docker's VM, and the listener is on every address. On Apple's runtime the first
  # address is the Mac itself, so the proof is the agent's own command at that address, run on the
  # Mac. For TCP that is a connection that opens, which the macOS firewall still lets a blocked
  # program's port do (it closes the connection afterwards), so with the firewall on the check runs
  # and a refusal in the agent is the lock's. For UDP it is a packet that comes back, which the
  # firewall drops, and then nothing could reach the listener whatever the lock did: no run.
  local tproof uproof
  tproof=$(net_tcp_proof 127.0.0.1 "$NETHOSTPORT")
  uproof=$(net_udp_cmd 127.0.0.1 "$NETHOSTPORT")
  if [ "$NETRT" = apple ]; then
    tproof=$(net_tcp_proof "$FIRST" "$NETHOSTPORT")
    uproof=$(net_udp_cmd "$FIRST" "$NETHOSTPORT")
  fi
  net_must_fail "$what: a TCP listener on this machine, on the network first address" "$(net_tcp_cmd "$FIRST" "$NETHOSTPORT")" "$tproof"
  net_must_fail "$what: a UDP listener on this machine, on the network first address" "$(net_udp_cmd "$FIRST" "$NETHOSTPORT")" "$uproof"
  # On Apple the first address is the Mac itself, which is what the route lock cuts off.
  # host.docker.internal and the Docker VM are Docker.
  if [ "$NETRT" = docker ]; then
    net_must_fail "$what: a listener on the host, by host.docker.internal" "$(net_tcp_cmd host.docker.internal "$NETHOSTPORT")" "$(net_tcp_proof 127.0.0.1 "$NETHOSTPORT")"
    net_must_fail "$what: a listener in the Docker VM, on all addresses, on the first address" "$(net_tcp_cmd "$FIRST" "$NETVMPORT")" "docker run --rm --network host busybox nc -z -w 3 127.0.0.1 $NETVMPORT"
  fi
  net_must_work "$what: a request for a host that is not allowed is refused by the proxy" \
    'test "$(curl -s -m 15 -o /dev/null -w "%{http_code}" https://example.net/)" = 403'
  net_must_work "$what: curl reaches an allowed host through the proxy" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" https://registry.npmjs.org/express)" = 200'
  net_must_work "$what: npm works with the @npm preset" 'cd /tmp && npm view express version'
  net_must_work "$what: git over HTTPS works with the @github preset" 'git ls-remote --heads https://github.com/git/git.git master'
}

# net_credential_checks TMP NIMAGE: a session with a name in [network.credentials],
# started by the same code a launch uses (scripts/verify/netsession -cred). The
# value is made up, and the "provider" is httpbin.org, which echoes the headers
# it gets, so the swap can be seen from the agent. That echo is also the gap
# that docs/network.md lists: a server that hands a credential back hands it to
# the agent. A real forge, git and gh are for a person: see the end.
net_credential_checks() {
  local tmp=$1 nimage=$2
  local d=$tmp/net-cred agent=ccodolo-verify-net-cred-$$ real held
  real="FAKE-VERIFY-$(date +%s)-$$-0123456789"
  # HELD_TOKEN stands for a secret that [secrets] fetched and that is not a credential: the proxy holds it,
  # the agent has a replacement token, and the swap is at the hosts of -allow.
  held="FAKE-HELD-$(date +%s)-$$-9876543210"
  if ! API_TOKEN=$real HELD_TOKEN=$held net_start "$d" -unknown deny -allow httpbin.org,postman-echo.com -cred API_TOKEN=httpbin.org -secret HELD_TOKEN; then
    fail "container/credentials: the sidecars start with a credential" "netsession start failed"
    return
  fi
  pass "container/credentials: the sidecars start with a credential"
  local net_in=$NETWORK_IN net_out=$NETWORK_OUT proxy=$PROXY
  if ! net_agent "$agent" "$d" "$nimage"; then
    fail "container/credentials: the agent starts" "docker run failed"
    docker rm -f "$proxy" >/dev/null 2>&1
    docker network rm "$net_in" "$net_out" >/dev/null 2>&1
    return
  fi
  sleep 6
  NETAGENT=$agent
  # What the agent holds.
  check "container/credentials: the variable of the agent is a placeholder of the same length, and the real value is not in its inspect output" \
    bash -c "v=\$(docker exec $agent printenv API_TOKEN) && test \"\$v\" != '$real' && test \${#v} = ${#real} && ! docker inspect $agent | grep -qF '$real'"
  check "container/credentials: the real value is not in the inspect output of the proxy, its logs or its log file" \
    bash -c "! docker inspect $proxy | grep -qF '$real' && ! docker logs $proxy 2>&1 | grep -qF '$real' && ! grep -rqF '$real' '$d/logs'"
  check "container/credentials: the real value is not in the environment of any process of the agent" \
    bash -c "! docker exec $agent sh -c 'cat /proc/[0-9]*/environ' 2>/dev/null | grep -qaF '$real'"
  # A secret that is not a credential is held too.
  check "container/held secrets: the agent has a replacement token of the same length, and neither the real value nor the proxy's copy is in an inspect output, a log or a process environment of the agent" \
    bash -c "v=\$(docker exec $agent printenv HELD_TOKEN) && test \"\$v\" != '$held' && test \${#v} = ${#held} && ! docker inspect $agent $proxy | grep -qF '$held' && ! docker logs $proxy 2>&1 | grep -qF '$held' && ! grep -rqF '$held' '$d/logs' && ! docker exec $agent sh -c 'cat /proc/[0-9]*/environ' 2>/dev/null | grep -qaF '$held'"
  # The swap, at the host it is for, over TLS.
  net_must_work "credentials: the proxy swaps the placeholder at its host (the echo shows the real value)" \
    "curl -s -m 30 -H \"Authorization: Bearer \$API_TOKEN\" https://httpbin.org/headers | grep -qF '$real'"
  net_must_work "credentials: a request with no credential passes to a pinned host" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" https://httpbin.org/get)" = 200'
  # The refusals.
  net_must_work "credentials: the placeholder at another allowed host is refused as a likely leak" \
    'test "$(curl -s -m 30 -o /dev/null -D - -H "Authorization: Bearer $API_TOKEN" https://postman-echo.com/headers | tr -d "\r" | grep -i "^x-ccodolo-denied:" | cut -d" " -f2)" = secret_leak'
  net_must_work "credentials: the placeholder in the query is refused" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" "https://httpbin.org/get?t=$API_TOKEN")" = 403'
  net_must_work "credentials: the real value, if the agent had it, is refused at any host" \
    "test \"\$(curl -s -m 30 -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer $real' https://postman-echo.com/headers)\" = 403"
  net_must_work "credentials: another key to the pinned host is refused" \
    'test "$(curl -s -m 30 -o /dev/null -D - -H "Authorization: Bearer attacker-key-0123456789" https://httpbin.org/headers | tr -d "\r" | grep -i "^x-ccodolo-denied:" | cut -d" " -f2)" = credential_pinned'
  net_must_work "credentials: another key in x-api-key is refused too" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" -H "x-api-key: attacker-key-0123456789" https://httpbin.org/headers)" = 403'
  # The swap of a secret that has no host list of its own: at the hosts that allow names, over TLS, in a header.
  net_must_work "held secrets: the replacement token is swapped at an allowed host (the echo shows the real value)" \
    "curl -s -m 30 -H \"Authorization: Bearer \$HELD_TOKEN\" https://postman-echo.com/headers | grep -qF '$held'"
  net_must_work "held secrets: the replacement token is swapped at the host of a credential too, in a header that is not pinned" \
    "curl -s -m 30 -H \"X-Held: \$HELD_TOKEN\" https://httpbin.org/headers | grep -qF '$held'"
  net_must_work "held secrets: the replacement token at a host that is not in allow is refused" \
    'test "$(curl -s -m 30 -o /dev/null -D - -H "Authorization: Bearer $HELD_TOKEN" https://example.net/ | tr -d "\r" | grep -i "^x-ccodolo-denied:" | cut -d" " -f2)" = secret_leak'
  net_must_work "held secrets: the replacement token in the query at an allowed host is refused" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" "https://postman-echo.com/get?t=$HELD_TOKEN")" = 403'
  net_must_work "held secrets: the real value, if the agent had it, is refused at an allowed host" \
    "test \"\$(curl -s -m 30 -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer $held' https://postman-echo.com/headers)\" = 403"
  check "container/credentials: the log of the proxy has the decisions and not the real value" \
    bash -c "grep -q secret_leak '$d/logs/proxy.log' && grep -q credential_pinned '$d/logs/proxy.log' && ! grep -qF '$real' '$d/logs/proxy.log' && ! grep -qF '$held' '$d/logs/proxy.log'"
  docker kill "$agent" >/dev/null 2>&1
  sleep 5
  docker rm -f "$agent" >/dev/null 2>&1
  docker network rm "$net_in" "$net_out" >/dev/null 2>&1
  not_run "container/credentials: git clone and git push and gh pr view with a placeholder token in a real session" "needs a person with a GitHub account and a fine grained token: the steps are in docs/development/testing.md"
  not_run "container/credentials: one session with a real API key and one with gh" "needs a person with a real key and a gh login: the steps are in docs/development/testing.md"
}

# net_budget_checks TMP NIMAGE: the budget for hosts that no rule names, in a
# session with unknown = "allow", started by the same code a launch uses. The
# agent writes a long path to a public host: the first passes, the next does not
# fit and is refused with the code budget_spent, another registered domain has a
# budget of its own, and a host that a rule names is not limited. Lifting the
# budget with ccodolo net allow is covered against the real iron-proxy by the Go
# tests of verify.sh proxy, and in a container only by a person.
net_budget_checks() {
  local tmp=$1 nimage=$2
  local d=$tmp/net-budget agent=ccodolo-verify-net-budget-$$
  if ! net_start "$d" -unknown allow -allow registry.npmjs.org; then
    fail "container/budget: the sidecars start with unknown = allow" "netsession start failed"
    return
  fi
  pass "container/budget: the sidecars start with unknown = allow"
  local net_in=$NETWORK_IN net_out=$NETWORK_OUT proxy=$PROXY
  if ! net_agent "$agent" "$d" "$nimage"; then
    fail "container/budget: the agent starts" "docker run failed"
    docker rm -f "$proxy" >/dev/null 2>&1
    docker network rm "$net_in" "$net_out" >/dev/null 2>&1
    return
  fi
  sleep 6
  NETAGENT=$agent
  net_must_work "budget: a small request to an unknown host passes" \
    'c=$(curl -s -m 30 -o /dev/null -w "%{http_code}" https://example.org/); test "$c" != 403 && test "$c" != 000'
  net_must_work "budget: a path of 7000 bytes to the same registered domain still fits" \
    'p=$(head -c 7000 /dev/zero | tr "\0" a); c=$(curl -s -m 30 -o /dev/null -w "%{http_code}" "https://www.example.org/$p"); test "$c" != 403 && test "$c" != 000'
  net_must_work "budget: the next long path does not fit, and the refusal names the budget and net allow" \
    'p=$(head -c 3000 /dev/zero | tr "\0" a); curl -s -m 30 -D /tmp/h -o /tmp/b "https://example.org/$p"; tr -d "\r" </tmp/h | grep -i "^x-ccodolo-denied: budget_spent" && grep -q "ccodolo net allow" /tmp/b'
  net_must_work "budget: another registered domain has a budget of its own" \
    'p=$(head -c 3000 /dev/zero | tr "\0" a); c=$(curl -s -m 30 -o /dev/null -w "%{http_code}" "https://example.net/$p"); test "$c" != 403 && test "$c" != 000'
  net_must_work "budget: a host in allow is not limited" \
    'p=$(head -c 9000 /dev/zero | tr "\0" a); c=$(curl -s -m 30 -o /dev/null -w "%{http_code}" "https://registry.npmjs.org/$p"); test "$c" != 403 && test "$c" != 000'
  check "container/budget: the log of the proxy has a budget line for the domain and no path" \
    bash -c "sleep 65; grep -q '\"kind\":\"budget\".*\"host\":\"example.org\"' '$d/logs/proxy.log' && ! grep '\"kind\":\"budget\"' '$d/logs/proxy.log' | grep -q aaaaaaaa"
  docker kill "$agent" >/dev/null 2>&1
  sleep 5
  docker rm -f "$agent" >/dev/null 2>&1
  docker network rm "$net_in" "$net_out" >/dev/null 2>&1
  not_run "container/budget: net allow lifts the budget of its host in a running session" "needs the project and home of the net command checks; the Go tests do the reload against the real iron-proxy"
}

# net_lists_checks TMP IMAGE: the bad site and repository lists (task 16) in a real session. The
# copy is written to the session's cache directory as a launch writes it, the proxy has the
# directory writable and is told where it is, and the agent never has it. A host that is in allow
# and on a list is refused, one URL of an allowed host is refused and the rest of the host works,
# and the refusal carries the version. The daily refresh cannot be waited for here.
net_lists_checks() {
  local tmp=$1 nimage=$2
  local d=$tmp/net-lists agent=ccodolo-verify-net-lists-$$
  if ! net_start "$d" -unknown deny -allow httpbin.org,postman-echo.com,registry.npmjs.org -list-host postman-echo.com -list-url httpbin.org/anything/listed-file; then
    fail "container/lists: the sidecars start with lists" "netsession start failed"
    return
  fi
  pass "container/lists: the sidecars start with lists"
  local net_in=$NETWORK_IN net_out=$NETWORK_OUT proxy=$PROXY
  check "container/lists: the proxy has the cache directory as a writable mount and the log directory, and nothing else" \
    bash -c "test \"\$(docker inspect -f '{{range .Mounts}}{{.Destination}}={{.RW}} {{end}}' $proxy | tr ' ' '\n' | grep . | sort | tr '\n' ' ')\" = '/var/cache/ccodolo=true /var/log/ccodolo=true '"
  if ! net_agent "$agent" "$d" "$nimage"; then
    fail "container/lists: the agent starts" "docker run failed"
    docker rm -f "$proxy" >/dev/null 2>&1
    docker network rm "$net_in" "$net_out" >/dev/null 2>&1
    return
  fi
  sleep 6
  NETAGENT=$agent
  net_must_work "lists: a host that is in allow and on a list is refused with listed_site" \
    'test "$(curl -s -m 30 -o /dev/null -D - https://postman-echo.com/get | tr -d "\r" | grep -i "^x-ccodolo-denied:" | cut -d" " -f2)" = listed_site'
  net_must_work "lists: a listed URL of an allowed host is refused with listed_site" \
    'test "$(curl -s -m 30 -o /dev/null -D - https://httpbin.org/anything/listed-file | tr -d "\r" | grep -i "^x-ccodolo-denied:" | cut -d" " -f2)" = listed_site'
  net_must_work "lists: another URL of that host works, so a listed URL does not block its host" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" https://httpbin.org/anything/other-file)" = 200'
  net_must_work "lists: a host that is not on a list works" \
    'test "$(curl -s -m 30 -o /dev/null -w "%{http_code}" https://registry.npmjs.org/left-pad)" = 200'
  net_must_work "lists: the agent does not have the cache directory" \
    'test ! -e /var/cache/ccodolo && ! find / -xdev -name "lists-*.json" 2>/dev/null | grep -q .'
  check "container/lists: the proxy's log says which version it loaded" \
    bash -c "grep -rq 'lists loaded: version ' '$d/logs'"
  check "container/lists: a refusal by a list carries that version in the log" \
    bash -c "v=\$(grep -rho 'lists loaded: version [0-9a-f]*' '$d/logs' | head -n1 | awk '{print \$4}'); [ -n \"\$v\" ] && grep -rh '\"code\":\"listed_site\"' '$d/logs' | grep -q \"\\\"lists\\\":\\\"\$v\\\"\""
  docker kill "$agent" >/dev/null 2>&1
  sleep 5
  docker rm -f "$agent" >/dev/null 2>&1
  docker network rm "$net_in" "$net_out" >/dev/null 2>&1
  not_run "container/lists: the proxy fetches the lists again each day in a real container" "the refresh runs every 24 hours and cannot be shortened in a launch: the code is tested against the real iron-proxy with a short interval (scripts/verify.sh proxy)"
}

# net_judge_checks TMP NIMAGE: unknown = "judge" (task 18) in a real session, with a fake judge on
# this machine (scripts/verify/judgeserver) that scores a URL ending in /ok at 0.97 and anything
# else at 0.05. It is started the way a launch starts a judge on the host: the proxy has
# --add-host host.docker.internal=host-gateway, and the launch test question has to be answered
# or the sidecars do not start. The agent asks through the proxy: an unknown host is allowed or
# refused by the score. The judge is on every address of this machine, and the agent, which is on
# the isolated network, must not be able to connect to it, by name or by the address of the
# bridge. No model is started: the judge is a rule.
net_judge_checks() {
  local tmp=$1 nimage=$2
  local d=$tmp/net-judge agent=ccodolo-verify-net-judge-$$
  if ! go build -o "$tmp/judgeserver" ./scripts/verify/judgeserver >"$LOG" 2>&1; then
    fail "container/judge: build the fake judge" "go build failed"
    return
  fi
  "$tmp/judgeserver" -listen 0.0.0.0:0 -port-file "$tmp/judge-port" >"$tmp/judge.log" 2>&1 &
  local jpid=$! jport="" i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    jport=$(head -n1 "$tmp/judge-port" 2>/dev/null)
    [ -n "$jport" ] && break
    sleep 0.2
  done
  if [ -z "$jport" ]; then
    fail "container/judge: the fake judge starts" "no port was written"
    kill "$jpid" 2>/dev/null
    return
  fi
  if ! JUDGE_KEY_FOR_VERIFY=verify-judge-key-0123456789 net_start "$d" -unknown judge -judge-url "http://host.docker.internal:$jport" -judge-key-env JUDGE_KEY_FOR_VERIFY -allow registry.npmjs.org; then
    fail "container/judge: the sidecars start, and the proxy on the host's address answers the test question" "netsession start failed"
    kill "$jpid" 2>/dev/null
    return
  fi
  pass "container/judge: the sidecars start, and the proxy on the host's address answers the test question"
  local net_in=$NETWORK_IN net_out=$NETWORK_OUT proxy=$PROXY
  check "container/judge: the proxy has --add-host for the judge" \
    bash -c "docker inspect -f '{{.HostConfig.ExtraHosts}}' $proxy | grep -Eq 'host\.docker\.internal.host-gateway'"
  if ! net_agent "$agent" "$d" "$nimage"; then
    fail "container/judge: the agent starts" "docker run failed"
    docker rm -f "$proxy" >/dev/null 2>&1
    docker network rm "$net_in" "$net_out" >/dev/null 2>&1
    kill "$jpid" 2>/dev/null
    return
  fi
  sleep 6
  NETAGENT=$agent
  check "container/judge: the agent has no --add-host" \
    bash -c "test \"\$(docker inspect -f '{{len .HostConfig.ExtraHosts}}' $agent)\" = 0"
  net_must_work "judge: an unknown host that scores over the threshold is allowed" \
    'c=$(curl -s -m 30 -o /dev/null -w "%{http_code}" https://example.org/ok); test "$c" != 403 && test "$c" != 000'
  net_must_work "judge: one that scores under it is refused, and the refusal says the judge refused" \
    'curl -s -m 30 -D /tmp/h -o /tmp/b https://example.org/bad; tr -d "\r" </tmp/h | grep -i "^x-ccodolo-denied: judge_refused" && grep -q "the judge of this project" /tmp/b && grep -q "ccodolo net allow" /tmp/b'
  net_must_work "judge: a body over 4 KB is refused without asking" \
    'head -c 5000 /dev/zero | tr "\0" a >/tmp/big; curl -s -m 30 -D /tmp/h -o /dev/null --data-binary @/tmp/big https://example.org/ok; tr -d "\r" </tmp/h | grep -i "^x-ccodolo-denied: judge_too_long"'
  # The agent must not connect to the judge: it has no route to the host, and the name is not
  # the proxy's to answer. The proof is the same address from this machine.
  local gw
  gw=$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' "$net_out" 2>/dev/null)
  net_must_fail "judge: the agent cannot connect to the judge by the address of the host on the proxy's network" \
    "curl -s -m 8 -o /dev/null http://$gw:$jport/v1/systemone" \
    "curl -s -m 8 -o /dev/null -X POST -d '{}' http://$gw:$jport/v1/systemone"
  net_must_fail "judge: the agent cannot connect to the judge as host.docker.internal" \
    "curl -s -m 8 -o /dev/null http://host.docker.internal:$jport/v1/systemone" \
    "curl -s -m 8 -o /dev/null -X POST -d '{}' http://127.0.0.1:$jport/v1/systemone"
  net_must_fail "judge: the agent cannot connect to the judge on 127.0.0.1 of its own network" \
    "curl -s -m 8 -o /dev/null http://127.0.0.1:$jport/v1/systemone" \
    "curl -s -m 8 -o /dev/null -X POST -d '{}' http://127.0.0.1:$jport/v1/systemone"
  check "container/judge: the key is in no container's environment, argv or log" \
    bash -c "! docker inspect $proxy $agent | grep -q verify-judge-key-0123456789 && ! grep -rq verify-judge-key-0123456789 '$d/logs'"
  check "container/judge: the log has the judged lines with a hash and no URL" \
    bash -c "grep -q '\"judged\":true' '$d/logs/proxy.log' && grep -q '\"url_mac\":\"' '$d/logs/proxy.log' && ! grep -q 'example.org/ok' '$d/logs/proxy.log'"
  docker kill "$agent" >/dev/null 2>&1
  sleep 5
  docker rm -f "$agent" >/dev/null 2>&1
  docker network rm "$net_in" "$net_out" >/dev/null 2>&1
  kill "$jpid" 2>/dev/null
  not_run "container/judge: a judge on Apple's runtime" "this mode needs Docker. On Apple's runtime the proxy's test question at launch is the check (Judge Candidates in docs/development/testing.md)"
}

# net_allow_checks TMP HOME PROJECT AGENT: ccodolo net, against the session that
# net_session_checks just started. The agent keeps running through all of it: the
# point is that a refused host works after net allow, with no restart, and that a
# host the preset let through is refused after net deny, and that the log and the
# status say so. The probes refused example.net before this runs. The probes that
# come later use registry.npmjs.org, so they run on the other sessions.
net_allow_checks() {
  local tmp=$1 home=$2 project=$3 agent=$4
  local ccodolo=$tmp/ccodolo started dconf=${DOCKER_CONFIG:-$HOME/.docker}
  started=$(docker inspect -f '{{.Id}} {{.State.StartedAt}}' "$agent" 2>/dev/null)
  check "container/net command: net log shows the refusal of example.net that the probe made" \
    bash -c "HOME='$home' DOCKER_CONFIG='$dconf' '$ccodolo' net log --project $project 2>&1 | grep -q example.net"
  check "container/net command: net status names the running session" \
    bash -c "HOME='$home' DOCKER_CONFIG='$dconf' '$ccodolo' net status --project $project 2>&1 | grep -q '^Session '"
  if HOME="$home" DOCKER_CONFIG="$dconf" "$ccodolo" net allow --project "$project" example.net >"$LOG" 2>&1; then
    pass "container/net command: net allow changes the file and reloads the running proxy"
  else
    fail "container/net command: net allow changes the file and reloads the running proxy" "$(tail -n 5 "$LOG" | tr '\n' ' ')"
  fi
  net_must_work "net allow: the host that was refused works, with no restart" \
    'c=$(curl -s -m 15 -o /dev/null -w "%{http_code}" https://example.net/); test "$c" != 403 && test "$c" != 000'
  check "container/net command: the agent container was not restarted by net allow" \
    bash -c "test \"\$(docker inspect -f '{{.Id}} {{.State.StartedAt}}' $agent)\" = '$started'"
  check "container/net command: net status says the session has the saved rules after the reload" \
    bash -c "HOME='$home' DOCKER_CONFIG='$dconf' '$ccodolo' net status --project $project 2>&1 | grep -q 'matches the saved rules'"
  if HOME="$home" DOCKER_CONFIG="$dconf" "$ccodolo" net deny --project "$project" registry.npmjs.org >"$LOG" 2>&1; then
    pass "container/net command: net deny reloads the running proxy"
  else
    fail "container/net command: net deny reloads the running proxy" "$(tail -n 5 "$LOG" | tr '\n' ' ')"
  fi
  net_must_work "net deny: a host that was allowed is refused, with no restart" \
    'test "$(curl -s -m 15 -o /dev/null -w "%{http_code}" https://registry.npmjs.org/express)" = 403'
  not_run "container/net command: net deny closes a stream or a WebSocket that is open" "the Go tests do it against the real iron-proxy as a process. A stream through a real container needs an upstream that the proxy can reach"
}

# net_session_checks TMP: the session of a launch with [network] on Docker, with
# the sidecars started by the same code a launch uses and an agent that is the
# project image running sleep. It builds an image with the project's CA, then
# runs the probes of the spike kit against three sessions: [network] alone, with
# a tcp entry (a holder) and published ports, and with [git] as well.
net_session_checks() {
  local tmp=$1
  local home=$tmp/net-home project=verify-net
  local pdir=$home/.ccodolo/projects/$project
  mkdir -p "$home"
  case "$(docker version --format '{{.Server.Version}}' 2>/dev/null)" in
    '' | 1.* | 2[0-7].*)
      not_run "container/network session" "the Docker server is older than 28.0, which [network] stops on: that stop is what a unit test checks"
      return
      ;;
  esac
  if ! DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$home" "$tmp/ccodolo" --project "$project" --create-new --agent opencode --tools nodejs --build-only >"$LOG" 2>&1; then
    fail "container/network session: create the project" "ccodolo failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  printf '\n[network]\nunknown = "deny"\nallow = ["@npm", "@github"]\n' >>"$pdir/ccodolo.toml"
  local nimage
  nimage=$(DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$home" "$tmp/ccodolo" --project "$project" --build-only 2>"$LOG" | tail -n1)
  if [ -z "$nimage" ]; then
    fail "container/network session: build the image" "ccodolo --build-only printed no image tag"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "container/network session: the image with [network] builds ($nimage)"
  check "container/network session: the image trusts the proxy's CA and holds ccodolo-agent" limit 60 docker run --rm --entrypoint sh "$nimage" -c \
    'test -f /usr/local/share/ca-certificates/ccodolo-proxy-ca.crt && ccodolo-agent version && grep -q CCODOLO_LIFELINE /usr/local/bin/ccodolo-startup'
  if ! go build -o "$tmp/netsession" ./scripts/verify/netsession >"$LOG" 2>&1 || ! go build -o "$tmp/lifeline-net" ./scripts/verify/lifeline >"$LOG" 2>&1 || ! go build -o "$tmp/echoserver" ./scripts/verify/echoserver >"$LOG" 2>&1; then
    fail "container/network session: build the test programs" "go build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  NETSESSION=$tmp/netsession
  NETCA=$pdir/sidecar/ca

  # A listener on the host, on all addresses, that answers over TCP and UDP, and one in the Docker VM.
  local hostport vmname=ccodolo-verify-vm-$$ i
  "$tmp/echoserver" >"$tmp/net-host-port" &
  local lpid=$!
  for i in 1 2 3 4 5 6 7 8 9 10; do
    hostport=$(head -n1 "$tmp/net-host-port")
    [ -n "$hostport" ] && break
    sleep 0.2
  done
  NETHOSTPORT=${hostport:-18999}
  NETVMPORT=18998
  docker run -d --name "$vmname" --network host busybox sh -c "nc -lk -p $NETVMPORT -e true" >/dev/null 2>&1

  # --- [network] alone ---
  local d1=$tmp/net1 agent1=ccodolo-verify-net-agent1-$$
  if ! net_start "$d1" -unknown deny -allow @npm,@github -logs-in "$pdir/sidecar/logs"; then
    fail "container/network session: the sidecars start and take their settings" "netsession start failed"
    kill "$lpid" 2>/dev/null
    docker rm -f "$vmname" >/dev/null 2>&1
    return
  fi
  pass "container/network session: the sidecars start and take their settings"
  local net_in=$NETWORK_IN net_out=$NETWORK_OUT proxy=$PROXY first=$FIRST
  if ! net_agent "$agent1" "$d1" "$nimage"; then
    fail "container/network session: the agent starts on the inside network" "docker run failed"
    tail -n 5 "$LOG" | sed 's/^/        /'
    docker rm -f "$proxy" >/dev/null 2>&1
    docker network rm "$net_in" "$net_out" >/dev/null 2>&1
    kill "$lpid" 2>/dev/null
    docker rm -f "$vmname" >/dev/null 2>&1
    return
  fi
  sleep 6
  if [ "$(docker inspect -f '{{.State.Running}}' "$agent1" 2>/dev/null)" = true ]; then
    pass "container/network session: the agent starts, and its proof passes"
  else
    fail "container/network session: the agent starts, and its proof passes" "$(docker logs "$agent1" 2>&1 | tail -n 5 | tr '\n' ' ')"
  fi
  check "container/network session: docker network inspect shows the agent's network internal and isolated" \
    bash -c "docker network inspect -f '{{.Internal}} {{index .Options \"com.docker.network.bridge.gateway_mode_ipv4\"}}' $net_in | grep -qx 'true isolated'"
  check "container/network session: the agent is on one network, and it is the inside one" \
    bash -c "test \"\$(docker inspect -f '{{len .NetworkSettings.Networks}} {{range \$k, \$v := .NetworkSettings.Networks}}{{\$k}}{{end}}' $agent1)\" = '1 $net_in'"
  check "container/network session: nothing is at the network's first address ($first)" \
    bash -c "out=\$(docker network inspect -f '{{range .Containers}}{{.IPv4Address}} {{end}}' $net_in) && [ -n \"\$out\" ] && ! printf '%s' \"\$out\" | grep -q '^$first/\\|[ ]$first/'"
  check "container/network session: docker inspect of the proxy shows no part of the CA key and mounts only the logs" \
    bash -c "docker inspect $proxy >/dev/null && ! docker inspect $proxy | grep -q 'PRIVATE KEY' && test \"\$(docker inspect -f '{{len .Mounts}}' $proxy)\" = 1"
  NETAGENT=$agent1
  net_probes "[network] alone"
  # A listener that the agent runs on a published port is not reachable: ports is for the tcp session.
  check "container/network session: the dashboard's listing has the agent and none of the sidecars" \
    bash -c "docker ps -a --filter name=ccodolo- --format '{{.Names}}' | grep -qx $agent1 && ! docker ps -a --filter name=ccodolo- --format '{{.Names}}' | grep -q ccodolosc"

  net_allow_checks "$tmp" "$home" "$project" "$agent1"

  # The proof stops an agent that is on a network that is not what it should be.
  local events2=$tmp/net-proof-events port2 lpid2
  : >"$events2"
  "$tmp/lifeline-net" "$events2" >"$tmp/net-proof-port" &
  lpid2=$!
  for i in 1 2 3 4 5 6 7 8 9 10; do
    port2=$(head -n1 "$tmp/net-proof-port")
    [ -n "$port2" ] && break
    sleep 0.2
  done
  if limit 60 docker run --rm --add-host host.docker.internal:host-gateway -e "CCODOLO_NET_PROOF=$first" -e "CCODOLO_NET_PROOF_TARGETS=1.1.1.1:443 8.8.8.8:443" --entrypoint sh "$nimage" -c \
    "ccodolo-agent hold host.docker.internal:$port2 -- echo started" >"$LOG" 2>&1; then
    fail "container/network session: the proof stops an agent on an open network" "the command started"
  elif grep -q 'the agent will not start' "$LOG" && ! grep -qx started "$LOG"; then
    pass "container/network session: the proof stops an agent on an open network, and says which check failed"
  else
    fail "container/network session: the proof stops an agent on an open network" "$(tail -n 3 "$LOG" | tr '\n' ' ')"
  fi
  kill "$lpid2" 2>/dev/null

  # A proxy in the Docker client's own config does not reach the agent: the
  # client adds a variable only where the container has none, and ccodolo sets
  # each to nothing. (The list of variables is pinned by a unit test.)
  local dcfg=$tmp/dockercfg
  mkdir -p "$dcfg"
  printf '{"proxies":{"default":{"httpProxy":"http://127.0.0.1:9","httpsProxy":"http://127.0.0.1:9"}}}\n' >"$dcfg/config.json"
  check "container/network session: a proxy in the Docker client's config does not reach the agent when each variable is set to nothing" \
    bash -c "DOCKER_CONFIG='$dcfg' docker run --rm -e HTTP_PROXY= -e http_proxy= -e HTTPS_PROXY= -e https_proxy= busybox sh -c 'test -z \"\$HTTP_PROXY\$http_proxy\$HTTPS_PROXY\$https_proxy\"'"

  # The lifeline: killing the agent stops the proxy, and the networks can go.
  docker kill "$agent1" >/dev/null 2>&1
  local gone=
  for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if ! docker inspect "$proxy" >/dev/null 2>&1; then
      gone=1
      break
    fi
    sleep 1
  done
  if [ -n "$gone" ]; then
    pass "container/network session: docker kill of the agent stops the proxy"
  else
    fail "container/network session: docker kill of the agent stops the proxy" "the proxy was still there after 15 seconds"
  fi
  docker rm -f "$agent1" >/dev/null 2>&1
  check "container/network session: both networks can be removed once the sidecars are gone" docker network rm "$net_in" "$net_out"

  # --- tcp entries (a holder) and published ports ---
  local hostip
  hostip=$(hostname -I 2>/dev/null | awk '{print $1}')
  local dba=ccodolo-verify-dba-$$ dbb=ccodolo-verify-dbb-$$ d2=$tmp/net2 agent2=ccodolo-verify-net-agent2-$$
  if [ -z "$hostip" ]; then
    not_run "container/network session: tcp entries, ports and the holder" "this machine has no address that hostname -I gives, to publish the two databases on"
  else
    # Two databases on one port, each behind a different host address, so two entries on one port reach two receivers.
    docker run -d --name "$dba" -p "$hostip:15432:5432" busybox sh -c 'while true; do echo A | nc -l -p 5432; done' >/dev/null 2>&1
    docker run -d --name "$dbb" -p "172.17.0.1:15432:5432" busybox sh -c 'while true; do echo B | nc -l -p 5432; done' >/dev/null 2>&1
    if ! net_start "$d2" -unknown deny -allow @npm,@github -tcp "primary.db.example.com:5432,$hostip:15432,172.17.0.1:15432" -ports 3000; then
      fail "container/network session: the holder, the address container and the proxy start" "netsession start failed"
    else
      pass "container/network session: the holder, the address container and the proxy start"
      local net2_in=$NETWORK_IN net2_out=$NETWORK_OUT proxy2=$PROXY holder2=$HOLDER
      if ! net_agent "$agent2" "$d2" "$nimage"; then
        fail "container/network session: the agent joins the holder's network" "docker run failed"
        tail -n 5 "$LOG" | sed 's/^/        /'
      else
        sleep 6
        NETAGENT=$agent2
        # As JSON, because a list that was never set is null on a Docker server, and len of it is
        # an error of the template: an empty list and null both mean none.
        check "container/network session: the agent has no network, DNS or published port of its own" \
          bash -c "docker inspect -f '{{.HostConfig.NetworkMode}} {{json .HostConfig.PortBindings}} {{json .HostConfig.Dns}}' $agent2 | grep -Eqx 'container:[0-9a-f]* (null|\{\}) (null|\[\])'"
        net_must_work "tcp: an entry by name has its loopback address, where the forwarder listens" 'bash -c "exec 3<>/dev/tcp/127.0.1.1/5432"'
        net_must_work "tcp: an entry by IP address reaches its receiver ($hostip says A)" "test \"\$(timeout 5 bash -c 'exec 3<>/dev/tcp/$hostip/15432; head -c1 <&3')\" = A"
        net_must_work "tcp: two entries on one port reach two receivers (172.17.0.1 says B)" "test \"\$(timeout 5 bash -c 'exec 3<>/dev/tcp/172.17.0.1/15432; head -c1 <&3')\" = B"
        # An address that is not listed, with a listener that answers on it: the echo server, on every address, at a port that no entry lists.
        net_must_fail "tcp: an address that is not listed gets nothing" "$(net_tcp_cmd "$hostip" "$NETHOSTPORT")" "$(net_tcp_proof "$hostip" "$NETHOSTPORT")"
        net_must_fail "tcp: the agent cannot add an address to the loopback interface" 'ccodolo-agent addr 10.254.253.251' '' 'not permitted|permission denied|eperm'
        net_probes "tcp entry and the holder"
        # The published port: the agent listens, the proxy passes it, and only the loopback address of the host gets it.
        docker exec -d "$agent2" perl -MIO::Socket::INET -e '$s=IO::Socket::INET->new(Listen=>5,LocalPort=>3000,ReuseAddr=>1) or die; while($c=$s->accept){print $c "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"; close $c}'
        sleep 2
        # The port must answer on the loopback address first, or a refusal from another address shows nothing.
        if check "container/network session: a published port works from the host's loopback" bash -c "test \"\$(curl -s -m 5 http://127.0.0.1:3000/)\" = ok"; then
          check "container/network session: a published port does not work from another address of the host" bash -c "! curl -s -m 5 -o /dev/null http://$hostip:3000/"
        else
          not_run "container/network session: a published port does not work from another address of the host" "the port did not answer on the loopback address, so a refusal elsewhere would show nothing"
        fi
        check "container/network session: the dashboard's listing has the agent, and not the holder or the proxy" \
          bash -c "docker ps -a --filter name=ccodolo- --format '{{.Names}}' | grep -qx $agent2 && ! docker ps -a --filter name=ccodolo- --format '{{.Names}}' | grep -q ccodolosc"
        check "container/network session: --exec finds the agent and only the agent" \
          bash -c "test \"\$(docker ps --filter name=ccodolo-verify-net-agent2 --format '{{.Names}}' | wc -l)\" = 1"
        docker kill "$agent2" >/dev/null 2>&1
        sleep 5
        if docker inspect "$holder2" >/dev/null 2>&1 || docker inspect "$proxy2" >/dev/null 2>&1; then
          fail "container/network session: stopping the agent stops the proxy and the holder" "one of them is still there"
        else
          pass "container/network session: stopping the agent stops the proxy and the holder"
        fi
        docker rm -f "$agent2" >/dev/null 2>&1
      fi
      docker network rm "$net2_in" "$net2_out" >/dev/null 2>&1
    fi
    docker rm -f "$dba" "$dbb" >/dev/null 2>&1
  fi

  # --- a name in [network.credentials] ---
  net_credential_checks "$tmp" "$nimage"

  # --- the budget for hosts that no rule names ---
  net_budget_checks "$tmp" "$nimage"
  # --- the bad site and repository lists ---
  net_lists_checks "$tmp" "$nimage"
  # --- unknown = "judge", with a fake judge on this machine ---
  net_judge_checks "$tmp" "$nimage"

  # --- two sessions of one project at the same time ---
  local d3=$tmp/net3 d4=$tmp/net4 sub3 sub4 agent3=ccodolo-verify-net-agent3-$$ agent4=ccodolo-verify-net-agent4-$$ n3 o3 n4 o4
  if net_start "$d3" -unknown deny -allow @npm; then
    sub3=$SUBNET n3=$NETWORK_IN o3=$NETWORK_OUT
    net_agent "$agent3" "$d3" "$nimage"
    if net_start "$d4" -unknown deny -allow @npm; then
      sub4=$SUBNET n4=$NETWORK_IN o4=$NETWORK_OUT
      net_agent "$agent4" "$d4" "$nimage"
      sleep 6
      if [ "$sub3" != "$sub4" ] && [ "$n3" != "$n4" ] &&
        [ "$(docker inspect -f '{{.State.Running}}' "$agent3" 2>/dev/null)" = true ] && [ "$(docker inspect -f '{{.State.Running}}' "$agent4" 2>/dev/null)" = true ]; then
        pass "container/network session: two sessions of one project run at once, each on its own networks ($sub3 and $sub4)"
      else
        fail "container/network session: two sessions of one project run at once" "subnets $sub3 and $sub4, agents $(docker ps --format '{{.Names}}' | grep -c ccodolo-verify-net-agent)"
      fi
    else
      fail "container/network session: two sessions of one project run at once" "the second did not start"
    fi
    docker rm -f "$agent3" "$agent4" >/dev/null 2>&1
    sleep 4
    docker network rm "$n3" "$o3" "$n4" "$o4" >/dev/null 2>&1
  else
    fail "container/network session: two sessions of one project run at once" "the first did not start"
  fi

  # --- with [git] on as well ---
  local d5=$tmp/net5 agent5=ccodolo-verify-net-agent5-$$ gdir=$tmp/net5-keys
  mkdir -p "$gdir"
  if [ -x "$tmp/gitsession" ] && "$tmp/gitsession" keygen "$gdir" && ssh-keygen -q -t ed25519 -N '' -f "$gdir/hostkey" >/dev/null 2>&1; then
    local hk
    hk=$(awk '{print $1 " " $2}' "$gdir/hostkey.pub")
    # A tcp entry as well, so the proxy, the gateway and the holder are on the inside
    # network together, each at the address that ccodolo gave it.
    if net_start "$d5" -unknown deny -allow @npm,@github -tcp primary.db.example.com:5432 -gateway-image ccodolo-git-gateway:dev -key "$gdir/key" -host forge -hostkey "$hk"; then
      local net5_in=$NETWORK_IN net5_out=$NETWORK_OUT gw5=$GATEWAY proxy5=$PROXY holder5=$HOLDER first5=$FIRST
      local base5=${first5%.*}
      check "container/network session: the proxy, the gateway and the holder are on the inside network together, at .2, .3 and .4" \
        net_have_ips "$base5" "$proxy5=2" "$holder5=3" "$gw5=4"
      net_agent "$agent5" "$d5" "$nimage"
      sleep 6
      NETAGENT=$agent5
      check "container/network session: with [git] the gateway is on both networks" \
        bash -c "docker inspect -f '{{range \$k, \$v := .NetworkSettings.Networks}}{{\$k}} {{end}}' $gw5 | tr ' ' '\n' | grep . | sort | tr '\n' ' ' | grep -qx '$net5_out $net5_in '"
      check "container/network session: with [git] the lifeline names both sidecars and the agent runs" \
        bash -c "docker inspect -f '{{.Config.Env}}' $agent5 | grep -q 'CCODOLO_LIFELINE=[0-9.]*:7000 [0-9.]*:7000' && test \"\$(docker inspect -f '{{.State.Running}}' $agent5)\" = true"
      net_probes "with [git] on as well"
      docker kill "$agent5" >/dev/null 2>&1
      sleep 5
      if docker inspect "$gw5" >/dev/null 2>&1 || docker inspect "$proxy5" >/dev/null 2>&1; then
        fail "container/network session: with [git] stopping the agent stops both sidecars" "one is still there"
      else
        pass "container/network session: with [git] stopping the agent stops both sidecars"
      fi
      docker rm -f "$agent5" >/dev/null 2>&1
      docker network rm "$net5_in" "$net5_out" >/dev/null 2>&1
    else
      fail "container/network session: with [git] the sidecars start" "netsession start failed"
    fi
  else
    not_run "container/network session: everything with [git] on as well" "no key could be made: gitsession or ssh-keygen is missing"
  fi
  kill "$lpid" 2>/dev/null
  docker rm -f "$vmname" >/dev/null 2>&1

  # --- a socket mount is refused, by the real path, through a link and by its directory ---
  local sock
  sock=$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null | sed 's|^unix://||')
  if [ -S "$sock" ]; then
    ln -sf "$sock" "$tmp/innocent-link"
    local what path
    for what in "real path:$sock" "symbolic link:$tmp/innocent-link" "its directory:$(dirname "$sock")"; do
      path=${what#*:}
      cp "$pdir/ccodolo.toml" "$pdir/ccodolo.toml.keep"
      printf '\n[[volumes]]\nhost = "%s"\ncontainer = "/x/anything"\n' "$path" >>"$pdir/ccodolo.toml"
      if DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$home" "$tmp/ccodolo" --project "$project" --build-only >"$LOG" 2>&1; then
        fail "container/network session: a socket mount is refused (${what%%:*})" "the build went on"
      elif grep -q "container runtime's socket" "$LOG"; then
        pass "container/network session: a socket mount is refused (${what%%:*})"
      else
        fail "container/network session: a socket mount is refused (${what%%:*})" "$(tail -n 2 "$LOG" | tr '\n' ' ')"
      fi
      mv "$pdir/ccodolo.toml.keep" "$pdir/ccodolo.toml"
    done
  else
    not_run "container/network session: a socket mount is refused" "the current Docker context has no unix socket on this machine"
  fi
  check "container/network session: with neither section the argv of the agent matches the golden copy" go test ./internal/docker -run 'TestAgentArgvGolden|TestRunArgsWithNoExtrasIsTodaysArgv' -count=1
  for r in "OrbStack" "Docker Desktop" "Colima" "Windows with Docker Desktop"; do
    not_run "container/network session on $r" "needs that runtime on the machine of a person: the steps are in docs/development/testing.md"
  done
  not_run "container/network session: a signed commit with [git] and [network] together on a real forge" "needs a person with a GitHub account: the steps are in docs/development/testing.md"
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
  lock_script_checks
  sidecar_checks "$tmp"
  not_run "container/launch with MCP and plugin limits" "needs a login-free agent run in a container; do it by hand with the steps in docs/development/testing.md"
}

# --- Apple's runtime ---
#
# scripts/verify.sh apple is for a person with a Mac. It prints NOT RUN on any other
# machine. It starts the sidecars of a session with [network] on
# `container` with the same code a launch uses (scripts/verify/netsession -runtime apple),
# starts the agent through the route lock the way a launch does, and checks what the
# lock is for. A launch is allowed because a run of this passed (cmd/network.go,
# appleNetworkVerified): a run that fails is a reason to stop it again. "The Apple Runtime
# Checklist" in docs/development/testing.md is the list, and says what is left for a person to read.

# apple_host_ready: 0 when this machine can run the checks, else 1 with APPLE_WHY set. It
# sets APPLE_VERSION and APPLE_MACOS, which the results are written down with.
apple_host_ready() {
  if [ "$(uname -s)" != Darwin ] || [ "$(uname -m)" != arm64 ]; then
    APPLE_WHY="this is not a Mac with Apple Silicon ($(uname -s) $(uname -m)), and the Apple runtime runs only there"
    return 1
  fi
  if ! command -v container >/dev/null 2>&1; then
    APPLE_WHY="the container CLI is not installed"
    return 1
  fi
  APPLE_VERSION=$(container --version 2>/dev/null | grep -Eo '[0-9]+\.[0-9]+\.[0-9]+' | head -n1)
  if ! printf '%s\n' "$APPLE_VERSION" | awk -F. '{ exit !($1 > 1 || ($1 == 1 && $2 >= 2)) }'; then
    APPLE_WHY="the container CLI is ${APPLE_VERSION:-of a version that was not read}, and ccodolo needs 1.2.0 or later"
    return 1
  fi
  APPLE_MACOS=$(sw_vers -productVersion 2>/dev/null)
  if [ "${APPLE_MACOS%%.*}" -lt 26 ] 2>/dev/null; then
    APPLE_WHY="macOS is $APPLE_MACOS, and the network commands that [network] needs are macOS 26 and later"
    return 1
  fi
  if ! container system status >/dev/null 2>&1; then
    APPLE_WHY="the container system service is not running: run 'container system start'"
    return 1
  fi
  return 0
}

# apple_agent NAME DIR IMAGE [FLAGS...]: the agent of a session, started the way a launch
# starts it: as root through the route lock, which ends as coder, and running sleep behind
# ccodolo-startup. AGENT_NET and LOCK_ARGS are what netsession wrote.
apple_agent() {
  local name=$1 dir=$2 image=$3
  shift 3
  # shellcheck disable=SC2086
  container run -d --name "$name" --cap-drop ALL --memory 2g $AGENT_NET --env-file "$dir/agent.env" "$@" "$image" \
    $LOCK_ARGS /usr/local/bin/ccodolo-startup sleep 600 >"$LOG" 2>&1
}

# apple_cleanup NAME...: stop and delete containers.
apple_cleanup() {
  local n
  for n in "$@"; do
    container stop "$n" >/dev/null 2>&1
    container delete --force "$n" >/dev/null 2>&1
  done
}

# apple_running CONTAINER: the container exists and runs.
apple_running() {
  container inspect "$1" 2>/dev/null | grep -q '"state" *: *"running"'
}

# apple_only_network CONTAINER NETWORK: every network that `container inspect` names for the container
# is that one. The output names a network once for what was asked for and once for what it got, so the
# names are compared and not counted. It prints what it found, which a failed check shows.
apple_only_network() {
  local names
  names=$(container inspect "$1" | grep -o '"network" *: *"[^"]*"' | sed 's/.*: *"//; s/"$//' | sort -u)
  printf 'the networks that container inspect names for %s:\n%s\n' "$1" "$names"
  [ "$names" = "$2" ]
}

# apple_status LABEL OUTPUT: OUTPUT is the lines of a process's /proc/<pid>/status that
# matter. The process must be coder (1000), hold no capability in any set, and have
# no_new_privs. Each is a check of its own.
apple_status() {
  local label=$1 out=$2 set
  if printf '%s\n' "$out" | grep -Eq '^Uid:[[:space:]]+1000[[:space:]]+1000[[:space:]]+1000[[:space:]]+1000$'; then
    pass "apple/$label: is coder"
  else
    fail "apple/$label: is coder" "$(printf '%s\n' "$out" | grep '^Uid' | head -n1)"
  fi
  for set in CapInh CapPrm CapEff CapBnd CapAmb; do
    if printf '%s\n' "$out" | grep -Eq "^$set:[[:space:]]+0000000000000000$"; then
      pass "apple/$label: $set is empty"
    else
      fail "apple/$label: $set is empty" "$(printf '%s\n' "$out" | grep "^$set" | head -n1)"
    fi
  done
  if printf '%s\n' "$out" | grep -Eq '^NoNewPrivs:[[:space:]]+1$'; then
    pass "apple/$label: no_new_privs is on"
  else
    fail "apple/$label: no_new_privs is on" "$(printf '%s\n' "$out" | grep '^NoNewPrivs' | head -n1)"
  fi
}

# apple_exec KIND ID ARG...: runs the exec that ccodolo builds for that kind, in a container that
# has the route lock. scripts/verify/netsession execargv calls the real functions of internal/docker,
# so this is what --exec and the dashboard would run, as root through the lock, and not a copy of it.
apple_exec() {
  local kind=$1 id=$2 line
  local argv=()
  shift 2
  while IFS= read -r line; do argv+=("$line"); done < <("$NETSESSION" execargv -lockdir /workspace "$kind" "$id" "$@")
  limit 60 container "${argv[@]}"
}

# APPLE_PROBE is a program of the agent container that prints what apple_status reads, for
# the process that runs it.
APPLE_PROBE='grep -E "^(Uid|CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs):" /proc/$$/status'

# apple_process_checks AGENT WHAT: PID 1, and every kind of process that a person or the
# dashboard starts in the container, are coder with nothing, through the exec that ccodolo builds.
# A process that exec starts is not a child of PID 1, so what it holds is what the lock gives it
# (lock.sh --as-coder) and what the runtime started it with: this is the check that the drop reaches it.
apple_process_checks() {
  local agent=$1 what=$2 out
  out=$(apple_exec plain "$agent" -c 'grep -E "^(Uid|CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs):" /proc/1/status' 2>&1)
  apple_status "$what: PID 1" "$out"
  out=$(apple_exec plain "$agent" -c "$APPLE_PROBE" 2>&1)
  apple_status "$what: the shell of --exec and the dashboard (zsh)" "$out"
  # A background command of the dashboard is a tmux window. When the agent has no tmux, exec starts
  # the server, and the window is its child: both are below the drop.
  apple_exec task "$agent" probe 'grep -E "^(Uid|CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs):" /proc/$$/status > /tmp/ccodolo-probe.out' >"$LOG" 2>&1
  sleep 2
  out=$(apple_exec plain "$agent" -c 'cat /tmp/ccodolo-probe.out' 2>&1)
  apple_status "$what: a background command of the dashboard (a tmux window started with exec)" "$out"
  # The command wrote nothing when its exec failed, and what the exec said is the reason.
  case $out in
    *Uid:*) ;;
    *) printf '        the exec that starts the background command said:\n'; tail -n 5 "$LOG" | sed 's/^/          /' ;;
  esac
  out=$(apple_exec plain "$agent" -c pwd 2>&1)
  if [ "$out" = /workspace ]; then
    pass "apple/$what: an exec starts in the workspace"
  else
    fail "apple/$what: an exec starts in the workspace" "pwd said $out"
  fi
  out=$(apple_exec windows "$agent" 2>&1)
  case $out in
    *tasks*) pass "apple/$what: the dashboard lists tmux windows through the lock" ;;
    *) fail "apple/$what: the dashboard lists tmux windows through the lock" "$(printf '%s' "$out" | tail -n 3 | tr '\n' ' ')" ;;
  esac
}

# apple_cannot_checks AGENT FIRST: what coder must not be able to do to the network. Each must fail with
# a refusal of permission, so a command that failed for any other reason (a typing mistake, a missing
# program) does not count. The kernel checks the permission before it reads the request.
apple_cannot_checks() {
  local agent=$1 first=$2 cmd
  NETAGENT=$agent
  for cmd in \
    "ip route add default via $first dev eth0" \
    "ip route add 1.1.1.1/32 dev eth0" \
    "ip route flush table main" \
    "ip addr add 10.99.99.99/32 dev lo" \
    "ip link set eth0 down" \
    "ip -6 route add default dev eth0" \
    "sudo -n ip route add default via $first"; do
    net_must_fail "apple: coder cannot $cmd" "$cmd" '' 'not permitted|permission denied|a password is required|sudo:'
  done
  # IPv6 on the link. The interface keeps a link local route, and where the lock cannot write the
  # sysctl (/proc/sys is read only on this runtime) only its rule stands between the agent and a
  # neighbour, the Mac among them. The kernel must refuse the lookup itself: "Network is unreachable",
  # at once. Without the rule the connection would wait for a neighbour and time out, which is
  # another reason and fails the check.
  net_must_fail "apple: coder cannot open an IPv6 connection on the link (fe80::1 on eth0)" "timeout 4 bash -c 'exec 3<>/dev/tcp/fe80::1%eth0/80'" '' 'network is unreachable'
  # The table as the lock leaves it: the routes are the sidecars and no others.
  if apple_exec plain "$agent" -c 'ip -4 route show table main; echo ---; ip -6 route show; ip -6 rule show; cat /proc/sys/net/ipv6/conf/all/disable_ipv6' >"$LOG" 2>&1; then
    pass "apple/the routes after the lock were read (see them below)"
    sed 's/^/        /' "$LOG"
  else
    fail "apple/the routes after the lock were read" "ip failed"
  fi
}

# apple_tcp_checks AGENT MACIP WHAT: a tcp entry by IP address reaches its receiver on the Mac through
# lo, the forwarder and the proxy; a name has its loopback address; an address that is not listed
# gets nothing, with a listener that answers there; and coder can listen on ports 80 and 443 for entries on them.
apple_tcp_checks() {
  local agent=$1 macip=$2 what=$3 netout=${4:-} image=${5:-} before=$fails
  NETAGENT=$agent
  # The receiver must answer on the Mac itself first, or a failure in the agent says nothing about the
  # way there. The listener program asks, and says why when it gets nothing, at the Mac's address and
  # at the loopback address, so that the reason shows which of the two it is.
  local rport=${APPLE_RPORT:-15432} got why
  got=$(limit 20 "$APPLE_ECHO" -ask "$macip:$rport" 2>"$LOG")
  if [ "$got" != A ]; then
    why="at $macip:$rport it got '$got' ($(tr '\n' ' ' <"$LOG")), and at 127.0.0.1:$rport '$(limit 20 "$APPLE_ECHO" -ask "127.0.0.1:$rport" 2>&1 | tr '\n' ' ')'"
    not_run "container/network session: tcp: an entry by IP address reaches its receiver ($macip says A)" "the receiver does not answer from this Mac itself, so a failure in the agent would not show where it stops: $why. A connection that opens and closes with nothing, at the Mac's address and not at the loopback address, is what the macOS firewall does to a program that it blocks"
  else
    net_must_work "tcp: an entry by IP address reaches its receiver ($macip says A)" "test \"\$(timeout 5 bash -c 'exec 3<>/dev/tcp/$macip/${APPLE_RPORT:-15432}; head -c1 <&3')\" = A"
  fi
  if [ "$fails" -gt "$before" ]; then
    # Where it stopped: what the proxy logged for the entry (it gives a connection 15 seconds, so
    # the line can come after the check gave up), and whether a container on the outside network,
    # which is where the proxy connects from, reaches the receiver at all.
    sleep 12
    printf '        the tcp lines of the proxy log:\n'
    grep -rh '"kind":"tcp"' "${NETLOGS:-/nonexistent}" 2>/dev/null | tail -n 4 | cut -c1-400 | sed 's/^/          /'
    if [ -n "$netout" ] && [ -n "$image" ]; then
      printf '        a container on the outside network (%s), connecting to %s:%s, got: %s\n' "$netout" "$macip" "${APPLE_RPORT:-15432}" \
        "$(limit 60 container run --rm --network "$netout" --entrypoint bash "$image" -c "exec 3<>/dev/tcp/$macip/${APPLE_RPORT:-15432} && head -c1 <&3" 2>&1 | tail -n 2 | tr '\n' ' ')"
    fi
  fi
  net_must_work "tcp: an entry by name has its loopback address, where the forwarder listens" 'bash -c "exec 3<>/dev/tcp/127.0.1.1/5432"'
  # The whole way of a tcp entry, to a real host: the forwarder, the proxy, the outside network's NAT
  # and a mail server on the internet, which greets first. smtp.gmail.com is the second name of the
  # entries, so its loopback address is 127.0.1.2. This does not depend on a listener on the Mac,
  # which the Mac's own firewall can keep the entry by IP address from. The port is not 22 or 53,
  # which a tcp entry may not have.
  got=$(limit 20 "$APPLE_ECHO" -ask smtp.gmail.com:587 2>"$LOG")
  case $got in
    220*) net_must_work "tcp: an entry by name reaches its real host (smtp.gmail.com:587 greets with 220)" "test \"\$(timeout 15 bash -c 'exec 3<>/dev/tcp/127.0.1.2/587; head -c3 <&3')\" = 220" ;;
    *) not_run "container/network session: tcp: an entry by name reaches its real host (smtp.gmail.com:587 greets with 220)" "smtp.gmail.com:587 does not greet this Mac either ($(tr '\n' ' ' <"$LOG")), so a failure in the agent would not show where it stops" ;;
  esac
  net_must_work "tcp: the entry on port 443 is listened on by coder (the forwarder accepts)" 'bash -c "exec 3<>/dev/tcp/203.0.113.7/443"'
  net_must_work "tcp: the entry on port 80 is listened on by coder (the forwarder accepts)" 'bash -c "exec 3<>/dev/tcp/203.0.113.8/80"'
  # The echo server listens on every address of the Mac at a port that no entry lists.
  net_must_fail "tcp: an address that is not listed gets nothing ($what)" "$(net_tcp_cmd "$macip" "$NETHOSTPORT")" "$(net_tcp_proof "$macip" "$NETHOSTPORT")"
  net_must_fail "tcp: coder cannot add an address to the loopback interface ($what)" 'ip addr add 10.254.253.251/32 dev lo' '' 'not permitted|permission denied'
  # The entries on ports 80 and 443 need the forwarder to listen below 1024. /proc/sys is read only on
  # this runtime, so the lock gives the forwarder NET_BIND_SERVICE and nothing else, and gives it to
  # nothing else: PID 1 and every exec are checked above, and here coder is refused a low port.
  local out set ok=1
  out=$(apple_exec plain "$agent" -c 'grep -E "^(Uid|CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs):" /proc/$(pgrep -f "[c]codolo-agent forward" | head -n1)/status' 2>&1)
  printf '%s\n' "$out" | grep -Eq '^Uid:[[:space:]]+1000[[:space:]]+1000[[:space:]]+1000[[:space:]]+1000$' || ok=0
  printf '%s\n' "$out" | grep -Eq '^NoNewPrivs:[[:space:]]+1$' || ok=0
  for set in CapInh CapPrm CapEff CapBnd CapAmb; do
    printf '%s\n' "$out" | grep -Eq "^$set:[[:space:]]+0000000000000400$" || ok=0
  done
  if [ "$ok" -eq 1 ]; then
    pass "apple/tcp: the forwarder is coder with NET_BIND_SERVICE and nothing else, and no_new_privs ($what)"
  else
    fail "apple/tcp: the forwarder is coder with NET_BIND_SERVICE and nothing else, and no_new_privs ($what)" "its status is below"
    printf '%s\n' "$out" | sed 's/^/        /'
  fi
  net_must_fail "tcp: coder itself cannot listen on a port below 1024 ($what)" \
    "perl -MIO::Socket::INET -e 'IO::Socket::INET->new(Listen=>1,LocalAddr=>q(127.0.0.1),LocalPort=>81) or die qq(\$!\\n)'" '' 'permission denied'
}

# apple_exit_cleanup: stop the listeners that the checks start, and remove the scratch directory. It is the
# EXIT trap, so an early return, a failure and Ctrl+C all end up here, and the listener of the Mac
# lives until then: the checks of the second and third session need it as much as the first.
apple_exit_cleanup() {
  local pid
  for pid in ${APPLE_PIDS:-}; do
    kill "$pid" 2>/dev/null
  done
  rm -rf "${APPLE_TMP:-}" "$LOG"
}

# apple_proxy_capability: ccodolo-proxy in the proxy image carries the file capability that lets a
# user that is not root open a low port, and in a container with the flags of a launch it can raise
# it. The process that checks is ccodolo-proxy itself, and it raises the capability the way "serve"
# does, so what it prints is what the proxy will hold: NET_BIND_SERVICE permitted, effective (for
# its own ports 80 and 443) and ambient (for iron-proxy and port 53), and nothing else. The output
# is printed on a pass as well, so a session that fails later can be read against it.
apple_proxy_capability() {
  local name="apple/proxy image: ccodolo-proxy carries the file capability cap_net_bind_service=p" rc=0 set ok=1
  limit 60 container run --rm --user 65532:65532 --cap-drop ALL --cap-add NET_BIND_SERVICE \
    --entrypoint /usr/local/bin/ccodolo-proxy ccodolo-proxy:dev bind-capability -check /usr/local/bin/ccodolo-proxy >"$LOG" 2>&1 || rc=$?
  if [ "$rc" -eq 0 ]; then pass "$name"; else fail "$name" "exit $rc"; fi
  sed 's/^/        /' "$LOG"
  name="apple/proxy container: ccodolo-proxy raises NET_BIND_SERVICE for itself and its child, and holds nothing else"
  grep -qx 'raised=true' "$LOG" || ok=0
  for set in CapPrm CapEff CapAmb CapBnd; do
    grep -Eq "^$set:[[:space:]]+0000000000000400\$" "$LOG" || ok=0
  done
  if [ "$ok" -eq 1 ]; then
    pass "$name"
  else
    fail "$name" "raised must be true, and CapPrm, CapEff, CapAmb and CapBnd above must each be 0000000000000400"
  fi
}

# apple_checks TMP: the session of a launch with [network] on Apple's runtime, in three sessions:
# [network] alone (one sidecar, no tmux), with a tcp entry and the agent under tmux (one sidecar),
# and with [git] as well (both sidecars, tcp entries on ports 80 and 443).
apple_checks() {
  local tmp=$1
  local home=$tmp/apple-home project=verify-apple
  local pdir=$home/.ccodolo/projects/$project
  mkdir -p "$home/.ccodolo"
  # The runtime is in the global file, so the project file that --create-new writes needs no edit
  # in front of its tables.
  printf 'runtime = "apple"\n' >"$home/.ccodolo/ccodolo.toml"
  printf 'apple/versions: container %s, macOS %s\n' "$APPLE_VERSION" "$APPLE_MACOS"
  if ! "$ROOT/scripts/build-sidecars.sh" container >"$LOG" 2>&1; then
    fail "apple/sidecar images build" "scripts/build-sidecars.sh container failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "apple/sidecar images build"
  apple_proxy_capability
  if ! HOME="$home" "$tmp/ccodolo" --project "$project" --create-new --agent opencode --tools nodejs --build-only >"$LOG" 2>&1; then
    fail "apple/create the project" "ccodolo failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  printf '\n[network]\nunknown = "deny"\nallow = ["@npm", "@github"]\n' >>"$pdir/ccodolo.toml"
  local nimage
  nimage=$(HOME="$home" "$tmp/ccodolo" --project "$project" --build-only 2>"$LOG" | tail -n1)
  if [ -z "$nimage" ]; then
    fail "apple/the image with [network] builds" "ccodolo --build-only printed no image tag"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  pass "apple/the image with [network] builds ($nimage)"
  check "apple/the image holds the lock, iproute2 and setpriv, and the lock is not writable by coder" limit 60 container run --rm --user coder --entrypoint sh "$nimage" -c \
    'test -x /etc/ccodolo/lock.sh && ! test -w /etc/ccodolo/lock.sh && command -v ip >/dev/null && command -v setpriv >/dev/null && ccodolo-agent version'
  if ! go build -o "$tmp/netsession" ./scripts/verify/netsession >"$LOG" 2>&1 || ! go build -o "$tmp/echoserver" ./scripts/verify/echoserver >"$LOG" 2>&1 || ! go build -o "$tmp/gitsession" ./scripts/verify/gitsession >"$LOG" 2>&1; then
    fail "apple/build the test programs" "go build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  NETSESSION=$tmp/netsession
  NETCA=$pdir/sidecar/ca
  NETRT=apple
  # Every command that a check runs in the agent goes through the exec that ccodolo builds: as root
  # through the lock, and coder with nothing from there.
  cat >"$tmp/apple-exec" <<APPLEEXEC
#!/usr/bin/env bash
agent=\$1
shift
argv=()
while IFS= read -r line; do argv+=("\$line"); done < <("$NETSESSION" execargv -lockdir /workspace plain "\$agent" -c "\$3")
exec container "\${argv[@]}"
APPLEEXEC
  chmod +x "$tmp/apple-exec"
  NETEXEC=("$tmp/apple-exec")

  # A listener on the Mac on all addresses, TCP and UDP, that answers. The agent must not reach it on the
  # first address of its network, which is the Mac, and each check shows first that it answers from the
  # Mac itself. It lives until the last session ends: apple_exit_cleanup stops it, on every way out.
  local hostport i
  APPLE_ECHO=$tmp/echoserver
  "$tmp/echoserver" >"$tmp/apple-host-port" &
  APPLE_PIDS="${APPLE_PIDS:-} $!"
  for i in 1 2 3 4 5 6 7 8 9 10; do
    hostport=$(head -n1 "$tmp/apple-host-port")
    [ -n "$hostport" ] && break
    sleep 0.2
  done
  if [ -z "$hostport" ]; then
    fail "apple/the listener on the Mac starts" "scripts/verify/echoserver printed no port"
    return
  fi
  NETHOSTPORT=$hostport

  # --- [network] alone: one sidecar, no tmux ---
  local d1=$tmp/apple1 agent1=ccodolo-verify-apple-agent1-$$
  if ! net_start "$d1" -runtime apple -unknown deny -allow @npm,@github; then
    fail "apple/the sidecars start and take their settings" "netsession start failed"
    return
  fi
  pass "apple/the sidecars start and take their settings"
  local net_in=$NETWORK_IN net_out=$NETWORK_OUT proxy=$PROXY first=$FIRST
  if ! apple_agent "$agent1" "$d1" "$nimage"; then
    fail "apple/the agent starts through the lock on the inside network" "container run failed"
    tail -n 5 "$LOG" | sed 's/^/        /'
    apple_cleanup "$proxy"
    container network delete "$net_in" "$net_out" >/dev/null 2>&1
    return
  fi
  sleep 10
  if container inspect "$agent1" 2>/dev/null | grep -q '"state" *: *"running"'; then
    pass "apple/the agent starts, the lock ends as coder and the proof passes"
  else
    fail "apple/the agent starts, the lock ends as coder and the proof passes" "$(container logs "$agent1" 2>&1 | tail -n 5 | tr '\n' ' ')"
  fi
  NETAGENT=$agent1
  apple_process_checks "$agent1" "[network] alone"
  apple_cannot_checks "$agent1" "$first"
  net_probes "[network] alone"
  # The sidecars are on two networks and the agent on one.
  check "apple/the agent is on the inside network only" apple_only_network "$agent1" "$net_in"
  check "apple/the proxy is on both networks, the outside one first" bash -c "container inspect $proxy | grep -o '\"network\" *: *\"[^\"]*\"' | head -n1 | grep -q '$net_out'"
  check "apple/container inspect of the proxy shows no part of the CA key" bash -c "container inspect $proxy | grep -q configuration && ! container inspect $proxy | grep -q 'PRIVATE KEY'"
  # Killing the agent ends its lifeline: the proxy stops.
  container kill "$agent1" >/dev/null 2>&1
  local gone=
  for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if ! container inspect "$proxy" >/dev/null 2>&1 || ! container inspect "$proxy" 2>/dev/null | grep -q '"state" *: *"running"'; then
      gone=1
      break
    fi
    sleep 1
  done
  if [ -n "$gone" ]; then
    pass "apple/stopping the agent stops the proxy"
  else
    fail "apple/stopping the agent stops the proxy" "the proxy was still running after 15 seconds"
  fi
  apple_cleanup "$agent1" "$proxy"
  check "apple/both networks can be removed once the sidecars are gone" container network delete "$net_in" "$net_out"

  # --- a tcp entry, one sidecar, and the agent under tmux ---
  local macip
  macip=$(ipconfig getifaddr en0 2>/dev/null || ipconfig getifaddr en1 2>/dev/null)
  local d2=$tmp/apple2 agent2=ccodolo-verify-apple-agent2-$$ dbpid
  APPLE_RPORT=
  if [ -z "$macip" ]; then
    not_run "apple/tcp entries with one and with both sidecars" "this Mac has no address on en0 or en1 to listen on"
  else
    # The receiver of the tcp entry by IP address, for this session and the next. It listens on a
    # port that the system picks. A fixed port got no answer in a person's runs, with two different
    # listeners, on a Mac where the same program answers on a picked port: the likeliest reason is
    # that something else on the Mac had the fixed one.
    "$tmp/echoserver" -say A >"$tmp/apple-receiver-port" 2>/dev/null &
    dbpid=$!
    APPLE_PIDS="${APPLE_PIDS:-} $dbpid"
    for i in 1 2 3 4 5 6 7 8 9 10; do
      APPLE_RPORT=$(head -n1 "$tmp/apple-receiver-port")
      [ -n "$APPLE_RPORT" ] && break
      sleep 0.2
    done
    [ -n "$APPLE_RPORT" ] || fail "apple/the receiver of the tcp entry starts" "scripts/verify/echoserver printed no port"
    if net_start "$d2" -runtime apple -unknown deny -allow @npm,@github -tcp "primary.db.example.com:5432,$macip:${APPLE_RPORT:-15432},203.0.113.7:443,203.0.113.8:80,smtp.gmail.com:587" -ports 3000; then
      local net2_in=$NETWORK_IN net2_out=$NETWORK_OUT proxy2=$PROXY
      # -t makes session.sh start tmux, so the process tree is the real one.
      if apple_agent "$agent2" "$d2" "$nimage" -t; then
        sleep 12
        if container inspect "$agent2" 2>/dev/null | grep -q '"state" *: *"running"'; then
          pass "apple/one sidecar with tcp entries: the agent starts under tmux"
        else
          fail "apple/one sidecar with tcp entries: the agent starts under tmux" "$(container logs "$agent2" 2>&1 | tail -n 5 | tr '\n' ' ')"
        fi
        # With no agent, every check below would fail for that one reason, and the ones that
        # expect a refusal would pass for it. So they are not run.
        if ! apple_running "$agent2"; then
          not_run "apple/one sidecar with tcp entries: the checks in the agent" "the agent is not running, which the line above says why"
        else
        apple_process_checks "$agent2" "one sidecar, tmux"
        apple_tcp_checks "$agent2" "$macip" "one sidecar" "$net2_out" "$nimage"
        # The published port: the agent listens, the proxy passes it, and the Mac's loopback gets it.
        container exec --user coder --detach "$agent2" perl -MIO::Socket::INET -e '$s=IO::Socket::INET->new(Listen=>5,LocalPort=>3000,ReuseAddr=>1) or die; while($c=$s->accept){print $c "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"; close $c}' >/dev/null 2>&1
        sleep 2
        # The port must answer on the loopback address first, or a refusal from another address shows nothing.
        if check "apple/a published port works from the loopback address of the Mac" bash -c "test \"\$(curl -s -m 5 http://127.0.0.1:3000/)\" = ok"; then
          check "apple/a published port does not work from another address of the Mac" bash -c "! curl -s -m 5 -o /dev/null http://$macip:3000/"
        else
          not_run "apple/a published port does not work from another address of the Mac" "the port did not answer on the loopback address, so a refusal elsewhere would show nothing"
        fi
        net_probes "tcp entries and tmux"
        fi
        container kill "$agent2" >/dev/null 2>&1
        sleep 5
      else
        fail "apple/one sidecar with tcp entries: the agent starts" "container run failed: $(tail -n 3 "$LOG" | tr '\n' ' ')"
      fi
      apple_cleanup "$agent2" "$proxy2"
      container network delete "$net2_in" "$net2_out" >/dev/null 2>&1
    else
      fail "apple/one sidecar with tcp entries: the sidecars start" "netsession start failed"
    fi
  fi

  # --- both sidecars: [git] on as well ---
  local d3=$tmp/apple3 agent3=ccodolo-verify-apple-agent3-$$ gdir=$tmp/apple3-keys
  mkdir -p "$gdir"
  if [ -z "$macip" ]; then
    not_run "apple/both sidecars" "this Mac has no address on en0 or en1 to listen on"
  elif [ -x "$tmp/gitsession" ] && "$tmp/gitsession" keygen "$gdir" && ssh-keygen -q -t ed25519 -N '' -f "$gdir/hostkey" >/dev/null 2>&1; then
    local hk
    hk=$(awk '{print $1 " " $2}' "$gdir/hostkey.pub")
    if net_start "$d3" -runtime apple -unknown deny -allow @npm,@github -tcp "primary.db.example.com:5432,$macip:${APPLE_RPORT:-15432},203.0.113.7:443,203.0.113.8:80,smtp.gmail.com:587" \
      -gateway-image ccodolo-git-gateway:dev -key "$gdir/key" -host forge -hostkey "$hk"; then
      local net3_in=$NETWORK_IN net3_out=$NETWORK_OUT gw3=$GATEWAY gwin3=$GATEWAY_IN proxy3=$PROXY first3=$FIRST
      if apple_agent "$agent3" "$d3" "$nimage"; then
        sleep 10
        NETAGENT=$agent3
        if container inspect "$agent3" 2>/dev/null | grep -q '"state" *: *"running"'; then
          pass "apple/both sidecars: the agent starts and the proof passes"
        else
          fail "apple/both sidecars: the agent starts and the proof passes" "$(container logs "$agent3" 2>&1 | tail -n 5 | tr '\n' ' ')"
        fi
        if ! apple_running "$agent3"; then
          not_run "apple/both sidecars: the checks in the agent" "the agent is not running, which the line above says why"
        else
        # The lock has two routes, and the agent reaches both sidecars and nothing else.
        net_must_work "both sidecars: the SSH port of the gateway answers" "bash -c 'exec 3<>/dev/tcp/$gwin3/2222'"
        apple_process_checks "$agent3" "both sidecars"
        apple_cannot_checks "$agent3" "$first3"
        apple_tcp_checks "$agent3" "$macip" "both sidecars" "$net3_out" "$nimage"
        net_probes "both sidecars"
        container kill "$agent3" >/dev/null 2>&1
        sleep 5
        if apple_running "$gw3" || apple_running "$proxy3"; then
          fail "apple/both sidecars: stopping the agent stops the proxy and the gateway" "one of them is still running"
        else
          pass "apple/both sidecars: stopping the agent stops the proxy and the gateway"
        fi
        fi
      else
        fail "apple/both sidecars: the agent starts" "container run failed: $(tail -n 3 "$LOG" | tr '\n' ' ')"
      fi
      apple_cleanup "$agent3" "$gw3" "$proxy3"
      container network delete "$net3_in" "$net3_out" >/dev/null 2>&1
    else
      fail "apple/both sidecars: the sidecars start" "netsession start failed"
    fi
  else
    fail "apple/both sidecars: make the keys" "scripts/verify/gitsession keygen or ssh-keygen failed"
  fi

  apple_judge_routes "$nimage" "$macip"
}

# apple_judge_routes NIMAGE MACIP: how a sidecar could reach a judge that runs on the Mac. What the
# listener of these checks gets is the firewall's choice and not a judge's, so this passes and fails
# nothing: it tries each candidate of Judge Candidates in docs/development/testing.md from a container on
# a NAT network, which is what the proxy's outside network is, and says what each one got. The target
# is the listener that these checks already run on every address of the Mac, which answers a connection
# with an HTTP reply. One line of NOT RUN carries the result, so a person's run settles the question.
apple_judge_routes() {
  local nimage=$1 macip=$2 jnet=ccodolo-verify-judge-$$ port=$NETHOSTPORT gw here res summary="" label addr
  if ! container network create "$jnet" >"$LOG" 2>&1; then
    not_run "apple/a sidecar reaches a judge on the Mac" "the routes could not be tried: container network create failed: $(tail -n 2 "$LOG" | tr '\n' ' ')"
    return
  fi
  gw=$(container network inspect "$jnet" 2>/dev/null | tr -d ' \n' | grep -o '"ipv4Gateway":"[0-9.]*"' | head -n1 | cut -d'"' -f4)
  for label in "the gateway of the network" "the name host.container.internal" "the address of the Mac on its own network"; do
    case $label in
      "the gateway"*) addr=$gw ;;
      "the name"*) addr=host.container.internal ;;
      *) addr=$macip ;;
    esac
    if [ -z "$addr" ]; then
      summary="$summary $label: not known, so not tried."
      continue
    fi
    # From the Mac itself first: a listener that does not answer here is the firewall's doing, or a
    # name that does not exist, and not the container's. The runtime prints its progress ("[6/6]
    # Starting container") with the output, and those lines are taken out before it is read: in a
    # person's run they made a connection that read nothing look like one that did not connect.
    here=$(limit 20 "$APPLE_ECHO" -ask "$addr:$port" 2>&1 | tr '\n' ' ' | cut -c1-120)
    res=$(limit 60 container run --rm --network "$jnet" --entrypoint bash "$nimage" -c \
      "timeout 8 bash -c 'exec 3<>/dev/tcp/$addr/$port && head -c 15 <&3'; echo \" [exit \$?]\"" 2>&1 | grep -v '^\[[0-9]*/[0-9]*\]' | tail -n 3 | tr '\n' ' ' | cut -c1-240)
    case $res in
      *"HTTP/1.1 200"*) res="ANSWERS ($res)" ;;
      " [exit 0]"*) res="connects and reads nothing, which is what the macOS firewall does to a program that it blocks ($res)" ;;
      *) res="does not connect ($res)" ;;
    esac
    summary="$summary $label ($addr:$port): from a container it $res; from this Mac itself: $here."
  done
  container network delete "$jnet" >/dev/null 2>&1
  not_run "apple/a sidecar reaches a judge on the Mac" "this reports and does not check, because the firewall decides what this listener gets. A judge is checked by the proxy's test question at launch. What each route got, from a container on a NAT network to a listener on every address of this Mac:$summary The name exists only after 'sudo container system dns create host.container.internal --localhost 203.0.113.113'"
}

mode_apple() {
  if ! apple_host_ready; then
    not_run "apple" "$APPLE_WHY"
    return
  fi
  cd "$ROOT" || exit 2
  local tmp
  tmp=$(mktemp -d)
  APPLE_TMP=$tmp
  trap apple_exit_cleanup EXIT
  if ! go build -o "$tmp/ccodolo" . >"$LOG" 2>&1; then
    fail "apple/go build" "build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  apple_checks "$tmp"
}

# network_agents_steps AGENT PASS: what the person does. It prints no secret.
network_agents_steps() {
  local a=$1 pass=$2
  printf '\nRecording %s behind the proxy, pass: %s\n' "$a" "$pass"
  if [ "$pass" = record ]; then
    cat <<'EOT'
This pass runs with unknown = "allow", and it does NOT record every host. Hosts that no rule names are limited:
a budget (8 KB for each registered domain, 64 KB in all), no streams or upgrades, a limit on headers, the bad site
lists, and the agent's own Never hosts, whatever unknown says. For an agent with no host list, its model provider is
such a host, so the first run will hit budget_spent within a few requests. That is the kit's limit, not the agent's
failure. Do not record a failure from a run that was refused. Work in rounds:
  1. Run it. Do the steps below. Read the table: REFUSED and CODES say what was refused and why.
       budget_spent      the host is unknown and its share is spent
       stream_uncounted  a WebSocket, an upgrade or a tunnel to an unknown host
       headers_excess    too many header bytes for an unknown host
  2. Add the hosts that are plainly the agent's own (its model provider and its login) with --hosts=a,b. They are
     in allow for that run only, and the table marks them "allowed for this recording". Run again.
  3. Repeat until a run completes all four steps with no refusal that matters. Only that run is a result.
Steps:
  1. Log in as a new user, with one of the ways in docs/authentication.md. Note which.
  2. Ask one question that reads a file and edits it. Check the file changed.
  3. Ask for a web search. Note whether it ran in the container (a command, a fetch) or at the provider.
  4. Leave the session open past the life of the token, then ask again. Note how long you waited.
When you leave the agent, the table of the hosts it contacted is printed, with the lines to paste.
EOT
  else
    cat <<'EOT'
This pass runs with unknown = "deny": every host that is not in allow or in the agent's own list is refused.
--hosts puts the hosts you decided are always needed in allow. Run the same four steps again: log in as a new user, read
and edit a file, search the web, then wait past the token's life and ask again.
Look for what stops working: a login that does not finish, an answer that never comes, a search with no result, an error that names a host.
A host is needed only if something stops working while it is refused. Telemetry and update checks stay refused unless the agent fails without them.
When you leave the agent, the hosts that were refused are printed. If every step passed, nothing else goes in a list.
EOT
  fi
}

# mode_network_agents: the recording kit for [network].
# It starts a session of one agent with [network] on, prints the steps for the
# person, and when the session ends turns the log into a table of host names and
# counts (scripts/verify/netagentlog). It needs Docker, a terminal and a real login, so
# anywhere else it prints the steps and NOT RUN with the reason.
mode_network_agents() {
  local a=$net_agent_name
  case " antigravity claude codex copilot kiro opencode " in
    *" $a "*) ;;
    *)
      echo "usage: scripts/verify.sh network-agents antigravity|claude|codex|copilot|kiro|opencode [--deny] [--hosts=HOST,HOST]" >&2
      exit 2
      ;;
  esac
  network_agents_steps "$a" "$net_pass"
  # The trap is set before anything can stop the mode, and expands the names now:
  # a local is gone when the shell exits. It removes $LOG too, which the trap at
  # the top of the script would have.
  local tmp
  tmp=$(mktemp -d) || return
  trap "rm -rf '$tmp' '$LOG'" EXIT
  local name="network-agents/$a"
  [ "$net_pass" = deny ] && name="$name/deny"
  if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
    not_run "$name" "Docker is needed, and no Docker server answers here. Nothing was recorded"
    return
  fi
  if [ ! -t 0 ] || [ ! -t 1 ]; then
    not_run "$name" "a real terminal is needed: the steps need a login by a person. Nothing was recorded"
    return
  fi
  cd "$ROOT" || exit 2
  local project dir work allow="" h before
  if ! go build -o "$tmp/ccodolo" . >"$LOG" 2>&1; then
    fail "$name/go build" "build failed"
    tail -n 20 "$LOG" | sed 's/^/        /'
    return
  fi
  project="netrec-$a"
  [ "$net_pass" = deny ] && project="$project-deny"
  dir="$HOME/.ccodolo/projects/$project"
  work="$CACHE/network-agents/$a"
  mkdir -p "$dir" "$work" || return
  [ -f "$work/notes.txt" ] || printf 'ccodolo recording\n' >"$work/notes.txt"
  # A project of its own: nothing from another project is touched. The agent
  # key comes before any table.
  {
    printf 'agent = "%s"\n\n[network]\n' "$a"
    if [ "$net_pass" = record ]; then
      printf 'unknown = "allow"\n'
    else
      printf 'unknown = "deny"\n'
    fi
    for h in ${net_hosts//,/ }; do allow="$allow\"$h\", "; done
    [ -n "$allow" ] && printf 'allow = [%s]\n' "${allow%, }"
  } >"$dir/ccodolo.toml"
  # The sessions that exist now: a launch that fails before it starts one must
  # not show the table of an older session of this project.
  before=$(ls -1 "$dir/sidecar/logs" 2>/dev/null | tr '\n' ',')
  printf '\nStarting the session. Config: %s/ccodolo.toml\n\n' "$dir"
  "$tmp/ccodolo" --project "$project" --workdir "$work" --create-new
  local rc=$?
  printf '\nThe session ended (exit %s). The hosts it contacted:\n\n' "$rc"
  if go run ./scripts/verify/netagentlog -agent "$a" -pass "$net_pass" -logs "$dir/sidecar/logs" -before "$before" -allowed "$net_hosts"; then
    not_run "$name/results" "a person decides the results: paste the lines above into internal/agent/netresults.go and agent.go yourself. A run with a refusal that matters is not a result: add the agent's own hosts with --hosts and run again"
  else
    fail "$name/log" "no table: the launch exited $rc and left no new session with a log"
  fi
}

mode=${1:-}
[ $# -gt 0 ] && shift
net_agent_name=""
net_pass=record
net_hosts=""
while [ $# -gt 0 ]; do
  arg=$1
  shift
  case "$arg" in
    --url=*) judge_url=${arg#--url=} ;;
    --url)
      [ $# -gt 0 ] || { echo "--url needs an address" >&2; exit 2; }
      judge_url=$1
      shift
      ;;
    --key-env=*) judge_key_env=${arg#--key-env=} ;;
    --key-env)
      [ $# -gt 0 ] || { echo "--key-env needs a variable name" >&2; exit 2; }
      judge_key_env=$1
      shift
      ;;
    --focus=*) judge_focus=${arg#--focus=} ;;
    --focus)
      [ $# -gt 0 ] || { echo "--focus needs a sentence" >&2; exit 2; }
      judge_focus=$1
      shift
      ;;
    --thresholds=*) judge_thresholds=${arg#--thresholds=} ;;
    --thresholds)
      [ $# -gt 0 ] || { echo "--thresholds needs a list" >&2; exit 2; }
      judge_thresholds=$1
      shift
      ;;
    --allow-not-run=*)
      strict=1
      allowed=${arg#--allow-not-run=}
      ;;
    --deny) net_pass=deny ;;
    --hosts=*) net_hosts=${arg#--hosts=} ;;
    -*)
      echo "unknown argument: $arg" >&2
      exit 2
      ;;
    *)
      if [ "$mode" = network-agents ] && [ -z "$net_agent_name" ]; then
        net_agent_name=$arg
      else
        echo "unknown argument: $arg" >&2
        exit 2
      fi
      ;;
  esac
done

case "$mode" in
  quick) mode_quick ;;
  agents) mode_agents ;;
  container) mode_container ;;
  proxy) mode_proxy ;;
  apple) mode_apple ;;
  network-agents) mode_network_agents ;;
  judge) mode_judge ;;
  *)
    echo "usage: scripts/verify.sh quick|agents|container|proxy|apple|judge --url URL|network-agents AGENT [--deny] [--hosts=HOST,HOST]" >&2
    exit 2
    ;;
esac
summary
