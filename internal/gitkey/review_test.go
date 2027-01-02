package gitkey

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/asn1"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"
)

// swapCipher rewrites the cipher name of an encrypted OpenSSH key, so the key
// is one that the library cannot decrypt whatever the passphrase is.
func swapCipher(t *testing.T, file []byte, name string) []byte {
	t.Helper()
	block, _ := pem.Decode(file)
	const magic = "openssh-key-v1\x00"
	der := block.Bytes
	n := binary.BigEndian.Uint32(der[len(magic):])
	rest := der[len(magic)+4+int(n):]
	var out bytes.Buffer
	out.WriteString(magic)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(name)))
	out.WriteString(name)
	out.Write(rest)
	return pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: out.Bytes()})
}

func TestLoadUnknownCipherStopsAtOnce(t *testing.T) {
	key := testKeys(t)[0]
	file := swapCipher(t, encodings[0].encode(t, key.priv, []byte("right")), "aes256-gcm@openssh.com")
	calls := 0
	_, _, err := loadFile(t, file, answers(&calls, "right", "right", "right"))
	if err == nil {
		t.Fatal("Load accepted a key with a cipher the library cannot read")
	}
	if calls != 1 {
		t.Errorf("asked %d times, want 1", calls)
	}
	if !strings.Contains(err.Error(), "cannot read") || strings.Contains(err.Error(), "not accepted") || strings.Contains(err.Error(), "right") {
		t.Errorf("error = %v, want one about the encryption and not the passphrase", err)
	}
}

func TestLoadECParametersBlockFirst(t *testing.T) {
	for _, key := range testKeys(t) {
		k, ok := key.priv.(*ecdsa.PrivateKey)
		if !ok {
			continue
		}
		t.Run(key.name, func(t *testing.T) {
			oid := map[string]asn1.ObjectIdentifier{
				"ecdsa-p256": {1, 2, 840, 10045, 3, 1, 7},
				"ecdsa-p384": {1, 3, 132, 0, 34},
				"ecdsa-p521": {1, 3, 132, 0, 35},
			}[key.name]
			params, err := asn1.Marshal(oid)
			if err != nil {
				t.Fatal(err)
			}
			der, err := x509.MarshalECPrivateKey(k)
			if err != nil {
				t.Fatal(err)
			}
			file := append(pem.EncodeToMemory(&pem.Block{Type: "EC PARAMETERS", Bytes: params}),
				pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})...)
			got, _, err := loadFile(t, file, neverAsked(t))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			checkLoaded(t, got, key)
		})
	}
	t.Run("parameters alone", func(t *testing.T) {
		file := pem.EncodeToMemory(&pem.Block{Type: "EC PARAMETERS", Bytes: []byte{1, 2, 3}})
		if _, _, err := loadFile(t, file, nil); err == nil || !strings.Contains(err.Error(), "not a private key") {
			t.Errorf("error = %v", err)
		}
	})
}

func TestLoadCancelledAtPrompt(t *testing.T) {
	key := testKeys(t)[0]
	file := encodings[0].encode(t, key.priv, []byte("p"))
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	asked := make(chan struct{})
	prompt := func() ([]byte, error) {
		close(asked)
		<-release
		return []byte("p"), nil
	}
	path := writeKeyFile(t, file)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Load(ctx, path, prompt)
		done <- err
	}()
	<-asked
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want one wrapping context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Load did not return after its context was cancelled at the prompt")
	}
}

func TestLoadUnknownPEMLabelIsNotShown(t *testing.T) {
	const label = "MY SECRET TOKEN hunter2"
	file := pem.EncodeToMemory(&pem.Block{Type: label, Bytes: []byte("abc")})
	_, _, err := loadFile(t, file, nil)
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(strings.ToLower(err.Error()), "secret") {
		t.Fatalf("error = %v, want one without the label", err)
	}
	// A known label is still named.
	file = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("abc")})
	if _, _, err := loadFile(t, file, nil); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("error = %v, want it to name a certificate", err)
	}
}
