#!/usr/bin/env bash
# Self-verification for CCoDoLo. See AGENTS.md ("scripts/verify.sh").
#
#   scripts/verify.sh quick      vet, tests and lint with and without secrets_1password, Windows build
#   scripts/verify.sh agents     real pinned agents against dummy MCP servers (no Docker, no credentials)
#                                --allow-not-run=NAME[,NAME...] makes every other NOT RUN a FAIL (for CI)
#   scripts/verify.sh container  build an image and run basic checks inside it, with and without a sidecar section (needs Docker)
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
  check "container/default image is unchanged: no helper, no lifeline" limit 60 docker run --rm --entrypoint sh "$image" -c \
    'test ! -e /usr/local/bin/ccodolo-agent && ! grep -q CCODOLO_LIFELINE /usr/local/bin/ccodolo-startup'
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
