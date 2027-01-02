package gitgateway

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// SignCommand is the one command the signing host accepts.
const SignCommand = "ccodolo-sign"

// Limits for a signing request.
const (
	// MaxSignInput is the most the gateway reads to sign. Git objects that
	// ccodolo signs are a few hundred bytes to a few kilobytes. 10 MB is far
	// above any real one.
	MaxSignInput = 10 << 20
	// signReadTime bounds how long the client has to send the text.
	signReadTime = 30 * time.Second
	// maxSubject is the most of a commit's subject that the log keeps.
	maxSubject = 80
)

// sshsig constants, from PROTOCOL.sshsig in OpenSSH.
const (
	sigMagic     = "SSHSIG"
	sigVersion   = 1
	sigNamespace = "git"
	sigHash      = "sha512"
	armorBegin   = "-----BEGIN SSH SIGNATURE-----"
	armorEnd     = "-----END SSH SIGNATURE-----"
)

// Kinds of object that the gateway signs.
const (
	KindCommit = "commit"
	KindTag    = "tag"
)

// SignedObject is what ParseSignable found in a text it accepts.
type SignedObject struct {
	Kind string // KindCommit or KindTag
	// Subject is the first line of the message, with control characters
	// removed and cut to a short length. It is for the log.
	Subject string
}

// ErrNotSignable is the error ParseSignable returns. Its text is safe to show
// to the client: it never quotes the payload.
var ErrNotSignable = errors.New("not a commit or tag that can be signed")

func notSignable(why string) error { return fmt.Errorf("%w: %s", ErrNotSignable, why) }

var (
	hexID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	// ident is the value of an author, committer or tagger header:
	// name, a space, <email>, a space, seconds, a space, +hhmm or -hhmm.
	// Neither the name nor the address can hold < or >, so there is one pair.
	ident      = regexp.MustCompile(`^([^<>]*) <([^<>]*)> ([0-9]{1,20}) ([+-][0-9]{4})$`)
	headerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	tagName    = regexp.MustCompile(`^[^\x00-\x20\x7f~^:?*\[\\]+$`)
)

// ParseSignable checks that payload is a git commit or an annotated tag
// exactly as git writes it for signing, and that its one committer (or
// tagger) address is email. It is strict on purpose: git can read looser
// text than this accepts, but the gateway signs only what it understands in
// full. The address is compared byte for byte, see docs/git-keys.md.
func ParseSignable(payload []byte, email string) (SignedObject, error) {
	if len(payload) == 0 || len(payload) > MaxSignInput {
		return SignedObject{}, notSignable("the text is empty or too large")
	}
	if bytes.IndexByte(payload, 0) >= 0 {
		return SignedObject{}, notSignable("it holds a NUL byte")
	}
	end := bytes.Index(payload, []byte("\n\n"))
	if end < 0 {
		return SignedObject{}, notSignable("it has no blank line after the headers")
	}
	head, body := payload[:end], payload[end+2:]
	if bytes.IndexByte(head, '\r') >= 0 {
		return SignedObject{}, notSignable("a header line holds a carriage return")
	}
	// No control character in the headers, whatever the encoding. The
	// author and an old commit's other bytes may be in another encoding, which
	// git records with an encoding header, so UTF-8 is required of the
	// committer or tagger line only.
	for _, c := range head {
		if c != '\n' && (c < 0x20 || c == 0x7f) {
			return SignedObject{}, notSignable("a header holds a control character")
		}
	}

	type header struct{ name, value string }
	var headers []header
	for _, line := range strings.Split(string(head), "\n") {
		if strings.HasPrefix(line, " ") {
			// A continuation, as in gpgsig and mergetag.
			if len(headers) == 0 {
				return SignedObject{}, notSignable("a header line starts with a space")
			}
			continue
		}
		name, value, ok := strings.Cut(line, " ")
		if !ok || !headerName.MatchString(name) {
			return SignedObject{}, notSignable("a header line is not of the form name and value")
		}
		headers = append(headers, header{name, value})
	}
	if len(headers) == 0 {
		return SignedObject{}, notSignable("there are no headers")
	}

	var kind, who string
	next := 0
	take := func(name string) (string, bool) {
		if next < len(headers) && headers[next].name == name {
			v := headers[next].value
			next++
			return v, true
		}
		return "", false
	}
	switch headers[0].name {
	case "tree":
		kind, who = KindCommit, "committer"
		if v, _ := take("tree"); !hexID.MatchString(v) {
			return SignedObject{}, notSignable("the tree is not an object id")
		}
		for {
			v, ok := take("parent")
			if !ok {
				break
			}
			if !hexID.MatchString(v) {
				return SignedObject{}, notSignable("a parent is not an object id")
			}
		}
		if v, ok := take("author"); !ok || !ident.MatchString(v) {
			return SignedObject{}, notSignable("the author line is missing or not well formed")
		}
	case "object":
		kind, who = KindTag, "tagger"
		if v, _ := take("object"); !hexID.MatchString(v) {
			return SignedObject{}, notSignable("the object is not an object id")
		}
		if v, ok := take("type"); !ok || (v != "commit" && v != "tree" && v != "blob" && v != "tag") {
			return SignedObject{}, notSignable("the type line is missing or not an object type")
		}
		if v, ok := take("tag"); !ok || !tagName.MatchString(v) {
			return SignedObject{}, notSignable("the tag line is missing or not a tag name")
		}
	default:
		return SignedObject{}, notSignable("it starts with neither tree nor object")
	}

	idv, ok := take(who)
	m := ident.FindStringSubmatch(idv)
	if !ok || m == nil {
		return SignedObject{}, notSignable("the " + who + " line is missing or not well formed")
	}
	if !utf8.ValidString(idv) {
		return SignedObject{}, notSignable("the " + who + " line is not UTF-8")
	}
	if m[2] != email {
		return SignedObject{}, notSignable("the " + who + " is not the address this session may sign for")
	}
	for _, h := range headers[next:] {
		switch h.name {
		case who:
			return SignedObject{}, notSignable("there is more than one " + who + " line")
		case "tree", "parent", "author", "object", "type", "tag", "gpgsig", "gpgsig-sha256":
			return SignedObject{}, notSignable("a header is out of place or the object is signed already")
		}
	}
	return SignedObject{Kind: kind, Subject: subjectOf(body)}, nil
}

// subjectOf returns the first line of body for the log: control characters
// removed, invalid UTF-8 replaced, cut to maxSubject runes.
func subjectOf(body []byte) string {
	if i := bytes.IndexByte(body, '\n'); i >= 0 {
		body = body[:i]
	}
	s := strings.ToValidUTF8(string(body), "\uFFFD")
	var b strings.Builder
	n := 0
	for _, r := range s {
		if !unicode.IsPrint(r) {
			continue
		}
		if n == maxSubject {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// signAlgorithm is the SSH signature algorithm for a key. An RSA key must
// use rsa-sha2-512: PROTOCOL.sshsig does not allow the old ssh-rsa.
func signAlgorithm(pub ssh.PublicKey) string {
	if pub.Type() == ssh.KeyAlgoRSA {
		return ssh.KeyAlgoRSASHA512
	}
	return pub.Type()
}

// SSHSignature returns the armoured SSH signature of message made with
// signer, in the "git" namespace with sha512, as PROTOCOL.sshsig describes.
func SSHSignature(signer ssh.Signer, message []byte) ([]byte, error) {
	as, ok := signer.(ssh.AlgorithmSigner)
	if !ok {
		return nil, errors.New("the signing key cannot choose its algorithm")
	}
	sum := sha512.Sum512(message)
	signed := signedData(sum[:])
	sig, err := as.SignWithAlgorithm(rand.Reader, signed, signAlgorithm(signer.PublicKey()))
	if err != nil {
		return nil, errors.New("signing failed")
	}
	// The magic is raw bytes, not a string. The rest is in SSH wire format.
	raw := append([]byte(sigMagic), ssh.Marshal(struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		Hash      string
		Signature []byte
	}{sigVersion, signer.PublicKey().Marshal(), sigNamespace, "", sigHash, ssh.Marshal(sig)})...)
	return armour(raw), nil
}

// signedData is the data that the key signs: the magic, then namespace,
// reserved and hash algorithm as strings, then the hash of the message.
func signedData(hash []byte) []byte {
	return append([]byte(sigMagic), ssh.Marshal(struct {
		Namespace string
		Reserved  string
		Hash      string
		H         []byte
	}{sigNamespace, "", sigHash, hash})...)
}

func armour(raw []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(raw)
	var b bytes.Buffer
	b.WriteString(armorBegin + "\n")
	for len(enc) > 70 {
		b.WriteString(enc[:70] + "\n")
		enc = enc[70:]
	}
	if enc != "" {
		b.WriteString(enc + "\n")
	}
	b.WriteString(armorEnd + "\n")
	return b.Bytes()
}

// runSign serves the ccodolo-sign command: it reads the text from the
// client, checks it, signs it and writes the armoured signature. It makes no
// connection of its own.
func (g *Gateway) runSign(ch ssh.Channel, command string) {
	refuse := func(e Entry, msg string) {
		e.Action, e.Result, e.Reason = "sign", ResultRefused, firstNonEmpty(e.Reason, "not allowed")
		g.log.write(e)
		_, _ = io.WriteString(ch.Stderr(), "ccodolo: "+msg+"\n")
		sendExit(ch, 1)
	}
	if command != SignCommand {
		refuse(Entry{Reason: "not the signing command"}, "only signing can run here.")
		return
	}
	if !g.set.sign {
		refuse(Entry{Reason: "signing is off"}, "signing is turned off for this project (sign = false).")
		return
	}

	// The client has a limited time to send, and the text is read up to one
	// byte past the limit, so an oversize text is seen and not cut.
	timer := time.AfterFunc(signReadTime, func() { _ = ch.Close() })
	payload, err := io.ReadAll(io.LimitReader(ch, MaxSignInput+1))
	if !timer.Stop() || err != nil {
		refuse(Entry{Reason: "the text did not arrive"}, "the text to sign did not arrive in time.")
		return
	}
	entry := Entry{Key: Fingerprint(g.set.signing.PublicKey())}
	if len(payload) > MaxSignInput {
		entry.Reason = "text over 10 MB"
		refuse(entry, "that text is over 10 MB, so it is not a commit or a tag.")
		return
	}
	sum := sha256.Sum256(payload)
	entry.PayloadSHA256 = hex.EncodeToString(sum[:])
	obj, err := ParseSignable(payload, g.set.email)
	if err != nil {
		entry.Reason = "not a signable commit or tag"
		refuse(entry, err.Error()+".")
		return
	}
	entry.Kind, entry.Subject = obj.Kind, obj.Subject
	sig, err := SSHSignature(g.set.signing, payload)
	if err != nil {
		entry.Reason = "signing failed"
		refuse(entry, "signing failed.")
		return
	}
	entry.Action, entry.Result = "sign", ResultAllowed
	g.log.write(entry)
	if _, err := ch.Write(sig); err != nil {
		return
	}
	sendExit(ch, 0)
}

// Fingerprint is the SHA256 fingerprint of a public key, as ssh-keygen -l
// prints it.
func Fingerprint(k ssh.PublicKey) string { return ssh.FingerprintSHA256(k) }
