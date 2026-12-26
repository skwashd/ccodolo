package extensions

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

// markerValue is a secret-looking value the tests put in the environment and
// then search for in everything ccodolo wrote.
const markerValue = "ccodolo-marker-7f3a9c1e-do-not-leak"

var testNow = time.Date(2026, 12, 24, 5, 9, 0, 0, time.UTC)

// fixture is a project directory and a repository directory.
type fixture struct {
	project string
	workdir string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	return fixture{project: t.TempDir(), workdir: t.TempDir()}
}

func (f fixture) write(t *testing.T, base, rel, content string) string {
	t.Helper()
	dir := f.project
	if base == "repo" {
		dir = f.workdir
	}
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func (f fixture) read(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.project, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func connp(b bool) *config.AccountConnectors { return &config.AccountConnectors{All: b} }

// servers is a small catalogue: a local server, a remote one with a bearer
// token, and one with a header and a variable.
func servers() map[string]config.MCPServer {
	return map[string]config.MCPServer{
		"local": {Command: "uvx", Args: []string{"example-server"}, Env: map[string]string{"MODE": "ro"}, EnvVars: []string{"AWS_PROFILE"}},
		"remote": {URL: "https://mcp.example.com/mcp", BearerTokenEnv: "GITHUB_TOKEN",
			Headers: map[string]string{"X-Team": "core"}, EnvHeaders: map[string]string{"X-Api-Key": "API_KEY"}},
	}
}

// plan runs Plan and fails the test on an error.
func (f fixture) plan(t *testing.T, a agent.Agent, cfg *config.Config) Launch {
	t.Helper()
	l, err := Plan(a, cfg, f.project, f.workdir)
	if err != nil {
		t.Fatalf("Plan(%s): %v", a, err)
	}
	return l
}

// apply writes l's changes, discarding Apply's output.
func apply(t *testing.T, l Launch) {
	t.Helper()
	l.Out = &bytes.Buffer{}
	if err := l.Apply(testNow); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

// backups lists the backup files under dir.
func backups(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(d.Name(), ".bak.") {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// jsonString quotes s as a JSON string.
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}
