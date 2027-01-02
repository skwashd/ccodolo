package sidecar

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// InterfaceLabel is the image label that names the interface version. A
// sidecar image and ccodolo agree on it, so a ccodolo never starts an image it
// does not understand.
const InterfaceLabel = "ccodolo.interface"

// SupportedInterfaces are the interface versions this ccodolo works with.
var SupportedInterfaces = []string{"1"}

// HelperPath is where an image keeps the helper program.
const HelperPath = "/ccodolo-agent"

// Exec runs the runtime CLI. It is the one seam: tests replace it, so no
// container runtime is needed. Output of the command goes to stdout, and
// anything it says on its error stream to stderr. The runtime does its own
// registry login, and ccodolo never reads or stores one.
type Exec func(binary string, args []string, stdout, stderr io.Writer) error

// Engine is a container runtime, as far as this package needs one.
type Engine struct {
	// Binary is "docker", or "container" for Apple's runtime.
	Binary string
	Exec   Exec
	// Progress receives what a pull prints. Nil discards it.
	Progress io.Writer
}

// OSExec runs the command for real.
func OSExec(binary string, args []string, stdout, stderr io.Writer) error {
	cmd := exec.Command(binary, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}

// inspectArgs, pullArgs and exportArgs build the argv after the binary. The
// binary is a parameter so that a divergence between the runtimes lands in one
// place.
func inspectArgs(_ string, image string) []string {
	return []string{"image", "inspect", image}
}

func pullArgs(_ string, image string) []string {
	return []string{"image", "pull", image}
}

// exportArgs runs an image that ccodolo cannot check only to print one file, so
// it takes away everything that run does not need. The image was pulled and
// checked by Ensure just before, so Docker is told not to pull again, which
// would otherwise reach a registry on a missing tag. Apple's container takes
// only --cap-drop among these: it is the one flag that internal/docker also
// uses for that runtime, and each container there is a VM of its own.
func exportArgs(binary string, image string) []string {
	args := []string{"run", "--rm", "--cap-drop", "ALL"}
	if binary != "container" {
		args = append(args,
			"--pull", "never",
			"--network", "none",
			"--security-opt", "no-new-privileges",
			"--read-only")
	}
	return append(args, "--entrypoint", HelperPath, image, "export")
}

// Present reports whether the image is in the local store.
func (e Engine) Present(image string) bool {
	return e.Exec(e.Binary, inspectArgs(e.Binary, image), io.Discard, io.Discard) == nil
}

// Ensure makes sure the image is in the local store. It pulls only when the
// image is missing, from exactly the reference given, and never tries another
// registry. A development build's image is never pulled.
func (e Engine) Ensure(ref Ref) error {
	if e.Present(ref.Image) {
		return nil
	}
	if ref.Local {
		return fmt.Errorf("the sidecar image %s is not in the local image store: this is a development build of ccodolo, so it does not pull. Build it with %s", ref.Image, BuildScript)
	}
	var stderr bytes.Buffer
	progress := e.Progress
	if progress == nil {
		progress = io.Discard
	}
	if err := e.Exec(e.Binary, pullArgs(e.Binary, ref.Image), progress, io.MultiWriter(progress, &stderr)); err != nil {
		return fmt.Errorf("pulling the sidecar image %s failed: %w%s. ccodolo does not try another registry. Check the image key in ccodolo.toml and your registry login (docker login, or container registry login)", ref.Image, err, tail(stderr.String()))
	}
	return nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return " (" + strings.Join(lines, "; ") + ")"
}

// Info is what ccodolo reads from an image.
type Info struct {
	// Interface is the value of the label ccodolo.interface, or "".
	Interface string
	// ID identifies the image contents: the same ID, the same helper. Empty
	// when the runtime's output has none that this package recognises.
	ID string
}

// Inspect reads the interface label and the image ID. Docker and Apple's
// runtime print different JSON, so it looks for the label and the ID by name
// anywhere in the document and does not rely on a layout.
func (e Engine) Inspect(image string) (Info, error) {
	var out, errb bytes.Buffer
	if err := e.Exec(e.Binary, inspectArgs(e.Binary, image), &out, &errb); err != nil {
		return Info{}, fmt.Errorf("inspecting the sidecar image %s failed: %w%s", image, err, tail(errb.String()))
	}
	return parseInspect(out.Bytes())
}

func parseInspect(data []byte) (Info, error) {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return Info{}, fmt.Errorf("reading the image description: %w", err)
	}
	if list, ok := doc.([]any); ok && len(list) > 0 {
		doc = list[0]
	}
	var info Info
	if v, ok := findString(doc, InterfaceLabel); ok {
		info.Interface = v
	}
	// Docker names it Id. Apple's runtime names the image digest.
	for _, key := range []string{"Id", "id", "digest", "Digest"} {
		if v, ok := findString(doc, key); ok && v != "" {
			info.ID = v
			break
		}
	}
	return info, nil
}

// findString returns the first string value stored under key, searching maps
// and lists in order of their keys.
func findString(v any, key string) (string, bool) {
	switch t := v.(type) {
	case map[string]any:
		if s, ok := t[key].(string); ok {
			return s, true
		}
		for _, k := range sortedKeys(t) {
			if s, ok := findString(t[k], key); ok {
				return s, true
			}
		}
	case []any:
		for _, item := range t {
			if s, ok := findString(item, key); ok {
				return s, true
			}
		}
	}
	return "", false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// CheckInterface stops when the image does not name an interface version that
// this ccodolo supports.
func CheckInterface(ref Ref, info Info) error {
	if info.Interface == "" {
		return fmt.Errorf("%s has no %s label, so it is not a ccodolo sidecar image that this ccodolo can use", ref.Image, InterfaceLabel)
	}
	for _, s := range SupportedInterfaces {
		if info.Interface == s {
			return nil
		}
	}
	return fmt.Errorf("%s is for sidecar interface %s, and this ccodolo supports %s: use an image that matches this version of ccodolo, or update ccodolo",
		ref.Image, info.Interface, strings.Join(SupportedInterfaces, ", "))
}

// Check makes sure the image is there and speaks an interface that this
// ccodolo supports, and returns what it read.
func (e Engine) Check(ref Ref) (Info, error) {
	if err := e.Ensure(ref); err != nil {
		return Info{}, err
	}
	info, err := e.Inspect(ref.Image)
	if err != nil {
		return Info{}, err
	}
	if err := CheckInterface(ref, info); err != nil {
		return Info{}, err
	}
	return info, nil
}

// Images are the sidecar images that a launch needs. A nil one is off.
type Images struct {
	Gateway *Ref
	Proxy   *Ref
}

// Helper takes the ccodolo-agent program out of the sidecar images and returns
// the path of a copy in cacheDir. With both images on it comes from the proxy
// image, and the two must name the same interface. The copy is kept by image
// ID, so a later launch starts no container.
func (e Engine) Helper(imgs Images, cacheDir string) (string, error) {
	var source *Ref
	var sourceInfo Info
	var firstInfo *Info
	for _, ref := range []*Ref{imgs.Proxy, imgs.Gateway} {
		if ref == nil {
			continue
		}
		info, err := e.Check(*ref)
		if err != nil {
			return "", err
		}
		if firstInfo == nil {
			source, sourceInfo, firstInfo = ref, info, &info
			continue
		}
		if info.Interface != firstInfo.Interface {
			return "", fmt.Errorf("the sidecar images disagree on the interface: %s is %s and %s is %s. Use images from the same release",
				source.Image, firstInfo.Interface, ref.Image, info.Interface)
		}
	}
	if source == nil {
		return "", errors.New("no sidecar image is on, so there is no helper to take")
	}

	if sourceInfo.ID != "" {
		if path := filepath.Join(cacheDir, cacheName(sourceInfo.ID)); fileExists(path) {
			return path, nil
		}
	}
	var data, errb bytes.Buffer
	if err := e.Exec(e.Binary, exportArgs(e.Binary, source.Image), &data, &errb); err != nil {
		return "", fmt.Errorf("taking the helper out of %s failed: %w%s", source.Image, err, tail(errb.String()))
	}
	if !bytes.HasPrefix(data.Bytes(), []byte("\x7fELF")) {
		return "", fmt.Errorf("%s did not give a program for %s: is it a ccodolo sidecar image?", source.Image, HelperPath)
	}
	name := cacheName(sourceInfo.ID)
	if sourceInfo.ID == "" {
		sum := sha256.Sum256(data.Bytes())
		name = fmt.Sprintf("content-%x", sum[:8])
	}
	return writeCache(cacheDir, name, data.Bytes())
}

// cacheName turns an image ID into a file name that is safe on every host.
func cacheName(id string) string {
	b := []byte(id)
	for i, c := range b {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '-' {
			b[i] = '-'
		}
	}
	return "ccodolo-agent-" + string(b)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// writeCache writes the program to a temporary file and renames it, so a
// launch that stops half way never leaves a short file under the final name.
func writeCache(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
