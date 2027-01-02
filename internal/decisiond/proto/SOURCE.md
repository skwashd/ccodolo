# Source of the Proto

`transform/v1/transform.proto` is a byte for byte copy of
`proto/transform/v1/transform.proto` from
[paradigmxyz/iron-proxy](https://github.com/paradigmxyz/iron-proxy) at commit
`d115109`. iron-proxy is Apache 2.0 licensed: its licence is in
`LICENSE.iron-proxy`. The repository moved from `ironsh/iron-proxy`, which redirects to it. The proto still says
`github.com/ironsh/iron-proxy` in its `go_package` line, because that is the Go module path of the
project at this commit, and the file is a byte for byte copy. Do not edit the proto. Change the commit here and
the SHA256 in `generate.sh` when a new iron-proxy is pinned, and read its
transform source again.

SHA256 of the proto: `7a47034c89081111b43b742ff399192489fb22173b36336e184a924b89aa0a86`

The release that the proxy sidecar runs (see `internal/ironpin`) has the same proto,
with the same checksum. It does not have every fix of that commit: see
`ironpin.ForwardsBodyRemainder`.

To fetch it again:

```sh
curl -sSfL https://raw.githubusercontent.com/paradigmxyz/iron-proxy/d115109/proto/transform/v1/transform.proto
```

The Go files in `../transformv1` are generated from it by `generate.sh`.
