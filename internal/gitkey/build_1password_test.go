//go:build secrets_1password

package gitkey

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestCheckBuildPassesWithTheProvider(t *testing.T) {
	if err := CheckBuild("op://Private/GitHub/private key"); err != nil {
		t.Errorf("CheckBuild in a secrets_1password build = %v, want nil", err)
	}
}

// TestLoadRealOnePassword is the manual check in docs/development/secrets.md.
// It needs the 1Password desktop app and an SSH key item, so it is skipped
// unless CCODOLO_TEST_OP_KEY names one. It prints the fingerprint, never the key.
func TestLoadRealOnePassword(t *testing.T) {
	ref := os.Getenv("CCODOLO_TEST_OP_KEY")
	if ref == "" {
		t.Skip("set CCODOLO_TEST_OP_KEY=op://<vault>/<item>/private key to run this against 1Password")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	k, err := Load(ctx, ref, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Logf("read a %s key with fingerprint %s", k.Type(), k.Fingerprint())
}
