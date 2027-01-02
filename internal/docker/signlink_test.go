package docker

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

const signLinkLine = "RUN ln -s ccodolo-agent /usr/local/bin/ccodolo-ssh-sign\n"

// ccodolo-ssh-sign is linked only when [git] is on, and only in an image that
// has the helper. The default Dockerfile is not touched.
func TestSignLinkOnlyWithGit(t *testing.T) {
	plain := *goldenConfigs["default"]
	withGit := plain
	withGit.Git = &config.GitConfig{Key: "~/.ssh/id_ed25519", Name: "n", Email: "e@example.com"}
	gatewayOnly := plain
	gatewayOnly.Git = &config.GitConfig{GatewayImage: "mirror.example.com/gateway"}

	for name, tc := range map[string]struct {
		cfg    *config.Config
		helper bool
		link   bool
	}{
		"no section":                {&plain, false, false},
		"no section, with a helper": {&plain, true, false}, // a [network] launch
		"git on, no helper":         {&withGit, false, false},
		"git on, with a helper":     {&withGit, true, true},
		"only gateway_image":        {&gatewayOnly, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			df, err := renderFrom(tc.cfg, standInAgent, standInTools, tc.helper)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(df, signLinkLine); got != tc.link {
				t.Errorf("link present = %v, want %v", got, tc.link)
			}
		})
	}

	// The link comes right after the helper, and nothing else changes.
	a, _ := renderFrom(&plain, standInAgent, standInTools, true)
	b, _ := renderFrom(&withGit, standInAgent, standInTools, true)
	if strings.ReplaceAll(withoutGitSSH(b), "# git runs this as gpg.ssh.program. The helper tells itself apart by its name.\n"+signLinkLine, "") != a {
		t.Error("[git] changes the Dockerfile in more than the link, the client and the SSH config")
	}
	if !strings.Contains(b, "/usr/local/bin/ccodolo-agent\n# git runs this as gpg.ssh.program") {
		t.Error("the link is not right after the helper")
	}
	// The default Dockerfile, from the real catalog, has no mention of it.
	def, err := RenderDockerfile(&plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(def, "ccodolo-ssh-sign") {
		t.Error("the default Dockerfile mentions ccodolo-ssh-sign")
	}
}
