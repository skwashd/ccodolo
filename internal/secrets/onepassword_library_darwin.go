//go:build secrets_1password && darwin

package secrets

import (
	"context"
	"debug/macho"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// The macOS release of ccodolo-1password is signed with the hardened runtime
// and the com.apple.security.cs.disable-library-validation entitlement (see
// .goreleaser.yml). Without that entitlement, library validation lets a
// hardened process load only libraries signed by Apple or by its own Team ID.
// The 1Password app's SDK library is signed by AgileBits, so dlopen fails.
// The entitlement turns library validation off for the whole process, so
// checkSDKLibrary puts the Team ID check back for the one library ccodolo
// means to load. It runs before the SDK client is created, so before any
// secret is fetched, and nothing is loaded if it fails.
//
// Residual risk: the file could be replaced in the short window between the
// check and the SDK's dlopen. Closing that window needs loading from a
// verified file descriptor, which neither dlopen nor the SDK offers.
// Replacing files inside an installed 1Password.app already needs a way past
// macOS App Management protection, which is outside ccodolo's threat model.

const (
	// sdkLibraryTeamID is AgileBits' Apple Team ID, from `codesign -dvv` of
	// libop_sdk_ipc_client.dylib: "Authority=Developer ID Application:
	// AgileBits Inc. (2BUA8C4S2C)" and "TeamIdentifier=2BUA8C4S2C".
	sdkLibraryTeamID = "2BUA8C4S2C"

	// sdkLibraryInApp is where the SDK looks for the library inside an
	// Applications folder. From onepassword-sdk-go v0.5.0,
	// internal/shared_lib_core.go, find1PasswordLibPath. Check it again when
	// the SDK is upgraded.
	sdkLibraryInApp = "1Password.app/Contents/Frameworks/libop_sdk_ipc_client.dylib"

	// sdkLibraryRequirement accepts a signature that chains to Apple's root
	// and whose leaf certificate belongs to AgileBits' team. It does not pin
	// the code identifier: if AgileBits renamed it, every user would break.
	sdkLibraryRequirement = `anchor apple generic and certificate leaf[subject.OU] = "` + sdkLibraryTeamID + `"`

	// codesignPath is absolute so that PATH cannot select another program.
	codesignPath    = "/usr/bin/codesign"
	codesignTimeout = 10 * time.Second
)

// codesignArgs is the codesign command line that checks path against
// sdkLibraryRequirement. With "-R=", codesign reads the requirement as text;
// without the "=" it reads a file of that name.
func codesignArgs(path string) []string {
	return []string{"--verify", "--strict", "-R=" + sdkLibraryRequirement, path}
}

// commandRunner runs a program, with no shell, and returns its combined
// output. Tests replace it.
type commandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// Nothing from the user's environment reaches codesign.
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	return cmd.CombinedOutput()
}

// libraryVerifier checks the SDK library before the SDK loads it.
type libraryVerifier struct {
	// candidates returns the paths the SDK tries, in the SDK's order.
	candidates func() ([]string, error)
	run        commandRunner
}

var sdkLibraryVerifier = libraryVerifier{candidates: sdkLibraryCandidates, run: runCommand}

// checkSDKLibrary verifies the 1Password app's SDK library and returns the
// path the SDK will load. The SDK does not let the caller choose the path,
// so this checks the same candidates the SDK tries, in the same order.
func checkSDKLibrary(ctx context.Context) (string, error) {
	return sdkLibraryVerifier.verify(ctx)
}

// sdkLibraryCandidates mirrors find1PasswordLibPath in the SDK.
func sdkLibraryCandidates() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("finding the 1Password app's SDK library: %w", err)
	}
	return []string{
		filepath.Join("/Applications", sdkLibraryInApp),
		filepath.Join(home, "Applications", sdkLibraryInApp),
	}, nil
}

// verify checks every candidate that exists and returns the first of them,
// which is the one the SDK loads: the SDK takes the first candidate that
// os.Stat finds. The later ones are checked too, so that if the first
// disappears before the SDK looks, the SDK can only fall back to a checked
// library. Any failure refuses; there is no fallthrough to loading.
func (v libraryVerifier) verify(ctx context.Context) (string, error) {
	paths, err := v.candidates()
	if err != nil {
		return "", err
	}
	first := ""
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return "", refuseLibrary(p, err.Error())
		}
		if err := v.verifyOne(ctx, p); err != nil {
			return "", err
		}
		if first == "" {
			first = p
		}
	}
	if first == "" {
		return "", &explainedError{msg: fmt.Sprintf(
			"the 1Password desktop app was not found (no SDK library at %s); install it, then %s",
			strings.Join(paths, " or "), integrateHint)}
	}
	return first, nil
}

// verifyOne checks one candidate: where it really is, who can write to it,
// and who signed it.
func (v libraryVerifier) verifyOne(ctx context.Context, path string) error {
	dir := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return refuseLibrary(path, err.Error())
	}
	// Comparing with the unresolved directory also rejects a symlink
	// anywhere in the directory chain, such as a linked 1Password.app.
	if filepath.Dir(resolved) != dir {
		return refuseLibrary(path, fmt.Sprintf("it resolves to %s, outside %s", resolved, dir))
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return refuseLibrary(path, err.Error())
	}
	if !info.Mode().IsRegular() {
		return refuseLibrary(path, resolved+" is not a regular file")
	}
	if err := notGroupOrWorldWritable(resolved, info); err != nil {
		return refuseLibrary(path, err.Error())
	}
	// Frameworks, Contents and 1Password.app.
	bundle := filepath.Dir(filepath.Dir(dir))
	for d := dir; ; d = filepath.Dir(d) {
		info, err := os.Lstat(d)
		if err != nil {
			return refuseLibrary(path, err.Error())
		}
		if !info.IsDir() {
			return refuseLibrary(path, d+" is not a directory")
		}
		if err := notGroupOrWorldWritable(d, info); err != nil {
			return refuseLibrary(path, err.Error())
		}
		if d == bundle || d == filepath.Dir(d) {
			break
		}
	}

	ctx, cancel := context.WithTimeout(ctx, codesignTimeout)
	defer cancel()
	out, err := v.run(ctx, codesignPath, codesignArgs(resolved)...)
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if ctx.Err() != nil {
			detail = fmt.Sprintf("codesign did not finish within %s", codesignTimeout)
		} else if detail == "" {
			detail = err.Error()
		}
		return refuseLibrary(path, fmt.Sprintf(
			"it failed the signature check (a valid signature from AgileBits, Team ID %s, is required): %s; reinstall the 1Password app",
			sdkLibraryTeamID, detail))
	}
	return nil
}

func notGroupOrWorldWritable(path string, info fs.FileInfo) error {
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is group- or world-writable (mode %v)", path, info.Mode().Perm())
	}
	return nil
}

func refuseLibrary(path, reason string) error {
	return &explainedError{msg: fmt.Sprintf("refusing to load the 1Password app's SDK library %s: %s", path, reason)}
}

// explainLibraryLoad turns the SDK's bare "failed to open library" into the
// loader's own reason and a checklist. path has passed checkSDKLibrary.
func explainLibraryLoad(path string, err error) error {
	if !strings.Contains(err.Error(), "failed to open library") {
		return err
	}
	reason := probeLibraryLoad(path)
	if reason == "" {
		reason = "failed to open library (the SDK does not report why)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the 1Password app's SDK library %s could not be loaded: %s\nCheck, in order:", path, reason)
	n := 0
	item := func(s string) {
		n++
		fmt.Fprintf(&b, "\n  %d. %s", n, s)
	}
	if rosettaMismatch(path, runtime.GOARCH) {
		item("this ccodolo is running as x86_64 (under Rosetta), and the library has only arm64 code; " +
			"run ccodolo natively, not with arch -x86_64 or from a Rosetta terminal")
	}
	item(integrateHint)
	item("the library passed ccodolo's signature check, so this ccodolo binary may lack the " +
		"com.apple.security.cs.disable-library-validation entitlement. Official release builds have it; " +
		"go install builds do not use the hardened runtime and do not need it; a re-signed binary must keep it. " +
		`Check with: codesign -d --entitlements - "$(which ccodolo)"`)
	return &explainedError{msg: b.String(), err: err}
}

// rosettaMismatch reports whether an x86_64 ccodolo is trying to load a
// library that has arm64 code but no x86_64 code. On Apple Silicon that means
// ccodolo runs under Rosetta. Any doubt reports false.
func rosettaMismatch(path, goarch string) bool {
	if goarch != "amd64" {
		return false
	}
	cpus, err := machoCPUs(path)
	if err != nil {
		return false
	}
	return cpus[macho.CpuArm64] && !cpus[macho.CpuAmd64]
}

// machoCPUs returns the architectures in a thin or universal Mach-O file.
func machoCPUs(path string) (map[macho.Cpu]bool, error) {
	cpus := map[macho.Cpu]bool{}
	fat, err := macho.OpenFat(path)
	if err == nil {
		defer func() { _ = fat.Close() }()
		for _, a := range fat.Arches {
			cpus[a.Cpu] = true
		}
		return cpus, nil
	}
	if !errors.Is(err, macho.ErrNotFat) {
		return nil, err
	}
	f, err := macho.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	cpus[f.Cpu] = true
	return cpus, nil
}
