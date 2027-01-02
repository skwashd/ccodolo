#!/usr/bin/env bash
# run-judge.sh: start Strands Decider on this machine, as a judge for unknown = "judge" and for
# scripts/verify.sh judge. It is for a person: it installs a Python package from PyPI and downloads
# a model of several GB from Hugging Face on the first run, and no check calls it.
#
#   scripts/run-judge.sh [--model NAME] [--device mps|mlx|cpu|cuda] [--port N] [--host ADDRESS]
#
# It runs in the foreground until Ctrl-C. In another terminal:
#
#   scripts/verify.sh judge --url http://localhost:8000
#
# The server has no authentication, so it listens on 127.0.0.1 unless --host says otherwise. Give
# another address only on a network that you trust.
#
# Environment:
#   CCODOLO_JUDGE_MODEL    the model, when --model is not given
#   CCODOLO_JUDGE_VERSION  the strands-decider release to install (default: the one below)
#   CCODOLO_JUDGE_DIR      where the package is installed (default ~/.cache/ccodolo-verify/strands-decider)
#   HF_HOME                where Hugging Face keeps the model (its own default is ~/.cache/huggingface)
set -euo pipefail

# The release this script was written against. The maintainer has started a judge with it on a
# Mac: see docs/development/testing.md.
VERSION=${CCODOLO_JUDGE_VERSION:-0.5.0}
# The smallest current model. Its publisher says it serves on a CPU.
model=${CCODOLO_JUDGE_MODEL:-StrandsAgents/strands-decider-E2B-gemma4-v2-2611}
device=""
port=8000
host=127.0.0.1
DIR=${CCODOLO_JUDGE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/ccodolo-verify/strands-decider}

usage() {
  echo "usage: scripts/run-judge.sh [--model NAME] [--device mps|mlx|cpu|cuda] [--port N] [--host ADDRESS]" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case $1 in
    --model=*) model=${1#--model=} ;;
    --device=*) device=${1#--device=} ;;
    --port=*) port=${1#--port=} ;;
    --host=*) host=${1#--host=} ;;
    --model | --device | --port | --host)
      [ $# -ge 2 ] || usage
      case $1 in
        --model) model=$2 ;;
        --device) device=$2 ;;
        --port) port=$2 ;;
        --host) host=$2 ;;
      esac
      shift
      ;;
    *) usage ;;
  esac
  shift
done

case $port in
  '' | *[!0-9]*) echo "run-judge: --port must be a number" >&2; exit 2 ;;
esac

# Without --device the server picks cuda, then mps, then cpu. mlx is only for the Qwen model on
# Apple Silicon and needs an extra package.
extra=""
case $device in
  "" | mps | cpu | cuda) ;;
  mlx) extra="[mlx]" ;;
  *) echo "run-judge: --device must be mps, mlx, cpu or cuda" >&2; exit 2 ;;
esac
spec="strands-decider$extra==$VERSION"

args=(serve "$model" --host "$host" --port "$port")
[ -z "$device" ] || args+=(--device "$device")

echo "run-judge: $spec, model $model, on http://$host:$port" >&2
echo "run-judge: the first run downloads the package and the model. Stop it with Ctrl-C." >&2
if [ "$host" != 127.0.0.1 ] && [ "$host" != localhost ]; then
  echo "run-judge: the server has no authentication, and $host may be reachable from other machines." >&2
fi

# uv brings its own Python, so prefer it.
if command -v uv >/dev/null 2>&1; then
  exec uv tool run --python '>=3.11' --from "$spec" strands-decider "${args[@]}"
fi

# Otherwise a venv, with a Python that is new enough for the package.
python=""
for candidate in python3.13 python3.12 python3.11 python3; do
  if command -v "$candidate" >/dev/null 2>&1 &&
    "$candidate" -c 'import sys; sys.exit(0 if sys.version_info >= (3, 11) else 1)' 2>/dev/null; then
    python=$candidate
    break
  fi
done
if [ -z "$python" ]; then
  echo "run-judge: needs uv, or Python 3.11 or later. Install uv (https://docs.astral.sh/uv/) and run this again." >&2
  exit 1
fi

venv=$DIR/venv-$VERSION$extra
if [ ! -x "$venv/bin/strands-decider" ]; then
  mkdir -p "$DIR"
  "$python" -m venv "$venv"
  "$venv/bin/python" -m pip install --quiet --upgrade pip
  "$venv/bin/python" -m pip install "$spec"
fi
exec "$venv/bin/strands-decider" "${args[@]}"
