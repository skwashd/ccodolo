// Package gitkey reads the SSH private key named by [git] key or signing_key.
//
// The key comes from a file on the host or from 1Password. It is parsed in
// memory, any passphrase is removed, and it is handed back in one format:
// an unencrypted OpenSSH private key in PEM form. Nothing here writes the key
// anywhere, sends it anywhere or puts it in an error: see the rules in
// docs/SECURITY.md.
package gitkey

import (
	"encoding/pem"
	"fmt"
	"log/slog"

	"golang.org/x/crypto/ssh"
)

// Key is a private key held in memory, and the public half of it.
//
// It cannot be printed by accident. Every fmt verb, encoding/json, encoding
// text and slog show the fingerprint only. The secret sits behind a pointer
// that Key does not export, so even a struct that holds a Key in an
// unexported field, which fmt prints without calling methods, shows an
// address and not the bytes.
//
// The only way to the key is PrivatePEM.
type Key struct {
	m *material
}

type material struct {
	pem         []byte // the OpenSSH private key, unencrypted
	authorized  string // "ssh-ed25519 AAAA..."
	fingerprint string // "SHA256:..."
	keyType     string // "ssh-ed25519"
}

// newKey builds a Key from an OpenSSH PEM block, which it takes over: the
// block's bytes are cleared once encoded.
func newKey(block *pem.Block, pub ssh.PublicKey) *Key {
	encoded := pem.EncodeToMemory(block)
	clear(block.Bytes)
	return &Key{m: &material{
		pem:         encoded,
		authorized:  string(trimNewline(ssh.MarshalAuthorizedKey(pub))),
		fingerprint: ssh.FingerprintSHA256(pub),
		keyType:     pub.Type(),
	}}
}

func trimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// PrivatePEM returns the private key as an unencrypted OpenSSH private key
// in PEM form ("-----BEGIN OPENSSH PRIVATE KEY-----"). This is the one format
// the git gateway is sent, whatever the file held. The slice is the Key's own
// copy, not a clone: the caller may clear it after use, and Zero does the same.
func (k *Key) PrivatePEM() []byte {
	if k == nil || k.m == nil {
		return nil
	}
	return k.m.pem
}

// AuthorizedKey returns the public key in authorized_keys form, without a
// comment or a newline: "ssh-ed25519 AAAA...".
func (k *Key) AuthorizedKey() string {
	if k == nil || k.m == nil {
		return ""
	}
	return k.m.authorized
}

// Fingerprint returns the SHA256 fingerprint as ssh-keygen -l prints it:
// "SHA256:" and unpadded base64.
func (k *Key) Fingerprint() string {
	if k == nil || k.m == nil {
		return ""
	}
	return k.m.fingerprint
}

// Type returns the SSH name of the key's algorithm, such as "ssh-ed25519" or
// "ecdsa-sha2-nistp256".
func (k *Key) Type() string {
	if k == nil || k.m == nil {
		return ""
	}
	return k.m.keyType
}

// Zero overwrites the private key bytes. See zero for what that does and does
// not guarantee. The Key can still say its fingerprint afterwards, and
// PrivatePEM returns zeros.
func (k *Key) Zero() {
	if k == nil || k.m == nil {
		return
	}
	zero(k.m.pem)
}

// String shows the fingerprint and nothing else.
func (k Key) String() string {
	if k.m == nil {
		return "gitkey.Key(empty)"
	}
	return "gitkey.Key(" + k.m.keyType + " " + k.m.fingerprint + ")"
}

// GoString is %#v. It is the same as String.
func (k Key) GoString() string { return k.String() }

// Format handles every fmt verb with the same text, so %v, %+v, %#v, %s, %q,
// %x and %d cannot print key material.
func (k Key) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(k.String()))
}

// MarshalJSON writes the fingerprint as a JSON string.
func (k Key) MarshalJSON() ([]byte, error) {
	return []byte(`"` + k.fingerprintOnly() + `"`), nil
}

// MarshalText covers encoders that use it in place of MarshalJSON.
func (k Key) MarshalText() ([]byte, error) {
	return []byte(k.fingerprintOnly()), nil
}

// LogValue is how slog prints a Key or a pointer to one.
func (k Key) LogValue() slog.Value {
	return slog.StringValue(k.String())
}

func (k Key) fingerprintOnly() string {
	if k.m == nil {
		return ""
	}
	return k.m.fingerprint
}

// zero overwrites b with zeros.
//
// This narrows how long a secret sits in memory that this program controls.
// It does not promise more. Go may have copied the bytes while it grew a
// slice or moved a stack, a string made from them cannot be cleared at all
// (the 1Password SDK returns the key as a string), parsed keys hold their
// numbers in big.Int values that this package cannot reach, and the operating
// system may have swapped the page out. The point is that no copy stays in a
// buffer that this package still holds.
func zero(b []byte) {
	clear(b)
}
