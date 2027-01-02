//go:build unix

package logline

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// within fails a test that blocks, so a regression is a failure and not a hang.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("it blocked: a file that is not regular was opened for reading")
	}
}

func goodLine() string {
	return `{"time":"2026-12-27T11:00:00Z","kind":"decision","decision":"refused","code":"not_allowed","host":"a.example.com"}` + "\n"
}

// A link, a FIFO and a directory in the place of the log are refused, and none
// of them blocks or is followed.
func TestReadersRefuseWhatIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secret, []byte(goodLine()), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(path string) error{
		"a link to a file":    func(p string) error { return os.Symlink(secret, p) },
		"a link to /dev/zero": func(p string) error { return os.Symlink("/dev/zero", p) },
		"a dangling link":     func(p string) error { return os.Symlink(filepath.Join(dir, "nowhere"), p) },
		"a FIFO":              func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"a directory":         func(p string) error { return os.Mkdir(p, 0o700) },
	}
	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), ProxyFile)
			if err := make(p); err != nil {
				t.Fatal(err)
			}
			within(t, 3*time.Second, func() {
				if _, err := ReadFile(p, "s"); err == nil {
					t.Error("ReadFile read it")
				}
				ls, err := NewFollower(p, "s").Next()
				if len(ls) != 0 {
					t.Errorf("Next read lines from it: %v", ls)
				}
				// A dangling link is a link: refused, and not as a missing file.
				if err == nil && name != "a dangling link" {
					t.Error("Next took it")
				}
			})
		})
	}
}

// A line with no end is dropped as it goes by. The reader does not grow with it,
// does not read it again on the next call, and says so once. A good line after
// it is read.
func TestAHugeLineWithNoNewlineIsDroppedAndNotReadAgain(t *testing.T) {
	p := filepath.Join(t.TempDir(), ProxyFile)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(goodLine())
	chunk := strings.Repeat("x", 1<<20)
	for range 100 { // 100 MB, and no newline
		_, _ = f.WriteString(chunk)
	}
	_ = f.Close()
	fo := NewFollower(p, "s")
	var got []Line
	within(t, 20*time.Second, func() { got, err = fo.Next() })
	if err != nil || len(got) != 1 || fo.LongLines != 1 {
		t.Fatalf("lines %d, long %d, err %v", len(got), fo.LongLines, err)
	}
	off := fo.off
	if off < 100<<20 {
		t.Errorf("only %d bytes were used up, so the next call would read them again", off)
	}
	// The line ends, and a good line follows: it is read, and the long one is not counted twice.
	fh, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = fh.WriteString("\n" + goodLine())
	_ = fh.Close()
	got, err = fo.Next()
	if err != nil || len(got) != 1 || fo.LongLines != 1 {
		t.Errorf("after the line ended: lines %d, long %d, err %v", len(got), fo.LongLines, err)
	}
	// ReadFile gives up on the same file in the same way, and is capped.
	within(t, 20*time.Second, func() {
		ls, err := ReadFile(p, "s")
		if err != nil || len(ls) > 2 {
			t.Errorf("ReadFile: %d lines, %v", len(ls), err)
		}
	})
}

// A refresh reads at most Limit bytes, and the rest comes on the next calls.
func TestFollowerLimitSpreadsAReadOverCalls(t *testing.T) {
	p := filepath.Join(t.TempDir(), ProxyFile)
	var b strings.Builder
	for range 1000 {
		b.WriteString(goodLine())
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	fo := NewFollower(p, "s")
	fo.Limit = int64(len(goodLine()) * 100)
	total, calls := 0, 0
	for total < 1000 && calls < 50 {
		ls, err := fo.Next()
		if err != nil {
			t.Fatal(err)
		}
		if len(ls) > 101 {
			t.Fatalf("one call read %d lines", len(ls))
		}
		total += len(ls)
		calls++
	}
	if total != 1000 || calls < 10 {
		t.Errorf("total %d in %d calls", total, calls)
	}
}
