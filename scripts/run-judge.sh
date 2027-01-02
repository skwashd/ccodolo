#!/usr/bin/env bash
# run-judge.sh: start Strands Decider on this machine, as a judge for unknown = "judge" and for
# scripts/verify.sh judge. It is for a person: it installs a Python package from PyPI and downloads
# a model of several GB from Hugging Face on the first run, and no check calls it.
#
#   scripts/run-judge.sh [--model NAME] [--device mps|mlx|cpu|cuda] [--port N] [--host ADDRESS] [--no-apple-dns]
#
# It runs in the foreground until Ctrl-C, and says when the model has answered a first question:
# launch after that line, because a cold model can be too slow for the test question of a launch.
# In another terminal:
#
#   scripts/verify.sh judge --url http://localhost:8000
#
# The server has no authentication, so it listens on 127.0.0.1 unless --host says otherwise. Give
# another address only on a network that you trust.
#
# On a Mac with Apple's container runtime it first makes the name host.docker.internal for
# containers, when the name is not there yet, with
#
#   sudo container system dns create host.docker.internal --localhost 203.0.113.113
#
# so that a judge on 127.0.0.1 can be reached from the proxy sidecar as
# url = "http://host.docker.internal:PORT". sudo asks for your password. The rule is for the whole
# Mac: every container on it can then reach every server that listens on 127.0.0.1 of the Mac,
# not only the judge. An agent that ccodolo runs with [network] on cannot, because the proxy
# refuses it. --no-apple-dns leaves the rule alone. To remove it:
#
#   sudo container system dns delete host.docker.internal
#
# Environment:
#   CCODOLO_JUDGE_MODEL    the model, when --model is not given
#   CCODOLO_JUDGE_VERSION  the strands-decider release to install (default: the one below)
#   CCODOLO_JUDGE_HOST_ADDRESS  the address that the rule gives the name (default 203.0.113.113)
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
apple_dns=1
HOST_NAME=host.docker.internal
HOST_ADDRESS=${CCODOLO_JUDGE_HOST_ADDRESS:-203.0.113.113}
DIR=${CCODOLO_JUDGE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/ccodolo-verify/strands-decider}

usage() {
  echo "usage: scripts/run-judge.sh [--model NAME] [--device mps|mlx|cpu|cuda] [--port N] [--host ADDRESS] [--no-apple-dns]" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case $1 in
    --model=*) model=${1#--model=} ;;
    --device=*) device=${1#--device=} ;;
    --port=*) port=${1#--port=} ;;
    --host=*) host=${1#--host=} ;;
    --no-apple-dns) apple_dns=0 ;;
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

# On a Mac with Apple's runtime: the name that a sidecar reaches this judge by. The header says
# what the rule opens. A failure here is not the judge's, so the judge still starts.
if [ "$apple_dns" = 1 ] && [ "$(uname -s)" = Darwin ] && command -v container >/dev/null 2>&1; then
  if container system dns list 2>/dev/null | grep -qw "$HOST_NAME"; then
    echo "run-judge: containers on Apple's runtime reach this judge as http://$HOST_NAME:$port" >&2
  else
    echo "run-judge: making the name $HOST_NAME for containers on Apple's runtime, which needs sudo:" >&2
    echo "run-judge:   sudo container system dns create $HOST_NAME --localhost $HOST_ADDRESS" >&2
    echo "run-judge: every container on this Mac can then reach every server on 127.0.0.1 of the Mac. --no-apple-dns skips this." >&2
    if sudo container system dns create "$HOST_NAME" --localhost "$HOST_ADDRESS" >&2; then
      echo "run-judge: containers on Apple's runtime reach this judge as http://$HOST_NAME:$port" >&2
    else
      echo "run-judge: the name was not made, so a sidecar on Apple's runtime cannot reach this judge. The judge starts anyway." >&2
    fi
  fi
fi

# Ask the judge one question as soon as it answers, so that the model is warm before a launch. A
# cold model can take longer on its first answer than the 5 seconds that a launch gives its test
# question, and the launch then stops. This runs beside the server, which takes over this process
# below, and ends when the judge has answered, when the server has gone, or after half an hour.
warm() {
  local server=$1 at=$host waited=0 code
  case $at in 0.0.0.0 | '' | '::') at=127.0.0.1 ;; esac
  command -v curl >/dev/null 2>&1 || return 0
  while [ "$waited" -lt 1800 ] && kill -0 "$server" 2>/dev/null; do
    code=$(curl -s -m 120 -o /dev/null -w '%{http_code}' -H 'content-type: application/json' \
      -d '{"state":"A first question, to warm the model.","questions":{"warm":{"type":"noul","instructions":"Is this a question?"}}}' \
      "http://$at:$port/v1/systemone" 2>/dev/null) || code=000
    if [ "$code" = 200 ]; then
      echo "run-judge: the judge answered a first question, so the model is warm. A launch can use it now." >&2
      return 0
    fi
    sleep 2
    waited=$((waited + 2))
  done
}
warm $$ &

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
