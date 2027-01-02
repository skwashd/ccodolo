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

## Reading One Secret

A provider can also read one secret by reference. `secrets.SecretResolver` is an optional interface beside `Provider`, with `ResolveSecret(ctx, ref) (string, error)`, and `secrets.ResolveSecret(ctx, provider, ref)` calls it with the same wait as `Resolve`: a timeout or Ctrl+C ends it even when the provider is stuck on an approval prompt. A build without the provider gives the `Lookup` error that names the build to install.

The 1Password provider reads an `op://vault/item/field` reference through the same desktop app client as `Fetch`, so the macOS library check still runs before the client opens. The account is `OP_ACCOUNT`. The SDK returns a string, so the value cannot be cleared from memory. `internal/gitkey` uses this to read an SSH key for `[git]`.

### Checking a Real SSH Key

The tests use a fake client. Reading a key from a real 1Password account is not tested, and a person has to check it. You need the 1Password desktop app, signed in, with Settings, Developer, Integrate with 1Password SDKs turned on, and an SSH Key item.

1. On Linux, run the test below as it is. On macOS, an unsigned test binary is refused by the library check, so check a signed `ccodolo-1password` release build once task 06 launches the gateway.
2. Run `OP_ACCOUNT=<account name> go test -tags secrets_1password ./internal/gitkey -run TestLoadRealOnePassword -v` with `CCODOLO_TEST_OP_KEY="op://<vault>/<item>/private key"` set. The test is skipped without that variable.
3. Expect 1Password to ask for approval, then the test to print the key type and the SHA256 fingerprint. Never the key. Compare the fingerprint with the one the item shows.
4. Run it again with `?ssh-format=openssh` on the end of the reference. The fingerprint must be the same.
5. Point it at a login item's password field. Expect "not a private key file" and no part of the value.

## How Secret Values Travel

Secret values travel in one way only: `docker.Run` adds them to the environment handed to the runtime CLI (`execCLI`'s `extraEnv`, merged by `mergeEnv`) and `runArgs` emits a bare `-e NAME`. `runArgs` is given names, never values, so a value cannot reach argv.

Do not `os.Setenv` them, write them to a file, or print them in an error.

`passthrough_vars` uses the same bare `-e NAME` on both runtimes.
