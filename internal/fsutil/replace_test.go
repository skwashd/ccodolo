package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 24, 5, 9, 0, 0, time.UTC)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBackupAndReplaceNewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", "config.json")
	backup, err := BackupAndReplace(path, []byte("new"), 0o600, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if backup != "" {
		t.Errorf("backup = %q, want none for a new file", backup)
	}
	if got := readFile(t, path); got != "new" {
		t.Errorf("content = %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("directory holds %d entries, want only the file", len(entries))
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, want 0600", info.Mode().Perm())
		}
	}
}

func TestBackupAndReplaceExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}

	backup, err := BackupAndReplace(path, []byte("new"), 0o600, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := path + ".bak.20261224050900"; backup != want {
		t.Errorf("backup = %q, want %q", backup, want)
	}
	if got := readFile(t, backup); got != "old" {
		t.Errorf("backup content = %q, want the original", got)
	}
	if got := readFile(t, path); got != "new" {
		t.Errorf("content = %q", got)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{path, backup} {
			if info, _ := os.Stat(p); info.Mode().Perm() != 0o640 {
				t.Errorf("%s mode = %v, want the original 0640", p, info.Mode().Perm())
			}
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("directory holds %d entries, want the file and one backup (no temp files)", len(entries))
	}
}

func TestBackupAndReplaceUsesUTC(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	local := testNow.In(time.FixedZone("AEDT", 11*3600))
	backup, err := BackupAndReplace(path, []byte("new"), 0o644, local)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(backup, ".bak.20261224050900") {
		t.Errorf("backup = %q, want the UTC time", backup)
	}
}

func TestBackupAndReplaceSameSecondKeepsEveryBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("v0"), 0o644); err != nil {
		t.Fatal(err)
	}
	var backups []string
	for i, content := range []string{"v1", "v2", "v3"} {
		b, err := BackupAndReplace(path, []byte(content), 0o644, testNow)
		if err != nil {
			t.Fatalf("replace %d: %v", i, err)
		}
		backups = append(backups, b)
	}
	base := path + ".bak.20261224050900"
	want := []string{base, base + ".1", base + ".2"}
	for i, w := range want {
		if backups[i] != w {
			t.Errorf("backup %d = %q, want %q", i, backups[i], w)
		}
		if got := readFile(t, w); got != "v"+strconv.Itoa(i) {
			t.Errorf("backup %d content = %q", i, got)
		}
	}
}

func TestBackupAndReplaceNeverOverwritesPlantedBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	planted := path + ".bak.20261224050900"
	if err := os.WriteFile(planted, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := BackupAndReplace(path, []byte("new"), 0o644, testNow); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, planted); got != "precious" {
		t.Errorf("planted backup = %q, want it untouched", got)
	}
}

func TestBackupAndReplaceFailedBackupLeavesOriginal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a directory that refuses new files")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	if _, err := BackupAndReplace(path, []byte("new"), 0o644, testNow); err == nil {
		t.Fatal("want an error when the backup cannot be written")
	}
	if got := readFile(t, path); got != "old" {
		t.Errorf("content = %q, want the original untouched", got)
	}
}

func TestBackupAndReplaceTooManyBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := path + ".bak.20261224050900"
	if err := os.WriteFile(base, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < maxBackupsPerSecond; i++ {
		if err := os.WriteFile(base+"."+strconv.Itoa(i), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := BackupAndReplace(path, []byte("new"), 0o644, testNow); err == nil {
		t.Fatal("want an error when every name for this second is taken")
	}
	if got := readFile(t, path); got != "old" {
		t.Errorf("content = %q, want the original untouched", got)
	}
}

func TestBackupAndReplaceSymlink(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realDir, "config.json")
	if err := os.WriteFile(realFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(realFile, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	backup, err := BackupAndReplace(link, []byte("new"), 0o644, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced by a regular file")
	}
	if got := readFile(t, realFile); got != "new" {
		t.Errorf("target content = %q", got)
	}
	// The backup is beside the resolved target. The temporary directory may
	// itself be reached through a link (/var on macOS) or a short name
	// (Windows), so resolve the expected path the same way.
	resolved, err := filepath.EvalSymlinks(realFile)
	if err != nil {
		t.Fatal(err)
	}
	if want := resolved + ".bak.20261224050900"; backup != want {
		t.Errorf("backup = %q, want it beside the target, %q", backup, want)
	}
	if got := readFile(t, backup); got != "old" {
		t.Errorf("backup content = %q", got)
	}
}

func TestBackupAndReplaceDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := BackupAndReplace(link, []byte("new"), 0o644, testNow); err == nil {
		t.Fatal("want an error for a link with no target")
	}
}

func TestBackupAndReplaceRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	if _, err := BackupAndReplace(dir, []byte("x"), 0o644, testNow); err == nil {
		t.Fatal("want an error when the path is a directory")
	}
}
