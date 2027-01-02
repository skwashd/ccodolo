#!/usr/bin/env bash
# Build the sidecar images for a development build of ccodolo.
#
#   scripts/build-sidecars.sh [docker|container]
#
# A development build never pulls: it uses ccodolo-git-gateway:dev (and
# ccodolo-proxy:dev, once sidecar/proxy exists) from the local image store.
# The programs are static, for the architecture of this machine, which is the
# one the runtime runs images for.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
RUNTIME=${1:-docker}
case "$RUNTIME" in
  docker | container) ;;
  *)
    echo "usage: scripts/build-sidecars.sh [docker|container]" >&2
    exit 2
    ;;
esac
command -v "$RUNTIME" >/dev/null 2>&1 || {
  echo "$RUNTIME is not installed" >&2
  exit 1
}

case "$(uname -m)" in
  x86_64 | amd64) GOARCH=amd64 ;;
  arm64 | aarch64) GOARCH=arm64 ;;
  *)
    echo "unsupported architecture: $(uname -m)" >&2
    exit 1
    ;;
esac

# out_name PACKAGE: the helper is written as ccodolo-agent, and any other
# program under its own directory name.
out_name() {
  case "$1" in
    sidecar/agent-helper) echo ccodolo-agent ;;
    sidecar/git-gateway) echo ccodolo-git-gateway ;;
    sidecar/proxy) echo ccodolo-proxy ;;
    *) basename "$1" ;;
  esac
}

# build_image NAME DIR PACKAGE...: build the Go packages for linux/$GOARCH
# into a fresh context, then the image from DIR/Dockerfile.
build_image() {
  local name=$1 dir=$2
  shift 2
  local ctx pkg
  ctx=$(mktemp -d)
  # An image built from scratch has no directories. This empty one, mode 0700,
  # is what a Dockerfile copies to make /run/ccodolo for the control socket.
  mkdir -m 0700 "$ctx/run-ccodolo"
  # Files that the image carries as they are: its licences.
  for f in ${EXTRA_FILES[@]+"${EXTRA_FILES[@]}"}; do cp "$ROOT/$f" "$ctx/$(basename "$f")"; done
  for pkg in "$@"; do
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" go build -trimpath -ldflags "-s -w" -o "$ctx/$(out_name "$pkg")" "./$pkg")
  done
  "$RUNTIME" build -f "$ROOT/$dir/Dockerfile" -t "$name:dev" "$ctx"
  rm -rf "$ctx"
  echo "built $name:dev"
}

# The helper is in every image. A main package under the image's own directory
# is added when there is one: the gateway and the proxy land there in their own tasks.
gw=(sidecar/agent-helper)
if compgen -G "$ROOT/sidecar/git-gateway/*.go" >/dev/null; then gw+=(sidecar/git-gateway); fi
EXTRA_FILES=()
build_image ccodolo-git-gateway sidecar/git-gateway "${gw[@]}"

if [ -f "$ROOT/sidecar/proxy/Dockerfile" ]; then
  px=(sidecar/agent-helper)
  if compgen -G "$ROOT/sidecar/proxy/*.go" >/dev/null; then px+=(sidecar/proxy); fi
  # The licence of iron-proxy is the one next to the copy of its proto.
  EXTRA_FILES=(internal/decisiond/proto/LICENSE.iron-proxy)
  build_image ccodolo-proxy sidecar/proxy "${px[@]}"
else
  echo "skipped ccodolo-proxy: sidecar/proxy does not exist yet"
fi
