// Package netca makes the certificate authority that the proxy sidecar signs
// with. There is one for each project, in the project's sidecar/ca directory
// on the host. The certificate is public: ccodolo stages it in the project
// image build and adds it to the container's system store. The key goes to
// the proxy through `load`, and no container gets the directory as a mount.
package netca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	// CertFile and KeyFile are the file names in the CA directory.
	CertFile = "ca.crt"
	KeyFile  = "ca.key"

	// Validity is how long a new CA lasts.
	Validity = 365 * 24 * time.Hour
	// RenewBefore is how long before it expires that a new one is made.
	RenewBefore = 30 * 24 * time.Hour
)

// CA is a certificate authority held in memory.
type CA struct {
	// CertPEM is the certificate, which is public.
	CertPEM []byte
	// KeyPEM is the private key, as PKCS #8. It is a secret: send it to the
	// proxy on standard input, and call Wipe when it is sent.
	KeyPEM   []byte
	NotAfter time.Time
	// Created is true when Ensure made a new CA.
	Created bool
}

// Wipe overwrites the key in memory.
func (c *CA) Wipe() { clear(c.KeyPEM) }

// Ensure returns the CA in dir. It makes one when there is none, when the files
// do not belong together or cannot be read, when the key can be read by
// anyone but its owner, and when the certificate expires in less than
// RenewBefore. A key that others could read is not used again, because it may
// have leaked. now is the clock, and nil means time.Now.
//
// The directory is made with mode 0700 and the key is written with mode 0600.
// The certificate has mode 0644, because it is public and the image build reads it.
func Ensure(dir string, now func() time.Time) (*CA, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the CA directory: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("close the CA directory to other users: %w", err)
		}
	}
	if ca, ok := load(dir, now()); ok {
		return ca, nil
	}
	ca, err := Generate(now())
	if err != nil {
		return nil, err
	}
	if err := write(dir, ca); err != nil {
		ca.Wipe()
		return nil, err
	}
	return ca, nil
}

// load reads the CA in dir, and reports false when it should be made again.
func load(dir string, now time.Time) (*CA, bool) {
	keyPath := filepath.Join(dir, KeyFile)
	fi, err := os.Lstat(keyPath)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, false
	}
	certPEM, err := os.ReadFile(filepath.Join(dir, CertFile))
	if err != nil {
		return nil, false
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, false
	}
	cert, err := Parse(certPEM, keyPEM)
	if err != nil {
		clear(keyPEM)
		return nil, false
	}
	if !now.Add(RenewBefore).Before(cert.NotAfter) || now.Before(cert.NotBefore) {
		clear(keyPEM)
		return nil, false
	}
	return &CA{CertPEM: certPEM, KeyPEM: keyPEM, NotAfter: cert.NotAfter}, true
}

// Parse checks that the certificate is a CA that can sign, and that the key
// belongs to it.
func Parse(certPEM, keyPEM []byte) (*x509.Certificate, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil || cb.Type != "CERTIFICATE" {
		return nil, errors.New("no certificate")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, errors.New("not a CA that can sign")
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("no key")
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an ECDSA key")
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&ek.PublicKey) {
		return nil, errors.New("the key does not belong to the certificate")
	}
	return cert, nil
}

// Generate makes a new CA that is valid from a minute before now for Validity.
// The key is ECDSA on P-256, which iron-proxy reads as PKCS #8 and signs its
// leaf certificates with. The CA can sign leaf certificates and nothing
// below them (path length 0). It carries no name constraint: the proxy has to
// sign for any host the user allows, and the allowed hosts are not known until
// launch.
func Generate(now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the CA key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ccodolo proxy CA", Organization: []string{"ccodolo"}},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(Validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("make the CA certificate: %w", err)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(kd)
	return &CA{
		CertPEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		KeyPEM:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}),
		NotAfter: tmpl.NotAfter,
		Created:  true,
	}, nil
}

// write puts the pair in dir. Each file is written to a temporary name, with
// its final mode, and renamed, so a crash leaves either the old file or a
// complete new one. If it stops between the two renames, the files do not
// belong together, and the next Ensure makes a new CA.
func write(dir string, ca *CA) error {
	if err := writeAtomic(filepath.Join(dir, KeyFile), ca.KeyPEM, 0o600); err != nil {
		return fmt.Errorf("write the CA key: %w", err)
	}
	if err := writeAtomic(filepath.Join(dir, CertFile), ca.CertPEM, 0o644); err != nil {
		return fmt.Errorf("write the CA certificate: %w", err)
	}
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(mode); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
