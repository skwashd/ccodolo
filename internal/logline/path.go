package logline

import "strings"

// RedactPath makes the text of a request's path that is safe to write. raw is
// the request target as iron-proxy has it: "/path?query", an absolute URL, or
// "//host:port" for a CONNECT.
//
//   - The secrets of the session are taken out first (redact may be nil), in
//     any form, and again after the text is cleaned, so an escape sequence put
//     in the middle of a secret cannot hide it.
//   - Every query value is dropped, and a fragment. The names stay.
//   - A host that is not in allow gets no path at all, and no query: inAllow
//     is false.
//   - Control characters and escape sequences are removed, and the text is cut.
//
// The result is never longer than 200 bytes.
func RedactPath(raw string, inAllow bool, redact func([]byte) []byte) string {
	if !inAllow {
		return ""
	}
	if redact != nil {
		raw = string(redact([]byte(raw)))
	}
	raw = Clean(raw, 4096)
	if redact != nil {
		raw = string(redact([]byte(raw)))
	}
	if strings.HasPrefix(raw, "//") {
		return "" // the CONNECT that opens a tunnel has a host and port, and no path
	}
	if i := strings.Index(raw, "://"); i >= 0 && !strings.ContainsAny(raw[:i], "/?#") {
		rest := raw[i+3:]
		j := strings.IndexAny(rest, "/?#")
		if j < 0 {
			return ""
		}
		raw = rest[j:]
	}
	if i := strings.IndexByte(raw, '#'); i >= 0 {
		raw = raw[:i]
	}
	path, query, hasQuery := strings.Cut(raw, "?")
	out := path
	if hasQuery && query != "" {
		var names []string
		for _, part := range strings.Split(query, "&") {
			if part == "" {
				continue
			}
			name, _, _ := strings.Cut(part, "=")
			// The name stays as it was written, percent codes included: decoding
			// it could bring a secret back that the redaction did not see.
			names = append(names, Clean(name, maxWord)+"=")
		}
		if len(names) > 0 {
			out += "?" + strings.Join(names, "&")
		}
	}
	return Clean(out, maxPath)
}
