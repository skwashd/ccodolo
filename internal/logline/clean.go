package logline

import (
	"strings"
	"unicode/utf8"
)

// strip removes terminal escape sequences, and then every control character.
//
// An escape sequence is removed whole: the CSI form (ESC [ ... final byte, and
// U+009B), the OSC, DCS, SOS, PM and APC forms, which end at BEL or ST, and the
// short forms of ESC and one more character. What is left is checked for any
// other control character, the C1 range included, and for the characters that
// make text read in another order or hide it (bidirectional overrides, zero
// width characters and the line and paragraph separators).
func strip(s string) string {
	if !needsStrip(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == 0x1b:
			i = skipEscape(s, i+1)
		case r == 0x9b: // 8 bit CSI
			i = skipCSI(s, i+size)
		case r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f: // OSC, DCS, SOS, PM, APC
			i = skipString(s, i+size)
		case removable(r):
			i += size
		default:
			b.WriteString(s[i : i+size])
			i += size
		}
	}
	return b.String()
}

func needsStrip(s string) bool {
	for _, r := range s {
		if removable(r) || r == 0x1b {
			return true
		}
	}
	return false
}

// removable is a character that never belongs in a line of the log.
func removable(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x206f, r == 0xfeff:
		return true
	}
	return false
}

// skipEscape is called with i after an ESC, and returns the index after the
// sequence.
func skipEscape(s string, i int) int {
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		return skipCSI(s, i+1)
	case ']', 'P', 'X', '^', '_':
		return skipString(s, i+1)
	}
	// ESC, any intermediate bytes (0x20 to 0x2f), and a final byte.
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipCSI skips parameter bytes (0x30 to 0x3f), intermediate bytes (0x20 to
// 0x2f) and the final byte (0x40 to 0x7e).
func skipCSI(s string, i int) int {
	for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
		i++
	}
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipString skips a string sequence to its end: BEL, ST (ESC \), or the
// 8 bit ST (U+009C). One that never ends takes the rest of the text, so
// nothing after it can be read as part of the line.
func skipString(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == 0x07:
			return i + 1
		case s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\':
			return i + 2
		case strings.HasPrefix(s[i:], "\u009c"):
			return i + len("\u009c")
		}
		i++
	}
	return i
}

// cut shortens s to n bytes at a character boundary, and marks the cut.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 3 {
		return s[:n]
	}
	end := n - 3
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
}
