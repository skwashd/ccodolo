package netpolicy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"path"
	"strings"
)

// gitNeed is what a Git request needs the right to do.
type gitNeed int

const (
	needFetch gitNeed = iota
	needPush
	// needDumbFetch is a fetch over dumb HTTP. The forge cannot refuse a
	// private repository there the way it does for the smart protocol, so a
	// repository that is not listed is never fetched this way, public or not.
	needDumbFetch
)

// gitRequest is a request that is for a Git repository on a forge.
type gitRequest struct {
	repository string
	need       gitNeed
}

// checkGit applies the repository rules of [git] to Git over HTTPS, with the
// same gitrules code that the SSH gateway uses. It runs before allow, so a
// preset such as @github does not go round it. It never allows a request: a
// request that passes goes on to allow and unknown like any other.
//
// It only looks at a host that [git] lists, and only at a request whose path
// is one of Git's: the website and the API of the forge are not Git, and the
// token's own limits apply there. A path that is Git's but is not one that this
// code knows exactly is refused, because the forge might read it as Git.
func checkGit(c *Call) *Decision {
	rules := c.State.Policy.GitRules()
	if len(rules) == 0 {
		return nil
	}
	// A host is found by its name. The rules name an entry by its SSH
	// address, so an entry for an SSH port other than 22 is found by name as
	// well. When two entries share a name, the request has to pass both.
	var addresses []string
	for _, h := range rules {
		if strings.EqualFold(h.Name, c.Host) {
			addresses = append(addresses, h.Address())
		}
	}
	if len(addresses) == 0 {
		return nil
	}

	g, found, ok := c.gitRequest()
	if !found {
		return nil
	}
	if !ok {
		return refuse(CodeGitRequest)
	}
	public := !c.hasCredential()
	for _, addr := range addresses {
		read, write, viaPublic := rules.Access(addr, g.repository)
		pass := false
		switch g.need {
		case needPush:
			pass = write
		case needFetch:
			pass = read || (viaPublic && public)
		case needDumbFetch:
			pass = read
		}
		if !pass {
			return &Decision{Code: CodeGitRepository, Push: g.need == needPush}
		}
	}
	return nil
}

// gitRequest reads the path of the request as a Git request. found is false
// when it is not one. ok is false when it is one that cannot be read.
//
// A request is Git when its path holds one of Git's markers (see markerAt) in
// any form that a forge might read it as: decoded once, decoded again, with dot
// and empty segments resolved, and with backslashes read as slashes. Only a
// path with no marker in any of those forms is left alone, so the GitLab API's
// "group%2Fproject" and a web page ".../commits/HEAD" pass to the next check.
// Once a request is Git, the rules are strict: a percent escape, a dot segment,
// an empty segment or a backslash is refused, and the tail must be exact. So an
// encoded marker, a doubly encoded one and one made of dot segments are all
// found, and all refused, and none can hide a Git request.
func (c *Call) gitRequest() (g gitRequest, found, ok bool) {
	raw := c.Req.URL
	if u, err := url.Parse(raw); err == nil {
		raw = u.EscapedPath()
	}
	hidden := false
	for _, v := range pathVariants(raw) {
		if _, _, _, ok := findMarker(splitPath(v)); ok {
			hidden = true
			break
		}
	}
	if !hidden {
		return g, false, true
	}
	segs := splitPath(c.Path)
	if oddPath(segs, raw) || strings.Contains(raw, "%") {
		return g, true, false
	}
	// Nothing was escaped or resolved, so c.Path is the path the forge reads.
	i, kind, wellFormed, found := findMarker(segs)
	if !found || !wellFormed {
		return g, true, false
	}
	g.repository = strings.Join(segs[:i], "/")
	need, ok := c.gitNeed(kind, segs[i:])
	g.need = need
	return g, true, ok
}

func splitPath(p string) []string { return strings.Split(strings.TrimPrefix(p, "/"), "/") }

// pathVariants returns the forms of an escaped path that a forge might read:
// decoded up to three times, and each of those with backslashes read as slashes
// and dot and empty segments resolved.
func pathVariants(raw string) []string {
	var out []string
	cur := raw
	for range 4 {
		for _, v := range []string{cur, strings.ReplaceAll(cur, `\`, "/")} {
			out = append(out, v, path.Clean("/"+v))
		}
		next, err := url.PathUnescape(cur)
		if err != nil || next == cur {
			break
		}
		cur = next
	}
	return out
}

// findMarker returns the first place in segs where one of Git's paths starts.
func findMarker(segs []string) (i, kind int, wellFormed, found bool) {
	for i := range segs {
		if kind, matched, wellFormed := markerAt(segs, i); matched {
			return i, kind, wellFormed, true
		}
	}
	return 0, 0, false, false
}

// markerAt says whether segs[i:] begins one of Git's paths. The dumb HTTP paths
// (a bare HEAD, objects/..., info/packs) count only where a dumb server puts
// them: directly under a name that ends in ".git", or directly under
// owner/repository. GitLab and Gitea serve dumb HTTP under a ".git" name, and
// without that, ".../tree/HEAD" and ".../commits/HEAD" are pages and not Git.
func markerAt(segs []string, i int) (kind int, matched, wellFormed bool) {
	kind, matched, wellFormed = classifyGitTail(segs[i:])
	if matched && kind == tailDumb {
		if i == 0 || (i != 2 && !strings.HasSuffix(strings.ToLower(segs[i-1]), ".git")) {
			return 0, false, false
		}
	}
	return kind, matched, wellFormed
}

// Kinds of Git tail.
const (
	tailInfoRefs = iota + 1
	tailUploadPack
	tailReceivePack
	tailLFS
	tailGitlabLFS
	tailDumb
)

// classifyGitTail says whether segs begins with one of Git's paths, and which.
// matched is false when it does not. wellFormed is false when it begins with
// one but has more after it than that path allows, which is a request that the
// forge might read as another.
func classifyGitTail(segs []string) (kind int, matched, wellFormed bool) {
	first := strings.ToLower(segs[0])
	second := ""
	if len(segs) > 1 {
		second = strings.ToLower(segs[1])
	}
	switch {
	case first == "info" && second == "refs":
		return tailInfoRefs, true, len(segs) == 2
	case first == "git-upload-pack":
		return tailUploadPack, true, len(segs) == 1
	case first == "git-receive-pack":
		return tailReceivePack, true, len(segs) == 1
	case first == "info" && second == "lfs":
		return tailLFS, true, true
	case first == "gitlab-lfs" && second == "objects":
		// GitLab keeps LFS objects on its own host, under the repository:
		// GET .../gitlab-lfs/objects/<oid>, PUT .../<oid>/<size> and
		// PUT .../<oid>/<size>/authorize. Source: GitLab's
		// config/routes/git_http.rb, "GitLab LFS object storage".
		return tailGitlabLFS, true, true
	case first == "info" && second == "packs":
		return tailDumb, true, len(segs) == 2
	case first == "head" && len(segs) == 1:
		// Only a bare HEAD at the end is dumb HTTP. A segment of that name
		// elsewhere is an ordinary path.
		return tailDumb, true, true
	case first == "objects" && second != "":
		// Dumb HTTP: objects/info/..., objects/pack/... and loose objects, a
		// two digit directory.
		if second == "info" || second == "pack" || (len(second) == 2 && isHex(second)) {
			return tailDumb, true, true
		}
	}
	return 0, false, false
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// gitNeed says what a request of a kind needs. ok is false when it cannot be
// told.
func (c *Call) gitNeed(kind int, tail []string) (need gitNeed, ok bool) {
	method := c.Req.Method
	switch kind {
	case tailInfoRefs:
		if method != "GET" && method != "HEAD" {
			return 0, false
		}
		q, err := url.ParseQuery(c.Query)
		if err != nil {
			return 0, false
		}
		for k := range q {
			if strings.EqualFold(k, "service") && k != "service" {
				return 0, false
			}
		}
		services, has := q["service"]
		if !has {
			return needDumbFetch, true
		}
		if len(services) != 1 {
			return 0, false
		}
		switch services[0] {
		case "git-upload-pack":
			return needFetch, true
		case "git-receive-pack":
			return needPush, true
		}
		return 0, false
	case tailUploadPack:
		return needFetch, method == "POST"
	case tailReceivePack:
		return needPush, method == "POST"
	case tailDumb:
		return needDumbFetch, method == "GET" || method == "HEAD"
	case tailGitlabLFS:
		switch method {
		case "GET", "HEAD":
			return needFetch, true
		case "PUT":
			return needPush, true
		}
		return 0, false
	case tailLFS:
		if method == "GET" || method == "HEAD" {
			return needFetch, true
		}
		// The batch request says in its body whether it is for a download or
		// an upload. A body that cannot be read, or was cut, is a push.
		if method == "POST" && len(tail) == 4 && strings.EqualFold(tail[2], "objects") && strings.EqualFold(tail[3], "batch") && !c.Truncated {
			if lfsIsDownload(c.Req.Body) {
				return needFetch, true
			}
		}
		return needPush, true
	}
	return 0, false
}

// oddPath reports whether a path has a dot segment, an empty segment in the
// middle, or an escaped slash, backslash or dot. A forge may resolve these
// into a path that the marker search did not see, so on a host that [git]
// lists they are refused. The proxy refuses dot segments as well.
func oddPath(segs []string, raw string) bool {
	for i, s := range segs {
		if s == "." || s == ".." || (s == "" && i < len(segs)-1) {
			return true
		}
	}
	if strings.Contains(raw, "\\") {
		return true
	}
	l := strings.ToLower(raw)
	return strings.Contains(l, "%2f") || strings.Contains(l, "%5c") || strings.Contains(l, "%2e")
}

// lfsIsDownload reports whether an LFS batch body is, beyond doubt, a download.
// encoding/json matches a key without regard to case and lets the last of two
// keys win, and a forge reads only the exact "operation" key, so the two can
// disagree about {"operation":"upload","OPERATION":"download"}. This walks the
// tokens instead. The body must be one JSON object, with exactly one key that
// folds to "operation", spelled exactly so, whose value is the string
// "download", and nothing after the object. Anything else needs push.
func lfsIsDownload(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	found, download := 0, false
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		if strings.EqualFold(key, "operation") {
			found++
			var v string
			download = key == "operation" && json.Unmarshal(raw, &v) == nil && v == "download"
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return found == 1 && download
}
