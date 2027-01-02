package gitkey

import (
	"bytes"
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func loadFile(t *testing.T, data []byte, prompt Prompt) (*Key, string, error) {
	t.Helper()
	path := writeKeyFile(t, data)
	k, err := Load(context.Background(), path, prompt)
	return k, path, err
}

// checkLoaded checks a Key against the key it was made from: one format, the
// same public key, the same fingerprint, and a signature that verifies.
func checkLoaded(t *testing.T, k *Key, want testKey) {
	t.Helper()
	wantPub, err := ssh.NewPublicKey(want.signer.Public())
	if err != nil {
		t.Fatal(err)
	}
	if got, w := k.AuthorizedKey(), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(wantPub))); got != w {
		t.Errorf("AuthorizedKey = %q, want %q", got, w)
	}
	if got, w := k.Fingerprint(), ssh.FingerprintSHA256(wantPub); got != w || !strings.HasPrefix(got, "SHA256:") {
		t.Errorf("Fingerprint = %q, want %q", got, w)
	}
	if k.Type() != wantPub.Type() {
		t.Errorf("Type = %q, want %q", k.Type(), wantPub.Type())
	}
	block, _ := pem.Decode(k.PrivatePEM())
	if block == nil || block.Type != "OPENSSH PRIVATE KEY" {
		t.Fatalf("PrivatePEM is not an OpenSSH private key block")
	}
	// Not encrypted: it parses with no passphrase.
	signer, err := ssh.ParsePrivateKey(k.PrivatePEM())
	if err != nil {
		t.Fatalf("PrivatePEM does not parse without a passphrase: %v", err)
	}
	sig, err := signer.Sign(nil, []byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := wantPub.Verify([]byte("data"), sig); err != nil {
		t.Errorf("signature from the loaded key does not verify against the original public key: %v", err)
	}
}

func TestLoadEveryFormatAndType(t *testing.T) {
	for _, key := range testKeys(t) {
		for _, enc := range encodings {
			if !enc.ok(key.priv) {
				continue
			}
			t.Run(key.name+"/"+enc.name, func(t *testing.T) {
				k, _, err := loadFile(t, enc.encode(t, key.priv, nil), neverAsked(t))
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				checkLoaded(t, k, key)
			})
			if !enc.canEncrypt {
				continue
			}
			t.Run(key.name+"/"+enc.name+"/passphrase", func(t *testing.T) {
				calls := 0
				given := []byte("correct horse")
				prompt := func() ([]byte, error) { calls++; return given, nil }
				k, _, err := loadFile(t, enc.encode(t, key.priv, []byte("correct horse")), prompt)
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if calls != 1 {
					t.Errorf("asked %d times, want 1", calls)
				}
				if !bytes.Equal(given, make([]byte, len(given))) {
					t.Error("the passphrase buffer was not cleared after use")
				}
				checkLoaded(t, k, key)
			})
		}
	}
}

func TestLoadWrongPassphrase(t *testing.T) {
	key := testKeys(t)[0]
	file := encodings[0].encode(t, key.priv, []byte("right"))

	t.Run("three wrong tries", func(t *testing.T) {
		calls := 0
		k, path, err := loadFile(t, file, answers(&calls, "wrong one", "wrong two", "wrong three", "right"))
		if err == nil || k != nil {
			t.Fatal("Load succeeded with a wrong passphrase")
		}
		if calls != 3 {
			t.Errorf("asked %d times, want 3", calls)
		}
		for _, bad := range append(secretMaterial(file), "wrong one", "wrong two", "wrong three") {
			if strings.Contains(err.Error(), bad) {
				t.Errorf("error holds %q: %v", bad, err)
			}
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("error does not name the file: %v", err)
		}
	})
	t.Run("right on the second try", func(t *testing.T) {
		calls := 0
		k, _, err := loadFile(t, file, answers(&calls, "wrong", "right"))
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if calls != 2 {
			t.Errorf("asked %d times, want 2", calls)
		}
		checkLoaded(t, k, key)
	})
	t.Run("legacy PEM encryption", func(t *testing.T) {
		rsaKey := testKeys(t)[len(testKeys(t))-1]
		calls := 0
		_, _, err := loadFile(t, encodings[1].encode(t, rsaKey.priv, []byte("right")), answers(&calls, "a", "b", "c"))
		if err == nil || calls != 3 {
			t.Errorf("error = %v after %d asks, want an error after 3", err, calls)
		}
	})
}

func TestLoadPassphraseWithNoTerminal(t *testing.T) {
	key := testKeys(t)[0]
	file := encodings[0].encode(t, key.priv, []byte("secret phrase"))
	for name, prompt := range map[string]Prompt{
		"nil prompt":      nil,
		"no terminal":     func() ([]byte, error) { return nil, ErrNoTerminal },
		"wrapped no term": func() ([]byte, error) { return nil, errors.Join(errors.New("x"), ErrNoTerminal) },
	} {
		t.Run(name, func(t *testing.T) {
			_, path, err := loadFile(t, file, prompt)
			if err == nil || !strings.Contains(err.Error(), "no terminal") || !strings.Contains(err.Error(), path) {
				t.Errorf("error = %v, want one naming the file and saying there is no terminal", err)
			}
		})
	}
	t.Run("another prompt error stops at once", func(t *testing.T) {
		calls := 0
		_, _, err := loadFile(t, file, func() ([]byte, error) { calls++; return nil, errors.New("read failed") })
		if err == nil || calls != 1 {
			t.Errorf("error = %v after %d asks, want an error after 1", err, calls)
		}
	})
}

func TestLoadPublicKeyIsRefused(t *testing.T) {
	key := testKeys(t)[0]
	pub, _ := ssh.NewPublicKey(key.signer.Public())
	line := ssh.MarshalAuthorizedKey(pub)

	t.Run("by its name", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "id_ed25519.pub")
		if err := os.WriteFile(path, line, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(context.Background(), path, neverAsked(t))
		if err == nil || !strings.Contains(err.Error(), "drop the .pub ending") || !strings.Contains(err.Error(), path) {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("by its content", func(t *testing.T) {
		_, _, err := loadFile(t, line, neverAsked(t))
		if err == nil || !strings.Contains(err.Error(), "public key") {
			t.Errorf("error = %v, want one that says public key", err)
		}
		if strings.Contains(err.Error(), string(line[:30])) {
			t.Errorf("error holds the key line: %v", err)
		}
	})
	t.Run("as a PEM block", func(t *testing.T) {
		der, _ := x509.MarshalPKIXPublicKey(key.signer.Public())
		_, _, err := loadFile(t, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), neverAsked(t))
		if err == nil || !strings.Contains(err.Error(), "public key") {
			t.Errorf("error = %v", err)
		}
	})
}

func TestLoadHardwareKeysAreRefused(t *testing.T) {
	for _, typ := range []string{"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com"} {
		t.Run(typ, func(t *testing.T) {
			file := skKeyPEM(t, typ)
			// Prove that the test file is what the parser cannot read, so the
			// test would fail if ccodolo relied on the parser's message.
			if _, err := ssh.ParseRawPrivateKey(file); err == nil {
				t.Fatal("x/crypto parsed the sk key: the test file is wrong")
			}
			_, path, err := loadFile(t, file, neverAsked(t))
			if err == nil {
				t.Fatal("Load accepted a hardware key")
			}
			for _, want := range []string{path, typ, "software key", "Secure Enclave"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error lacks %q: %v", want, err)
				}
			}
		})
	}
}

func TestLoadNotAKey(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"text", "just some notes\nabout nothing\n", "not a private key file"},
		{"empty", "", "not a private key file"},
		{"binary", "\x00\x01\x02\xff\xfe", "not a private key file"},
		{"PuTTY", "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none\n", "PuTTY key"},
		{"certificate", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("abc")})), "certificate"},
		{"encrypted pkcs8", string(pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte("abc")})), "encrypted PKCS#8"},
		{"hostile label", string(pem.EncodeToMemory(&pem.Block{Type: "X\x1b[31mRED", Bytes: []byte("abc")})), "not a private key ccodolo can read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, path, err := loadFile(t, []byte(tt.data), neverAsked(t))
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), path) {
				t.Fatalf("error = %v, want one naming the file with %q", err, tt.want)
			}
			if strings.ContainsRune(err.Error(), 0x1b) {
				t.Errorf("an escape character from the file reached the error: %q", err)
			}
		})
	}
}

func TestLoadFileProblems(t *testing.T) {
	dir := t.TempDir()
	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(dir, "nope")
		_, err := Load(context.Background(), path, nil)
		if err == nil || !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), path) {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		_, err := Load(context.Background(), dir, nil)
		if err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("too big", func(t *testing.T) {
		path := filepath.Join(dir, "big")
		// Starts like a key, so only the size can refuse it.
		data := append([]byte("-----BEGIN OPENSSH PRIVATE KEY-----\n"), make([]byte, maxKeyBytes+10)...)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(context.Background(), path, nil)
		if err == nil || !strings.Contains(err.Error(), "bigger than") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("empty reference", func(t *testing.T) {
		if _, err := Load(context.Background(), "  ", nil); err == nil {
			t.Error("expected an error")
		}
	})
}

// A broken key file must give an error that holds none of the file, whichever
// way the parser fails. Parsers sometimes quote what they were given.
func TestLoadBrokenKeyNeverLeaksContent(t *testing.T) {
	for _, key := range testKeys(t) {
		for _, enc := range encodings {
			if !enc.ok(key.priv) {
				continue
			}
			t.Run(key.name+"/"+enc.name, func(t *testing.T) {
				good := enc.encode(t, key.priv, nil)
				secrets := secretMaterial(good)
				if len(secrets) == 0 {
					t.Fatal("no material to look for")
				}
				lines := strings.Split(string(good), "\n")
				// Break the start of the body: keep valid base64 so the PEM
				// block decodes and the parser sees the damage.
				mid := 1 // the first line of the body: it holds the format's header
				lines[mid] = strings.Repeat("AAAA", len(lines[mid])/4)
				broken := []byte(strings.Join(lines, "\n"))

				// And a second break that stops the PEM decoding at all.
				lines2 := strings.Split(string(good), "\n")
				lines2[mid] = "%%%% not base64 %%%%"
				for _, file := range [][]byte{broken, []byte(strings.Join(lines2, "\n"))} {
					_, path, err := loadFile(t, file, neverAsked(t))
					if err == nil {
						t.Fatal("Load accepted a broken key")
					}
					if !strings.Contains(err.Error(), path) {
						t.Errorf("error does not name the file: %v", err)
					}
					for _, s := range secrets {
						if strings.Contains(err.Error(), s) {
							t.Errorf("error holds key material %q: %v", s, err)
						}
					}
					for _, l := range lines {
						if len(l) > 20 && strings.Contains(err.Error(), l) {
							t.Errorf("error holds a line of the file: %v", err)
						}
					}
					for _, word := range []string{"asn1", "x509", "ssh:"} {
						if strings.Contains(err.Error(), word) {
							t.Errorf("error holds parser text %q: %v", word, err)
						}
					}
				}
			})
		}
	}
}

func TestLoadExpandsHome(t *testing.T) {
	home := t.TempDir()
	key := testKeys(t)[0]
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_test"), encodings[0].encode(t, key.priv, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	l := loader{userHomeDir: func() (string, error) { return home, nil }}
	k, err := l.load(context.Background(), "~/.ssh/id_test", nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	checkLoaded(t, k, key)

	l = loader{userHomeDir: func() (string, error) { return "", errors.New("no home") }}
	if _, err := l.load(context.Background(), "~/.ssh/id_test", nil); err == nil || !strings.Contains(err.Error(), "home directory") {
		t.Errorf("error = %v, want one about the home directory", err)
	}
}

func TestLoadOnePassword(t *testing.T) {
	key := testKeys(t)[0]
	pkcs8 := string(encodings[3].encode(t, key.priv, nil))
	const ref = "op://Private/GitHub/private key?ssh-format=openssh"

	loaderWith := func(value string, err error, gotRef *string) loader {
		return loader{checkBuild: func(string) error { return nil }, resolveSecret: func(_ context.Context, provider, r string) (string, error) {
			if provider != "1password" {
				t.Errorf("provider = %q", provider)
			}
			if gotRef != nil {
				*gotRef = r
			}
			return value, err
		}}
	}

	t.Run("a key", func(t *testing.T) {
		var got string
		k, err := loaderWith(pkcs8, nil, &got).load(context.Background(), ref, nil)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if got != ref {
			t.Errorf("resolved %q, want %q", got, ref)
		}
		checkLoaded(t, k, key)
	})
	t.Run("an item that is not an SSH key", func(t *testing.T) {
		_, err := loaderWith("hunter2-the-password", nil, nil).load(context.Background(), ref, nil)
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), ref) {
			t.Errorf("error = %v, want one naming the reference and not the value", err)
		}
	})
	t.Run("an empty field", func(t *testing.T) {
		_, err := loaderWith("", nil, nil).load(context.Background(), ref, nil)
		if err == nil || !strings.Contains(err.Error(), "empty") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("a failure", func(t *testing.T) {
		_, err := loaderWith("", errors.New("item not found"), nil).load(context.Background(), ref, nil)
		if err == nil || !strings.Contains(err.Error(), ref) || !strings.Contains(err.Error(), "item not found") {
			t.Errorf("error = %v", err)
		}
	})
}

func TestZero(t *testing.T) {
	key := testKeys(t)[0]
	k, _, err := loadFile(t, encodings[0].encode(t, key.priv, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	fp := k.Fingerprint()
	if len(k.PrivatePEM()) == 0 {
		t.Fatal("no key")
	}
	k.Zero()
	if !bytes.Equal(k.PrivatePEM(), make([]byte, len(k.PrivatePEM()))) {
		t.Error("PrivatePEM is not zero after Zero")
	}
	if k.Fingerprint() != fp {
		t.Error("Zero changed the fingerprint")
	}
	var nilKey *Key
	nilKey.Zero()
	if nilKey.PrivatePEM() != nil || nilKey.AuthorizedKey() != "" {
		t.Error("a nil Key should be empty")
	}
}

var _ crypto.Signer // keep the crypto import honest for helpers
