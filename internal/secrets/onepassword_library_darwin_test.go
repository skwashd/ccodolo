//go:build secrets_1password && darwin

package secrets

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeBundle builds <root>/Applications/1Password.app/.../libop_sdk_ipc_client.dylib
// with the modes a real install has, and returns the root and the library
// path. The root is resolved because macOS temp dirs sit behind the /var
// symlink, and the verifier rejects symlinked directories.
func fakeBundle(t *testing.T) (root, lib string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lib = filepath.Join(root, "Applications", sdkLibraryInApp)
	if err := os.MkdirAll(filepath.Dir(lib), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lib, []byte("not really a dylib"), 0o644); err != nil {
		t.Fatal(err)
	}
	chmod(t, lib, 0o644)
	for d := filepath.Dir(lib); d != root; d = filepath.Dir(d) {
		chmod(t, d, 0o755)
	}
	return root, lib
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// recorder stands in for codesign: it records each command and fails with
// out and err when err is set.
type recorder struct {
	calls [][]string
	out   string
	err   error
}

func (r *recorder) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if r.err != nil {
		return []byte(r.out), r.err
	}
	return nil, nil
}

func verifierFor(r *recorder, paths ...string) libraryVerifier {
	return libraryVerifier{
		candidates: func() ([]string, error) { return paths, nil },
		run:        r.run,
	}
}

func TestSDKLibraryRequirement(t *testing.T) {
	const want = `anchor apple generic and certificate leaf[subject.OU] = "2BUA8C4S2C"`
	if sdkLibraryRequirement != want {
		t.Errorf("requirement = %q, want %q", sdkLibraryRequirement, want)
	}
	gotArgs := codesignArgs("/x/lib.dylib")
	wantArgs := []string{"--verify", "--strict", "-R=" + want, "/x/lib.dylib"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("codesign args = %q, want %q", gotArgs, wantArgs)
	}
}

func TestSDKLibraryCandidates(t *testing.T) {
	t.Setenv("HOME", "/Users/someone")
	got, err := sdkLibraryCandidates()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/Applications/1Password.app/Contents/Frameworks/libop_sdk_ipc_client.dylib",
		"/Users/someone/Applications/1Password.app/Contents/Frameworks/libop_sdk_ipc_client.dylib",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("candidates = %q, want %q (the SDK's order)", got, want)
	}
}

func TestVerifyAccepts(t *testing.T) {
	_, lib := fakeBundle(t)
	r := &recorder{}
	got, err := verifierFor(r, lib).verify(context.Background())
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got != lib {
		t.Errorf("verify returned %q, want %q", got, lib)
	}
	want := [][]string{append([]string{"/usr/bin/codesign"}, codesignArgs(lib)...)}
	if !reflect.DeepEqual(r.calls, want) {
		t.Errorf("ran %q, want %q", r.calls, want)
	}
}

func TestVerifyRefuses(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T, root, lib string)
		runErr  error
		runOut  string
		wantErr string
		wantRun bool
	}{
		{
			name:    "codesign exits non-zero",
			runErr:  errors.New("exit status 3"),
			runOut:  "test-requirement: code failed to satisfy specified code requirement(s)",
			wantErr: "failed the signature check (a valid signature from AgileBits, Team ID 2BUA8C4S2C, is required): test-requirement",
			wantRun: true,
		},
		{
			name: "symlink to a file elsewhere",
			setup: func(t *testing.T, root, lib string) {
				other := filepath.Join(root, "elsewhere.dylib")
				if err := os.WriteFile(other, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(lib); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, lib); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "outside",
		},
		{
			name: "app bundle is a symlink",
			setup: func(t *testing.T, root, lib string) {
				app := filepath.Join(root, "Applications", "1Password.app")
				moved := filepath.Join(root, "Other.app")
				if err := os.Rename(app, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, app); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "outside",
		},
		{
			name:    "group-writable library",
			setup:   func(t *testing.T, _, lib string) { chmod(t, lib, 0o664) },
			wantErr: "group- or world-writable",
		},
		{
			name:    "world-writable library",
			setup:   func(t *testing.T, _, lib string) { chmod(t, lib, 0o646) },
			wantErr: "group- or world-writable",
		},
		{
			name:    "world-writable Frameworks",
			setup:   func(t *testing.T, _, lib string) { chmod(t, filepath.Dir(lib), 0o757) },
			wantErr: "Frameworks is group- or world-writable",
		},
		{
			name: "group-writable app bundle",
			setup: func(t *testing.T, root, _ string) {
				chmod(t, filepath.Join(root, "Applications", "1Password.app"), 0o775)
			},
			wantErr: "1Password.app is group- or world-writable",
		},
		{
			name: "not a regular file",
			setup: func(t *testing.T, _, lib string) {
				if err := os.Remove(lib); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(lib, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "not a regular file",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, lib := fakeBundle(t)
			if tt.setup != nil {
				tt.setup(t, root, lib)
			}
			r := &recorder{out: tt.runOut, err: tt.runErr}
			got, err := verifierFor(r, lib).verify(context.Background())
			if err == nil {
				t.Fatalf("verify accepted %s", got)
			}
			if !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), lib) {
				t.Errorf("error = %q, want one naming %s and containing %q", err, lib, tt.wantErr)
			}
			if ran := len(r.calls) > 0; ran != tt.wantRun {
				t.Errorf("codesign ran = %v, want %v", ran, tt.wantRun)
			}
		})
	}
}

func TestVerifyNoLibrary(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	_, err = verifierFor(r, filepath.Join(root, "Applications", sdkLibraryInApp)).verify(context.Background())
	if err == nil || !strings.Contains(err.Error(), "1Password desktop app was not found") {
		t.Errorf("error = %v, want app not found", err)
	}
	if len(r.calls) > 0 {
		t.Errorf("codesign ran with no library: %q", r.calls)
	}
}

// The SDK loads the first candidate that exists, but every one that exists
// is checked, and the first is what verify returns.
func TestVerifyChecksEveryCandidate(t *testing.T) {
	_, first := fakeBundle(t)
	_, second := fakeBundle(t)

	r := &recorder{}
	got, err := verifierFor(r, first, second).verify(context.Background())
	if err != nil || got != first {
		t.Fatalf("verify = %q, %v; want %q", got, err, first)
	}
	if len(r.calls) != 2 {
		t.Errorf("codesign ran %d times, want 2", len(r.calls))
	}

	chmod(t, second, 0o666)
	_, err = verifierFor(&recorder{}, first, second).verify(context.Background())
	if err == nil || !strings.Contains(err.Error(), second) {
		t.Errorf("error = %v, want a refusal naming %s", err, second)
	}
}

func TestRefusedLibraryIsNeverLoaded(t *testing.T) {
	_, lib := fakeBundle(t)
	r := &recorder{err: errors.New("exit status 3")}
	opened := false
	_, err := connectChecked(context.Background(), "work", verifierFor(r, lib).verify,
		func(context.Context, string) (environmentReader, error) {
			opened = true
			return nil, nil
		})
	if err == nil {
		t.Fatal("connectChecked succeeded with a library that failed codesign")
	}
	if opened {
		t.Error("the SDK client was created after codesign refused the library")
	}
	// The refusal already says what to do; explainError leaves it alone.
	if got := explainError(err); got != err {
		t.Errorf("explainError rewrote the refusal: %v", got)
	}
}

func TestExplainLibraryLoad(t *testing.T) {
	_, lib := fakeBundle(t)
	sdkErr := errors.New("failed to open library")
	got := explainLibraryLoad(lib, sdkErr)
	if !errors.Is(got, sdkErr) {
		t.Errorf("explained error does not wrap the SDK's: %v", got)
	}
	msg := got.Error()
	for _, want := range []string{
		"the 1Password app's SDK library " + lib + " could not be loaded",
		"Check, in order:",
		"Integrate with 1Password SDKs",
		"com.apple.security.cs.disable-library-validation",
		`codesign -d --entitlements - "$(which ccodolo)"`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
	// The fake library is not a Mach-O file, so there is no arch mismatch.
	if strings.Contains(msg, "Rosetta") {
		t.Errorf("message has the Rosetta item without a mismatch:\n%s", msg)
	}
	if again := explainError(got); again != got {
		t.Errorf("explainError rewrote the checklist: %v", again)
	}

	other := errors.New("desktop app connection channel is closed")
	if got := explainLibraryLoad(lib, other); got != other {
		t.Errorf("explainLibraryLoad changed an unrelated error: %v", got)
	}
}

// thinMachO is a 64-bit Mach-O header with no load commands.
func thinMachO(cpu uint32) []byte {
	var b bytes.Buffer
	for _, v := range []uint32{0xfeedfacf, cpu, 0, 6 /* MH_DYLIB */, 0, 0, 0, 0} {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	return b.Bytes()
}

// fatMachO wraps thin headers for cpus in a universal file.
func fatMachO(cpus ...uint32) []byte {
	var head, body bytes.Buffer
	_ = binary.Write(&head, binary.BigEndian, []uint32{0xcafebabe, uint32(len(cpus))})
	offset := uint32(8 + 20*len(cpus))
	for _, cpu := range cpus {
		thin := thinMachO(cpu)
		_ = binary.Write(&head, binary.BigEndian, []uint32{cpu, 0, offset + uint32(body.Len()), uint32(len(thin)), 0})
		body.Write(thin)
	}
	head.Write(body.Bytes())
	return head.Bytes()
}

func TestRosettaMismatch(t *testing.T) {
	const arm64, amd64 = 0x0100000c, 0x01000007
	tests := []struct {
		name   string
		file   []byte
		goarch string
		want   bool
	}{
		{"arm64 library, x86_64 ccodolo", thinMachO(arm64), "amd64", true},
		{"arm64 library, arm64 ccodolo", thinMachO(arm64), "arm64", false},
		{"x86_64 library, x86_64 ccodolo", thinMachO(amd64), "amd64", false},
		{"universal library, x86_64 ccodolo", fatMachO(arm64, amd64), "amd64", false},
		{"universal arm64-only library, x86_64 ccodolo", fatMachO(arm64), "amd64", true},
		{"not Mach-O", []byte("not really a dylib"), "amd64", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "lib.dylib")
			if err := os.WriteFile(path, tt.file, 0o644); err != nil {
				t.Fatal(err)
			}
			if got := rosettaMismatch(path, tt.goarch); got != tt.want {
				t.Errorf("rosettaMismatch = %v, want %v", got, tt.want)
			}
		})
	}
}

// The tests below run the real /usr/bin/codesign.

// TestRealCodesignRefusesOtherTeam checks the requirement against a binary
// with a valid signature from another team: a copy of Apple's /bin/ls.
func TestRealCodesignRefusesOtherTeam(t *testing.T) {
	if _, err := os.Stat(codesignPath); err != nil {
		t.Skip("no codesign")
	}
	data, err := os.ReadFile("/bin/ls")
	if err != nil {
		t.Skip("no /bin/ls to copy")
	}
	path := filepath.Join(t.TempDir(), "ls")
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// The copy's signature is valid, so a refusal below is the requirement.
	if out, err := runCommand(ctx, codesignPath, "--verify", "--strict", path); err != nil {
		t.Skipf("the copy of /bin/ls does not verify on its own: %v: %s", err, out)
	}
	if out, err := runCommand(ctx, codesignPath, codesignArgs(path)...); err == nil {
		t.Errorf("codesign accepted an Apple binary against the AgileBits requirement: %s", out)
	}
}

// TestRealSDKLibrary verifies the installed 1Password app's library. CI has
// no 1Password app, so this runs only on a developer's Mac.
func TestRealSDKLibrary(t *testing.T) {
	if _, err := os.Stat("/Applications/1Password.app"); err != nil {
		t.Skip("1Password.app is not installed in /Applications")
	}
	path, err := checkSDKLibrary(context.Background())
	if err != nil {
		t.Fatalf("checkSDKLibrary: %v", err)
	}
	t.Logf("verified %s", path)
}
