package docker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAgentExecUser(t *testing.T) {
	if got := agentExecUser(RuntimeDocker); got != "" {
		t.Errorf("Docker names user %q: its argv would change", got)
	}
	if got := agentExecUser(RuntimeApple); got != "coder" {
		t.Errorf("Apple's user = %q, want coder", got)
	}
}

func TestExecArgsOrder(t *testing.T) {
	got := execArgs("coder", []string{"-it", "-e", "TERM=x"}, "abc", "tmux", "ls")
	want := []string{"exec", "-it", "-e", "TERM=x", "--user", "coder", "abc", "tmux", "ls"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("execArgs = %q, want %q", got, want)
	}
	got = execArgs("", nil, "abc", "ls")
	if want := []string{"exec", "abc", "ls"}; !reflect.DeepEqual(got, want) {
		t.Errorf("execArgs with no user = %q, want %q", got, want)
	}
}

// Every exec of the agent's container on Apple's runtime names coder, because
// the container starts as root there. Docker's argv is pinned in
// actions_test.go and is unchanged.
func TestAppleExecsAreCoder(t *testing.T) {
	t.Setenv("TERM", "xterm-ghostty")
	t.Setenv("COLORTERM", "")
	t.Setenv("WT_SESSION", "")
	rt := RuntimeApple
	for name, argv := range map[string][]string{
		"attach":    AttachArgs(rt, "abc", AgentSession),
		"new shell": NewShellArgs(rt, "abc"),
		"plain":     PlainShellArgs(rt, "abc"),
		"windows":   ListWindowsArgs(rt, "abc"),
		"task":      TaskArgs(rt, "abc", "t", "make", false),
		"kill":      KillWindowArgs(rt, "abc", "tasks", "t"),
		"capture":   CaptureArgs(rt, "abc", "agent"),
	} {
		if argv[0] != "exec" {
			t.Errorf("%s: argv starts %q", name, argv[0])
			continue
		}
		i := slices.Index(argv, "--user")
		if i < 0 || i+2 >= len(argv) || argv[i+1] != "coder" || argv[i+2] != "abc" {
			t.Errorf("%s: want --user coder directly before the container id, got %q", name, argv)
		}
	}
	want := []string{"exec", "-it", "-e", "TERM=xterm-ghostty", "--user", "coder", "abc", "/bin/zsh"}
	if got := PlainShellArgs(rt, "abc"); !reflect.DeepEqual(got, want) {
		t.Errorf("PlainShellArgs = %q, want %q", got, want)
	}
}

// The sidecar's load is not an exec of the agent's container: it never names a
// user, on either runtime.
func TestSidecarLoadNamesNoUser(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		want := []string{"exec", "-i", "n", "/bin/x", "load"}
		if got := loadExecArgs(rt, "n", "/bin/x"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: loadExecArgs = %q, want %q", rt, got, want)
		}
	}
}

// TestEveryExecGoesThroughExecArgs fails when an argument list that starts a
// command in a container is built anywhere but execArgs. A container on Apple's
// runtime starts as root, so an `exec` that forgot --user coder would give a
// root shell, or a root tmux. It parses the source of this package and of the
// dashboard, which builds its argv through this package, and looks at every
// string literal "exec". A new one needs a reason to be here, and the reason is
// almost certainly to call execArgs instead.
func TestEveryExecGoesThroughExecArgs(t *testing.T) {
	dirs := []string{".", filepath.Join("..", "dashboard")}
	found := 0
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				fn, ok := n.(*ast.FuncDecl)
				if !ok {
					// A package level var or const has no function: check it too.
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && lit.Value == `"exec"` {
						found++
						t.Errorf("%s: the literal \"exec\" is outside a function", fset.Position(lit.Pos()))
					}
					return true
				}
				ast.Inspect(fn, func(n ast.Node) bool {
					lit, ok := n.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING || lit.Value != `"exec"` {
						return true
					}
					found++
					if fn.Name.Name != "execArgs" {
						t.Errorf("%s: the literal \"exec\" is in %s. Build every exec argv with execArgs, which names the user that Apple's runtime needs", fset.Position(lit.Pos()), fn.Name.Name)
					}
					return true
				})
				return false
			})
		}
	}
	if found != 1 {
		t.Errorf("found %d literals \"exec\", want exactly 1, in execArgs", found)
	}
}
