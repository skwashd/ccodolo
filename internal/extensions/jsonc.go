package extensions

import "errors"

// errUnterminatedComment is returned for a /* comment that never ends. Copilot
// and OpenCode both refuse such a file, so ccodolo must not read a value out
// of it.
var errUnterminatedComment = errors.New("a /* comment never ends")

// stripJSONC turns JSONC into JSON: it removes // and /* */ comments and the
// commas before a closing } or ], and leaves everything inside strings alone.
// A UTF-8 byte order mark is dropped. It does not validate; the JSON decoder
// does that on the result. It also returns the text of each comment (without
// its delimiters), for the rules that look inside comments.
//
// A // comment ends at \n or \r, as in Copilot 1.0.129 and OpenCode 1.19.6
// (tested). U+2028 and U+2029 do not end one in either, so they do not here.
func stripJSONC(data []byte) (out []byte, comments [][]byte, err error) {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		data = data[3:]
	}
	out = make([]byte, 0, len(data))
	// comma is the index in out of a comma that has not been followed by a
	// value yet, or -1. Whitespace and comments after it do not count.
	comma := -1
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch {
		case c == '"':
			comma = -1
			out = append(out, c)
			for i++; i < len(data); i++ {
				out = append(out, data[i])
				if data[i] == '\\' && i+1 < len(data) {
					i++
					out = append(out, data[i])
				} else if data[i] == '"' {
					break
				}
			}
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			start := i + 2
			for i < len(data) && data[i] != '\n' && data[i] != '\r' {
				i++
			}
			comments = append(comments, data[start:i])
			if i < len(data) {
				out = append(out, data[i])
			}
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			start := i + 2
			i += 2
			for i+1 < len(data) && (data[i] != '*' || data[i+1] != '/') {
				i++
			}
			if i+1 >= len(data) {
				return nil, nil, errUnterminatedComment
			}
			comments = append(comments, data[start:i])
			i++
			out = append(out, ' ')
		case c == ',':
			comma = len(out)
			out = append(out, c)
		case c == '}' || c == ']':
			if comma >= 0 {
				out[comma] = ' '
			}
			comma = -1
			out = append(out, c)
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			out = append(out, c)
		default:
			comma = -1
			out = append(out, c)
		}
	}
	return out, comments, nil
}
