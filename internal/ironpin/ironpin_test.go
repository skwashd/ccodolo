package ironpin

import (
	"regexp"
	"strings"
	"testing"
)

func TestPinsLookRight(t *testing.T) {
	hex := regexp.MustCompile(`^[0-9a-f]{64}$`)
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Version) || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(Commit) {
		t.Errorf("version %q commit %q", Version, Commit)
	}
	if !strings.HasPrefix(ImageDigest, "sha256:") || !hex.MatchString(strings.TrimPrefix(ImageDigest, "sha256:")) {
		t.Errorf("image digest %q", ImageDigest)
	}
	for arch, a := range Archives {
		if !strings.Contains(a.Name, Version) || !strings.Contains(a.Name, "linux_"+arch) || !hex.MatchString(a.SHA256) || !hex.MatchString(a.Binary) {
			t.Errorf("%s: %+v", arch, a)
		}
	}
	if len(Archives) != 2 {
		t.Errorf("want amd64 and arm64, got %d archives", len(Archives))
	}
}
