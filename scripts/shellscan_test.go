package scripts

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// scanned is a shell script with what is not code taken out. code has the same
// length and line structure as the source: the inside of every quoted string
// and every comment and here document body is replaced by spaces, and the
// quote marks stay. So an index in code is an index in the source, and a test
// can read the original text of a string it finds. cBodies are the single
// quoted strings that follow -c, as sh -c takes them.
type scanned struct {
	src, code string
	cBodies   []string
}

// scanShell understands as much shell quoting as these tests need: comments (a
// # that starts a word), single quotes (no escapes inside), double quotes
// (backslash escapes, and $(...) inside them, where quoting starts again),
// backslash escapes outside quotes, and here documents (<<EOF, <<'EOF',
// <<"EOF", <<-EOF). It does not run anything, and it does not need a shell on
// the machine.
func scanShell(src string) scanned {
	s := &scanner{src: src, out: []byte(src)}
	s.code(0, 0)
	return scanned{src: src, code: string(s.out), cBodies: s.bodies}
}

type heredoc struct {
	delim string
	strip bool // <<-: leading tabs are dropped before the delimiter is compared
}

type scanner struct {
	src     string
	out     []byte
	bodies  []string
	pending []heredoc
}

func (s *scanner) blank(from, to int) {
	for i := from; i < to && i < len(s.out); i++ {
		if s.out[i] != '\n' {
			s.out[i] = ' '
		}
	}
}

func (s *scanner) wordStart(i int) bool {
	return i == 0 || strings.IndexByte(" \t\n;&|()<>", s.src[i-1]) >= 0
}

// code scans code from i. With closer ')' it stops at the parenthesis that
// closes a $(, and returns the index after it. With 0 it runs to the end.
func (s *scanner) code(i int, closer byte) int {
	depth := 0
	for i < len(s.src) {
		c := s.src[i]
		switch {
		case c == '\\':
			i += 2
		case c == '\'':
			end := strings.IndexByte(s.src[i+1:], '\'')
			if end < 0 {
				end = len(s.src)
			} else {
				end += i + 1
			}
			if s.followsDashC(i) {
				s.bodies = append(s.bodies, s.src[i+1:end])
			}
			s.blank(i+1, end)
			i = end + 1
		case c == '"':
			i = s.double(i)
		case c == '#' && s.wordStart(i):
			end := strings.IndexByte(s.src[i:], '\n')
			if end < 0 {
				end = len(s.src)
			} else {
				end += i
			}
			s.blank(i, end)
			i = end
		case c == '<' && strings.HasPrefix(s.src[i:], "<<<"):
			i += 3
		case c == '<' && strings.HasPrefix(s.src[i:], "<<") && !strings.HasPrefix(s.src[i:], "<<<"):
			i = s.heredocSpec(i + 2)
		case c == '\n':
			i++
			i = s.heredocBodies(i)
		case closer == ')' && c == '(':
			depth++
			i++
		case closer == ')' && c == ')':
			if depth == 0 {
				return i + 1
			}
			depth--
			i++
		default:
			i++
		}
	}
	return len(s.src)
}

// followsDashC reports whether the quote at i is the argument of -c, possibly
// after a backslash and a line break.
func (s *scanner) followsDashC(i int) bool {
	before := strings.TrimRight(string(s.out[:i]), " \t\\\n")
	return before == "-c" || strings.HasSuffix(before, " -c") || strings.HasSuffix(before, "\t-c") || strings.HasSuffix(before, "\n-c")
}

// double scans a double quoted string that starts at i and returns the index
// after it.
func (s *scanner) double(i int) int {
	k := i + 1
	for k < len(s.src) {
		switch {
		case s.src[k] == '\\':
			k += 2
		case s.src[k] == '"':
			s.blank(i+1, k)
			return k + 1
		case s.src[k] == '$' && k+1 < len(s.src) && s.src[k+1] == '(':
			k = s.code(k+2, ')')
		case s.src[k] == '`':
			end := strings.IndexByte(s.src[k+1:], '`')
			if end < 0 {
				k = len(s.src)
			} else {
				k += end + 2
			}
		default:
			k++
		}
	}
	s.blank(i+1, len(s.src))
	return len(s.src)
}

// heredocSpec reads what follows <<, notes the delimiter, and returns the
// index after it. The body starts after the next line break.
func (s *scanner) heredocSpec(i int) int {
	h := heredoc{}
	if i < len(s.src) && s.src[i] == '-' {
		h.strip = true
		i++
	}
	for i < len(s.src) && (s.src[i] == ' ' || s.src[i] == '\t') {
		i++
	}
	start := i
	for i < len(s.src) && strings.IndexByte(" \t\n;&|<>()", s.src[i]) < 0 {
		i++
	}
	h.delim = strings.Trim(s.src[start:i], `'"\`)
	s.pending = append(s.pending, h)
	return i
}

// heredocBodies blanks the body of each pending here document, from i, and
// returns the index of the line after the last delimiter.
func (s *scanner) heredocBodies(i int) int {
	for _, h := range s.pending {
		for i < len(s.src) {
			end := strings.IndexByte(s.src[i:], '\n')
			line, next := s.src[i:], len(s.src)
			if end >= 0 {
				line, next = s.src[i:i+end], i+end+1
			}
			if h.strip {
				line = strings.TrimLeft(line, "\t")
			}
			s.blank(i, next-boolInt(end >= 0))
			i = next
			if line == h.delim {
				break
			}
		}
	}
	s.pending = nil
	return i
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- helpers the script tests share ---

var checksDef = regexp.MustCompile(`(?m)^([a-z_]+_checks)\(\) \{`)

// uncalledChecks returns each *_checks function that is defined and never
// called, on a line of its own, in code.
func uncalledChecks(sc scanned) []string {
	var bad []string
	for _, m := range checksDef.FindAllStringSubmatch(sc.code, -1) {
		call := regexp.MustCompile(`(?m)^[ \t]+` + m[1] + `([ \t]|$)`)
		if !call.MatchString(sc.code) {
			bad = append(bad, m[1])
		}
	}
	return bad
}

// unparsedBodies returns each sh -c body that sh -n rejects, with the error.
func unparsedBodies(t *testing.T, sc scanned) []string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("NOT RUN: no sh on this machine")
	}
	var bad []string
	for _, body := range sc.cBodies {
		cmd := exec.Command(sh, "-n")
		cmd.Stdin = strings.NewReader(body)
		if out, err := cmd.CombinedOutput(); err != nil {
			bad = append(bad, strings.TrimSpace(string(out))+"\n"+body)
		}
	}
	return bad
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// --- the scanner ---

func TestScanShell(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		seen []string // words that must be code
		gone []string // words that must not be code
	}{
		{"an apostrophe in double quotes", `echo "Apple's runtime"; one_checks; echo "the agent's lifeline"; two_checks`, []string{"one_checks", "two_checks"}, []string{"runtime", "lifeline"}},
		{"a double quote in single quotes", `echo '"'; one_checks; echo 'say "hi'; two_checks`, []string{"one_checks", "two_checks"}, []string{"say"}},
		{"an escaped quote outside quotes", `echo \"; one_checks; echo \'; two_checks`, []string{"one_checks", "two_checks"}, nil},
		{"an escaped quote inside double quotes", `echo "a \" b"; one_checks`, []string{"one_checks"}, []string{"a "}},
		{"a command substitution with its own quotes", `x="$(cmd 'a b' "c d")"; one_checks; y="$(echo "it's")"; two_checks`, []string{"one_checks", "two_checks"}, []string{"a b", "c d", "it's"}},
		{"a nested substitution", `x="$(a "$(b ')')")"; one_checks`, []string{"one_checks"}, nil},
		{"a hash inside a string", `echo "# not a comment"; one_checks; echo '# nor this'; two_checks`, []string{"one_checks", "two_checks"}, []string{"comment", "nor"}},
		{"a hash that starts a comment", "echo ok # note one_checks\ntwo_checks", []string{"two_checks"}, []string{"one_checks", "note"}},
		{"a hash that does not start a word", "echo $#; one_checks\necho ${x#y}; two_checks\necho a#b; three_checks", []string{"one_checks", "two_checks", "three_checks"}, nil},
		{"a comment with an apostrophe", "# it's a comment\none_checks\n", []string{"one_checks"}, []string{"comment"}},
		{"a here document with quotes", "cat <<'EOF'\nit's \"quoted\nhidden_checks\nEOF\none_checks\n", []string{"one_checks"}, []string{"hidden_checks", "quoted"}},
		{"an unquoted here document", "cat <<EOF\nit's hidden_checks\nEOF\none_checks\n", []string{"one_checks"}, []string{"hidden_checks"}},
		{"a here document with a stripped tab", "cat <<-EOF\n\tit's hidden_checks\n\tEOF\none_checks\n", []string{"one_checks"}, []string{"hidden_checks"}},
		{"a here document with a quoted word after it", "cat >f <<'EOF' && echo 'x'\nbody 'unclosed\nEOF\none_checks\n", []string{"one_checks"}, []string{"unclosed"}},
		{"a here string is not a here document", "cat <<< 'a'\none_checks\n", []string{"one_checks"}, []string{"a'"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := scanShell(tc.src)
			if len(sc.code) != len(tc.src) || strings.Count(sc.code, "\n") != strings.Count(tc.src, "\n") {
				t.Fatalf("the length or the lines changed:\n%q\n%q", tc.src, sc.code)
			}
			for _, w := range tc.seen {
				if !strings.Contains(sc.code, w) {
					t.Errorf("%q is not code in %q", w, sc.code)
				}
			}
			for _, w := range tc.gone {
				if strings.Contains(sc.code, w) {
					t.Errorf("%q is still code in %q", w, sc.code)
				}
			}
		})
	}
}

func TestScanShellFindsDashCBodies(t *testing.T) {
	sc := scanShell("a sh -c 'one two'\nb -c \\\n  'three'\necho 'not -c'\nc -c \"x\"\nd -c ''\n")
	want := []string{"one two", "three", ""}
	if strings.Join(sc.cBodies, "|") != strings.Join(want, "|") {
		t.Errorf("bodies = %q, want %q", sc.cBodies, want)
	}
}

// The mistake that these tests exist for: a call pasted inside the single
// quoted body of a check. bash -n accepts the file, and the call never runs.
// The fixture has that shape, and both tests must fail on it.
const brokenFixture = `mode_container() {
  sidecar_checks "$tmp"
}

sidecar_checks() {
  check "x" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'out=$(ccodolo-agent hold 127.0.0.1:9 -- echo ran 2>&1); echo "$out"   git_session_checks "$tmp" "$simage"
| grep -q "cannot reach" && ! echo "$out" | grep -qx ran'
}

git_session_checks() {
  :
}
`

const fixedFixture = `mode_container() {
  sidecar_checks "$tmp"
}

sidecar_checks() {
  check "x" limit 60 docker run --rm --entrypoint sh "$simage" -c \
    'out=$(ccodolo-agent hold 127.0.0.1:9 -- echo ran 2>&1); echo "$out" | grep -q "cannot reach" && ! echo "$out" | grep -qx ran'
  git_session_checks "$tmp" "$simage"
}

git_session_checks() {
  :
}
`

func TestTheBrokenShapeIsCaught(t *testing.T) {
	broken := scanShell(brokenFixture)
	if got := uncalledChecks(broken); len(got) != 1 || got[0] != "git_session_checks" {
		t.Errorf("the call inside the string was not reported: %v", got)
	}
	if got := unparsedBodies(t, broken); len(got) != 1 {
		t.Errorf("the damaged body was not reported: %v", got)
	}
	fixed := scanShell(fixedFixture)
	if got := uncalledChecks(fixed); len(got) != 0 {
		t.Errorf("the good shape was reported: %v", got)
	}
	if got := unparsedBodies(t, fixed); len(got) != 0 {
		t.Errorf("the good body was reported: %v", got)
	}
}
