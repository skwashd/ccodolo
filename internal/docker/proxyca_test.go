package docker

import (
	"os"
	"strings"
	"testing"
)

const proxyCALines = "USER root\nCOPY --chmod=0644 ccodolo-sidecar/ccodolo-proxy-ca.crt /usr/local/share/ca-certificates/ccodolo-proxy-ca.crt\nRUN update-ca-certificates\n"

// The CA block is in the image only when asked for, in the root part before the
// startup runner, and the default Dockerfile is not touched.
func TestProxyCABlockIsGated(t *testing.T) {
	cfg := goldenConfigs["default"]
	plain, err := renderFrom(cfg, standInAgent, standInTools, false)
	if err != nil {
		t.Fatal(err)
	}
	withHelper, _ := renderFrom(cfg, standInAgent, standInTools, true)
	withCA, err := renderFrom(cfg, standInAgent, standInTools, true, withProxyCA())
	if err != nil {
		t.Fatal(err)
	}
	for name, df := range map[string]string{"default": plain, "helper only": withHelper} {
		if strings.Contains(df, "update-ca-certificates\n") || strings.Contains(df, "ccodolo-proxy-ca") {
			t.Errorf("%s: the CA block is in an image that did not ask for it", name)
		}
	}
	if !strings.Contains(withCA, proxyCALines) {
		t.Fatalf("the CA block is missing or changed:\n%s", withCA)
	}
	// Taking the block out gives the helper render, so nothing else changed.
	block := "# The proxy's CA is public. update-ca-certificates needs root, and it cannot run\n# at launch: the agent container never runs as root on Docker.\n" + proxyCALines
	if strings.Replace(withCA, block, "", 1) != withHelper {
		t.Error("the CA changes the Dockerfile in more than its block")
	}
	// It is before the startup runner and the squash, and the block is root.
	i, j := strings.Index(withCA, "update-ca-certificates\n"), strings.Index(withCA, "COPY --chmod=0755 scripts/git-hygiene.sh")
	if i < 0 || j < i || strings.Index(withCA, "FROM scratch") < j {
		t.Error("the CA block is in the wrong place")
	}
	// A different certificate changes the tag, because the staged file is hashed.
	a := ImageTag("p", cfg.Agent, withCA, []stagedFile{{RelPath: CAContextPath, SrcPath: writeTemp(t, "one")}})
	b := ImageTag("p", cfg.Agent, withCA, []stagedFile{{RelPath: CAContextPath, SrcPath: writeTemp(t, "two")}})
	if a == b {
		t.Error("the tag does not change with the certificate")
	}
	// The real catalog renders too.
	if df, err := RenderDockerfileWithHelperAndCA(cfg); err != nil || !strings.Contains(df, proxyCALines) {
		t.Errorf("RenderDockerfileWithHelperAndCA: %v", err)
	}
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := t.TempDir() + "/f"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
