package extensions

import (
	"errors"
	"testing"
)

func TestStripJSONC(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"plain", `{"a":1}`, `{"a":1}`},
		{"line comment", "{\"a\":1 // c\n}", "{\"a\":1 \n}"},
		{"block comment", `{"a":/* c */1}`, `{"a": 1}`},
		{"trailing comma object", `{"a":1,}`, `{"a":1 }`},
		{"trailing comma array with space and comment", "[1,2, // x\n ]", "[1,2  \n ]"},
		{"comment markers in a string", `{"a":"http://x/*y*/","b":"\" // z"}`, `{"a":"http://x/*y*/","b":"\" // z"}`},
		{"comma in a string before brace", `{"a":",}"}`, `{"a":",}"}`},
		{"bom", "\xef\xbb\xbf{}", "{}"},
		// A // comment ends at a bare carriage return, as in Copilot and
		// OpenCode (tested): what follows is code.
		{"line comment ended by a carriage return", "{\"a\":1 // c\r\"b\":2}", "{\"a\":1 \r\"b\":2}"},
		{"line comment ended by crlf", "{\"a\":1 // c\r\n}", "{\"a\":1 \r\n}"},
		// Neither agent ends a // comment at U+2028 or U+2029 (tested).
		{"line separator stays in the comment", "{\"a\":1 // c\u2028\"b\":2\n}", "{\"a\":1 \n}"},
		{"paragraph separator stays in the comment", "{\"a\":1 // c\u2029\"b\":2\n}", "{\"a\":1 \n}"},
	} {
		got, _, err := stripJSONC([]byte(tc.in))
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
}

// Copilot and OpenCode refuse a file with a /* comment that never ends, so
// ccodolo does not read a value from it either.
func TestStripJSONCUnterminatedBlockComment(t *testing.T) {
	for _, in := range []string{`{"a":1 /* x`, `{"a":1} /*`, `/*/`, `{"a": /* }`} {
		if _, _, err := stripJSONC([]byte(in)); !errors.Is(err, errUnterminatedComment) {
			t.Errorf("%q: err = %v", in, err)
		}
	}
}

func TestStripJSONCReturnsComments(t *testing.T) {
	_, comments, err := stripJSONC([]byte("{/* a */\"k\":\"// no\" // b\r}"))
	if err != nil || len(comments) != 2 || string(comments[0]) != " a " || string(comments[1]) != " b" {
		t.Errorf("comments = %q, %v", comments, err)
	}
}
