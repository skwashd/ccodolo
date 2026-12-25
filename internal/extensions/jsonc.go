package extensions

// stripJSONC turns JSONC into JSON: it removes // and /* */ comments and the
// commas before a closing } or ], and leaves everything inside strings alone.
// A UTF-8 byte order mark is dropped. It does not validate; the JSON decoder
// does that on the result.
func stripJSONC(data []byte) []byte {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		data = data[3:]
	}
	out := make([]byte, 0, len(data))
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
			for i < len(data) && data[i] != '\n' {
				i++
			}
			if i < len(data) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			i += 2
			for i+1 < len(data) && (data[i] != '*' || data[i+1] != '/') {
				i++
			}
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
	return out
}
