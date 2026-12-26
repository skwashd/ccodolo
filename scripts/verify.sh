#!/usr/bin/env bash
# Self-verification for CCoDoLo. See AGENTS.md ("scripts/verify.sh").
#
#   scripts/verify.sh quick      vet, tests and lint with and without secrets_1password, Windows build
#   scripts/verify.sh agents     real pinned agents against dummy MCP servers (no Docker, no credentials)
#                                --allow-not-run=NAME[,NAME...] makes every other NOT RUN a FAIL (for CI)
#   scripts/verify.sh container  build an image and run basic checks inside it (needs Docker)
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
  not_run "agents/antigravity" "Antigravity is not pinned and needs a login: its mcp_config.json was checked with 'antigravity mcp list' (no login), but not the cover, which needs a session. Steps: sign in, set mcp = [] in a project, put a server in the repository's .agents/mcp_config.json, run /mcp in the session"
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
