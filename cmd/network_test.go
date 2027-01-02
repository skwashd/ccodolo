package cmd

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const (
	netGlobal = `[network]
unknown = "deny"
allow = ["@github", "docs.example.com"]
tcp = ["10.20.0.15:5432"]
deny = ["gist.github.com"]
`
	netProjectOff = projectClaude + "\n[network]\nenabled = false\n"
)

// A launch with [network] on stops before the image build, the session
// listing and the run, and says it is not ready.
func TestLaunchWithNetworkStopsBeforeBuild(t *testing.T) {
	for name, tc := range map[string]struct{ global, project string }{
		"project section":      {"", projectClaude + "\n" + netGlobal},
		"global section":       {netGlobal, projectClaude},
		"global and a project": {netGlobal, projectClaude + "\n[network]\nallow = [\"api.example.com:8443\"]\n"},
		"unknown allow":        {"", projectClaude + "\n[network]\nunknown = \"allow\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, _ := setupLaunch(t, tc.global, tc.project)
			err := runRoot(rootCmd, nil)
			if err == nil || !strings.Contains(err.Error(), "[network] is not ready in this version of ccodolo") {
				t.Fatalf("error = %v", err)
			}
			if len(rec.calls) != 0 || rec.listed != 0 {
				t.Errorf("calls = %v, sessions listed = %d: the stop must come before the build", rec.calls, rec.listed)
			}
		})
	}
}

// --build-only and --exec start nothing that [network] changes, so they work.
func TestBuildOnlyAndExecIgnoreNetwork(t *testing.T) {
	for mode, want := range map[string]string{"build-only": "build", "exec": "exec"} {
		t.Run(mode, func(t *testing.T) {
			rec, _ := setupLaunch(t, netGlobal, projectClaude)
			flagBuildOnly, flagExec = mode == "build-only", mode == "exec"
			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rec.calls, []string{want}) {
				t.Errorf("calls = %v, want [%s]", rec.calls, want)
			}
		})
	}
}

// A section with only proxy_image turns nothing on, and a section that a
// project turns off is the same: both launch as before.
func TestLaunchWithNetworkOffRunsAsBefore(t *testing.T) {
	for name, tc := range map[string]struct{ global, project string }{
		"only proxy_image":     {"", projectClaude + "\n[network]\nproxy_image = \"mirror.example.com/proxy\"\n"},
		"global only proxy":    {"[network]\nproxy_image = \"mirror.example.com/proxy\"\n", projectClaude},
		"project turns it off": {netGlobal, netProjectOff},
		"no section at all":    {"", projectClaude},
		"enabled alone":        {"", projectClaude + "\n[network]\nenabled = true\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, _ := setupLaunch(t, tc.global, tc.project)
			if err := runRoot(rootCmd, nil); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rec.calls, []string{"build", "run"}) {
				t.Errorf("calls = %v, want [build run]", rec.calls)
			}
		})
	}
}

// An invalid [network] stops every path that loads config, with the reason
// and not the not ready message, and before anything is built.
func TestInvalidNetworkStopsEveryPath(t *testing.T) {
	const bad = "\n[network]\nunknown = \"deny\"\nallow = [\"docs.example.com\"]\ndeny = [\"docs.example.com\"]\n"
	for _, mode := range []string{"launch", "build-only", "exec"} {
		t.Run(mode, func(t *testing.T) {
			rec, _ := setupLaunch(t, "", projectClaude+bad)
			flagBuildOnly, flagExec = mode == "build-only", mode == "exec"
			err := runRoot(rootCmd, nil)
			if err == nil || !strings.Contains(err.Error(), "in allow and in deny") {
				t.Fatalf("error = %v", err)
			}
			if len(rec.calls) != 0 {
				t.Errorf("calls = %v", rec.calls)
			}
		})
	}
	t.Run("dump", func(t *testing.T) {
		setupDumpHome(t, "", projectClaude+bad)
		var out bytes.Buffer
		err := dumpConfig(&out, "demo")
		if err == nil || !strings.Contains(err.Error(), "in allow and in deny") {
			t.Fatalf("error = %v", err)
		}
		if !strings.Contains(out.String(), "[network]") {
			t.Errorf("dump should still print the config:\n%s", out.String())
		}
	})
}

// dump works on a config that has [network] on, and marks where each value
// came from.
func TestDumpShowsNetworkOrigins(t *testing.T) {
	setupDumpHome(t, netGlobal+"\n[network.credentials]\nGH_TOKEN = [\"github.com\"]\n", projectClaude+`
[network]
unknown = "judge"
allow = ["@npm", "docs.example.com"]
purpose = "Triage tickets."

[network.credentials]
GH_TOKEN = ["api.github.com"]

[network.judge]
url = "http://host.docker.internal:8000"
threshold = 0.8
`)
	var out bytes.Buffer
	if err := dumpConfig(&out, "demo"); err != nil {
		t.Fatalf("dump of a config with [network] on: %v", err)
	}
	for _, want := range []string{
		"[network]\n",
		`unknown = "judge"  # project (overrides global: "deny")`,
		`  "@github",  # global`,
		`  "@npm",  # project`,
		`  "docs.example.com",  # global`,
		`  "10.20.0.15:5432",  # global`,
		`  "gist.github.com",  # global`,
		`purpose = "Triage tickets."  # project`,
		"[network.credentials]\n",
		`GH_TOKEN = ["api.github.com"]  # project (overrides global: ["github.com"])`,
		"[network.judge]\n",
		`threshold = 0.8  # project`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dump is missing %q:\n%s", want, out.String())
		}
	}
}

// A config with no [network] dumps without the section.
func TestDumpWithoutNetworkHasNoSection(t *testing.T) {
	setupDumpHome(t, "", projectClaude)
	var out bytes.Buffer
	if err := dumpConfig(&out, "demo"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "network") {
		t.Errorf("dump mentions network:\n%s", out.String())
	}
}

// A name in [network.credentials] and passthrough_vars stops every path, and
// the message names both files and no value.
func TestCredentialClashStopsLaunch(t *testing.T) {
	rec, _ := setupLaunch(t, "passthrough_vars = [\"GH_TOKEN\"]\n", projectClaude+"\n[network]\nunknown = \"deny\"\nallow = [\"github.com\"]\n\n[network.credentials]\nGH_TOKEN = [\"github.com\"]\n")
	err := runRoot(rootCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "passthrough_vars (global config)") || !strings.Contains(err.Error(), "(project config)") {
		t.Fatalf("error = %v", err)
	}
	if len(rec.calls) != 0 {
		t.Errorf("calls = %v", rec.calls)
	}
}

// dump writes before it validates, so it must not print a judge URL that has
// a password or a query, in the value or in the note of what it replaced.
func TestDumpHidesJudgeURLWithSecrets(t *testing.T) {
	setupDumpHome(t, "[network]\nunknown = \"deny\"\n[network.judge]\nurl = \"http://u:g1obalpw@host.docker.internal:8000\"\n",
		projectClaude+"\n[network.judge]\nurl = \"http://host.docker.internal:8000/?key=pr0jectkey\"\n")
	var out bytes.Buffer
	err := dumpConfig(&out, "demo")
	if err == nil {
		t.Error("dump should report the invalid url")
	}
	if strings.Contains(out.String(), "g1obalpw") || strings.Contains(out.String(), "pr0jectkey") || !strings.Contains(out.String(), "(hidden") {
		t.Errorf("dump:\n%s", out.String())
	}
	if err != nil && (strings.Contains(err.Error(), "g1obalpw") || strings.Contains(err.Error(), "pr0jectkey")) {
		t.Errorf("error shows the value: %v", err)
	}
	// Overriding a global URL: the "overrides global" note hides it too.
	setupDumpHome(t, "[network]\nunknown = \"deny\"\n[network.judge]\nurl = \"http://u:g1obalpw@host.docker.internal:8000\"\n",
		projectClaude+"\n[network.judge]\nurl = \"http://j.example.com:8000\"\n")
	out.Reset()
	_ = dumpConfig(&out, "demo")
	if strings.Contains(out.String(), "g1obalpw") || !strings.Contains(out.String(), `url = "http://j.example.com:8000"  # project (overrides global: "(hidden`) {
		t.Errorf("dump:\n%s", out.String())
	}
}

// A remote mcp url with no host never stops --build-only or --exec, with or
// without a credential.
func TestMCPURLWithoutHostDoesNotStopOtherModes(t *testing.T) {
	for name, creds := range map[string]string{"no credential": "", "with a credential": "\n[network.credentials]\nGH_TOKEN = [\"github.com\"]\n"} {
		for mode, want := range map[string]string{"build-only": "build", "exec": "exec"} {
			t.Run(name+" "+mode, func(t *testing.T) {
				rec, _ := setupLaunch(t, "", projectClaude+"mcp = [\"r\"]\n[mcp_servers.r]\nurl = \"$MCP_URL\"\n[network]\nunknown = \"deny\"\nallow = [\"@github\"]\n"+creds)
				flagBuildOnly, flagExec = mode == "build-only", mode == "exec"
				if err := runRoot(rootCmd, nil); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(rec.calls, []string{want}) {
					t.Errorf("calls = %v", rec.calls)
				}
			})
		}
	}
}
