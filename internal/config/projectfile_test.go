package config

import (
	"errors"
	"fmt"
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

// A config that is a symbolic link stays a link, and the file it points to is
// the one that is updated, by Save and by ProjectFile.Save.
func TestSavesWriteThroughSymbolicLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	cfgOf := func(agent string) *Config { return &Config{Agent: agent} }
	for _, shape := range []string{"absolute link", "relative link", "chain of two", "regular file"} {
		for _, viaFile := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s via ProjectFile %v", shape, viaFile), func(t *testing.T) {
				pp, other := t.TempDir(), t.TempDir()
				path := ProjectConfigPath(pp)
				real := filepath.Join(other, "dotfiles.toml")
				if err := os.WriteFile(real, []byte(`agent = "claude"`), 0o640); err != nil {
					t.Fatal(err)
				}
				switch shape {
				case "absolute link":
					must(t, os.Symlink(real, path))
				case "relative link":
					rel, _ := filepath.Rel(pp, real)
					must(t, os.Symlink(rel, path))
				case "chain of two":
					mid := filepath.Join(other, "mid.toml")
					must(t, os.Symlink(real, mid))
					must(t, os.Symlink(mid, path))
				default:
					must(t, os.Remove(real))
					real = path
					must(t, os.WriteFile(path, []byte(`agent = "claude"`), 0o640))
				}
				if viaFile {
					f, err := ReadProjectFile(pp)
					must(t, err)
					f.Config.Agent = "codex"
					must(t, f.Save())
				} else {
					must(t, Save(cfgOf("codex"), path))
				}
				fi, err := os.Lstat(path)
				must(t, err)
				if isLink := fi.Mode()&os.ModeSymlink != 0; isLink != (shape != "regular file") {
					t.Errorf("the link was replaced, or made: link = %v", isLink)
				}
				got, err := os.ReadFile(real)
				must(t, err)
				if !strings.Contains(string(got), `agent = "codex"`) {
					t.Errorf("the target is stale: %s", got)
				}
				if st, _ := os.Stat(real); st.Mode().Perm() != 0o640 {
					t.Errorf("mode %v", st.Mode().Perm())
				}
				if ents, _ := os.ReadDir(other); shape != "regular file" && len(ents) > 2 {
					t.Errorf("a temporary file was left: %v", ents)
				}
			})
		}
	}
}

// A link that leads to nothing is followed, and the file is made where it points,
// as os.Create did. A file that changed since it was read is still refused, through
// a link as well.
func TestDanglingLinkAndChangeCheckThroughALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	pp, other := t.TempDir(), t.TempDir()
	path := ProjectConfigPath(pp)
	target := filepath.Join(other, "later.toml")
	must(t, os.Symlink(target, path))
	must(t, Save(&Config{Agent: "codex"}, path))
	if fi, _ := os.Lstat(path); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the dangling link was replaced")
	}
	if got, err := os.ReadFile(target); err != nil || !strings.Contains(string(got), "codex") {
		t.Errorf("the file was not made where the link points: %v %s", err, got)
	}
	f, err := ReadProjectFile(pp)
	must(t, err)
	must(t, os.WriteFile(target, []byte("agent = \"claude\"\n# edited\n"), 0o600))
	if err := f.Save(); !errors.Is(err, ErrChangedSinceRead) {
		t.Errorf("a change through a link was not seen: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
