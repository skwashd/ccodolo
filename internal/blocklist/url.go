package blocklist

import (
	"errors"
	"strconv"
	"strings"
)

// NormalizeURL returns the key that a URL is compared by. An entry of a list and a
// request both go through it, so they are compared by one rule:
//
//   - The scheme is http or https, and is not part of the key: a server that
//     serves a file over one serves it over the other, and a list that names
//     "http://example.com/a.exe" means "https://example.com/a.exe" as well. A
//     port that is the default of the scheme (80 for http, 443 for https) is
//     dropped. Any other port is kept, so ":8080" and ":8081" are different
//     URLs, and so are ":443" over http and no port over http.
//   - The host is lower case, with no trailing dot.
//   - The fragment is dropped, because a client never sends it.
//   - An empty path is "/". The path keeps its case, and a trailing "/" is
//     part of it: "/a" and "/a/" are different URLs.
//   - A percent escape of an unreserved character (a letter, a digit, "-",
//     ".", "_", "~") is decoded, and the hex digits of any other are
//     upper case. "%2F" stays "%2F": it is not a "/".
//   - The query is kept as written, apart from the escapes, and an empty one
//     ("?" and nothing) is dropped. Its parameters are not sorted: a URL with
//     them in another order is another URL.
//   - A user name or a password is refused: a list that names one has the URL
//     of someone's login in it.
//
// A line with no scheme ("example.com/a.exe") is read as https.
// The key is "host[:port]/path[?query]", without the scheme.
func NormalizeURL(raw string) (string, error) {
	scheme, rest := "https", raw
	// "://" is a scheme separator only before the first "/", "?" or "#": after one it is text in the
	// path or the query, as in example.com/redirect?u=http://other.test/x.
	if i := strings.Index(raw, "://"); i >= 0 && i < strings.IndexAny(raw+"/", "/?#") {
		scheme, rest = strings.ToLower(raw[:i]), raw[i+3:]
		if scheme != "http" && scheme != "https" {
			return "", errors.New("a URL whose scheme is not http or https")
		}
	}
	return Key(scheme == "https", rest)
}

// Key is NormalizeURL for a URL that has no scheme: authority, path and query.
// tls says which scheme the default port is of.
func Key(tls bool, rest string) (string, error) {
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = rest[:i]
	}
	end := strings.IndexAny(rest, "/?")
	authority, pathQuery := rest, ""
	if end >= 0 {
		authority, pathQuery = rest[:end], rest[end:]
	}
	if strings.ContainsAny(authority, "@[]") {
		return "", errors.New("a URL with a user name, a password or an address in brackets")
	}
	host, portText, hasPort := authority, "", false
	if i := strings.LastIndexByte(authority, ':'); i >= 0 {
		host, portText, hasPort = authority[:i], authority[i+1:], true
	}
	h, err := NormalizeHost(host)
	if err != nil {
		return "", err
	}
	port := 0
	if hasPort {
		n, err := strconv.Atoi(portText)
		if err != nil || n < 1 || n > 65535 || portText != strconv.Itoa(n) {
			return "", errors.New("a URL with a port that is not a port")
		}
		port = n
	}
	return KeyOf(tls, h, port, pathQuery), nil
}

// KeyOf makes the key from a host that is already normalised, a port (0 for
// none) and the path and query as written, which may be empty. The request side
// calls it with what it has parsed.
func KeyOf(tls bool, host string, port int, pathQuery string) string {
	var sb strings.Builder
	sb.Grow(len(host) + len(pathQuery) + 8)
	sb.WriteString(host)
	if port != 0 && (tls || port != 80) && (!tls || port != 443) {
		sb.WriteByte(':')
		sb.WriteString(strconv.Itoa(port))
	}
	path, query, hasQuery := pathQuery, "", false
	if i := strings.IndexByte(pathQuery, '?'); i >= 0 {
		path, query, hasQuery = pathQuery[:i], pathQuery[i+1:], true
	}
	if path == "" {
		path = "/"
	}
	sb.WriteString(normalizeEscapes(path))
	if hasQuery && query != "" {
		sb.WriteByte('?')
		sb.WriteString(normalizeEscapes(query))
	}
	return sb.String()
}

// CollapseSlashes returns the key with each run of "/" in its path made one,
// and whether that changed it. A server often reads "//a" as "/a", so a request
// is tried with this form as well.
func CollapseSlashes(key string) (string, bool) {
	i := strings.IndexByte(key, '/')
	if i < 0 {
		return key, false
	}
	q := len(key)
	if j := strings.IndexByte(key[i:], '?'); j >= 0 {
		q = i + j
	}
	path := key[i:q]
	if !strings.Contains(path, "//") {
		return key, false
	}
	for strings.Contains(path, "//") {
		path = strings.ReplaceAll(path, "//", "/")
	}
	return key[:i] + path + key[q:], true
}

func isUnreserved(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// normalizeEscapes decodes the escapes of unreserved characters and upper cases
// the hex digits of the rest. A "%" that does not start an escape is left.
// A pass can make a new escape out of the pieces of a broken one ("%0%61" is "%0a"), so it
// goes on until nothing changes, and the key of a key is the key.
func normalizeEscapes(s string) string {
	for range 4 {
		n := normalizeEscapesOnce(s)
		if n == s {
			break
		}
		s = n
	}
	return s
}

func normalizeEscapesOnce(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	const hex = "0123456789ABCDEF"
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				v := hi<<4 | lo
				if isUnreserved(v) {
					sb.WriteByte(v)
				} else {
					sb.WriteByte('%')
					sb.WriteByte(hex[hi])
					sb.WriteByte(hex[lo])
				}
				i += 2
				continue
			}
		}
		sb.WriteByte(c)
	}
	return sb.String()
}
