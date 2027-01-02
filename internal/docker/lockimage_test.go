package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/embedded"
)

// The image of a launch with [network] on Docker is what it was before the
// route lock: the lock is for Apple's runtime only. The golden file was made
// from the code at that point.
func TestGoldenDockerNetworkDockerfile(t *testing.T) {
	df, err := renderFrom(goldenConfigs["default"], standInAgent, standInTools, true, withProxyCA())
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "network.Dockerfile", df)
}

func appleNetworkDockerfile(t *testing.T) string {
	t.Helper()
	df, err := renderFrom(goldenConfigs["default"], standInAgent, standInTools, true, withProxyCA(), withLock())
	if err != nil {
		t.Fatal(err)
	}
	return df
}

// The image of Apple's runtime with [network] on holds the lock. The golden file
// pins the whole Dockerfile, with the hash of the script in it.
func TestGoldenAppleNetworkDockerfile(t *testing.T) {
	checkGolden(t, "apple-network.Dockerfile", appleNetworkDockerfile(t))
}

const lockBlock = "# Apple's runtime starts the container as root with this script as the entrypoint,\n" +
	"# and it ends as coder with no capabilities. See embedded/scripts/lock.sh.\n"

// The lock adds iproute2, util-linux (setpriv) and the script, and nothing else.
func TestLockAddsOnlyItsOwnLines(t *testing.T) {
	apple := appleNetworkDockerfile(t)
	docker, err := renderFrom(goldenConfigs["default"], standInAgent, standInTools, true, withProxyCA())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"iproute2", "util-linux", "lock.sh"} {
		if strings.Contains(docker, name) {
			t.Errorf("the image of Docker mentions %s", name)
		}
	}
	sum := sha256.Sum256(embedded.LockScript())
	stripped := apple
	for _, cut := range []string{
		"    iproute2 \\\n", "    util-linux \\\n",
		lockBlock + "# lock.sh sha256 " + hex.EncodeToString(sum[:]) + ": a change to the script gives the image another tag.\n" +
			"COPY --chmod=0755 scripts/lock.sh /etc/ccodolo/lock.sh\n",
	} {
		if strings.Count(stripped, cut) != 1 {
			t.Fatalf("the lock's lines are not as expected: missing %q", cut)
		}
		stripped = strings.Replace(stripped, cut, "", 1)
	}
	if stripped != docker {
		t.Error("the lock changes the Dockerfile in more than its own lines")
	}
	// The packages are in sorted place, as the file's other optional ones are.
	if !strings.Contains(apple, "    gpg \\\n    iproute2 \\\n    jq \\\n") || !strings.Contains(apple, "    unzip \\\n    util-linux \\\n    vim \\\n") {
		t.Error("the packages are not in sorted place")
	}
	// The script is copied by root, as 0755, so coder cannot change it.
	i := strings.Index(apple, "COPY --chmod=0755 scripts/lock.sh")
	if i < 0 || strings.Index(apple, "FROM scratch") < i {
		t.Error("the script is not copied before the squash")
	}
	if j := strings.LastIndex(apple[:i], "\nUSER "); j < 0 || !strings.HasPrefix(apple[j:], "\nUSER root") {
		t.Error("the script is not copied as root")
	}
}

// A change to the script gives another Dockerfile, so another tag, and the tag
// of an image without the lock does not depend on it.
func TestLockScriptRotatesOnlyItsOwnTag(t *testing.T) {
	apple := appleNetworkDockerfile(t)
	sum := sha256.Sum256(embedded.LockScript())
	if !strings.Contains(apple, hex.EncodeToString(sum[:])) {
		t.Error("the hash of lock.sh is not in the Dockerfile")
	}
	var buf strings.Builder
	hashEmbeddedFS(&buf, embedded.Scripts, lockScriptPath)
	var all strings.Builder
	hashEmbeddedFS(&all, embedded.Scripts)
	if buf.String() == all.String() || strings.Contains(buf.String(), "lock.sh") {
		t.Error("lock.sh is hashed with the other scripts, which would change the tag of every image")
	}
}

// Only Apple's runtime with [network] on gets the lock.
func TestDockerfileRendererChoice(t *testing.T) {
	cfg := goldenConfigs["default"]
	render := func(rt Runtime, helper, ca string) string {
		t.Helper()
		f, err := dockerfileRenderer(rt, helper, ca)
		if err != nil {
			t.Fatal(err)
		}
		df, err := f(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return df
	}
	for _, tc := range []struct {
		name         string
		rt           Runtime
		helper, ca   string
		wantLock     bool
		wantCABlock  bool
		wantHelperIn bool
	}{
		{"docker, nothing", RuntimeDocker, "", "", false, false, false},
		{"apple, nothing", RuntimeApple, "", "", false, false, false},
		{"docker, git", RuntimeDocker, "h", "", false, false, true},
		{"apple, git", RuntimeApple, "h", "", false, false, true},
		{"docker, network", RuntimeDocker, "h", "ca", false, true, true},
		{"apple, network", RuntimeApple, "h", "ca", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			df := render(tc.rt, tc.helper, tc.ca)
			if got := strings.Contains(df, "lock.sh"); got != tc.wantLock {
				t.Errorf("lock in the image = %v, want %v", got, tc.wantLock)
			}
			if got := strings.Contains(df, "ccodolo-proxy-ca"); got != tc.wantCABlock {
				t.Errorf("CA in the image = %v, want %v", got, tc.wantCABlock)
			}
			if got := strings.Contains(df, "ccodolo-agent"); got != tc.wantHelperIn {
				t.Errorf("helper in the image = %v, want %v", got, tc.wantHelperIn)
			}
		})
	}
	if _, err := dockerfileRenderer(RuntimeApple, "", "ca"); err == nil {
		t.Error("a CA with no helper was accepted")
	}
}
