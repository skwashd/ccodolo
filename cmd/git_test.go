package cmd

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const (
	gitGlobal = `[git]
key = "~/.ssh/id_ed25519"
name = "Dave Example"
email = "dave@example.com"

[[git.hosts]]
host = "github.com"
push = ["acme/tools"]
`
	gitProjectOff = projectClaude + "\n[git]\nenabled = false\n"
)

// A launch with [git] on stops before the image build, the session listing
// and the run, and says it is not ready.
func TestLaunchWithGitStopsBeforeBuild(t *testing.T) {
	for name, tc := range map[string]struct{ global, project string }{
		"project section":      {"", projectClaude + "\n" + strings.TrimPrefix(gitGlobal, "")},
		"global section":       {gitGlobal, projectClaude},
		"global and a project": {gitGlobal, projectClaude + "\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"acme/web\"]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, _ := setupLaunch(t, tc.global, tc.project)
			err := runRoot(rootCmd, nil)
			if err == nil || !strings.Contains(err.Error(), "[git] is not ready in this version of ccodolo") {
				t.Fatalf("error = %v", err)
			}
			if len(rec.calls) != 0 || rec.listed != 0 {
				t.Errorf("calls = %v, sessions listed = %d: the stop must come before the build", rec.calls, rec.listed)
			}
		})
	}
}

// --build-only and --exec start nothing that [git] changes, so they work.
func TestBuildOnlyAndExecIgnoreGit(t *testing.T) {
	for mode, want := range map[string]string{"build-only": "build", "exec": "exec"} {
		t.Run(mode, func(t *testing.T) {
			rec, _ := setupLaunch(t, gitGlobal, projectClaude)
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

// A section with only gateway_image turns nothing on, and a section that a
// project turns off is the same: both launch as before.
func TestLaunchWithGitOffRunsAsBefore(t *testing.T) {
	for name, tc := range map[string]struct{ global, project string }{
		"only gateway_image":   {"", projectClaude + "\n[git]\ngateway_image = \"mirror.example.com/gateway\"\n"},
		"global only gateway":  {"[git]\ngateway_image = \"mirror.example.com/gateway\"\n", projectClaude},
		"project turns it off": {gitGlobal, gitProjectOff},
		"no section at all":    {"", projectClaude},
		"enabled alone":        {"", projectClaude + "\n[git]\nenabled = true\n"},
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

// dump works on a config that has [git] on, and marks where each value
// came from.
func TestDumpShowsGitOrigins(t *testing.T) {
	setupDumpHome(t, gitGlobal, projectClaude+`
[[git.hosts]]
host = "github.com"
push = ["acme/web"]

[[git.hosts]]
host = "gitlab.com"
fetch = ["grp/sub/repo"]
`)
	var out bytes.Buffer
	if err := dumpConfig(&out, "demo"); err != nil {
		t.Fatalf("dump of a config with [git] on: %v", err)
	}
	for _, want := range []string{
		"[git]\n",
		`key = "~/.ssh/id_ed25519"  # global`,
		`name = "Dave Example"  # global`,
		"[[git.hosts]]  # global and project\n",
		`push = ["acme/web"]  # project (overrides global: ["acme/tools"])`,
		"[[git.hosts]]  # project\n",
		`fetch = ["grp/sub/repo"]  # project`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dump is missing %q:\n%s", want, out.String())
		}
	}
}

// A config with no [git] dumps without the section.
func TestDumpWithoutGitHasNoSection(t *testing.T) {
	setupDumpHome(t, "", projectClaude)
	var out bytes.Buffer
	if err := dumpConfig(&out, "demo"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "git") {
		t.Errorf("dump mentions git:\n%s", out.String())
	}
}

const gitDupHosts = "\n[git]\nkey = \"~/.ssh/id\"\nname = \"N\"\nemail = \"e@x\"\n\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/b\"]\n\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"c/d\"]\n"

// A host listed twice in one file stops every path that loads config,
// whatever the merge would have made of it.
func TestHostListedTwiceStopsEveryPath(t *testing.T) {
	for _, mode := range []string{"launch", "build-only", "exec"} {
		t.Run(mode, func(t *testing.T) {
			rec, _ := setupLaunch(t, "", projectClaude+gitDupHosts)
			flagBuildOnly, flagExec = mode == "build-only", mode == "exec"
			err := runRoot(rootCmd, nil)
			if err == nil || !strings.Contains(err.Error(), "more than once") {
				t.Fatalf("error = %v", err)
			}
			if len(rec.calls) != 0 {
				t.Errorf("calls = %v", rec.calls)
			}
		})
	}
	t.Run("dump", func(t *testing.T) {
		setupDumpHome(t, "", projectClaude+gitDupHosts)
		var out bytes.Buffer
		err := dumpConfig(&out, "demo")
		if err == nil || !strings.Contains(err.Error(), "more than once") {
			t.Fatalf("error = %v", err)
		}
		if !strings.Contains(out.String(), "[[git.hosts]]") {
			t.Errorf("dump should still print the config:\n%s", out.String())
		}
	})
}
