#!/usr/bin/env bash
# Claude Code Stop hook: run the quick checks when there are uncommitted
# changes, and send Claude back to work if they fail. Claude is sent back once
# per turn, so a failure it cannot fix does not loop.
set -u

grep -q '"stop_hook_active"[[:space:]]*:[[:space:]]*true' && exit 0

cd "$CLAUDE_PROJECT_DIR" || exit 1
[ -n "$(git status --porcelain)" ] || exit 0

if ! out=$(scripts/verify.sh quick 2>&1); then
  printf 'scripts/verify.sh quick failed. Fix it and run it again before you stop.\n\n%s\n' "$out" >&2
  exit 2
fi
