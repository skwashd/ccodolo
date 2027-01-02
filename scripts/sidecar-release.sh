#!/usr/bin/env bash
# What the release does with the sidecar images on the registry. It needs
# docker with buildx, and jq.
#
#   scripts/sidecar-release.sh lookup REPOSITORY VERSION
#       Prints the digest of the multi platform index REPOSITORY:VERSION and
#       exits 0. Exits 3 and prints nothing when that tag does not exist. Any
#       other failure (no login, no such repository, no network) exits 1: it
#       is never taken for "does not exist", because a push would follow.
#
#   scripts/sidecar-release.sh check BINARY VERSION
#       Runs BINARY version, the released ccodolo, and fails unless each image
#       it names is REPOSITORY:VERSION@sha256:... with a digest that the
#       registry gives for REPOSITORY:VERSION today, for both platforms.
#
# Release rule: a version tag never moves to a different digest. The release
# job calls lookup before it builds, and check once goreleaser is done.
set -euo pipefail

# The images a release publishes: the label that "ccodolo version" prints
# before "image:", and the repository.
IMAGES=(
  "git gateway|docker.io/skwashd/ccodolo-git-gateway"
  "proxy|docker.io/skwashd/ccodolo-proxy"
)

PLATFORMS=(linux/amd64 linux/arm64)

die() {
  echo "sidecar-release: $*" >&2
  exit 1
}

# platforms_missing REF: prints each platform of PLATFORMS that the index REF
# lacks. A single platform manifest has no manifests list, so all are missing.
platforms_missing() {
  local ref=$1 raw p
  raw=$(docker buildx imagetools inspect --raw "$ref") || die "cannot read $ref"
  for p in "${PLATFORMS[@]}"; do
    echo "$raw" | jq -e --arg os "${p%/*}" --arg arch "${p#*/}" \
      '[.manifests[]? | select(.platform.os == $os and .platform.architecture == $arch)] | length > 0' >/dev/null || echo "$p"
  done
}

lookup() {
  local repo=$1 version=$2 err out digest
  err=$(mktemp)
  # {{json .Manifest}} is the descriptor of the top of the tag. For an index
  # that is the index itself, so .digest is the digest of the multi platform
  # index and not of one platform's manifest.
  if out=$(docker buildx imagetools inspect "$repo:$version" --format '{{json .Manifest}}' 2>"$err"); then
    digest=$(echo "$out" | jq -er '.digest') || die "no digest in the answer for $repo:$version"
    case "$digest" in
      sha256:????????????????????????????????????????????????????????????????) ;;
      *) die "not a digest: $digest" ;;
    esac
    local missing
    missing=$(platforms_missing "$repo@$digest" | tr '\n' ' ')
    [ -z "$missing" ] || die "$repo:$version exists but is not an index for ${missing}"
    rm -f "$err"
    echo "$digest"
    return 0
  fi
  # buildx says "...: not found" when the repository is there and the tag is not.
  if grep -q ': not found' "$err"; then
    rm -f "$err"
    return 3
  fi
  cat "$err" >&2
  rm -f "$err"
  die "could not look up $repo:$version"
}

check() {
  local binary=$1 version=$2 entry label repo out line ref digest now
  out=$("$binary" version) || die "$binary version failed"
  echo "$out"
  for entry in "${IMAGES[@]}"; do
    label=${entry%%|*}
    repo=${entry#*|}
    line=$(echo "$out" | grep "^$label image: " || true)
    [ -n "$line" ] || die "ccodolo version has no \"$label image:\" line"
    ref=$(echo "$line" | sed -E "s/^$label image: //; s/ \(.*//")
    case "$ref" in
      "$repo:$version@sha256:"????????????????????????????????????????????????????????????????) ;;
      *) die "$label image is \"$ref\", want $repo:$version@sha256:<digest>: the binary was built without the digest" ;;
    esac
    digest=${ref#*@}
    now=$(lookup "$repo" "$version") || die "the registry has no $repo:$version"
    [ "$digest" = "$now" ] || die "$label image: the binary has $digest, the registry has $now for $repo:$version"
    echo "ok: $label image $ref matches the registry"
  done
}

case "${1:-}" in
  lookup)
    [ $# -eq 3 ] || die "usage: lookup REPOSITORY VERSION"
    lookup "$2" "$3"
    ;;
  check)
    [ $# -eq 3 ] || die "usage: check BINARY VERSION"
    check "$2" "$3"
    ;;
  *)
    die "usage: sidecar-release.sh lookup REPOSITORY VERSION | check BINARY VERSION"
    ;;
esac
