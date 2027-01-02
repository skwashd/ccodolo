#!/usr/bin/env bash
# Build the sidecar images.
#
#   scripts/build-sidecars.sh [docker|container]
#       A development build. Builds ccodolo-git-gateway:dev (and
#       ccodolo-proxy:dev, once sidecar/proxy exists) in the local image store
#       for the architecture of this machine, which is the one the runtime runs
#       images for. A development build of ccodolo never pulls: it uses these.
#
#   scripts/build-sidecars.sh stage OUTDIR [amd64|arm64...]
#       Makes the build context of each image under OUTDIR/<image name>/ for
#       each architecture (both when none is given), and builds nothing. The
#       release job and validate.yml hand each context to buildx with the
#       Dockerfile at sidecar/<image>/Dockerfile. This is the one definition of
#       what goes into an image: the Go programs are static, so they are cross
#       compiled here and the image is assembled without emulation.
#
# The context of an image holds bin/<arch>/<program> for each program, and
# run-ccodolo. The Dockerfile copies bin/$TARGETARCH, which BuildKit sets. The
# proxy's Dockerfile also runs bin/$BUILDARCH/ccodolo-proxy in a build step, so
# the architecture of the machine that builds has to be one of those staged: a
# development build stages exactly that one, and the release stages both.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
USAGE="usage: scripts/build-sidecars.sh [docker|container] | scripts/build-sidecars.sh stage OUTDIR [amd64|arm64...]"

MODE=${1:-docker}
case "$MODE" in
  docker | container | stage) ;;
  *)
    echo "$USAGE" >&2
    exit 2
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

# extra_files NAME: files that an image carries as they are, which are its
# licences. They go in the root of its context.
extra_files() {
  case "$1" in
    # The licence of iron-proxy is the one next to the copy of its proto.
    ccodolo-proxy) echo internal/decisiond/proto/LICENSE.iron-proxy ;;
  esac
}

# stage_context NAME CTX "ARCH..." PACKAGE...: build the Go packages for linux/ARCH
# into CTX/bin/ARCH, and make the empty directory the Dockerfile copies.
stage_context() {
  local name=$1 ctx=$2 arches=$3 pkg arch file
  shift 3
  # An image built from scratch has no directories. This empty one, mode 0700,
  # is what a Dockerfile copies to make /run/ccodolo for the control socket.
  mkdir -m 0700 "$ctx/run-ccodolo"
  for file in $(extra_files "$name"); do cp "$ROOT/$file" "$ctx/$(basename "$file")"; done
  for arch in $arches; do
    mkdir -p "$ctx/bin/$arch"
    for pkg in "$@"; do
      (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags "-s -w" -o "$ctx/bin/$arch/$(out_name "$pkg")" "./$pkg")
    done
  done
}

# images: one "NAME DIR PACKAGE..." line for each image that can be built. The
# helper is in every image. A main package under the image's own directory is
# added when there is one: the proxy has its own.
images() {
  local gw=(sidecar/agent-helper)
  if compgen -G "$ROOT/sidecar/git-gateway/*.go" >/dev/null; then gw+=(sidecar/git-gateway); fi
  echo "ccodolo-git-gateway sidecar/git-gateway ${gw[*]}"
  if [ -f "$ROOT/sidecar/proxy/Dockerfile" ]; then
    local px=(sidecar/agent-helper)
    if compgen -G "$ROOT/sidecar/proxy/*.go" >/dev/null; then px+=(sidecar/proxy); fi
    echo "ccodolo-proxy sidecar/proxy ${px[*]}"
  else
    echo "skipped ccodolo-proxy: sidecar/proxy does not exist yet" >&2
  fi
}

if [ "$MODE" = stage ]; then
  OUT=${2:-}
  [ -n "$OUT" ] || {
    echo "$USAGE" >&2
    exit 2
  }
  shift 2
  ARCHES=${*:-amd64 arm64}
  for a in $ARCHES; do
    case "$a" in
      amd64 | arm64) ;;
      *)
        echo "$USAGE" >&2
        exit 2
        ;;
    esac
  done
  mkdir -p "$OUT"
  while read -r name dir pkgs; do
    [ -n "$name" ] || continue
    mkdir "$OUT/$name"
    # shellcheck disable=SC2086
    stage_context "$name" "$OUT/$name" "$ARCHES" $pkgs
    echo "staged $name in $OUT/$name for $ARCHES (Dockerfile: $dir/Dockerfile)"
  done < <(images)
  exit 0
fi

RUNTIME=$MODE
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

while read -r name dir pkgs; do
  [ -n "$name" ] || continue
  ctx=$(mktemp -d)
  # shellcheck disable=SC2086
  stage_context "$name" "$ctx" "$GOARCH" $pkgs
  "$RUNTIME" build -f "$ROOT/$dir/Dockerfile" -t "$name:dev" "$ctx"
  rm -rf "$ctx"
  echo "built $name:dev"
done < <(images)
