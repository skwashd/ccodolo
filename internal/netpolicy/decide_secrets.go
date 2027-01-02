package netpolicy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
)

// MaxUnpackedBody is how much of a compressed request body is unpacked to be
// searched. The search holds a chunk at a time, so this bounds time and not
// memory. A body that does not unpack within it, or fails part way, or is packed
// in a way that is not read here, was not fully checked: it is searched as far as
// it can be, and the call is marked Unreadable. A body that is not in allow is
// then refused (body_unreadable), and one that is passes and is marked in the log.
// That is not the rule for a body that was cut, because nothing was cut: the
// proxy has the whole body, it only cannot read it.
const MaxUnpackedBody = 32 << 20

// MaxUnpacking is how many bodies are unpacked at once. Another waits for
// unpackWait, and is then refused: unpacking is the one step that costs time
// and memory in proportion to what the agent sends.
const MaxUnpacking = 4

// unpackWait is how long a request waits for a place to unpack in. A test
// changes it.
var unpackWait = 2 * time.Second

// pinnedHeaders are the headers that carry a credential to a host that has
// one in [network.credentials]. A request to such a host that has one of them
// must have our placeholder in it and nothing else that could be a credential.
// The first five are the ones the design names. The others are the same thing
// under other names, which a provider is as likely to read.
var pinnedHeaders = []string{
	"authorization", "proxy-authorization", "x-api-key", "private-token", "cookie",
	"x-goog-api-key", "api-key", "x-auth-token", "x-access-token",
}

// pinnedQueryKeys are the names of a query parameter that carry a credential.
// A request to a host that has a credential, with one of these in its query, is
// refused: our placeholder is not swapped in a query, so the key is not ours.
var pinnedQueryKeys = []string{
	"access_token", "api_key", "apikey", "api-key", "key", "token", "auth", "auth_token",
	"private_token", "private-token", "secret", "client_secret", "password", "authorization",
	"x-api-key", "x-goog-api-key", "bearer", "sig", "signature",
}

// bearerWords are the words that may come before a credential in a header
// value, such as "Bearer <token>".
var bearerWords = []string{"bearer", "token", "bot", "oauth", "apikey"}

// secretHits is what a search of a request found.
type secretHits struct {
	// other is the entries that were found in the host, URL, a header name or
	// the body: anywhere but a header value.
	other map[int32]bool
	// header is the entries that were found in a header value, and in which.
	header map[int32][]string
}

// checkSecrets is the check before deny. It refuses a request that carries a
// secret to a place it was not meant for, and a request to the host of a
// credential that carries another credential. It has four rules:
//
//  1. The real value of any secret that the proxy holds, in any form and in any
//     place, is refused for any host. The agent never has it, so a request
//     that does was made by something that read it from the proxy or the user's
//     machine: it is marked as a likely leak.
//  2. The placeholder of a credential in a header of a request to one of its
//     own hosts, over TLS, passes. Anywhere else it is refused and marked as a
//     likely leak: another host, the URL, a header name, the body, or plain
//     HTTP. iron-proxy swaps it in a header only.
//  3. The placeholder of a secret that [secrets] fetched and that is not a
//     credential follows the same rule, with the hosts that SwapPatterns gives
//     in place of the credential's own, and with no pinning: no host is its own.
//     The AWS key pair, when the proxy signs with it, is a fifth case: the placeholder key ID may
//     be in the Authorization header of a request over TLS to a host that is signed for
//     (netpolicy.SigningPatterns), once, in the credential scope, and nowhere else. The
//     placeholder secret access key is refused everywhere. Neither makes a host allowed.
//  4. Pinning. A request to a host that has a credential must not carry any
//     other credential in a header that carries one, or in a query key that
//     names one. A request with no credential passes.
//
// The search covers the host, the URL, every header, and the body, which is
// unpacked first when it is gzip. See SecretSet for the forms. Without a set
// the check does nothing, except that a policy that lists credentials and has
// no set is refused for those hosts: it cannot pin them.
func checkSecrets(c *Call) *Decision {
	set := c.State.Secrets
	if set == nil {
		if hostHasCredential(c.State.Policy, c.Host) {
			return refuse(CodeInternal)
		}
		return nil
	}
	h := set.search(c)
	if c.busy {
		// No place to unpack in, after the wait: the check took too long.
		return refuse(CodeTimeout)
	}

	// Rules 1 and 2, then 3, in the order of the entries, so that the answer
	// does not depend on the order of a map.
	found := set.sortedEntries(h)
	for _, e := range found {
		en := set.entries[e]
		switch en.kind {
		case kindValue:
			return &Decision{Code: CodeSecretLeak, Secret: en.name}
		case kindPlaceholder:
			// A reload cannot change what iron-proxy swaps, so the policy in force now has to
			// still allow the host, or the token would be swapped where the user has since
			// taken the host away (a host left out of allow, or a net deny).
			if _, still := c.State.Policy.Allowed(c.Host, c.Port); h.other[e] || !set.ownsHost(en.cred, c.Host) || !c.TLS || !still {
				return &Decision{Code: CodeSecretLeak, Secret: en.name}
			}
		case kindHeldPlaceholder:
			// Harmless where it is not swapped, since the agent has nothing real to send,
			// but the request will not work, and it may be a probe for where the
			// swap happens. The answer is the same as for a credential's.
			// The same for the hosts of the policy in force now: a reload only ever narrows
			// where a token goes. A host that a reload adds stays not swapped, because
			// swapsAt is the set from load.
			if h.other[e] || !c.TLS || !set.swapsAt(c.Host, c.Port) || !c.State.Policy.swapCovers(c.Host, c.Port) {
				return &Decision{Code: CodeSecretLeak, Secret: en.name}
			}
		case kindSigningID:
			// The proxy signs for the pair, so the container has a placeholder key ID that
			// the AWS SDK puts in the credential scope of the Authorization header, and
			// iron-proxy's aws_auth replaces the signature. That header, over TLS, at a host
			// that is signed for, is the one place. A presigned URL has it in the query, so
			// it is refused. Which hosts are allowed at all is the ordinary policy, below.
			if h.other[e] || !c.signingIDOK(set, e, string(en.raw), h.header[e]) {
				return &Decision{Code: CodeSecretLeak, Secret: en.name}
			}
		case kindSigningSecret:
			// Signing uses it and never sends it, so a request that carries it was not made
			// by a client that signs.
			return &Decision{Code: CodeSecretLeak, Secret: en.name}
		}
	}

	// Rule 4.
	if creds := set.credentialsFor(c.Host); len(creds) > 0 {
		if d := set.pin(c, creds); d != nil {
			return d
		}
	}
	return nil
}

// hostHasCredential reports whether the policy lists a credential for host.
func hostHasCredential(p *Policy, host string) bool {
	for _, cr := range p.Credentials {
		for _, h := range cr.Hosts {
			if h == host {
				return true
			}
		}
	}
	return false
}

// ownsHost reports whether the credential ci has host among its hosts.
func (s *SecretSet) ownsHost(ci int, host string) bool {
	_, ok := slices.BinarySearch(s.creds[ci].hosts, host)
	return ok
}

// sortedEntries lists the entries that were found, in order, so that the
// answer does not depend on the order of a map.
func (s *SecretSet) sortedEntries(h secretHits) []int32 {
	var out []int32
	for e := range h.other {
		out = append(out, e)
	}
	for e := range h.header {
		if !h.other[e] {
			out = append(out, e)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// search looks for the secrets in the request, and notes where each was found.
// It sets c.Unreadable when part of the body could not be read, and c.busy when it
// had no place to unpack in.
func (s *SecretSet) search(c *Call) secretHits {
	h := secretHits{other: map[int32]bool{}, header: map[int32][]string{}}
	if s.auto == nil {
		return h
	}
	// The host, and the URL as written. The path and query are in the URL.
	for _, text := range []string{c.Req.Host, c.Req.SNI, c.Req.Target, c.Req.URL, c.Path, c.Query} {
		s.scanBytes([]byte(text), h.other)
	}
	// Header names as they were written: c.Header has them in lower case.
	for name := range c.Req.Headers {
		s.scanBytes([]byte(name), h.other)
	}
	for name, values := range c.Header {
		for _, v := range values {
			tmp := map[int32]bool{}
			s.scanBytes([]byte(v), tmp)
			// An Authorization header with HTTP Basic holds base64 that iron-proxy
			// decodes before the swap. All three alignments of base64 are looked for,
			// so the secret in it is found by the search of the text itself.
			for e := range tmp {
				h.header[e] = append(h.header[e], name)
			}
		}
	}
	s.searchBody(c, h.other)
	return h
}

// searchBody searches the body, unpacked first when it is gzip or deflate.
func (s *SecretSet) searchBody(c *Call, into map[int32]bool) {
	body := c.Req.Body
	if len(body) == 0 {
		return
	}
	codings := bodyCodings(c)
	switch {
	case len(codings) == 0:
		s.scanBytes(body, into)
	case len(codings) == 1 && isUnpackable(codings[0]):
		s.unpackAndScan(c, body, codings[0], into)
	default:
		// A coding that is not read here (brotli, zstd, a name that is not known, or
		// two): the bytes are searched as they are, and a secret that the coding
		// hides is not found.
		s.scanBytes(body, into)
		c.Unreadable = true
	}
}

// bodyCodings are the content codings of the request, in lower case, without
// "identity". The secret search and the judge read them the same way.
func bodyCodings(c *Call) []string {
	var codings []string
	for _, v := range c.Header["content-encoding"] {
		for _, p := range strings.Split(v, ",") {
			if p = strings.ToLower(strings.TrimSpace(p)); p != "" && p != "identity" {
				codings = append(codings, p)
			}
		}
	}
	return codings
}

// isUnpackable is true for the codings that unpackReader reads.
func isUnpackable(coding string) bool {
	return coding == "gzip" || coding == "x-gzip" || coding == "deflate"
}

// unpackReader opens a gzip or deflate body for reading. It is the one place that
// chooses the decoder, for the secret search and for the judge, so that both read
// what the server will.
func unpackReader(body []byte, coding string) (io.Reader, error) {
	if coding == "deflate" {
		// "deflate" is a zlib stream, and some senders write a bare one.
		if r, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			return r, nil
		}
		return flate.NewReader(bytes.NewReader(body)), nil
	}
	return gzip.NewReader(bytes.NewReader(body))
}

// unpackAndScan unpacks a gzip or deflate body a chunk at a time, and searches
// each chunk as it comes, so the unpacked body is never held. If it fails part way,
// what was unpacked before the failure has been searched, and the compressed bytes
// are searched as well.
func (s *SecretSet) unpackAndScan(c *Call, body []byte, coding string, into map[int32]bool) {
	if !s.acquireUnpack() {
		c.busy = true
		return
	}
	defer s.releaseUnpack()
	r, err := unpackReader(body, coding)
	if err != nil {
		s.scanBytes(body, into)
		c.Unreadable = true
		return
	}
	p := s.newPipe()
	buf := make([]byte, chunkSize)
	total, failed := 0, false
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			if total+n > MaxUnpackedBody {
				p.write(buf[:MaxUnpackedBody-total])
				failed = true
				break
			}
			total += n
			p.write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			failed = true
			break
		}
	}
	p.collect(into)
	if failed {
		s.scanBytes(body, into)
		c.Unreadable = true
	}
}

// acquireUnpack waits for a place to unpack in.
func (s *SecretSet) acquireUnpack() bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
	}
	t := time.NewTimer(unpackWait)
	defer t.Stop()
	select {
	case s.slots <- struct{}{}:
		return true
	case <-t.C:
		return false
	}
}

func (s *SecretSet) releaseUnpack() { <-s.slots }

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// pin answers rule 4 for a request to a host that has the credentials creds.
func (s *SecretSet) pin(c *Call, creds []int) *Decision {
	own := map[int32]bool{}
	for e, en := range s.entries {
		if en.kind != kindPlaceholder {
			continue
		}
		for _, ci := range creds {
			if en.cred == ci {
				own[int32(e)] = true
			}
		}
	}
	name := s.creds[creds[0]].name
	for _, hn := range pinnedHeaders {
		for _, v := range c.Header[hn] {
			if strings.TrimSpace(v) == "" {
				continue
			}
			if !s.ownPlaceholderOnly(hn, v, own) {
				return &Decision{Code: CodePinned, Secret: name}
			}
		}
	}
	for _, part := range strings.FieldsFunc(c.Query, func(r rune) bool { return r == '&' || r == ';' }) {
		k, _, _ := strings.Cut(part, "=")
		for i := 0; i < 3; i++ {
			d, err := url.QueryUnescape(k)
			if err != nil || d == k {
				break
			}
			k = d
		}
		if containsFold(pinnedQueryKeys, strings.TrimSpace(k)) {
			return &Decision{Code: CodePinned, Secret: name}
		}
	}
	return nil
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// ownPlaceholderOnly reports whether a header value is one of our placeholders
// and nothing else that could be a credential. The value must contain a
// placeholder of the host, and what is left when the placeholder is taken out
// must be only the word that goes in front of a credential ("Bearer"), or for
// a cookie its name. So "Bearer <placeholder>, Bearer <their key>" is refused.
// HTTP Basic is read by basicOK.
func (s *SecretSet) ownPlaceholderOnly(header, value string, own map[int32]bool) bool {
	text := value
	if header == "authorization" || header == "proxy-authorization" {
		// iron-proxy decodes "Basic <base64>" in this header, with the word
		// spelled as it is here, and swaps in the text.
		if rest, ok := strings.CutPrefix(value, "Basic "); ok {
			if dec, err := base64.StdEncoding.DecodeString(rest); err == nil {
				return s.basicOK(string(dec), own)
			}
		}
	}
	found := false
	for e := range own {
		p := string(s.entries[e].raw)
		if strings.Contains(text, p) {
			found = true
			text = strings.ReplaceAll(text, p, "")
		}
	}
	if !found {
		return false
	}
	rest := strings.TrimSpace(text)
	if header == "cookie" {
		name, ok := strings.CutSuffix(rest, "=")
		return ok && name != "" && len(name) <= 64 && tokenChars(name)
	}
	return rest == "" || containsFold(bearerWords, rest)
}

// basicOK reads the text of a Basic header, "user:password". The token may be
// the user name, with a short plain password such as x-oauth-basic, or the
// password, with a short plain user name. One half is a placeholder of the host
// as it is, and the other half is one rule: printable ASCII, at most 64
// characters, and not something that the secret search flags. That rule does
// not tell a short key of an attacker from a user name, so a key of 64
// characters or fewer in the other half passes: it is a known gap, and the
// docs say so.
func (s *SecretSet) basicOK(text string, own map[int32]bool) bool {
	user, pass, ok := strings.Cut(text, ":")
	if !ok {
		return false
	}
	isOwn := func(h string) bool {
		for e := range own {
			if h == string(s.entries[e].raw) {
				return true
			}
		}
		return false
	}
	switch {
	case isOwn(user) && isOwn(pass):
		return true
	case isOwn(user):
		return s.plainHalf(pass)
	case isOwn(pass):
		return s.plainHalf(user)
	}
	return false
}

// plainHalf is the rule for the half of a Basic header that is not our
// placeholder.
func (s *SecretSet) plainHalf(h string) bool {
	if len(h) > 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		if h[i] < 0x20 || h[i] > 0x7e {
			return false
		}
	}
	if s.auto == nil {
		return true
	}
	return !s.auto.scanSet([]byte(h), make([]bool, s.auto.npat))
}

func tokenChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("._@+-", rune(c)) {
			return false
		}
	}
	return true
}
