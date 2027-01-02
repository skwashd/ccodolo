package docker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var (
	appleTarget  = ExecTarget{Runtime: RuntimeApple}
	lockedTarget = ExecTarget{Runtime: RuntimeApple, LockDir: "/workspace/p/wd"}
)

func TestExecArgsOrder(t *testing.T) {
	got := execArgs(appleTarget, []string{"-it", "-e", "TERM=x"}, "abc", "tmux", "ls")
	want := []string{"exec", "-it", "-e", "TERM=x", "--user", "coder", "abc", "tmux", "ls"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("execArgs = %q, want %q", got, want)
	}
	got = execArgs(dockerTarget, nil, "abc", "ls")
	if want := []string{"exec", "abc", "ls"}; !reflect.DeepEqual(got, want) {
		t.Errorf("execArgs for Docker = %q, want %q", got, want)
	}
	// With the lock: root, through the as-coder entry point, in the workspace.
	got = execArgs(lockedTarget, []string{"-it"}, "abc", "tmux", "ls")
	want = []string{"exec", "-it", "--user", "root", "abc", "/etc/ccodolo/lock.sh", "--as-coder", "--workdir", "/workspace/p/wd", "--", "/usr/bin/env", "tmux", "ls"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("execArgs with the lock = %q, want %q", got, want)
	}
	// Docker never goes through the lock, whatever the target says.
	if got := execArgs(ExecTarget{Runtime: RuntimeDocker, LockDir: "/w"}, nil, "abc", "ls"); !reflect.DeepEqual(got, []string{"exec", "abc", "ls"}) {
		t.Errorf("Docker with a lock dir = %q", got)
	}
}

// The six call sites, with and without the lock on Apple's runtime. Without the lock they
// name coder, as before. With it, each is root through the as-coder entry point, and has the
// workspace as its directory argument, which is built by ccodolo and not by the shell.
func TestEveryCallSiteGoesThroughTheLockOnApple(t *testing.T) {
	t.Setenv("TERM", "xterm-ghostty")
	t.Setenv("COLORTERM", "")
	t.Setenv("WT_SESSION", "")
	calls := func(tg ExecTarget) map[string][]string {
		return map[string][]string{
			"attach":    AttachArgs(tg, "abc", AgentSession),
			"new shell": NewShellArgs(tg, "abc"),
			"plain":     PlainShellArgs(tg, "abc"),
			"windows":   ListWindowsArgs(tg, "abc"),
			"task":      TaskArgs(tg, "abc", "t", "make", false),
			"kill":      KillWindowArgs(tg, "abc", "tasks", "t"),
			"capture":   CaptureArgs(tg, "abc", "agent"),
			"started":   execArgs(tg, nil, "abc", "ps", "-o", "etimes=", "-p", "1"),
		}
	}
	for name, argv := range calls(appleTarget) {
		i := slices.Index(argv, "--user")
		if argv[0] != "exec" || i < 0 || argv[i+1] != "coder" || argv[i+2] != "abc" {
			t.Errorf("%s without the lock: %q", name, argv)
		}
	}
	for name, argv := range calls(lockedTarget) {
		i := slices.Index(argv, "--user")
		want := []string{"--user", "root", "abc", "/etc/ccodolo/lock.sh", "--as-coder", "--workdir", "/workspace/p/wd", "--"}
		if argv[0] != "exec" || i < 0 || !reflect.DeepEqual(argv[i:i+len(want)], want) {
			t.Errorf("%s with the lock: %q", name, argv)
			continue
		}
		// What comes after the "--" is the command and nothing of the lock.
		rest := argv[i+len(want):]
		if len(rest) == 0 || slices.Contains(rest, "--as-coder") {
			t.Errorf("%s: the command is %q", name, rest)
		}
		// The lock refuses a command that is not an absolute path ("the command must be an
		// absolute path", a person's run of scripts/verify.sh apple). A command by name goes
		// through env, which looks it up as coder after the drop.
		if len(rest) > 0 && !path.IsAbs(rest[0]) {
			t.Errorf("%s: the lock would refuse the command %q", name, rest)
		}
		if len(rest) > 1 && rest[0] == "/usr/bin/env" && (path.IsAbs(rest[1]) || strings.HasPrefix(rest[1], "-") || strings.Contains(rest[1], "=")) {
			t.Errorf("%s: env is given %q, which is not a program's name", name, rest[1])
		}
		// Flags are before --user, so the runtime reads them.
		for _, f := range argv[1:i] {
			if f == "tmux" || f == "/bin/zsh" {
				t.Errorf("%s: the command is before the user: %q", name, argv)
			}
		}
	}
	// The interactive ones keep their terminal flags and the host's terminal variables.
	if got := PlainShellArgs(lockedTarget, "abc"); !reflect.DeepEqual(got, []string{"exec", "-it", "-e", "TERM=xterm-ghostty", "--user", "root", "abc", "/etc/ccodolo/lock.sh", "--as-coder", "--workdir", "/workspace/p/wd", "--", "/bin/zsh"}) {
		t.Errorf("PlainShellArgs = %q", got)
	}
}

// The workspace of a lock container comes from its label. It is a container path, so a
// label that is not a clean absolute path still means the lock, in /, and never means no lock.
func TestLockDirOfALabel(t *testing.T) {
	for label, want := range map[string]string{
		"":                  "",
		"/workspace/p/wd":   "/workspace/p/wd",
		"/":                 "/",
		"workspace/p":       "/",
		"/workspace/../etc": "/",
		"/workspace//p":     "/",
		"/workspace/p/":     "/",
		"C:\\workspace":     "/",
	} {
		if got := lockDirOf(label); got != want {
			t.Errorf("lockDirOf(%q) = %q, want %q", label, got, want)
		}
	}
	for _, label := range []string{"/workspace/../etc", "x"} {
		argv := execArgs(ExecTarget{Runtime: RuntimeApple, LockDir: label}, nil, "abc", "ls")
		i := slices.Index(argv, "--workdir")
		if argv[i+1] != "/" {
			t.Errorf("a bad directory %q reached the argv: %q", label, argv)
		}
	}
}

// --exec and the dashboard learn whether a container has the lock from its label.
func TestAppleExecTargetFromInspect(t *testing.T) {
	locked, err := parseAppleExecTarget([]byte(`[{"id":"c","configuration":{"id":"c","labels":{"ccodolo.lock":"/workspace/p/wd","ccodolo.project":"p"}}}]`))
	if err != nil || locked != lockedTarget {
		t.Errorf("locked = %+v, %v", locked, err)
	}
	plain, err := parseAppleExecTarget([]byte(`[{"id":"c","configuration":{"id":"c","labels":{"ccodolo.project":"p"}}}]`))
	if err != nil || plain != appleTarget {
		t.Errorf("plain = %+v, %v", plain, err)
	}
	if _, err := parseAppleExecTarget([]byte(`nonsense`)); err == nil {
		t.Error("nonsense was accepted")
	}
	// The dashboard's listing reads the same label.
	sessions, err := parseAppleSessions([]byte(`[{"status":{"state":"running"},"configuration":{"id":"ccodolo-p-wd-1","labels":{"ccodolo.project":"p","ccodolo.workdir":"/h/wd","ccodolo.lock":"/workspace/p/wd"}}},{"status":{"state":"running"},"configuration":{"id":"ccodolo-q-wd-1","labels":{"ccodolo.project":"q","ccodolo.workdir":"/h/wd"}}}]`))
	if err != nil || len(sessions) != 2 {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	if sessions[0].ExecTarget() != lockedTarget || sessions[1].ExecTarget() != appleTarget {
		t.Errorf("targets = %+v, %+v", sessions[0].ExecTarget(), sessions[1].ExecTarget())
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
// runtime starts as root, so an `exec` that forgot the lock would give a root
// shell, or a root tmux. It parses the source of this package and of the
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
						t.Errorf("%s: the literal \"exec\" is in %s. Build every exec argv with execArgs, which names the user and the lock that Apple's runtime needs", fset.Position(lit.Pos()), fn.Name.Name)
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
