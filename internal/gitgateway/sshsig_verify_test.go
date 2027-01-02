package gitgateway

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// This file checks signatures without ssh-keygen, which this machine may not
// have. It is written from PROTOCOL.sshsig in OpenSSH, and shares nothing with
// sign.go: it reads the armoured block, checks the magic, the version, the
// namespace and the hash, and verifies the signature over the blob that the
// document defines. It stands in for "ssh-keygen -Y verify", it is not that:
// tests that need the real program skip with NOT RUN when it is missing.

// verifySSHSig checks armoured over payload. It returns the public key that
// the signature names, after checking that the signature is valid for it.
func verifySSHSig(armoured, payload []byte) (ssh.PublicKey, error) {
	text := strings.TrimRight(string(armoured), "\n")
	lines := strings.Split(text, "\n")
	if len(lines) < 3 || lines[0] != "-----BEGIN SSH SIGNATURE-----" || lines[len(lines)-1] != "-----END SSH SIGNATURE-----" {
		return nil, errors.New("not an armoured SSH signature")
	}
	for _, l := range lines[1 : len(lines)-1] {
		if len(l) > 76 || l == "" {
			return nil, errors.New("a base64 line is empty or over 76 characters")
		}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(lines[1:len(lines)-1], ""))
	if err != nil {
		return nil, err
	}
	if len(raw) < 6 || string(raw[:6]) != "SSHSIG" {
		return nil, errors.New("bad magic")
	}
	var blob struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		Hash      string
		Signature []byte
	}
	if err := ssh.Unmarshal(raw[6:], &blob); err != nil {
		return nil, fmt.Errorf("blob: %w", err)
	}
	if blob.Version != 1 {
		return nil, fmt.Errorf("version %d", blob.Version)
	}
	if blob.Namespace != "git" {
		return nil, fmt.Errorf("namespace %q", blob.Namespace)
	}
	if blob.Hash != "sha512" {
		return nil, fmt.Errorf("hash %q", blob.Hash)
	}
	pub, err := ssh.ParsePublicKey(blob.PublicKey)
	if err != nil {
		return nil, err
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(blob.Signature, &sig); err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	if pub.Type() == ssh.KeyAlgoRSA && sig.Format != ssh.KeyAlgoRSASHA512 {
		return nil, fmt.Errorf("an RSA key signed with %q, not rsa-sha2-512", sig.Format)
	}
	h := sha512.Sum512(payload)
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace string
		Reserved  string
		Hash      string
		H         []byte
	}{"git", blob.Reserved, "sha512", h[:]})...)
	if err := pub.Verify(signed, &sig); err != nil {
		return nil, fmt.Errorf("the signature does not verify: %w", err)
	}
	return pub, nil
}

func TestSSHSigVerifierRejectsWhatItShould(t *testing.T) {
	signer, _ := newKey(t)
	payload := []byte("tree 1\n\nmsg\n")
	good, err := SSHSignature(signer, payload)
	if err != nil {
		t.Fatal(err)
	}
	if pub, err := verifySSHSig(good, payload); err != nil || !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) {
		t.Fatalf("the good signature: %v", err)
	}
	if _, err := verifySSHSig(good, append([]byte("x"), payload...)); err == nil {
		t.Error("a changed payload verified")
	}
	if _, err := verifySSHSig([]byte(strings.Replace(string(good), "SSH SIGNATURE", "SSH SIGNATURF", 1)), payload); err == nil {
		t.Error("a bad header verified")
	}
	// Flip one bit in the last signature byte, which is in the last line.
	lines := strings.Split(strings.TrimSpace(string(good)), "\n")
	last := lines[len(lines)-2]
	flip := map[byte]byte{'A': 'B'}
	c := last[len(last)-6]
	if f, ok := flip[c]; ok {
		c = f
	} else {
		c = 'A'
	}
	lines[len(lines)-2] = last[:len(last)-6] + string(c) + last[len(last)-5:]
	if _, err := verifySSHSig([]byte(strings.Join(lines, "\n")+"\n"), payload); err == nil {
		t.Error("a damaged signature verified")
	}
}
