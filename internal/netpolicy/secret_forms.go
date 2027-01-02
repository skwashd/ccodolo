package netpolicy

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
)

// MinSecretLen is the length under which a value is not searched for. A string
// that short is in the text of ordinary requests, so searching for it would
// refuse them, and a refusal is not worth a guess.
const MinSecretLen = 8

// secretForms returns the forms in which a value can appear in a request, and
// that a search has to look for. Each is a byte string that occurs in the
// request when the value is in it in that form, whatever is around it. They
// are, with duplicates removed:
//
//   - the value as it is;
//   - URL encoded: the escape of a query (a space is "+"), the escape of a path,
//     and every byte as %XX, each with the hex digits in upper and in lower
//     case. Any other mix of escaped and plain bytes is found by decoding the
//     request first: see decodeRounds;
//   - base64, both alphabets, at each of the three alignments: see b64Forms;
//   - hex, in upper and in lower case.
//
// A form that cannot be told from the value is left out. It never returns an
// empty form.
func secretForms(v []byte) [][]byte {
	seen := map[string]bool{}
	var out [][]byte
	add := func(b []byte) {
		if len(b) == 0 || seen[string(b)] {
			return
		}
		seen[string(b)] = true
		out = append(out, b)
	}
	add(append([]byte(nil), v...))

	s := string(v)
	for _, e := range []string{url.QueryEscape(s), url.PathEscape(s), percentAll(v, "0123456789ABCDEF"), percentAll(v, "0123456789abcdef")} {
		add([]byte(e))
		add([]byte(lowerHexEscapes(e)))
	}
	for _, f := range b64Forms(v) {
		add(f)
	}
	add([]byte(hex.EncodeToString(v)))
	add([]byte(strings.ToUpper(hex.EncodeToString(v))))
	return out
}

// percentAll writes every byte as %XX with the digits of the given alphabet.
func percentAll(v []byte, digits string) string {
	var sb strings.Builder
	sb.Grow(len(v) * 3)
	for _, b := range v {
		sb.WriteByte('%')
		sb.WriteByte(digits[b>>4])
		sb.WriteByte(digits[b&15])
	}
	return sb.String()
}

// lowerHexEscapes writes the hex digits of each %XX in s in lower case. The
// bytes that are not part of an escape are not touched.
func lowerHexEscapes(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] != '%' {
			continue
		}
		for j := i + 1; j <= i+2; j++ {
			if b[j] >= 'A' && b[j] <= 'F' {
				b[j] += 'a' - 'A'
			}
		}
		i += 2
	}
	return string(b)
}

// b64Forms returns the base64 forms of v, in the standard and the URL alphabet,
// for each of the three alignments that v can have inside an encoded stream.
//
// Base64 turns each three bytes into four characters, so the characters that
// v produces depend on where v starts, modulo three, and the characters at
// each end also depend on the bytes next to v. The construction, for v of n
// bytes that starts k bytes into a group (k is 0, 1 or 2):
//
//  1. Put k bytes in front of v. Their value does not matter, and zeros are
//     used. Encode the whole, with no padding.
//  2. Keep only the characters that are made of bits of v alone. Character i
//     holds bits 6i to 6i+5 of the stream. The first k bytes are 8k bits, so
//     the first character that has no bit of the prefix is i = ceil(8k/6). The
//     stream that is known ends at 8(k+n) bits, so the last whole character is
//     the one before floor(8(k+n)/6).
//
// The characters that are cut off at either end are the ones that carry bits of
// the neighbours, and are different each time. What is kept is the same
// wherever v is. For n of 8 or more at least 10 characters are kept at every
// alignment. The test encodes v at every offset inside random bytes and
// looks for the forms.
func b64Forms(v []byte) [][]byte {
	n := len(v)
	var out [][]byte
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for k := 0; k < 3; k++ {
			buf := make([]byte, k+n)
			copy(buf[k:], v)
			e := enc.EncodeToString(buf)
			from := (8*k + 5) / 6
			to := 8 * (k + n) / 6
			if to > from && to <= len(e) {
				out = append(out, []byte(e[from:to]))
			}
		}
	}
	return out
}
