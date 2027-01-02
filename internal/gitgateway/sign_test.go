package gitgateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/gitwire"
)

const testEmail = "dave@example.com"

// keyOfKind makes a key of one type, as the signer and as an OpenSSH PEM.
func keyOfKind(t testing.TB, kind string) (ssh.Signer, string) {
	t.Helper()
	var priv crypto.PrivateKey
	var err error
	switch kind {
	case "ed25519":
		s, p := newKey(t)
		return s, p
	case "ecdsa":
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "rsa":
		priv, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return signer, string(pemEncode(blk))
}

// signRig is a gateway that may sign for testEmail.
func signRig(t *testing.T, edit func(*gitwire.LoadRequest), opts func(*Options)) *rig {
	t.Helper()
	r := startRig(t, rigOptions{
		hosts: func(*forge) []gitwire.Host { return nil },
		opts:  opts,
		edit: func(req *gitwire.LoadRequest) {
			req.Sign, req.Email = true, testEmail
			if edit != nil {
				edit(req)
			}
		},
	})
	r.lifeline()
	return r
}

// signRaw sends text to the signing host as the helper does.
func (r *rig) signRaw(text []byte) (out, errOut string, status int) {
	r.t.Helper()
	c, err := r.dial(gitwire.SignHost, 22)
	if err != nil {
		r.t.Fatal(err)
	}
	var o, e bytes.Buffer
	status = runSession(c, SignCommand, "", bytes.NewReader(text), &o, &e)
	return o.String(), e.String(), status
}

// commitPayload makes a commit with real git, and returns what git hands to
// the signing program: the commit as stored, with no signature.
func commitPayload(t testing.TB, msg, committer, author string, parents ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	tree := runGit(t, dir, "mktree")
	args := []string{"commit-tree", tree, "-m", msg}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	cmd := execGit(t, dir, args...)
	cmd.Env = append(cmd.Env, "GIT_COMMITTER_EMAIL="+committer, "GIT_AUTHOR_EMAIL="+author)
	id, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return []byte(runGitRaw(t, dir, "cat-file", "commit", strings.TrimSpace(string(id))))
}

func tagPayload(t testing.TB, msg, tagger string) []byte {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	tree := runGit(t, dir, "mktree")
	cmd := execGit(t, dir, "commit-tree", tree, "-m", "c")
	id, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tag := execGit(t, dir, "tag", "-a", "-m", msg, "v1", strings.TrimSpace(string(id)))
	tag.Env = append(tag.Env, "GIT_COMMITTER_EMAIL="+tagger)
	if out, err := tag.CombinedOutput(); err != nil {
		t.Fatalf("git tag: %v\n%s", err, out)
	}
	return []byte(runGitRaw(t, dir, "cat-file", "tag", "v1"))
}

// runGitRaw is runGit without trimming.
func runGitRaw(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := execGit(t, dir, args...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

const (
	tree0  = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	parent = "1111111111111111111111111111111111111111"
	ts     = " 1700000000 +1000"
)

func commitText(headers string, body string) []byte {
	return []byte(headers + body)
}

func TestParseSignable(t *testing.T) {
	goodHead := "tree " + tree0 + "\nauthor A U Thor <other@example.org>" + ts + "\ncommitter D <" + testEmail + ">" + ts + "\n"
	tagHead := "object " + parent + "\ntype commit\ntag v1\ntagger D <" + testEmail + ">" + ts + "\n"
	accept := map[string]struct {
		text []byte
		kind string
		subj string
	}{
		"commit":                  {commitText(goodHead, "\nSubject line\n\nbody\n"), KindCommit, "Subject line"},
		"root commit, no message": {commitText(goodHead, "\n"), KindCommit, ""},
		"another author":          {commitText(goodHead, "\nx\n"), KindCommit, "x"},
		"parents": {commitText("tree "+tree0+"\nparent "+parent+"\nparent "+parent+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nmerge\n"),
			KindCommit, "merge"},
		"sha256 ids":      {commitText("tree "+strings.Repeat("a", 64)+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n"), KindCommit, "x"},
		"encoding header": {commitText(goodHead+"encoding ISO-8859-1\n", "\nx\n"), KindCommit, "x"},
		"mergetag continuation lines": {commitText(goodHead+"mergetag object "+parent+"\n type commit\n tag v1\n tagger X <x@y> 1 +0000\n \n message\n", "\nmerge\n"),
			KindCommit, "merge"},
		"an author in ISO-8859-1, with an encoding header": {commitText("tree "+tree0+"\nauthor Ren\xe9 <r@x.fr>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\nencoding ISO-8859-1\n", "\nx\n"), KindCommit, "x"},
		"a CR in the body": {commitText(goodHead, "\nwindows\r\nline\r\n"), KindCommit, "windows"},
		"annotated tag":    {commitText(tagHead, "\nrelease\n"), KindTag, "release"},
		"an empty name":    {commitText("tree "+tree0+"\nauthor  <a@b>"+ts+"\ncommitter  <"+testEmail+">"+ts+"\n", "\nx\n"), KindCommit, "x"},
		"the subject has controls and is cut": {commitText(goodHead, "\n\x1b[31mred\x07"+strings.Repeat("é", 100)+"\n"), KindCommit,
			"[31mred" + strings.Repeat("é", 80-len("[31mred")) + "..."},
		"subject with bad UTF-8": {commitText(goodHead, "\nab\xffcd\n"), KindCommit, "ab\uFFFDcd"},
	}
	for name, tc := range accept {
		t.Run("accept "+name, func(t *testing.T) {
			got, err := ParseSignable(tc.text, testEmail)
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != tc.kind || got.Subject != tc.subj {
				t.Errorf("got %+v, want kind %s subject %q", got, tc.kind, tc.subj)
			}
		})
	}

	refuse := map[string][]byte{
		"another committer":                          commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <mallory@example.com>"+ts+"\n", "\nx\n"),
		"upper case address":                         commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <Dave@example.com>"+ts+"\n", "\nx\n"),
		"upper case domain":                          commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <dave@Example.com>"+ts+"\n", "\nx\n"),
		"a longer address":                           commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+"m>"+ts+"\n", "\nx\n"),
		"a space in the address":                     commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D < "+testEmail+">"+ts+"\n", "\nx\n"),
		"two committer lines":                        commitText(goodHead+"committer D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"two committer lines, the second is another": commitText(goodHead+"committer D <mallory@example.com>"+ts+"\n", "\nx\n"),
		"two addresses on one line":                  commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <mallory@example.com> <"+testEmail+">"+ts+"\n", "\nx\n"),
		"the right committer only in the body":       commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <mallory@example.com>"+ts+"\n", "\ncommitter D <"+testEmail+">"+ts+"\n"),
		"no committer, one in the body":              commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\n", "\ncommitter D <"+testEmail+">"+ts+"\n"),
		"committer before author":                    commitText("tree "+tree0+"\ncommitter D <"+testEmail+">"+ts+"\nauthor a <a@b>"+ts+"\n", "\nx\n"),
		"no author":                                  commitText("tree "+tree0+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"a bad tree":                                 commitText("tree xyz\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"a bad time zone":                            commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+"> 1 +99\n", "\nx\n"),
		"a continuation line first":                  []byte(" tree " + tree0 + "\n\nx\n"),
		"a committer line hidden in a continuation":  commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <mallory@example.com>"+ts+"\n committer D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"already signed":                             commitText(goodHead+"gpgsig -----BEGIN SSH SIGNATURE-----\n AAAA\n -----END SSH SIGNATURE-----\n", "\nx\n"),
		"a committer name that is not UTF-8":         commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D\xe9 <"+testEmail+">"+ts+"\n", "\nx\n"),
		"a tagger name that is not UTF-8":            commitText("object "+parent+"\ntype commit\ntag v1\ntagger D\xe9 <"+testEmail+">"+ts+"\n", "\nx\n"),
		"a control character in the author":          commitText("tree "+tree0+"\nauthor a\x07 <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"a control character in a continuation":      commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\nmergetag x\n y\x1b\n", "\nx\n"),
		"a NUL byte in the message":                  commitText(goodHead, "\nx\x00y\n"),
		"a NUL byte in a header":                     commitText("tree "+tree0+"\nauthor a\x00 <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"CRLF header lines":                          []byte("tree " + tree0 + "\r\nauthor a <a@b>" + ts + "\r\ncommitter D <" + testEmail + ">" + ts + "\r\n\r\nx\r\n"),
		"one CR in a header line":                    commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\r\n", "\nx\n"),
		"plain text":                                 []byte("hello, please sign this\n"),
		"an empty text":                              nil,
		"no blank line":                              []byte("tree " + tree0 + "\nauthor a <a@b>" + ts + "\ncommitter D <" + testEmail + ">" + ts + "\n"),
		"a push certificate": []byte("certificate version 0.1\npusher D <" + testEmail + "> 1700000000 +1000\npushee git@github.com:acme/tools.git\n" +
			"nonce 1700000000-abc\n\n" + "0000 1111 refs/heads/main\n"),
		"a push certificate that fakes a committer": []byte("certificate version 0.1\ncommitter D <" + testEmail + ">" + ts + "\n\nx\n"),
		"a tag with no tagger":                      commitText("object "+parent+"\ntype commit\ntag v1\n", "\nx\n"),
		"a tag with another tagger":                 commitText("object "+parent+"\ntype commit\ntag v1\ntagger D <mallory@example.com>"+ts+"\n", "\nx\n"),
		"a tag of an unknown type":                  commitText("object "+parent+"\ntype nothing\ntag v1\ntagger D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"a tag with two taggers":                    commitText(tagHead+"tagger D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"an unknown first header":                   commitText("magic 1\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n"),
		"an oversize text":                          append(commitText(goodHead, "\n"), bytes.Repeat([]byte("x"), MaxSignInput)...),
	}
	for name, text := range refuse {
		t.Run("refuse "+name, func(t *testing.T) {
			_, err := ParseSignable(text, testEmail)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), "not a commit or tag that can be signed") {
				t.Errorf("error = %v", err)
			}
			// The error says why in general terms, and never quotes the text.
			for _, secret := range []string{"mallory", "please sign"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error quotes the text: %v", err)
				}
			}
		})
	}
}

// Real git writes what the parser accepts, for every shape that matters.
func TestParseSignableAcceptsWhatGitWrites(t *testing.T) {
	requireGit(t)
	root := commitPayload(t, "root\n\nbody", testEmail, "other@example.org")
	for name, text := range map[string][]byte{
		"commit":  root,
		"tag":     tagPayload(t, "release 1", testEmail),
		"another": commitPayload(t, "x", testEmail, "someone.else@example.net"),
	} {
		if _, err := ParseSignable(text, testEmail); err != nil {
			t.Errorf("%s: %v\n%s", name, err, text)
		}
	}
	if _, err := ParseSignable(commitPayload(t, "x", "mallory@example.com", testEmail), testEmail); err == nil {
		t.Error("a commit by another committer was accepted, though its author is the user")
	}
	if _, err := ParseSignable(tagPayload(t, "x", "mallory@example.com"), testEmail); err == nil {
		t.Error("a tag by another tagger was accepted")
	}
}

func FuzzParseSignable(f *testing.F) {
	good := "tree " + tree0 + "\nauthor A <a@b>" + ts + "\ncommitter D <" + testEmail + ">" + ts + "\n"
	for _, s := range []string{
		good + "\nmsg\n",
		good + "gpgsig x\n y\n\nmsg\n",
		"object " + parent + "\ntype commit\ntag v\ntagger D <" + testEmail + ">" + ts + "\n\nm\n",
		good + "committer D <" + testEmail + ">" + ts + "\n\nm\n",
		"tree " + tree0 + "\r\n\r\nx",
		"certificate version 0.1\n\n",
		"\n\n", "", " \n\n", "tree\n\n", "tree " + tree0 + "\ncommitter <" + testEmail + "> 1 +0000\n\n",
		good + "\n\ncommitter D <" + testEmail + ">" + ts + "\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		obj, err := ParseSignable(text, testEmail)
		if err != nil {
			return
		}
		// Whatever is accepted holds to what the gateway promises.
		if bytes.IndexByte(text, 0) >= 0 {
			t.Fatal("accepted a NUL byte")
		}
		head, _, ok := bytes.Cut(text, []byte("\n\n"))
		if !ok || bytes.IndexByte(head, '\r') >= 0 {
			t.Fatal("accepted a text with no blank line, or a CR in the headers")
		}
		who := "\ncommitter "
		if obj.Kind == KindTag {
			who = "\ntagger "
		}
		if n := strings.Count("\n"+string(head), who); n != 1 {
			t.Fatalf("%d %s lines", n, strings.TrimSpace(who))
		}
		line := strings.SplitN(strings.SplitN("\n"+string(head), who, 2)[1], "\n", 2)[0]
		if !strings.Contains(line, "<"+testEmail+"> ") || strings.Count(line, "<") != 1 {
			t.Fatalf("the address is not exactly the configured one: %q", line)
		}
		for _, r := range obj.Subject {
			if r != unicode.ReplacementChar && !unicode.IsPrint(r) {
				t.Fatalf("control character in the subject: %q", obj.Subject)
			}
		}
		if len([]rune(obj.Subject)) > maxSubject+3 {
			t.Fatal("the subject is not cut")
		}
	})
}

// A signed commit or tag verifies, and names the user's key.
func TestGatewaySignsWithTheUsersKey(t *testing.T) {
	requireGit(t)
	for _, kind := range []string{"ed25519", "ecdsa", "rsa"} {
		t.Run(kind, func(t *testing.T) {
			user, userPEM := keyOfKind(t, kind)
			r := signRig(t, func(req *gitwire.LoadRequest) { req.PrivateKey = userPEM }, nil)
			if r.reply.SigningKey != authorizedLine(user.PublicKey()) {
				t.Fatalf("the reply's signing key is not the user's")
			}
			hostKey, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(r.hostPub))
			for name, text := range map[string][]byte{
				"commit": commitPayload(t, "a subject\n\nthe body, SECRETBODY", testEmail, "other@example.org"),
				"tag":    tagPayload(t, "a tag", testEmail),
			} {
				out, errOut, status := r.signRaw(text)
				if status != 0 || errOut != "" {
					t.Fatalf("%s: status %d: %s", name, status, errOut)
				}
				pub, err := verifySSHSig([]byte(out), text)
				if err != nil {
					t.Fatalf("%s: %v\n%s", name, err, out)
				}
				if !bytes.Equal(pub.Marshal(), user.PublicKey().Marshal()) {
					t.Errorf("%s: the public key in the signature is not the user's", name)
				}
				if bytes.Equal(pub.Marshal(), hostKey.Marshal()) {
					t.Errorf("%s: the session's host key signed", name)
				}
				// The session token is not a key, but nothing derived from
				// the session must verify either.
				if strings.Contains(out, r.token) {
					t.Errorf("%s: the token is in the signature", name)
				}
			}
			log := r.logs.String()
			for _, want := range []string{ssh.FingerprintSHA256(user.PublicKey()), `"payload_sha256"`, `"subject":"a subject"`, `"sign_kind":"commit"`, `"sign_kind":"tag"`} {
				if !strings.Contains(log, want) {
					t.Errorf("the log lacks %s:\n%s", want, log)
				}
			}
			if strings.Contains(log, "SECRETBODY") || strings.Contains(log, "tree ") {
				t.Errorf("the log holds the text:\n%s", log)
			}
			assertNoSecrets(t, r)
		})
	}
}

// signing_key signs, and the key that signs in to the forge does not.
func TestSigningKeyIsUsedWhenSet(t *testing.T) {
	requireGit(t)
	other, otherPEM := newKey(t)
	r := signRig(t, func(req *gitwire.LoadRequest) { req.SigningKey = otherPEM }, nil)
	text := commitPayload(t, "x", testEmail, testEmail)
	out, errOut, status := r.signRaw(text)
	if status != 0 {
		t.Fatal(errOut)
	}
	pub, err := verifySSHSig([]byte(out), text)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pub.Marshal(), other.PublicKey().Marshal()) {
		t.Error("the signature is not from signing_key")
	}
	if ssh.FingerprintSHA256(pub) == ssh.FingerprintSHA256(mustPublic(t, r.userKey)) {
		t.Error("the login key signed")
	}
}

func TestGatewayRefusesToSign(t *testing.T) {
	requireGit(t)
	r := signRig(t, nil, nil)
	mallory := commitPayload(t, "x", "mallory@example.com", testEmail)
	for name, tc := range map[string]struct {
		text []byte
		want string
	}{
		"another committer": {mallory, "not the address this session may sign for"},
		"plain text":        {[]byte("sign this\n"), "not a commit or tag that can be signed"},
		"push certificate":  {[]byte("certificate version 0.1\npusher D <" + testEmail + "> 1 +0000\n\n"), "neither tree nor object"},
		"two committers":    {append(commitPayload(t, "x", testEmail, testEmail)[:0:0], commitText("tree "+tree0+"\nauthor a <a@b>"+ts+"\ncommitter D <"+testEmail+">"+ts+"\ncommitter D <"+testEmail+">"+ts+"\n", "\nx\n")...), "more than one committer"},
		"empty":             {nil, "empty or too large"},
		"oversize":          {append([]byte("tree "+tree0+"\n\n"), bytes.Repeat([]byte("x"), MaxSignInput)...), "over 10 MB"},
	} {
		t.Run(name, func(t *testing.T) {
			out, errOut, status := r.signRaw(tc.text)
			if status != 1 || out != "" || !strings.Contains(errOut, tc.want) {
				t.Errorf("status %d, stdout %q, stderr %q, want %q", status, out, errOut, tc.want)
			}
			if strings.Contains(errOut, "mallory") {
				t.Error("the message quotes the text")
			}
		})
	}
	if !strings.Contains(r.logs.String(), `"action":"sign","decision":"refused"`) {
		t.Errorf("no refusal in the log:\n%s", r.logs.String())
	}
}

func TestSigningOffRefusesEvenWhenAskedDirectly(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{
		hosts: func(*forge) []gitwire.Host { return nil },
		edit:  func(req *gitwire.LoadRequest) { req.Sign, req.Email = false, testEmail },
	})
	r.lifeline()
	if r.reply.SigningKey != "" {
		t.Error("the reply names a signing key with sign = false")
	}
	out, errOut, status := r.signRaw(commitPayload(t, "x", testEmail, testEmail))
	if status != 1 || out != "" || !strings.Contains(errOut, "signing is turned off") {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, errOut)
	}
}

func TestSigningNeedsAnAddress(t *testing.T) {
	for _, email := range []string{"", "a<b@c", "a@b>", "a@b\nc", " a@b.c", "a@b.c ", ",a@b.c", "a@b.c;", `"a@b.c"`, "'a@b.c'", "\ta@b.c"} {
		g := New(Options{SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0"})
		_, pemText := newKey(t)
		req := gitwire.LoadRequest{Version: gitwire.Version, Token: newToken(), PrivateKey: pemText, Sign: true, Email: email}
		b, _ := json.Marshal(req)
		if _, err := g.Load(b); err == nil {
			t.Errorf("sign with email %q was accepted", email)
		}
		g.Close()
	}
}

// Signing makes no connection to a forge, and needs no [[git.hosts]].
func TestSigningMakesNoOutgoingConnection(t *testing.T) {
	requireGit(t)
	var dials atomic.Int32
	r := signRig(t, nil, func(o *Options) {
		o.Dial = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, net.ErrClosed
		}
	})
	text := commitPayload(t, "x", testEmail, testEmail)
	if _, errOut, status := r.signRaw(text); status != 0 {
		t.Fatal(errOut)
	}
	// A refusal makes none either.
	r.signRaw([]byte("nonsense"))
	if n := dials.Load(); n != 0 {
		t.Errorf("%d outgoing connections", n)
	}
	if _, _, keys, _ := r.forge.snapshot(); len(keys) != 0 {
		t.Error("the forge saw a sign in")
	}
}

// The signing command runs on the signing host only, and nothing else does.
func TestSigningCommandOnlyOnTheSigningHost(t *testing.T) {
	r := signRig(t, nil, nil)
	_, errOut, status := r.exec("forge.test", SignCommand)
	if status != 1 || !strings.Contains(errOut, "only git fetch and push") {
		t.Errorf("on a forge host: status %d, %q", status, errOut)
	}
	for _, cmd := range []string{"git-upload-pack 'owner/app'", "ccodolo-sign extra", "ssh-keygen -Y sign", ""} {
		_, errOut, status := r.exec(gitwire.SignHost, cmd)
		if status != 1 || !strings.Contains(errOut, "only signing can run here") {
			t.Errorf("%q on the signing host: status %d, %q", cmd, status, errOut)
		}
	}
	// A bad token is turned away before any of this.
	if _, err := r.dialToken("not the token", gitwire.SignHost, 22); err == nil {
		t.Error("a bad token reached the signing host")
	}
}

func TestSignedObjectsAreWrittenToDisk(t *testing.T) {
	// A smoke test for the verifier against a file on disk, as git reads it.
	requireGit(t)
	r := signRig(t, nil, nil)
	text := tagPayload(t, "x", testEmail)
	out, _, status := r.signRaw(text)
	if status != 0 {
		t.Fatal("status", status)
	}
	p := filepath.Join(t.TempDir(), "sig")
	if err := os.WriteFile(p, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if _, err := verifySSHSig(b, text); err != nil {
		t.Fatal(err)
	}
}

// A cherry pick of a commit whose author is in ISO-8859-1 can be signed, and
// so can the other headers that real git writes after the committer.
func TestParseSignableAcceptsRealGitOptionalHeaders(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	env := func(extra ...string) []string {
		return append(plainGitEnv(t), extra...)
	}
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(env(), "init", "-b", "main")
	run(env(), "commit", "--allow-empty", "-m", "base")
	run(env(), "switch", "-c", "legacy")
	// A commit made in ISO-8859-1: the author bytes stay as they were.
	latin := env("GIT_AUTHOR_NAME=Ren\xe9 Dupont", "GIT_AUTHOR_EMAIL=rene@example.fr", "GIT_COMMITTER_EMAIL=rene@example.fr")
	run(latin, "-c", "i18n.commitEncoding=ISO-8859-1", "commit", "--allow-empty", "-m", "caf\xe9")
	pick := run(env(), "rev-parse", "HEAD")
	raw := run(env(), "cat-file", "commit", pick)
	if !strings.Contains(raw, "encoding ISO-8859-1") {
		t.Fatalf("setup: no encoding header:\n%q", raw)
	}
	run(env(), "switch", "main")
	mine := env("GIT_COMMITTER_EMAIL="+testEmail, "GIT_COMMITTER_NAME=Dave")
	run(mine, "cherry-pick", "--allow-empty", pick)
	out, err := execGit(t, dir, "cat-file", "commit", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("\xe9")) && !bytes.Contains(out, []byte("encoding")) {
		t.Logf("git recoded the commit; the test still checks what it wrote:\n%q", out)
	}
	if _, err := ParseSignable(out, testEmail); err != nil {
		t.Errorf("the cherry pick of a legacy commit: %v\n%q", err, out)
	}
	// The ISO-8859-1 commit itself, with a committer that is the user: the
	// encoding header sits after the committer.
	legacy := env("GIT_AUTHOR_NAME=Ren\xe9 Dupont", "GIT_AUTHOR_EMAIL=rene@example.fr", "GIT_COMMITTER_EMAIL="+testEmail)
	run(legacy, "-c", "i18n.commitEncoding=ISO-8859-1", "commit", "--allow-empty", "-m", "caf\xe9 again")
	raw2, _ := execGit(t, dir, "cat-file", "commit", "HEAD").Output()
	if !bytes.Contains(raw2, []byte("\nencoding ISO-8859-1\n")) {
		t.Fatalf("no encoding header:\n%q", raw2)
	}
	if _, err := ParseSignable(raw2, testEmail); err != nil {
		t.Errorf("a commit with an encoding header: %v\n%q", err, raw2)
	}
	// A merge commit that has a mergetag, from a signed tag, as git writes it.
	run(env(), "switch", "-c", "side")
	run(env(), "commit", "--allow-empty", "-m", "side")
	// git adds a mergetag header only for a tag with a signature block, and
	// does not check it, so a hand made one is enough to get real git to write it.
	side := run(env(), "rev-parse", "HEAD")
	tagText := "object " + side + "\ntype commit\ntag release\ntagger a <a@b.example> 1700000000 +0000\n\ntagged\n" +
		"-----BEGIN PGP SIGNATURE-----\n\nAAAA\n-----END PGP SIGNATURE-----\n"
	hash := exec.Command("git", "hash-object", "-t", "tag", "-w", "--stdin")
	hash.Dir, hash.Env, hash.Stdin = dir, env(), strings.NewReader(tagText)
	tagID, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	run(env(), "update-ref", "refs/tags/release", strings.TrimSpace(string(tagID)))
	run(env(), "switch", "main")
	run(mine, "commit", "--allow-empty", "-m", "main moves")
	run(mine, "merge", "--no-ff", "-m", "merge the tag", "release")
	merge, _ := execGit(t, dir, "cat-file", "commit", "HEAD").Output()
	if !bytes.Contains(merge, []byte("\nmergetag ")) {
		t.Fatalf("no mergetag:\n%q", merge)
	}
	if _, err := ParseSignable(merge, testEmail); err != nil {
		t.Errorf("a merge with a mergetag: %v\n%q", err, merge)
	}
}
