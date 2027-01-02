#!/usr/bin/env bash
# Regenerates ../transformv1 from the iron-proxy proto. Run it with
# `go generate ./internal/decisiond`. It needs, on the PATH:
#
#   protoc 37.1             from github.com/protocolbuffers/protobuf releases
#   protoc-gen-go v1.36.12  go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
#   protoc-gen-go-grpc v1.6.2
#                           go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
#
# It refuses a proto that is not the one in SOURCE.md.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"

want=7a47034c89081111b43b742ff399192489fb22173b36336e184a924b89aa0a86
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum transform/v1/transform.proto | cut -d' ' -f1)
else
  got=$(shasum -a 256 transform/v1/transform.proto | cut -d' ' -f1)
fi
[ "$got" = "$want" ] || { echo "transform.proto is not the iron-proxy file in SOURCE.md" >&2; exit 1; }

[ "$(protoc --version)" = "libprotoc 37.1" ] || { echo "need protoc 37.1" >&2; exit 1; }

# The go_package option in the proto names iron-proxy's module. The M option
# puts the generated code in this repository instead, and leaves the proto
# itself untouched.
out=../transformv1
pkg=github.com/skwashd/ccodolo/internal/decisiond/transformv1
protoc \
  --proto_path=. \
  --go_out="$out" --go_opt=paths=source_relative \
  --go_opt="Mtransform/v1/transform.proto=$pkg" \
  --go-grpc_out="$out" --go-grpc_opt=paths=source_relative \
  --go-grpc_opt="Mtransform/v1/transform.proto=$pkg" \
  transform/v1/transform.proto
# paths=source_relative puts the files under transform/v1, so move them up.
mv "$out"/transform/v1/*.go "$out"/
rmdir "$out"/transform/v1 "$out"/transform
