package cmd

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/sidecar"
)

// scripts/sidecar-release.sh reads these lines from the released binary, so
// their form is part of the release check.
func TestImageLines(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tests := []struct {
		name string
		rel  sidecar.Release
		want []string
	}{
		{
			"release with a digest",
			sidecar.Release{Version: "1.2.3", Digests: map[string]string{sidecar.GitGateway: digest}},
			[]string{"git gateway image: docker.io/skwashd/ccodolo-git-gateway:1.2.3@" + digest},
		},
		{
			"release with both digests",
			sidecar.Release{Version: "1.2.3", Digests: map[string]string{sidecar.GitGateway: digest, sidecar.Proxy: digest}},
			[]string{
				"git gateway image: docker.io/skwashd/ccodolo-git-gateway:1.2.3@" + digest,
				"proxy image: docker.io/skwashd/ccodolo-proxy:1.2.3@" + digest,
			},
		},
		{
			"release with no digest, as a go install build",
			sidecar.Release{Version: "1.2.3", Digests: map[string]string{}},
			[]string{"git gateway image: docker.io/skwashd/ccodolo-git-gateway:1.2.3 (no digest, not checked)"},
		},
		{
			"development build",
			sidecar.Release{Digests: map[string]string{}},
			[]string{"git gateway image: ccodolo-git-gateway:dev (development build, not pulled)"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(imageLines(tt.rel), "\n")
			if want := strings.Join(tt.want, "\n"); got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}
