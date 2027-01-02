//go:build !secrets_1password

package gitkey

import (
	"context"
	"strings"
	"testing"
)

// In a default build an op:// key stops with the message that [secrets] gives,
// from CheckBuild before any image build, and from Load.
func TestOnePasswordNeedsItsBuild(t *testing.T) {
	const ref = "op://Private/GitHub/private key"
	const want = "this build of ccodolo has no 1password support; install the ccodolo-1password build"

	if err := CheckBuild(ref); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), ref) {
		t.Errorf("CheckBuild = %v, want one with %q", err, want)
	}
	if _, err := Load(context.Background(), ref, nil); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Load = %v, want one with %q", err, want)
	}
	if err := CheckBuild("~/.ssh/id_ed25519"); err != nil {
		t.Errorf("CheckBuild of a path = %v, want nil", err)
	}
}
