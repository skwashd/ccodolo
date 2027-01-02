package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Nobody can run a release here, so a shell script that does not parse would
// stop the first release that calls it. bash -n reads a script without running
// it, and this runs it on every shell script and on every bash step of the
// workflows and composite actions.

func bashPath(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("NOT RUN: no bash on this machine")
	}
	return bash
}

func absPath(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func bashSyntax(t *testing.T, bash, what, src string) {
	t.Helper()
	cmd := exec.Command(bash, "-n")
	cmd.Stdin = strings.NewReader(src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s does not parse with bash -n: %v\n%s", what, err, out)
	}
}

// Every scripts/*.sh, the ones under it, and every .sh file that a run block
// of a workflow or action names, parses.
func TestShellScriptsParse(t *testing.T) {
	bash := bashPath(t)
	files := map[string]bool{}
	for _, pattern := range []string{"*.sh", "*/*.sh", "*/*/*.sh"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range m {
			files[absPath(t, f)] = true
		}
	}
	named := regexp.MustCompile(`[A-Za-z0-9_./-]+\.sh\b`)
	for _, r := range runBlocks(t) {
		for _, f := range named.FindAllString(r.src, -1) {
			if _, err := os.Stat(filepath.Join("..", f)); err == nil {
				files[absPath(t, filepath.Join("..", f))] = true
			}
		}
	}
	if len(files) < 3 {
		t.Fatalf("found only %d shell scripts", len(files))
	}
	for f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		bashSyntax(t, bash, f, string(b))
	}
}

type runBlock struct {
	where string
	src   string
}

var expression = regexp.MustCompile(`\$\{\{.*?\}\}`)

// runBlocks returns each run block of the workflows and composite actions
// whose shell is bash, or unset, with each ${{ }} expression replaced by a
// word. A step with another shell (pwsh, python) is not bash.
func runBlocks(t *testing.T) []runBlock {
	t.Helper()
	var paths []string
	for _, pattern := range []string{"../.github/workflows/*.yml", "../.github/actions/*/action.yml"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, m...)
	}
	type step struct {
		Name  string `yaml:"name"`
		Run   string `yaml:"run"`
		Shell string `yaml:"shell"`
	}
	var doc struct {
		Jobs map[string]struct {
			Steps []step `yaml:"steps"`
		} `yaml:"jobs"`
		Runs struct {
			Steps []step `yaml:"steps"`
		} `yaml:"runs"`
	}
	var out []runBlock
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		doc.Jobs, doc.Runs.Steps = nil, nil
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		add := func(job string, s step) {
			if s.Run == "" || (s.Shell != "" && s.Shell != "bash" && !strings.HasPrefix(s.Shell, "bash ")) {
				return
			}
			out = append(out, runBlock{
				where: p + " " + job + " step " + s.Name,
				src:   expression.ReplaceAllString(s.Run, "EXPR"),
			})
		}
		for job, j := range doc.Jobs {
			for _, s := range j.Steps {
				add(job, s)
			}
		}
		for _, s := range doc.Runs.Steps {
			add("action", s)
		}
	}
	return out
}

func TestWorkflowRunBlocksParse(t *testing.T) {
	bash := bashPath(t)
	blocks := runBlocks(t)
	if len(blocks) < 10 {
		t.Fatalf("found only %d run blocks", len(blocks))
	}
	for _, r := range blocks {
		bashSyntax(t, bash, r.where, r.src)
	}
}
