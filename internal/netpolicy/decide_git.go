package netpolicy

import (
	"encoding/json"
	"net/url"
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
func (c *Call) gitRequest() (g gitRequest, found, ok bool) {
	// Git sends a plain path. A percent escape in a path that is Git's is
	// never legitimate, and is how an agent would hide a marker, so it is
	// refused when the decoded path is Git's.
	raw := c.Req.URL
	if u, err := url.Parse(raw); err == nil {
		raw = u.EscapedPath()
	}
	segs := strings.Split(strings.TrimPrefix(c.Path, "/"), "/")
	if oddPath(segs, raw) {
		return g, true, false
	}

	for i, s := range segs {
		var tail []string
		switch strings.ToLower(s) {
		case "info", "git-upload-pack", "git-receive-pack", "head", "objects":
			tail = segs[i:]
		default:
			continue
		}
		kind, matched, wellFormed := classifyGitTail(tail)
		if !matched {
			continue
		}
		if !wellFormed || strings.Contains(raw, "%") || strings.ContainsAny(c.Path, "\\\x00") {
			return g, true, false
		}
		repo := segs[:i]
		for _, p := range repo {
			if p == "" || p == "." || p == ".." {
				return g, true, false
			}
		}
		g.repository = strings.Join(repo, "/")
		need, ok := c.gitNeed(kind, tail)
		g.need = need
		return g, true, ok
	}
	// The path has no marker, but it may have one hidden by a dot segment or an
	// empty one that a forge could resolve: "/ok/repo/x/../../../../other".
	return g, false, true
}

// Kinds of Git tail.
const (
	tailInfoRefs = iota + 1
	tailUploadPack
	tailReceivePack
	tailLFS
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
	case tailLFS:
		if method == "GET" || method == "HEAD" {
			return needFetch, true
		}
		// The batch request says in its body whether it is for a download or
		// an upload. A body that cannot be read, or was cut, is a push.
		if method == "POST" && len(tail) == 4 && strings.EqualFold(tail[2], "objects") && strings.EqualFold(tail[3], "batch") && !c.Truncated {
			var b struct {
				Operation string `json:"operation"`
			}
			if json.Unmarshal(c.Req.Body, &b) == nil && b.Operation == "download" {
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
