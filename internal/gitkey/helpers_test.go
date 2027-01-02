package gitkey

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Every test key is made here, in memory, so there is nothing to keep in
// testdata and nothing written from memory by hand. A secret string that must
// never show up in any output is the key's own base64 text.

type testKey struct {
	name   string
	priv   crypto.PrivateKey
	signer crypto.Signer
}

var (
	keysOnce sync.Once
	keys     []testKey
)

func testKeys(t *testing.T) []testKey {
	t.Helper()
	keysOnce.Do(func() {
		must := func(err error) {
			if err != nil {
				panic(err)
			}
		}
		_, ed, err := ed25519.GenerateKey(rand.Reader)
		must(err)
		keys = append(keys, testKey{"ed25519", ed, ed})
		for name, curve := range map[string]elliptic.Curve{"ecdsa-p256": elliptic.P256(), "ecdsa-p384": elliptic.P384(), "ecdsa-p521": elliptic.P521()} {
			k, err := ecdsa.GenerateKey(curve, rand.Reader)
			must(err)
			keys = append(keys, testKey{name, k, k})
		}
		r, err := rsa.GenerateKey(rand.Reader, 2048)
		must(err)
		keys = append(keys, testKey{"rsa-2048", r, r})
	})
	return keys
}

// encoding is one way to write a private key as PEM text.
type encoding struct {
	name string
	// ok says whether the format can hold this key type.
	ok func(crypto.PrivateKey) bool
	// encode returns PEM text, encrypted when pass is not nil.
	encode func(t *testing.T, k crypto.PrivateKey, pass []byte) []byte
	// canEncrypt says whether the format has a passphrase.
	canEncrypt bool
}

func isRSA(k crypto.PrivateKey) bool   { _, ok := k.(*rsa.PrivateKey); return ok }
func isECDSA(k crypto.PrivateKey) bool { _, ok := k.(*ecdsa.PrivateKey); return ok }
func always(crypto.PrivateKey) bool    { return true }

var encodings = []encoding{
	{
		name: "openssh", ok: always, canEncrypt: true,
		encode: func(t *testing.T, k crypto.PrivateKey, pass []byte) []byte {
			var block *pem.Block
			var err error
			if pass == nil {
				block, err = ssh.MarshalPrivateKey(k, "test")
			} else {
				block, err = ssh.MarshalPrivateKeyWithPassphrase(k, "test", pass)
			}
			if err != nil {
				t.Fatal(err)
			}
			return pem.EncodeToMemory(block)
		},
	},
	{
		name: "pkcs1", ok: isRSA, canEncrypt: true,
		encode: func(t *testing.T, k crypto.PrivateKey, pass []byte) []byte {
			return encryptLegacy(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(k.(*rsa.PrivateKey)), pass)
		},
	},
	{
		name: "sec1", ok: isECDSA, canEncrypt: true,
		encode: func(t *testing.T, k crypto.PrivateKey, pass []byte) []byte {
			der, err := x509.MarshalECPrivateKey(k.(*ecdsa.PrivateKey))
			if err != nil {
				t.Fatal(err)
			}
			return encryptLegacy(t, "EC PRIVATE KEY", der, pass)
		},
	},
	{
		// PKCS#8 has an encrypted form that ccodolo does not read, so it is
		// tested without a passphrase here and refused in its own test.
		name: "pkcs8", ok: always,
		encode: func(t *testing.T, k crypto.PrivateKey, _ []byte) []byte {
			der, err := x509.MarshalPKCS8PrivateKey(k)
			if err != nil {
				t.Fatal(err)
			}
			return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		},
	},
}

// encryptLegacy writes the old PEM encryption (Proc-Type and DEK-Info
// headers), which is what ssh-keygen -m PEM and OpenSSL produce.
func encryptLegacy(t *testing.T, typ string, der, pass []byte) []byte {
	t.Helper()
	if pass == nil {
		return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
	}
	block, err := x509.EncryptPEMBlock(rand.Reader, typ, der, pass, x509.PEMCipherAES256) //nolint:staticcheck // the only way to make the format under test
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func writeKeyFile(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "id_test")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// onePass is a Prompt that gives each answer once, and counts the asks.
func answers(calls *int, pass ...string) Prompt {
	return func() ([]byte, error) {
		i := *calls
		*calls++
		if i >= len(pass) {
			return []byte("no more answers"), nil
		}
		return []byte(pass[i]), nil
	}
}

func neverAsked(t *testing.T) Prompt {
	return func() ([]byte, error) {
		t.Error("the passphrase was asked for")
		return nil, ErrNoTerminal
	}
}

// secretMaterial returns pieces of a key's private data that must not appear
// in any message: two lines of the PEM body, and the tail of the raw bytes.
func secretMaterial(pemBytes []byte) []string {
	lines := strings.Split(strings.TrimSpace(string(pemBytes)), "\n")
	var out []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if len(l) >= 40 && !strings.Contains(l, ":") && !strings.HasPrefix(l, "-----") {
			out = append(out, l[5:40])
		}
		if len(out) == 2 {
			break
		}
	}
	return out
}

// skKeyPEM builds an OpenSSH private key file of type
// sk-ssh-ed25519@openssh.com, the way ssh-keygen -t ed25519-sk writes one.
// The private part is not valid, and does not need to be: ccodolo names the
// type from the public part and stops.
func skKeyPEM(t *testing.T, keyType string) []byte {
	t.Helper()
	pub := ssh.Marshal(struct {
		Type, Key, App string
	}{keyType, string(make([]byte, 32)), "ssh:"})
	private := ssh.Marshal(struct {
		Check1, Check2 uint32
		Type           string
		Key, App       string
		Flags          byte
		Handle         string
		Reserved       string
		Comment        string
	}{1, 1, keyType, string(make([]byte, 32)), "ssh:", 1, "handle", "", "test"})
	var buf bytes.Buffer
	buf.WriteString("openssh-key-v1\x00")
	for _, s := range []string{"none", "none", ""} {
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(s)))
		buf.WriteString(s)
	}
	_ = binary.Write(&buf, binary.BigEndian, uint32(1))
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(pub)))
	buf.Write(pub)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(private)))
	buf.Write(private)
	return pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: buf.Bytes()})
}
