// Package netcred is the host side of [network.credentials]: the placeholder
// that the agent gets in place of a real value, the choice of which values go
// to the proxy, and the lines that the launch prints about them. It reads no
// environment and no file. A function that is given a value reads it and never
// returns it in an error, a log line or a string that a caller might print.
package netcred

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// MinValueLen is the length under which a value is not searched for, and a
// credential is not accepted. The proxy sidecar uses the same number.
const MinValueLen = 8

// ErrShort is returned for a credential whose value is under MinValueLen. A
// caller names the variable, and the message never has the value.
var ErrShort = errors.New("the value is shorter than 8 characters, which is too short to tell from other text")

// Prefix is a known prefix of a provider's tokens. A tool checks it before it
// sends a token, so the placeholder keeps it.
type Prefix struct {
	Text string
	// Source is where the prefix is documented.
	Source string
}

// Prefixes are the token prefixes that a placeholder keeps, longest first.
// There is no list of names of variables: ccodolo never decides that a variable
// is a credential. A value that starts with none of these gets a placeholder
// with no prefix.
//
// Each was read in the provider's own documentation:
//
//   - github_pat_ (fine grained), ghp_ (classic), gho_, ghu_, ghs_, ghr_: the
//     table of token prefixes in
//     https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/about-authentication-to-github
//     The body of a token is Base62, with a six character checksum at the end:
//     https://github.blog/engineering/platform-security/behind-githubs-new-authentication-token-formats/
//   - npm_: https://github.blog/security/announcing-npms-new-access-token-format/
//     (the same format as GitHub's, with the same Base62 body).
//   - glpat-: the table of token prefixes in https://docs.gitlab.com/security/tokens/
//     The page does not say what characters the rest has.
//   - sk-ant-: the prefix of an Anthropic key (sk-ant-api03-..., sk-ant-admin01-...),
//     in https://platform.claude.com/docs/en/api/administration-api.md and
//     https://platform.claude.com/docs/en/manage-claude/compliance-api-access.md
//     The documentation does not say what characters the rest has.
//
// None of the pages gives the length or the whole alphabet of a body. So the
// placeholder's body is made of letters and digits only, which every one of these
// providers' tokens may contain, and which a tool's own check of the format
// accepts when it accepts any token of that provider. The length is that of the
// real value. That is checked against nothing but the documents above: not
// against a real token of each.
var Prefixes = []Prefix{
	{"github_pat_", "GitHub fine grained personal access token"},
	{"sk-ant-", "Anthropic API key"},
	{"glpat-", "GitLab personal, project and group access token"},
	{"ghp_", "GitHub classic personal access token"},
	{"gho_", "GitHub OAuth access token"},
	{"ghu_", "GitHub user to server token"},
	{"ghs_", "GitHub server to server token"},
	{"ghr_", "GitHub refresh token"},
	{"npm_", "npm access token"},
}

const (
	alnum = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	// minRandom is how many random characters a placeholder has at least. A
	// shorter one could be in the text of a request by chance, and the proxy
	// refuses a placeholder where it does not belong. 62^8 is 2e14.
	minRandom = 8
	// minRandomHex is the same for a value that is all hex digits, which has
	// 16 choices a character and not 62: 16^12 is 3e14.
	minRandomHex = 12
)

// Source gives random bytes. It is crypto/rand in a launch and a fixed
// sequence in a test.
type Source = io.Reader

// DefaultSource is crypto/rand.
var DefaultSource Source = rand.Reader

// PrefixOf returns the known prefix that value starts with, or "".
func PrefixOf(value []byte) string {
	for _, p := range Prefixes {
		if len(value) >= len(p.Text) && string(value[:len(p.Text)]) == p.Text {
			return p.Text
		}
	}
	return ""
}

// IsClassicGitHubToken reports whether value starts with "ghp_", the prefix of a
// classic personal access token, which cannot be limited to a repository. It
// reads the prefix only.
func IsClassicGitHubToken(value []byte) bool {
	return len(value) >= 4 && string(value[:4]) == "ghp_"
}

// New returns a placeholder for value: random, with the same length, and with
// the known prefix when there is one and enough room for random characters
// after it. A value that is shorter than a prefix plus 8 random characters
// (12 for a value of hex digits) gets no prefix, and is random in all its
// length. A value of fewer than MinValueLen bytes is refused.
//
// src is where the randomness comes from. The result is never equal to value,
// and never has value in it or is in it.
func New(value []byte, src Source) ([]byte, error) {
	if len(value) < MinValueLen {
		return nil, ErrShort
	}
	prefix := PrefixOf(value)
	body := value[len(prefix):]
	alphabet := alnum
	need := minRandom
	if isHex(body) {
		alphabet = hexAlphabet(body)
		need = minRandomHex
	}
	if len(body) < need {
		// Not enough room after the prefix.
		prefix, body = "", value
		alphabet, need = alnum, minRandom
		if isHex(body) {
			alphabet = hexAlphabet(body)
			need = minRandomHex
		}
	}
	if len(body) < need {
		// A value of 8 to 11 hex digits: use letters and digits, which no tool
		// has a reason to refuse for so short a string.
		alphabet = alnum
	}
	for tries := 0; tries < 16; tries++ {
		out := make([]byte, 0, len(value))
		out = append(out, prefix...)
		r, err := randomString(len(body), alphabet, src)
		if err != nil {
			return nil, err
		}
		out = append(out, r...)
		clear(r)
		if !overlaps(out, value) {
			return out, nil
		}
	}
	return nil, errors.New("could not make a placeholder that differs from the value")
}

func overlaps(a, b []byte) bool {
	return strings.Contains(string(a), string(b)) || strings.Contains(string(b), string(a))
}

func isHex(b []byte) bool {
	lower, upper := true, true
	for _, c := range b {
		isDigit := c >= '0' && c <= '9'
		if !isDigit && (c < 'a' || c > 'f') {
			lower = false
		}
		if !isDigit && (c < 'A' || c > 'F') {
			upper = false
		}
	}
	return len(b) > 0 && (lower || upper)
}

// hexAlphabet is the alphabet that body's digits come from: lower case hex when
// it has no upper case letter, and upper case otherwise.
func hexAlphabet(body []byte) string {
	for _, c := range body {
		if c >= 'A' && c <= 'F' {
			return "0123456789ABCDEF"
		}
	}
	return "0123456789abcdef"
}

// randomString returns n characters of alphabet, with no bias: a byte that
// would favour the first characters is thrown away.
func randomString(n int, alphabet string, src Source) ([]byte, error) {
	out := make([]byte, 0, n)
	limit := 256 - 256%len(alphabet)
	buf := make([]byte, n+8)
	for len(out) < n {
		if _, err := io.ReadFull(src, buf); err != nil {
			clear(out)
			return nil, fmt.Errorf("reading random bytes: %w", err)
		}
		for _, b := range buf {
			if int(b) >= limit {
				continue
			}
			out = append(out, alphabet[int(b)%len(alphabet)])
			if len(out) == n {
				break
			}
		}
	}
	clear(buf)
	return out, nil
}

// Distinct makes a placeholder for each value, and makes sure that no
// placeholder is in another, or in any value, or the other way round: the
// proxy has to tell each from the rest. Names are the variables, for the
// error. The returned map is by name.
func Distinct(values map[string][]byte, src Source) (map[string][]byte, error) {
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, n)
	}
	slices.Sort(names)
	out := map[string][]byte{}
	for _, n := range names {
		var ph []byte
		for tries := 0; ; tries++ {
			p, err := newFor(n, values[n], src)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", n, err)
			}
			clash := false
			for m, v := range values {
				if m != n && overlaps(p, v) {
					clash = true
				}
			}
			for _, q := range out {
				if overlaps(p, q) {
					clash = true
				}
			}
			if !clash {
				ph = p
				break
			}
			if tries > 16 {
				return nil, fmt.Errorf("%s: could not make a placeholder that differs from the other values", n)
			}
		}
		out[n] = ph
	}
	return out, nil
}
