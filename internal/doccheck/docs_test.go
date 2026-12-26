// Package doccheck holds tests that keep the docs in step with the code. It
// has no non-test files: the tests read README.md, AGENTS.md and docs/ and
// check them against the config structs, the config loader and the planners.
// The style follows internal/tool/docs_test.go.
package doccheck

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

// repoRoot is the repository root, from this package's directory.
var repoRoot = filepath.Join("..", "..")

// doc is one markdown file. Path is from the repository root, with slashes.
type doc struct {
	Path string
	Text string
}

// readDoc reads one file, named from the repository root with slashes.
func readDoc(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(data)
}

// globDocs returns the files that match each pattern, sorted. A pattern that
// matches nothing is an error: the docs have moved and the test must follow.
func globDocs(t *testing.T, patterns ...string) []doc {
	t.Helper()
	var out []doc
	for _, p := range patterns {
		matches, err := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			t.Fatalf("no file matches %s: have the docs moved?", p)
		}
		slices.Sort(matches)
		for _, m := range matches {
			rel, err := filepath.Rel(repoRoot, m)
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.ToSlash(rel)
			out = append(out, doc{rel, readDoc(t, rel)})
		}
	}
	return out
}

// userDocs returns what a user reads: README.md and the pages of docs/. The
// config key, toml block and pinned version checks cover these.
func userDocs(t *testing.T) []doc {
	t.Helper()
	return globDocs(t, "README.md", "docs/*.md")
}

// allDocs adds what a contributor reads: AGENTS.md and docs/development/.
// The link check covers these too.
func allDocs(t *testing.T) []doc {
	t.Helper()
	return append(userDocs(t), globDocs(t, "AGENTS.md", "docs/development/*.md")...)
}

// mdLine is one line of a markdown file. Fence is true for the lines of a
// fenced code block, including the fence lines. Lang is the info string of
// the block's opening fence.
type mdLine struct {
	No    int
	Text  string
	Fence bool
	Lang  string
	Role  fenceRole
}

type fenceRole int

const (
	roleText fenceRole = iota
	roleOpen
	roleBody
	roleClose
)

var fenceRE = regexp.MustCompile("^\\s*(`{3,}|~{3,})\\s*([^`]*?)\\s*$")

// splitMarkdown marks which lines are inside fenced code blocks. A fence
// closes on a line of the same character, at least as long, with nothing
// else on it, so a four-backtick block can hold three-backtick blocks.
func splitMarkdown(text string) []mdLine {
	var out []mdLine
	var open, lang string
	for i, l := range strings.Split(text, "\n") {
		m := fenceRE.FindStringSubmatch(l)
		switch {
		case open == "" && m != nil:
			open, lang = m[1], m[2]
			out = append(out, mdLine{i + 1, l, true, lang, roleOpen})
		case open != "":
			if m != nil && m[2] == "" && m[1][0] == open[0] && len(m[1]) >= len(open) {
				out = append(out, mdLine{i + 1, l, true, lang, roleClose})
				open, lang = "", ""
			} else {
				out = append(out, mdLine{i + 1, l, true, lang, roleBody})
			}
		default:
			out = append(out, mdLine{No: i + 1, Text: l})
		}
	}
	return out
}

var (
	headingRE   = regexp.MustCompile(`^(#{1,6})\s+(.*?)(\s+#+)?\s*$`)
	mdLinkRE    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	htmlTagRE   = regexp.MustCompile(`<[^>]*>`)
	inlineLink  = regexp.MustCompile(`\]\(#([^)\s]*)\)`)
	refLink     = regexp.MustCompile(`^\s*\[[^\]]+\]:\s*#(\S+)\s*$`)
	htmlAnchor  = regexp.MustCompile(`<a\s[^>]*(?:name|id)="([^"]+)"`)
	codeSpanRE  = regexp.MustCompile("`[^`]*`")
	slugStripRE = regexp.MustCompile(`[^\p{L}\p{N}\p{M} _-]`)
)

// slug is GitHub's anchor for a heading: the text without markup, in lower
// case, with everything but letters, digits, spaces, hyphens and underscores
// removed, and spaces turned into hyphens. A repeat gets -1, -2 and so on.
func slug(heading string) string {
	s := mdLinkRE.ReplaceAllString(heading, "$1")
	s = htmlTagRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ToLower(s)
	s = slugStripRE.ReplaceAllString(s, "")
	return strings.ReplaceAll(s, " ", "-")
}

// anchors returns every anchor of a markdown file: the slug of each heading
// outside code fences, numbered for repeats, and explicit HTML anchors.
func anchors(lines []mdLine) map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	for _, l := range lines {
		if l.Fence {
			continue
		}
		if m := headingRE.FindStringSubmatch(l.Text); m != nil {
			s := slug(m[2])
			if n := seen[s]; n > 0 {
				out[fmt.Sprintf("%s-%d", s, n)] = true
			} else {
				out[s] = true
			}
			seen[s]++
		}
		for _, m := range htmlAnchor.FindAllStringSubmatch(l.Text, -1) {
			out[m[1]] = true
		}
	}
	return out
}

// pageLinks returns each in-page link target with its line number, ignoring
// code fences and inline code.
func pageLinks(lines []mdLine) []struct {
	No     int
	Target string
} {
	var out []struct {
		No     int
		Target string
	}
	add := func(no int, target string) {
		out = append(out, struct {
			No     int
			Target string
		}{no, target})
	}
	for _, l := range lines {
		if l.Fence {
			continue
		}
		text := codeSpanRE.ReplaceAllString(l.Text, "")
		for _, m := range inlineLink.FindAllStringSubmatch(text, -1) {
			add(l.No, m[1])
		}
		if m := refLink.FindStringSubmatch(text); m != nil {
			add(l.No, m[1])
		}
	}
	return out
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Contents":                                                     "contents",
		"Merge semantics (global + project)":                           "merge-semantics-global--project",
		"The 1Password app's SDK library":                              "the-1password-apps-sdk-library",
		"A `[secrets]` table":                                          "a-secrets-table",
		"What this does and does not protect":                          "what-this-does-and-does-not-protect",
		"Link to [Authentication](#whatever)":                          "link-to-authentication",
		"Under_score and <b>html</b> and a-b":                          "under_score-and-html-and-a-b",
		"A connector or server is missing, or a launch stops on `mcp`": "a-connector-or-server-is-missing-or-a-launch-stops-on-mcp",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnchorsRepeatsAndFences(t *testing.T) {
	text := "# One\n## Two\n## Two\n## Two\n```sh\n# not a heading\n```\n````markdown\n```toml\n# nor this\n```\n## nor this either\n````\n<a name=\"x\"></a>\n"
	a := anchors(splitMarkdown(text))
	for _, want := range []string{"one", "two", "two-1", "two-2", "x"} {
		if !a[want] {
			t.Errorf("missing anchor %q in %v", want, a)
		}
	}
	for _, bad := range []string{"two-3", "not-a-heading", "nor-this", "nor-this-either"} {
		if a[bad] {
			t.Errorf("unexpected anchor %q", bad)
		}
	}
}

var fileLinkRE = regexp.MustCompile(`\]\(([^)\s#]+)(?:#([^)\s]*))?\)`)

// fileLink is a link to another file of the repository, with the anchor in
// that file if the link names one.
type fileLink struct {
	No           int
	File, Anchor string
}

// fileLinks returns each link to a relative path, ignoring code fences,
// inline code and links with a scheme (https:, mailto:).
func fileLinks(lines []mdLine) []fileLink {
	var out []fileLink
	for _, l := range lines {
		if l.Fence {
			continue
		}
		text := codeSpanRE.ReplaceAllString(l.Text, "")
		for _, m := range fileLinkRE.FindAllStringSubmatch(text, -1) {
			if strings.Contains(m[1], ":") {
				continue
			}
			out = append(out, fileLink{l.No, m[1], m[2]})
		}
	}
	return out
}

func TestFileLinks(t *testing.T) {
	text := "[a](docs/a.md) [b](../b.md#two) [c](https://example.com/x#y) [d](#here) `[e](e.md)`\n```\n[f](f.md)\n```\n"
	got := fileLinks(splitMarkdown(text))
	want := []fileLink{{1, "docs/a.md", ""}, {1, "../b.md", "two"}}
	if !slices.Equal(got, want) {
		t.Errorf("fileLinks = %v, want %v", got, want)
	}
}

// Every link from one page resolves: a link to a heading of the same page, a
// link to another file of the repository, and a link to a heading of another
// page. The docs are many pages that point at each other, so a renamed
// heading or a moved page shows here.
func TestDocsLinksResolve(t *testing.T) {
	docs := allDocs(t)
	have := map[string]map[string]bool{}
	for _, d := range docs {
		have[d.Path] = anchors(splitMarkdown(d.Text))
	}
	checked := 0
	for _, d := range docs {
		lines := splitMarkdown(d.Text)
		for _, l := range pageLinks(lines) {
			checked++
			if !have[d.Path][l.Target] {
				t.Errorf("%s:%d: link to #%s, but no heading has that anchor", d.Path, l.No, l.Target)
			}
		}
		for _, l := range fileLinks(lines) {
			checked++
			target := path.Join(path.Dir(d.Path), l.File)
			if strings.HasPrefix(target, "../") {
				t.Errorf("%s:%d: link to %s, which is outside the repository", d.Path, l.No, l.File)
				continue
			}
			if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(target))); err != nil {
				t.Errorf("%s:%d: link to %s, but %s does not exist", d.Path, l.No, l.File, target)
				continue
			}
			if l.Anchor == "" {
				continue
			}
			page, ok := have[target]
			if !ok {
				t.Errorf("%s:%d: link to %s#%s, but %s is not a page this test reads", d.Path, l.No, l.File, l.Anchor, target)
			} else if !page[l.Anchor] {
				t.Errorf("%s:%d: link to %s#%s, but no heading of %s has that anchor", d.Path, l.No, l.File, l.Anchor, target)
			}
		}
	}
	if checked < 50 {
		t.Fatalf("checked only %d links: has the link syntax or the layout changed?", checked)
	}
}

// tomlKeys returns every TOML key of a struct type, following nested
// structs, slices and maps of structs.
func tomlKeys(t reflect.Type, seen map[reflect.Type]bool, out map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag, ok := f.Tag.Lookup("toml")
		name, _, _ := strings.Cut(tag, ",")
		if !ok || name == "-" || name == "" {
			continue
		}
		out[name] = true
		tomlKeys(f.Type, seen, out)
	}
}

// Every TOML key of the config structs appears in the user docs, in a code
// span or in a toml block, as a whole word (so "env" is not found in
// "env_vars").
func TestDocsMentionEveryConfigKey(t *testing.T) {
	keys := map[string]bool{}
	seen := map[reflect.Type]bool{}
	tomlKeys(reflect.TypeOf(config.Config{}), seen, keys)
	tomlKeys(reflect.TypeOf(config.MCPServer{}), seen, keys)
	if !keys["mcp_servers"] || !keys["bearer_token_env"] || !keys["agent"] {
		t.Fatalf("reflection found too few keys: %v", keys)
	}

	var searchable strings.Builder
	for _, d := range userDocs(t) {
		for _, l := range splitMarkdown(d.Text) {
			switch {
			case l.Fence && l.Lang == "toml":
				searchable.WriteString(l.Text + "\n")
			case !l.Fence:
				for _, span := range codeSpanRE.FindAllString(l.Text, -1) {
					searchable.WriteString(span + "\n")
				}
			}
		}
	}
	for key := range keys {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(key) + `\b`).MatchString(searchable.String()) {
			t.Errorf("README.md and docs/*.md never mention the config key %q in a code span or a toml block", key)
		}
	}
}

// tomlBlock is one ```toml block of a page.
type tomlBlock struct {
	Path string
	Line int
	Text string
}

func tomlBlocks(lines []mdLine) []tomlBlock {
	var out []tomlBlock
	for _, l := range lines {
		if !l.Fence || !strings.EqualFold(strings.TrimSpace(l.Lang), "toml") {
			continue
		}
		switch l.Role {
		case roleOpen:
			out = append(out, tomlBlock{Line: l.No})
		case roleBody:
			out[len(out)-1].Text += l.Text + "\n"
		}
	}
	return out
}

var fileHeaderRE = regexp.MustCompile(`(?m)^# (~/\.ccodolo/(?:projects/([^/\s]+)/)?ccodolo\.toml)\s*$`)

// splitFiles applies the rule for a block that shows more than one file. A
// block is one project file, unless it has comment lines that name files,
// such as "# ~/.ccodolo/ccodolo.toml": the text after each such line is
// that file, the global one or a project's.
func splitFiles(b tomlBlock) (files map[string]string, err error) {
	files = map[string]string{}
	idx := fileHeaderRE.FindAllStringSubmatchIndex(b.Text, -1)
	if len(idx) == 0 {
		files["projects/block/ccodolo.toml"] = b.Text
		return files, nil
	}
	if pre := strings.TrimSpace(b.Text[:idx[0][0]]); pre != "" {
		return nil, fmt.Errorf("text before the first file header: %q", pre)
	}
	for i, m := range idx {
		end := len(b.Text)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		name := "ccodolo.toml"
		if m[4] >= 0 {
			name = "projects/" + b.Text[m[4]:m[5]] + "/ccodolo.toml"
		}
		if _, dup := files[name]; dup {
			return nil, fmt.Errorf("two headers for %s", name)
		}
		files[name] = b.Text[m[1]:end]
	}
	return files, nil
}

// Every toml block of the user docs loads through config.Load and passes
// validation. The rule for what a block is: see splitFiles. No block is
// skipped: a block that is only a fragment fails here, so a page must
// show a whole file, or use another fence language for a fragment.
func TestDocsTOMLBlocksLoad(t *testing.T) {
	var blocks []tomlBlock
	for _, d := range userDocs(t) {
		for _, b := range tomlBlocks(splitMarkdown(d.Text)) {
			b.Path = d.Path
			blocks = append(blocks, b)
		}
	}
	if len(blocks) < 10 {
		t.Fatalf("found only %d toml blocks: has the fence syntax changed?", len(blocks))
	}
	for _, b := range blocks {
		t.Run(fmt.Sprintf("%s:%d", b.Path, b.Line), func(t *testing.T) {
			files, err := splitFiles(b)
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			var project string
			for name, text := range files {
				p := filepath.Join(home, ".ccodolo", filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(name, "projects/") {
					project = filepath.Dir(p)
				}
			}
			if project == "" {
				project = filepath.Join(home, ".ccodolo", "projects", "empty")
				if err := os.MkdirAll(project, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Load(project)
			if err != nil {
				t.Fatalf("%s:%d: %v", b.Path, b.Line, err)
			}
			if err := config.ValidateMerged(cfg); err != nil {
				t.Errorf("%s:%d: %v", b.Path, b.Line, err)
			}
			// Each file on its own, as --reconfigure loads the project's.
			if p, err := config.LoadProjectOnly(project); err != nil {
				t.Errorf("%s:%d: %v", b.Path, b.Line, err)
			} else if err := config.Validate(p); err != nil {
				t.Errorf("%s:%d: project file: %v", b.Path, b.Line, err)
			}
		})
	}
}
