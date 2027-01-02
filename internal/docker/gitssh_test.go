package docker

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

// sshConfigLines is the file that the task writes to
// /etc/ssh/ssh_config.d/00-ccodolo.conf, one line each.
var sshConfigLines = []string{
	"Host *",
	"  ProxyCommand /usr/local/bin/ccodolo-agent connect %h %p",
	"  HostKeyAlias ccodolo-gateway",
	"  KnownHostsCommand /usr/local/bin/ccodolo-agent known-hosts",
	"  UserKnownHostsFile /dev/null",
	"  GlobalKnownHostsFile /dev/null",
	"  StrictHostKeyChecking yes",
	"  IdentityFile none",
	"  IdentityAgent none",
	"  ControlMaster no",
	"  LogLevel ERROR",
}

func gitOnConfig() *config.Config {
	cfg := *goldenConfigs["default"]
	cfg.Git = &config.GitConfig{Key: "~/.ssh/id_ed25519", Name: "n", Email: "e@example.com"}
	return &cfg
}

// A launch with [git] on gets the SSH client and the config that sends every
// connection to the gateway. The golden file pins the whole Dockerfile.
func TestGoldenGitDockerfile(t *testing.T) {
	df, err := renderFrom(gitOnConfig(), standInAgent, standInTools, true)
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "git.Dockerfile", df)
}

func TestGitOnAddsTheSSHClientAndConfig(t *testing.T) {
	on, err := renderFrom(gitOnConfig(), standInAgent, standInTools, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(on, "    man \\\n    openssh-client \\\n    procps \\\n") {
		t.Error("openssh-client is not in the apt list, in sorted place")
	}
	for _, l := range sshConfigLines {
		if !strings.Contains(on, "    '"+l+"' \\\n") {
			t.Errorf("the SSH config lacks the line %q", l)
		}
	}
	for _, want := range []string{
		"> /etc/ssh/ssh_config.d/00-ccodolo.conf \\\n && chmod 0644 /etc/ssh/ssh_config.d/00-ccodolo.conf\n",
	} {
		if !strings.Contains(on, want) {
			t.Errorf("Dockerfile lacks %q", want)
		}
	}
	// It is written as root: the last USER before it is root.
	before := on[:strings.Index(on, "/etc/ssh/ssh_config.d/00-ccodolo.conf")]
	if i := strings.LastIndex(before, "\nUSER "); i < 0 || !strings.HasPrefix(before[i:], "\nUSER root") {
		t.Errorf("the SSH config is not written as root")
	}

	// Everything else is the helper Dockerfile for a config with no [git].
	off, _ := renderFrom(goldenConfigs["default"], standInAgent, standInTools, true)
	stripped := withoutGitSSH(on)
	stripped = strings.ReplaceAll(stripped, "# git runs this as gpg.ssh.program. The helper tells itself apart by its name.\n"+signLinkLine, "")
	if stripped != off {
		t.Error("[git] changes the Dockerfile in more than the client, the SSH config and the link")
	}
}

// With [git] off, or with no helper, nothing about SSH is in the image.
func TestNoSSHConfigWithoutGit(t *testing.T) {
	only := *goldenConfigs["default"]
	only.Git = &config.GitConfig{GatewayImage: "mirror.example.com/gateway"}
	for name, tc := range map[string]struct {
		cfg    *config.Config
		helper bool
	}{
		"default":            {goldenConfigs["default"], false},
		"helper, no section": {goldenConfigs["default"], true},
		"git on, no helper":  {gitOnConfig(), false},
		"only gateway_image": {&only, true},
	} {
		t.Run(name, func(t *testing.T) {
			df, err := renderFrom(tc.cfg, standInAgent, standInTools, tc.helper)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(df, "openssh") || strings.Contains(df, "ssh_config") {
				t.Error("the Dockerfile mentions SSH")
			}
		})
	}
	// The real catalog's default Dockerfile has none either.
	df, err := RenderDockerfile(goldenConfigs["default"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(df, "openssh") || strings.Contains(df, "ssh_config") {
		t.Error("the default Dockerfile mentions SSH")
	}
}

// The image tag of a [git] image differs from the default, because the
// Dockerfile does.
func TestGitImageTagDiffers(t *testing.T) {
	on, _ := renderFrom(gitOnConfig(), standInAgent, standInTools, true)
	off, _ := renderFrom(goldenConfigs["default"], standInAgent, standInTools, false)
	if ImageTag("p", "claude", on, nil) == ImageTag("p", "claude", off, nil) {
		t.Error("the tags are the same")
	}
}

// withoutGitSSH removes the lines that [git] adds for SSH: the client in the
// apt list and the SSH config block.
func withoutGitSSH(df string) string {
	df = strings.ReplaceAll(df, "    openssh-client \\\n", "")
	i := strings.Index(df, "# Send every SSH connection")
	j := strings.Index(df, "RUN printf '%s\\n' \\\n    '#!/bin/sh'")
	if i >= 0 && j > i {
		df = df[:i] + df[j:]
	}
	return df
}
