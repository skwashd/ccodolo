package sidecar

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

const dockerInspect = `[{"Id":"sha256:aaaa","Config":{"Labels":{"ccodolo.interface":"1"}}}]`
const appleInspect = `[{"name":"x","index":{"digest":"sha256:bbbb"},"variants":[{"config":{"config":{"Labels":{"ccodolo.interface":"1"}}}}]}]`

// fake is a runtime that records every call.
type fake struct {
	calls   [][]string
	present map[string]bool
	inspect map[string]string
	pullErr error
	export  map[string][]byte
}

func (f *fake) exec(binary string, args []string, stdout, stderr io.Writer) error {
	f.calls = append(f.calls, append([]string{binary}, args...))
	image := args[len(args)-1]
	switch {
	case args[0] == "image" && args[1] == "inspect":
		if !f.present[image] {
			return errors.New("no such image")
		}
		_, _ = io.WriteString(stdout, f.inspect[image])
	case args[0] == "image" && args[1] == "pull":
		if f.pullErr != nil {
			_, _ = io.WriteString(stderr, "denied: requested access to the resource is denied\n")
			return f.pullErr
		}
		f.present[image] = true
	case args[0] == "run":
		_, _ = stdout.Write(f.export[args[len(args)-2]])
	}
	return nil
}

func newFake() *fake {
	return &fake{present: map[string]bool{}, inspect: map[string]string{}, export: map[string][]byte{}}
}

func (f *fake) engine(binary string) Engine {
	return Engine{Binary: binary, Exec: f.exec}
}

func TestArgv(t *testing.T) {
	for _, bin := range []string{"docker", "container"} {
		if got := inspectArgs(bin, "img"); !reflect.DeepEqual(got, []string{"image", "inspect", "img"}) {
			t.Errorf("%s inspect: %v", bin, got)
		}
		if got := pullArgs(bin, "img"); !reflect.DeepEqual(got, []string{"image", "pull", "img"}) {
			t.Errorf("%s pull: %v", bin, got)
		}
		want := []string{"run", "--rm", "--cap-drop", "ALL", "--pull", "never", "--network", "none",
			"--security-opt", "no-new-privileges", "--read-only", "--entrypoint", "/ccodolo-agent", "img", "export"}
		if bin == "container" {
			want = []string{"run", "--rm", "--cap-drop", "ALL", "--entrypoint", "/ccodolo-agent", "img", "export"}
		}
		if got := exportArgs(bin, "img"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s export: %v", bin, got)
		}
	}
}

func TestEnsureSkipsPullWhenPresent(t *testing.T) {
	f := newFake()
	f.present["img:1"] = true
	if err := f.engine("docker").Ensure(Ref{Image: "img:1"}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || f.calls[0][2] != "inspect" {
		t.Errorf("only an inspect was expected: %v", f.calls)
	}
}

func TestEnsurePullsWhenMissing(t *testing.T) {
	f := newFake()
	if err := f.engine("container").Ensure(Ref{Image: "img:1"}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"container", "image", "inspect", "img:1"}, {"container", "image", "pull", "img:1"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls %v, want %v", f.calls, want)
	}
}

func TestFailedPullNamesTheReferenceAndTriesNothingElse(t *testing.T) {
	f := newFake()
	f.pullErr = errors.New("exit status 1")
	ref := Ref{Image: "artifactory.example.com/mirror/ccodolo-git-gateway:1.4.0"}
	_, err := f.engine("docker").Check(ref)
	if err == nil {
		t.Fatal("a failed pull must stop")
	}
	if !strings.Contains(err.Error(), ref.Image) || !strings.Contains(err.Error(), "does not try another registry") {
		t.Errorf("the error should name the reference: %v", err)
	}
	pulls := 0
	for _, c := range f.calls {
		if c[2] == "pull" {
			pulls++
			if c[3] != ref.Image {
				t.Errorf("pulled %q, which is not the configured reference", c[3])
			}
		}
		if c[1] == "run" {
			t.Error("nothing may run after a failed pull")
		}
	}
	if pulls != 1 {
		t.Errorf("want exactly one pull, got %d: %v", pulls, f.calls)
	}
}

func TestLocalImageIsNeverPulled(t *testing.T) {
	f := newFake()
	err := f.engine("docker").Ensure(Ref{Image: "ccodolo-git-gateway:dev", Local: true})
	if err == nil || !strings.Contains(err.Error(), BuildScript) {
		t.Fatalf("want an error naming %s, got %v", BuildScript, err)
	}
	for _, c := range f.calls {
		if c[2] == "pull" {
			t.Error("a development image must not be pulled")
		}
	}
}

func TestUnsupportedInterfaceStops(t *testing.T) {
	f := newFake()
	f.present["img"] = true
	f.inspect["img"] = `[{"Id":"sha256:aaaa","Config":{"Labels":{"ccodolo.interface":"2"}}}]`
	_, err := f.engine("docker").Check(Ref{Image: "img"})
	if err == nil || !strings.Contains(err.Error(), "interface 2") {
		t.Fatalf("want an interface error, got %v", err)
	}
	f.inspect["img"] = `[{"Id":"sha256:aaaa","Config":{"Labels":{}}}]`
	if _, err := f.engine("docker").Check(Ref{Image: "img"}); err == nil || !strings.Contains(err.Error(), InterfaceLabel) {
		t.Fatalf("a missing label should stop: %v", err)
	}
}

func TestParseInspectBothLayouts(t *testing.T) {
	for name, tc := range map[string]struct{ in, id string }{
		"docker": {dockerInspect, "sha256:aaaa"},
		"apple":  {appleInspect, "sha256:bbbb"},
	} {
		info, err := parseInspect([]byte(tc.in))
		if err != nil || info.Interface != "1" || info.ID != tc.id {
			t.Errorf("%s: %+v, %v", name, info, err)
		}
	}
	if _, err := parseInspect([]byte("not json")); err == nil {
		t.Error("bad JSON should be an error")
	}
}

var elf = []byte("\x7fELFprogram")

func TestHelperIsCachedByImageID(t *testing.T) {
	f := newFake()
	f.present["gw:1"] = true
	f.inspect["gw:1"] = dockerInspect
	f.export["gw:1"] = elf
	dir := t.TempDir()
	e := f.engine("docker")

	path, err := e.Helper(Images{Gateway: &Ref{Image: "gw:1"}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, elf) {
		t.Errorf("cached file %q", got)
	}
	// Windows has no execute bit, and Docker there mounts the file as one that can be run.
	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", info.Mode())
	}
	if filepath.Dir(path) != dir || strings.Contains(filepath.Base(path), ":") {
		t.Errorf("path %q", path)
	}
	runs := countRuns(f)
	if runs != 1 {
		t.Fatalf("want one export, got %d", runs)
	}

	// A tag that now points at other contents has another ID: it exports again.
	// The same ID does not.
	if _, err := e.Helper(Images{Gateway: &Ref{Image: "gw:1"}}, dir); err != nil {
		t.Fatal(err)
	}
	if countRuns(f) != 1 {
		t.Error("the second launch must not start a container")
	}
	f.inspect["gw:1"] = strings.Replace(dockerInspect, "aaaa", "cccc", 1)
	if _, err := e.Helper(Images{Gateway: &Ref{Image: "gw:1"}}, dir); err != nil {
		t.Fatal(err)
	}
	if countRuns(f) != 2 {
		t.Error("a new image ID must export again")
	}
}

func countRuns(f *fake) int {
	n := 0
	for _, c := range f.calls {
		if c[1] == "run" {
			n++
		}
	}
	return n
}

func TestHelperWithoutImageIDStillWorks(t *testing.T) {
	f := newFake()
	f.present["gw:1"] = true
	f.inspect["gw:1"] = `[{"Config":{"Labels":{"ccodolo.interface":"1"}}}]`
	f.export["gw:1"] = elf
	path, err := f.engine("docker").Helper(Images{Gateway: &Ref{Image: "gw:1"}}, t.TempDir())
	if err != nil || !strings.Contains(path, "content-") {
		t.Fatalf("%q, %v", path, err)
	}
}

func TestHelperTakenFromProxyWhenBothAreOn(t *testing.T) {
	f := newFake()
	for _, img := range []string{"gw:1", "px:1"} {
		f.present[img] = true
	}
	f.inspect["gw:1"] = dockerInspect
	f.inspect["px:1"] = strings.Replace(dockerInspect, "aaaa", "dddd", 1)
	f.export["gw:1"] = []byte("\x7fELFgateway")
	f.export["px:1"] = []byte("\x7fELFproxy")
	path, err := f.engine("docker").Helper(Images{Gateway: &Ref{Image: "gw:1"}, Proxy: &Ref{Image: "px:1"}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "\x7fELFproxy" {
		t.Errorf("the helper should come from the proxy image, got %q", got)
	}
}

func TestHelperStopsWhenInterfacesDiffer(t *testing.T) {
	f := newFake()
	f.present["gw:1"], f.present["px:1"] = true, true
	f.inspect["gw:1"] = dockerInspect
	f.inspect["px:1"] = dockerInspect
	// Both are supported today, so make the check itself see two values.
	old := SupportedInterfaces
	SupportedInterfaces = []string{"1", "2"}
	t.Cleanup(func() { SupportedInterfaces = old })
	f.inspect["px:1"] = strings.Replace(dockerInspect, `"1"`, `"2"`, 1)
	_, err := f.engine("docker").Helper(Images{Gateway: &Ref{Image: "gw:1"}, Proxy: &Ref{Image: "px:1"}}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("want a disagreement, got %v", err)
	}
	if countRuns(f) != 0 {
		t.Error("nothing may run when the images disagree")
	}
}

func TestHelperRejectsOutputThatIsNotAProgram(t *testing.T) {
	f := newFake()
	f.present["gw:1"] = true
	f.inspect["gw:1"] = dockerInspect
	f.export["gw:1"] = []byte("exec: not found")
	if _, err := f.engine("docker").Helper(Images{Gateway: &Ref{Image: "gw:1"}}, t.TempDir()); err == nil {
		t.Error("output that is not a program must stop")
	}
}

func TestHelperNeedsAnImage(t *testing.T) {
	if _, err := newFake().engine("docker").Helper(Images{}, t.TempDir()); err == nil {
		t.Error("no image, no helper")
	}
}

func TestCacheName(t *testing.T) {
	if got := cacheName("sha256:ab/cd"); got != "ccodolo-agent-sha256-ab-cd" {
		t.Errorf("got %q", got)
	}
}
