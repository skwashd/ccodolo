package proxysidecar

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/ironpin"
	"github.com/skwashd/ccodolo/internal/proxywire"
	isidecar "github.com/skwashd/ccodolo/internal/sidecar"
)

// The Dockerfile and the Go constants name the same programs, directory, label,
// ports and iron-proxy. Drift between them breaks a launch that no unit test of
// Go code would see.
func TestDockerfileAgreesWithTheConstants(t *testing.T) {
	b, err := os.ReadFile("../../sidecar/proxy/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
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
	if want := "FROM " + ironpin.Image + "@" + ironpin.ImageDigest + " AS iron"; has("FROM "+ironpin.Image) != want {
		t.Errorf("iron-proxy is not taken from the pinned digest:\n got: %s\nwant: %s", has("FROM "+ironpin.Image), want)
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "FROM ") && !strings.Contains(l, "@sha256:") && l != "FROM scratch" {
			t.Errorf("a base that is not pinned by digest: %s", l)
		}
	}
	// ccodolo-proxy goes through the stage that gives it the file capability, which Apple's
	// runtime needs for ports 53, 80 and 443. That stage runs the ccodolo-proxy of the build's
	// architecture, and marks the one of the target. The last copy has no mode and no owner: a
	// change of owner takes the capability away. iron-proxy comes from the pinned image as it
	// is: it gets the capability from ccodolo-proxy when it starts.
	bin := path.Base(proxywire.BinaryPath)
	for _, want := range []string{
		// Not scratch: BuildKit runs a scratch stage on the target's platform whatever
		// --platform says, and the step then runs the wrong program under emulation.
		"FROM --platform=$BUILDPLATFORM " + ironpin.Image + "@" + ironpin.ImageDigest + " AS caps",
		"USER 0:0",
		"ARG BUILDARCH",
		"COPY --from=iron --chmod=0755 /usr/local/bin/iron-proxy " + proxywire.IronProxyPath,
		"COPY --chmod=0755 bin/${TARGETARCH}/" + bin + " /target/ccodolo-proxy",
		"COPY --chmod=0755 bin/${BUILDARCH}/" + bin + " /ccodolo-proxy",
		`RUN ["/ccodolo-proxy", "bind-capability", "/target/ccodolo-proxy"]`,
		"COPY --from=caps /target/ccodolo-proxy " + proxywire.BinaryPath,
	} {
		if has(want) != want {
			t.Errorf("the Dockerfile has no line %q", want)
		}
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "RUN ") && !strings.Contains(l, "bind-capability") {
			t.Errorf("a build step that is not the capability: %s", l)
		}
	}
	// A COPY with --chmod gives the mode to the directories that it makes too. With a mode
	// that has no execute bit, the user of the image cannot enter them: /etc held
	// resolv.conf and hosts, and the proxy could look no name up.
	for _, l := range lines {
		if strings.HasPrefix(l, "COPY ") && strings.Contains(l, "--chmod=") && !strings.Contains(l, "--chmod=0755") {
			t.Errorf("a COPY with a mode that is not 0755 makes directories that cannot be entered: %s", l)
		}
	}
	if l := has("COPY --from=iron /etc/ssl/certs/ca-certificates.crt"); !strings.HasSuffix(l, " /etc/ssl/certs/ca-certificates.crt") {
		t.Errorf("the CA bundle of iron-proxy is copied to the wrong place: %s", l)
	}
	if !strings.HasSuffix(has("COPY --chmod=0755 bin/${TARGETARCH}/ccodolo-agent "), " "+isidecar.HelperPath) {
		t.Error("the helper is copied to the wrong place")
	}
	if l := has("COPY --chown="); !strings.HasSuffix(l, " "+proxywire.RunDir) || path.Dir(proxywire.SocketPath) != proxywire.RunDir || path.Dir(proxywire.DecisionSocketPath) != proxywire.RunDir {
		t.Errorf("the run directory is not %s: %s", proxywire.RunDir, l)
	}
	// The image's user is the USER of the last stage. The stage of the capability has one
	// too, root, and that stage is not in the image.
	u := ""
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "FROM "):
			u = ""
		case strings.HasPrefix(l, "USER "):
			u = l
		}
	}
	if u == "" || u == "USER root" || u == "USER 0" || strings.HasPrefix(u, "USER 0:") {
		t.Errorf("the image runs as root, or its last stage names no user: %q", u)
	}
	if l := has("LABEL "); l != `LABEL `+isidecar.InterfaceLabel+`="`+strconv.Itoa(proxywire.Version)+`"` {
		t.Errorf("the label is %s", l)
	}
	var ep []string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(has("ENTRYPOINT "), "ENTRYPOINT ")), &ep); err != nil || len(ep) != 2 || ep[0] != proxywire.BinaryPath || ep[1] != "serve" {
		t.Errorf("the entrypoint is %v (%v)", ep, err)
	}
	exp := has("EXPOSE ")
	for _, p := range []int{proxywire.HTTPPort, proxywire.HTTPSPort, proxywire.LifelinePort, proxywire.RawTCPPort} {
		if !regexp.MustCompile(`\b` + strconv.Itoa(p) + `\b`).MatchString(exp) {
			t.Errorf("port %d is not exposed: %s", p, exp)
		}
	}
	if !strings.Contains(exp, strconv.Itoa(proxywire.DNSPort)+"/udp") {
		t.Errorf("the DNS port is not exposed as UDP: %s", exp)
	}
	// Nothing the agent could use as a way in is exposed.
	for _, p := range []int{proxywire.MetricsPort, proxywire.InternalHTTPPort, proxywire.InternalHTTPSPort} {
		if regexp.MustCompile(`\b` + strconv.Itoa(p) + `\b`).MatchString(exp) {
			t.Errorf("port %d is exposed, and it is not for the agent", p)
		}
	}
	// The licence is carried, and it is the one in the repository.
	if !strings.HasSuffix(has("COPY LICENSE.iron-proxy"), " /licenses/iron-proxy/LICENSE") {
		t.Error("the licence of iron-proxy is not carried")
	}
	lic, err := os.ReadFile("../decisiond/proto/LICENSE.iron-proxy")
	if err != nil || !strings.Contains(string(lic), "Apache License") || !strings.Contains(string(lic), "Version 2.0") {
		t.Errorf("the licence file: %v", err)
	}

	if has("ARG TARGETARCH") != "ARG TARGETARCH" {
		t.Error("TARGETARCH is not declared in the last stage")
	}

	sh, err := os.ReadFile("../../scripts/build-sidecars.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(sh)
	if !strings.Contains(s, "sidecar/proxy) echo "+path.Base(proxywire.BinaryPath)) {
		t.Errorf("build-sidecars.sh does not name the proxy binary %s", path.Base(proxywire.BinaryPath))
	}
	if !strings.Contains(s, "ccodolo-proxy) echo internal/decisiond/proto/LICENSE.iron-proxy") {
		t.Error("build-sidecars.sh does not put the licence in the context")
	}
	if !strings.Contains(s, `mkdir -m 0700 "$ctx/run-ccodolo"`) {
		t.Error("build-sidecars.sh does not make the run-ccodolo directory the Dockerfile copies")
	}
	found := false
	for _, v := range isidecar.SupportedInterfaces {
		found = found || v == strconv.Itoa(proxywire.Version)
	}
	if !found {
		t.Errorf("interface %d is not in isidecar.SupportedInterfaces", proxywire.Version)
	}
}

// The proto that the decision service speaks is a copy from an iron-proxy
// commit, and the release that is pinned (internal/ironpin) has the same file.
func TestProtoSourceNote(t *testing.T) {
	b, err := os.ReadFile("../decisiond/proto/SOURCE.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "7a47034c89081111b43b742ff399192489fb22173b36336e184a924b89aa0a86") {
		t.Error("SOURCE.md does not carry the checksum of the proto")
	}
}
