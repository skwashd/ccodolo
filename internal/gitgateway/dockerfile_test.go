package gitgateway

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/sidecar"
)

// The Dockerfile and the Go constants name the same binary, entrypoint, label,
// directory and ports. Drift between them breaks a launch that no unit test of
// Go code would see.
func TestDockerfileAgreesWithTheConstants(t *testing.T) {
	b, err := os.ReadFile("../../sidecar/git-gateway/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	df := string(b)
	var lines []string
	for _, l := range strings.Split(df, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	has := func(prefix string) string {
		for _, l := range lines {
			if strings.HasPrefix(l, prefix) {
				return l
			}
		}
		t.Errorf("the Dockerfile has no %s line", prefix)
		return ""
	}
	if has("FROM ") != "FROM scratch" {
		t.Error("the image is not from scratch")
	}
	if l := has("COPY --chmod=0755 ccodolo-git-gateway "); !strings.HasSuffix(l, " "+gitwire.BinaryPath) {
		t.Errorf("the gateway is copied to the wrong place: %s", l)
	}
	if l := has("COPY --chmod=0755 ccodolo-agent "); !strings.HasSuffix(l, " "+sidecar.HelperPath) {
		t.Errorf("the helper is copied to the wrong place: %s", l)
	}
	if l := has("COPY --chown="); !strings.HasSuffix(l, " "+gitwire.RunDir) || path.Dir(gitwire.SocketPath) != gitwire.RunDir {
		t.Errorf("the socket directory is not %s: %s", gitwire.RunDir, l)
	}
	if u := has("USER "); u == "USER root" || u == "USER 0" || strings.HasPrefix(u, "USER 0:") {
		t.Errorf("the image runs as root: %s", u)
	}
	if l := has("LABEL "); l != `LABEL `+sidecar.InterfaceLabel+`="`+strconv.Itoa(gitwire.Version)+`"` {
		t.Errorf("the label is %s", l)
	}
	found := false
	for _, v := range sidecar.SupportedInterfaces {
		found = found || v == strconv.Itoa(gitwire.Version)
	}
	if !found {
		t.Errorf("interface %d is not in sidecar.SupportedInterfaces", gitwire.Version)
	}
	var ep []string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(has("ENTRYPOINT "), "ENTRYPOINT ")), &ep); err != nil || len(ep) != 2 || ep[0] != gitwire.BinaryPath || ep[1] != "serve" {
		t.Errorf("the entrypoint is %v (%v)", ep, err)
	}
	exp := has("EXPOSE ")
	for _, p := range []int{gitwire.SSHPort, gitwire.LifelinePort} {
		if !regexp.MustCompile(`\b` + strconv.Itoa(p) + `\b`).MatchString(exp) {
			t.Errorf("port %d is not exposed: %s", p, exp)
		}
	}

	sh, err := os.ReadFile("../../scripts/build-sidecars.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sh), "sidecar/git-gateway) echo "+path.Base(gitwire.BinaryPath)) {
		t.Errorf("build-sidecars.sh does not name the gateway binary %s", path.Base(gitwire.BinaryPath))
	}
	if !strings.Contains(string(sh), `mkdir -m 0700 "$ctx/run-ccodolo"`) {
		t.Error("build-sidecars.sh does not make the run-ccodolo directory the Dockerfile copies")
	}
}
