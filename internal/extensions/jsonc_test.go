package extensions

import "testing"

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
		{"unterminated comment", `{"a":1 /* x`, `{"a":1  `},
	} {
		if got := string(stripJSONC([]byte(tc.in))); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
