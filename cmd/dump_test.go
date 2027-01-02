package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/skwashd/ccodolo/internal/config"
)

// setupDumpHome points HOME at a temp dir and writes the global and project
// ccodolo.toml for a project named "demo"; an empty string skips that file.
// It returns the project directory.
func setupDumpHome(t *testing.T, globalToml, projectToml string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows

	projectPath, err := config.ProjectPath("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if globalToml != "" {
		globalPath, err := config.GlobalConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(globalPath, []byte(globalToml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if projectToml != "" {
		if err := os.WriteFile(config.ProjectConfigPath(projectPath), []byte(projectToml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return projectPath
}

func TestDumpConfigMerged(t *testing.T) {
	projectPath := setupDumpHome(t,
		`
[tools]
python = ""

[[volumes]]
host = "~/.aws"
container = "/home/coder/.aws"
readonly = true

[[volumes]]
host = "~/global-data"
container = "/data"

[environment]
AWS_PROFILE = "dev"
REGION = "global"
`,
		`
agent = "codex"

[tools]
uv = ""

[[volumes]]
host = "~/project-data"
container = "/data"

[environment]
REGION = "project"
`)

	var buf bytes.Buffer
	if err := dumpConfig(&buf, "demo"); err != nil {
		t.Fatalf("dumpConfig: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, "# project: "+config.ProjectConfigPath(projectPath)) {
		t.Errorf("header does not name the project file:\n%s", out)
	}

	// The output must be valid TOML that reads back as the merged config.
	var got config.Config
	if _, err := toml.Decode(out, &got); err != nil {
		t.Fatalf("output is not valid TOML: %v\n%s", err, out)
	}
	if got.Agent != "codex" {
		t.Errorf("agent = %q, want codex", got.Agent)
	}
	if _, ok := got.Tools["python"]; !ok {
		t.Errorf("global tool python missing: %v", got.Tools)
	}
	if _, ok := got.Tools["uv"]; !ok {
		t.Errorf("project tool uv missing: %v", got.Tools)
	}
	if got.Environment["REGION"] != "project" || got.Environment["AWS_PROFILE"] != "dev" {
		t.Errorf("environment = %v, want project REGION and global AWS_PROFILE", got.Environment)
	}
	if len(got.Volumes) != 2 {
		t.Fatalf("volumes = %v, want 2 (project /data replaces global /data)", got.Volumes)
	}
	if got.Volumes[1].Container != "/data" || got.Volumes[1].Host != "~/project-data" {
		t.Errorf("volumes[1] = %+v, want the project's /data mount", got.Volumes[1])
	}
}

func TestDumpConfigDefaultAgent(t *testing.T) {
	setupDumpHome(t, "", "[tools]\n")

	var buf bytes.Buffer
	if err := dumpConfig(&buf, "demo"); err != nil {
		t.Fatalf("dumpConfig: %v", err)
	}
	if !strings.Contains(buf.String(), `agent = "claude"`) {
		t.Errorf("want the launch default agent claude:\n%s", buf.String())
	}
}

func TestDumpConfigMissingProject(t *testing.T) {
	setupDumpHome(t, "", "")

	err := dumpConfig(&bytes.Buffer{}, "nope")
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v, want a does-not-exist error", err)
	}
	// dump must not create the project.
	projectPath, _ := config.ProjectPath("nope")
	if dirExists(projectPath) {
		t.Errorf("dump created %s", projectPath)
	}
}

func TestDumpConfigInvalidStillPrints(t *testing.T) {
	setupDumpHome(t, "", "runtime = \"podman\"\n")

	var buf bytes.Buffer
	err := dumpConfig(&buf, "demo")
	if err == nil || !strings.Contains(err.Error(), "invalid config") {
		t.Fatalf("err = %v, want an invalid config error", err)
	}
	if !strings.Contains(buf.String(), `runtime = "podman"`) {
		t.Errorf("invalid config was not printed:\n%s", buf.String())
	}
}

func TestDumpConfigUnparseable(t *testing.T) {
	setupDumpHome(t, "", "[secret]\n1password = \"x\"\n")

	var buf bytes.Buffer
	if err := dumpConfig(&buf, "demo"); err == nil {
		t.Fatal("want an error for an unknown key")
	}
	if buf.Len() != 0 {
		t.Errorf("printed output for a config that did not load:\n%s", buf.String())
	}
}

func TestDumpConfigDoesNotMigrate(t *testing.T) {
	projectPath := setupDumpHome(t, "", "")
	oldPath := filepath.Join(projectPath, "ccodolo.config")
	if err := os.WriteFile(oldPath, []byte("agent=codex\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := dumpConfig(&bytes.Buffer{}, "demo")
	if err == nil || !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("err = %v, want a migrate-first error", err)
	}
	if fileExists(config.ProjectConfigPath(projectPath)) {
		t.Error("dump wrote ccodolo.toml")
	}
	if !fileExists(oldPath) {
		t.Error("dump moved ccodolo.config")
	}
}

// dump writes before it validates, so that an invalid config can be read. A value that validation
// does not show, because it may be a key pasted where a name, a path or a host goes, is not
// printed by dump either, from either file, as a value or as the one that was replaced.
func TestDumpHidesWhatValidationDoesNotShow(t *testing.T) {
	file := func(tag string) string {
		return `
[git]
key = "-----BEGIN OPENSSH PRIVATE KEY----- s3cr3t` + tag + `1"
signing_key = "s3cr3t` + tag + `2"

[network]
unknown = "judge"
allow = ["github.com", "https://user:s3cr3t` + tag + `3@x.example.com/"]
tcp = ["s3cr3t` + tag + `4 value"]
deny = ["s3cr3t` + tag + `5!"]
blocklists = ["s3cr3t` + tag + `6 not a list"]
proxy_image = "s3cr3t` + tag + `7 image"

[network.credentials]
GH_TOKEN = ["api.github.com", "s3cr3t` + tag + `8 host"]
"s3cr3t` + tag + `9-value" = ["github.com"]

[network.judge]
url = "sk-s3cr3t` + tag + `10"
key = "sk-s3cr3t` + tag + `11"
`
	}
	for name, tc := range map[string]struct{ global, project string }{
		"in the project":   {"", file("P")},
		"in the global":    {file("G"), ""},
		"in both":          {file("G"), file("P")},
		"a removed global": {file("G"), "[network.credentials]\n\"s3cr3tG9-value\" = []\n"},
	} {
		t.Run(name, func(t *testing.T) {
			setupDumpHome(t, tc.global, tc.project)
			var buf bytes.Buffer
			err := dumpConfig(&buf, "demo")
			if err == nil || !strings.Contains(err.Error(), "invalid config") {
				t.Fatalf("err = %v, want an invalid config error", err)
			}
			out := buf.String()
			if strings.Contains(out, "s3cr3t") || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("a value that is not shown was printed.\nerr: %v\n%s", err, out)
			}
			// What is valid is still there, and each hidden value says that it is hidden.
			for _, want := range []string{`"github.com"`, `GH_TOKEN = ["api.github.com", "(hidden: `, `key = "(hidden: `, `signing_key = "(hidden: `, `proxy_image = "(hidden: `, `url = "(hidden: `} {
				if !strings.Contains(out, want) {
					t.Errorf("the dump lacks %q:\n%s", want, out)
				}
			}
		})
	}
}
