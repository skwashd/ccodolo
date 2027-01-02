package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

const richProject = `# my notes stay in my head
agent = "codex"
runtime = "docker"
memory = "6g"
cpus = 3
tmux = false
protect_git = true
passthrough_vars = ["GH_TOKEN"]
mcp = ["linear"]
plugins = []

[tools]
python = "3.12-slim"

[build]
custom_steps = ["RUN echo hi"]

[environment]
FOO = "bar"

[[volumes]]
host = "/tmp/x"
container = "/x"

[mcp_servers.linear]
url = "https://mcp.linear.app/mcp"

[git]
key = "~/.ssh/id_ed25519"
name = "A"
email = "a@example.com"

[[git.hosts]]
host = "github.com"
push = ["a/b"]

[network]
unknown = "deny"
allow = ["@github", "docs.example.com"]
tcp = ["10.1.1.1:5432"]
deny = ["gist.github.com"]
purpose = "Triage."

[network.credentials]
GH_TOKEN = ["github.com"]
`

func writeProject(t *testing.T, body string) (projectPath string) {
	t.Helper()
	projectPath = t.TempDir()
	if err := os.WriteFile(ProjectConfigPath(projectPath), []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	return projectPath
}

// A file with other keys keeps them all. Comments and the order of keys are
// lost, as they are with --reconfigure, and the file is replaced by a rename.
func TestProjectFileKeepsOtherKeys(t *testing.T) {
	pp := writeProject(t, richProject)
	before, err := LoadProjectOnly(pp)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ReadProjectFile(pp)
	if err != nil {
		t.Fatal(err)
	}
	f.Config.Network.Allow = append(f.Config.Network.Allow, "new.example.com")
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	after, err := LoadProjectOnly(pp)
	if err != nil {
		t.Fatalf("the saved file does not load: %v", err)
	}
	if got := after.Network.Allow; !reflect.DeepEqual(got, []string{"@github", "docs.example.com", "new.example.com"}) {
		t.Errorf("allow: %v", got)
	}
	after.Network.Allow = before.Network.Allow
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a key changed:\nbefore %+v\nafter  %+v", before, after)
	}
	data, _ := os.ReadFile(ProjectConfigPath(pp))
	if strings.Contains(string(data), "my notes") {
		t.Error("comments are kept, which Save does not do: the docs say they are lost")
	}
	ents, _ := os.ReadDir(pp)
	if len(ents) != 1 {
		t.Errorf("a temporary file was left: %v", ents)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(ProjectConfigPath(pp)); fi.Mode().Perm() != 0o640 {
			t.Errorf("mode %v, want it kept", fi.Mode().Perm())
		}
	}
}

func TestProjectFileStopsIfTheFileChanged(t *testing.T) {
	pp := writeProject(t, richProject)
	f, err := ReadProjectFile(pp)
	if err != nil {
		t.Fatal(err)
	}
	other := richProject + "\n# edited by hand\n"
	if err := os.WriteFile(ProjectConfigPath(pp), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	f.Config.Network.Allow = append(f.Config.Network.Allow, "x.example.com")
	if err := f.Save(); !errors.Is(err, ErrChangedSinceRead) {
		t.Fatalf("got %v", err)
	}
	if got, _ := os.ReadFile(ProjectConfigPath(pp)); string(got) != other {
		t.Error("the file was written over")
	}
	// A file that was not there, and has been made since.
	pp2 := t.TempDir()
	f2, err := ReadProjectFile(pp2)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(ProjectConfigPath(pp2), []byte(`agent = "claude"`), 0o600)
	if err := f2.Save(); !errors.Is(err, ErrChangedSinceRead) {
		t.Errorf("a file made since: %v", err)
	}
	// A file that was there and has gone.
	pp3 := writeProject(t, richProject)
	f3, _ := ReadProjectFile(pp3)
	_ = os.Remove(ProjectConfigPath(pp3))
	if err := f3.Save(); !errors.Is(err, ErrChangedSinceRead) {
		t.Errorf("a file removed since: %v", err)
	}
}

func TestSaveWritesByRenameAndKeepsTheMode(t *testing.T) {
	pp := writeProject(t, `agent = "claude"`)
	cfg, _ := LoadProjectOnly(pp)
	cfg.Agent = "codex"
	if err := Save(cfg, ProjectConfigPath(pp)); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(ProjectConfigPath(pp)); fi.Mode().Perm() != 0o640 {
			t.Errorf("mode %v", fi.Mode().Perm())
		}
	}
	got, _ := LoadProjectOnly(pp)
	if got.Agent != "codex" {
		t.Error(got.Agent)
	}
	// A path in a directory that is not there yet is made.
	if err := Save(cfg, filepath.Join(t.TempDir(), "new", "ccodolo.toml")); err != nil {
		t.Error(err)
	}
}
