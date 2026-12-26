# Secrets Providers and the 1Password Build

How `[secrets]` is built and shipped. What it does for a user is in
[Secrets](../secrets.md). The rules that protect a secret's value are in
[Security](../SECURITY.md#rules-the-code-keeps).

## Providers Are Opt In at Build Time

Secrets providers are opt in at build time. The convention is one build tag and one release build per provider: `secrets_1password` and `ccodolo-1password` today.

A tagged provider file only calls `secrets.Register` from `init`; the registry, spec parsing, fetch and conflict checks in `internal/secrets` are always built and must not import a provider SDK.

A new provider adds a tagged file, an entry in `knownProviders` (`internal/secrets/secrets.go`) and in `config.SecretProviderNames` (a test keeps the two in step), a goreleaser build, and the tagged runs in `validate.yml`.

A default build must still be able to validate a config that has `[secrets]`, and to run `--exec` and `--build-only` against it: `cmd/root.go` calls `secrets.Lookup` only when a container is about to launch.

## Why 1Password Is a Separate Build

1Password is a separate build, not part of the default one, because the SDK links its 9.5 MB WASM core even though desktop app mode never uses it: the stripped binary goes from about 8 MB to about 26 MB. Desktop app mode also needs cgo on macOS and Linux (the SDK `dlopen`s the app's `libop_sdk_ipc_client`), and the default build does not use cgo.

## Linking the macOS Build

The macOS `ccodolo-1password` builds link with `-linkmode=internal`. They are cross compiled on Linux with `zig cc`, and zig has no macOS SDK stubs, so external linking fails on `-lresolv`, CoreFoundation and Security; Go's internal linker only records those system library paths.

Do not remove the flag without a macOS SDK on the runner.

darwin/arm64 also needs `release/macos-frameworks`: Go's `runtime/cgo` links `-framework CoreFoundation` there, and if go build cannot link it, it marks `runtime/cgo` as needing external linking and refuses `-linkmode=internal`

## The One Entitlement

The signed macOS `ccodolo-1password` build has exactly one entitlement, `com.apple.security.cs.disable-library-validation` (`release/macos-entitlements/`, its own `notarize.macos` entry). Without it the hardened runtime refuses the app's `libop_sdk_ipc_client.dylib`, which AgileBits signs and ccodolo's team does not. Because it turns library validation off for the whole process, `internal/secrets/onepassword_library_darwin.go` restores the Team ID check for that one library before the SDK loads it, and fails closed.

Do not add other entitlements (above all not `allow-dyld-environment-variables`), do not drop the hardened runtime, do not give the default build the entitlement, and do not add a switch that skips the check.

The SDK picks the library path itself (`find1PasswordLibPath`), so the candidate list mirrors it: recheck it when the SDK is upgraded.

## How Secret Values Travel

Secret values travel in one way only: `docker.Run` adds them to the environment handed to the runtime CLI (`execCLI`'s `extraEnv`, merged by `mergeEnv`) and `runArgs` emits a bare `-e NAME`. `runArgs` is given names, never values, so a value cannot reach argv.

Do not `os.Setenv` them, write them to a file, or print them in an error.

`passthrough_vars` uses the same bare `-e NAME` on both runtimes.
