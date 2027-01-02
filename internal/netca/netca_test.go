package netca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func parseCert(t *testing.T, p []byte) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode(p)
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGenerateMakesACAThatCanSignLeavesAndNothingElse(t *testing.T) {
	ca, err := Generate(t0)
	if err != nil {
		t.Fatal(err)
	}
	c := parseCert(t, ca.CertPEM)
	if !c.IsCA || !c.BasicConstraintsValid || c.MaxPathLen != 0 || !c.MaxPathLenZero {
		t.Errorf("constraints: CA=%v len=%d zero=%v", c.IsCA, c.MaxPathLen, c.MaxPathLenZero)
	}
	if c.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign {
		t.Errorf("key usage %v", c.KeyUsage)
	}
	if len(c.ExtKeyUsage) != 0 {
		t.Errorf("ext key usage %v", c.ExtKeyUsage)
	}
	if !c.NotBefore.Before(t0) || !c.NotAfter.Equal(t0.Add(Validity)) || !ca.NotAfter.Equal(c.NotAfter) {
		t.Errorf("validity %v to %v", c.NotBefore, c.NotAfter)
	}
	if c.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		t.Errorf("signature %v", c.SignatureAlgorithm)
	}
	if _, err := Parse(ca.CertPEM, ca.KeyPEM); err != nil {
		t.Error(err)
	}
	kb, _ := pem.Decode(ca.KeyPEM)
	if kb.Type != "PRIVATE KEY" {
		t.Errorf("key block %q: iron-proxy reads PKCS #8", kb.Type)
	}
}

// A leaf signed the way iron-proxy signs one (P-256 key, the domain as the
// only name, server auth, signed with the CA key) verifies against the CA, for
// that name only, and not as a CA.
func TestALeafSignedLikeIronProxyVerifies(t *testing.T) {
	ca, _ := Generate(t0)
	cb, _ := pem.Decode(ca.CertPEM)
	caCert, _ := x509.ParseCertificate(cb.Bytes)
	kb, _ := pem.Decode(ca.KeyPEM)
	k, _ := x509.ParsePKCS8PrivateKey(kb.Bytes)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: "api.example.com"},
		DNSNames:     []string{"api.example.com"},
		NotBefore:    t0.Add(-time.Minute),
		NotAfter:     t0.Add(72 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &leafKey.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	opts := x509.VerifyOptions{Roots: pool, DNSName: "api.example.com", CurrentTime: t0.Add(time.Hour), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if _, err := leaf.Verify(opts); err != nil {
		t.Errorf("leaf did not verify: %v", err)
	}
	opts.DNSName = "other.example.com"
	if _, err := leaf.Verify(opts); err == nil {
		t.Error("leaf verified for another name")
	}
	opts.DNSName, opts.CurrentTime = "api.example.com", t0.Add(100*time.Hour)
	if _, err := leaf.Verify(opts); err == nil {
		t.Error("expired leaf verified")
	}
	// The CA's path length is 0, so a certificate below a leaf CA is refused.
	subKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	subTmpl := &x509.Certificate{SerialNumber: big.NewInt(8), Subject: pkix.Name{CommonName: "sub"}, NotBefore: t0.Add(-time.Minute), NotAfter: t0.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	subDER, err := x509.CreateCertificate(rand.Reader, subTmpl, caCert, &subKey.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := x509.ParseCertificate(subDER)
	endKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	endTmpl := &x509.Certificate{SerialNumber: big.NewInt(9), DNSNames: []string{"x.example.com"}, NotBefore: t0.Add(-time.Minute), NotAfter: t0.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	endDER, _ := x509.CreateCertificate(rand.Reader, endTmpl, sub, &endKey.PublicKey, subKey)
	end, _ := x509.ParseCertificate(endDER)
	inter := x509.NewCertPool()
	inter.AddCert(sub)
	if _, err := end.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter, DNSName: "x.example.com", CurrentTime: t0.Add(time.Minute), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Error("a certificate below a sub CA verified, so the path length is not 0")
	}
}

func TestEnsureMakesFilesWithTheRightModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sidecar", "ca")
	ca, err := Ensure(dir, func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	if !ca.Created {
		t.Error("Created is false for a new CA")
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, KeyFile): 0o600, filepath.Join(dir, CertFile): 0o644} {
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s has mode %v, want %v", path, fi.Mode().Perm(), want)
			}
		}
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
	// The file on disk is what Ensure returned.
	onDisk, _ := os.ReadFile(filepath.Join(dir, CertFile))
	if string(onDisk) != string(ca.CertPEM) {
		t.Error("certificate on disk differs")
	}
	ca.Wipe()
	for _, b := range ca.KeyPEM {
		if b != 0 {
			t.Fatal("Wipe left key bytes")
		}
	}
}

func TestEnsureKeepsTheCAUntilThirtyDaysBeforeExpiry(t *testing.T) {
	dir := t.TempDir()
	clock := t0
	now := func() time.Time { return clock }
	first, err := Ensure(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	cert1, _ := os.ReadFile(filepath.Join(dir, CertFile))

	// Well inside the lifetime, and one hour before the renewal point.
	for _, at := range []time.Time{t0.Add(time.Hour), first.NotAfter.Add(-RenewBefore - time.Hour)} {
		clock = at
		again, err := Ensure(dir, now)
		if err != nil {
			t.Fatal(err)
		}
		if again.Created {
			t.Errorf("a new CA was made at %v, before the renewal point", at)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, CertFile)); string(got) != string(cert1) {
			t.Errorf("the certificate changed at %v", at)
		}
	}

	// One hour after the renewal point.
	clock = first.NotAfter.Add(-RenewBefore + time.Hour)
	renewed, err := Ensure(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if !renewed.Created {
		t.Fatal("no new CA 29 days before expiry")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, CertFile)); string(got) == string(cert1) {
		t.Error("the certificate on disk is the old one")
	}
	if !renewed.NotAfter.After(first.NotAfter) {
		t.Error("the new CA does not last longer")
	}
	// An expired CA is replaced as well.
	clock = renewed.NotAfter.Add(time.Hour)
	if again, err := Ensure(dir, now); err != nil || !again.Created {
		t.Errorf("expired CA kept: %v %v", again, err)
	}
}

func TestEnsureMakesANewCAWhenTheFilesAreBad(t *testing.T) {
	now := func() time.Time { return t0 }
	cases := map[string]func(t *testing.T, dir string){
		"key missing":  func(t *testing.T, dir string) { _ = os.Remove(filepath.Join(dir, KeyFile)) },
		"cert missing": func(t *testing.T, dir string) { _ = os.Remove(filepath.Join(dir, CertFile)) },
		"cert garbage": func(t *testing.T, dir string) { _ = os.WriteFile(filepath.Join(dir, CertFile), []byte("no"), 0o644) },
		"key garbage":  func(t *testing.T, dir string) { _ = os.WriteFile(filepath.Join(dir, KeyFile), []byte("no"), 0o600) },
		"key from another CA": func(t *testing.T, dir string) {
			other, _ := Generate(t0)
			_ = os.WriteFile(filepath.Join(dir, KeyFile), other.KeyPEM, 0o600)
		},
		"key is a link": func(t *testing.T, dir string) {
			p := filepath.Join(dir, KeyFile)
			data, _ := os.ReadFile(p)
			_ = os.Remove(p)
			real := filepath.Join(t.TempDir(), "real")
			_ = os.WriteFile(real, data, 0o600)
			if err := os.Symlink(real, p); err != nil {
				t.Skip(err)
			}
		},
	}
	if runtime.GOOS != "windows" {
		cases["key readable by others"] = func(t *testing.T, dir string) { _ = os.Chmod(filepath.Join(dir, KeyFile), 0o644) }
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := Ensure(dir, now); err != nil {
				t.Fatal(err)
			}
			damage(t, dir)
			ca, err := Ensure(dir, now)
			if err != nil {
				t.Fatal(err)
			}
			if !ca.Created {
				t.Error("the damaged CA was kept")
			}
			if _, err := Parse(ca.CertPEM, ca.KeyPEM); err != nil {
				t.Error(err)
			}
			onDisk, _ := os.ReadFile(filepath.Join(dir, KeyFile))
			if _, err := Parse(ca.CertPEM, onDisk); err != nil {
				t.Errorf("files on disk do not belong together: %v", err)
			}
			if fi, _ := os.Lstat(filepath.Join(dir, KeyFile)); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
				t.Errorf("key mode %v", fi.Mode().Perm())
			}
		})
	}
}

func TestCertEnvSetsNineVariablesAndTheUsersValueWins(t *testing.T) {
	vars, warns := CertEnv(nil)
	if len(vars) != 9 || len(warns) != 0 {
		t.Fatalf("got %d variables and %d warnings", len(vars), len(warns))
	}
	for _, n := range []string{"AWS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "PIP_CERT", "REQUESTS_CA_BUNDLE", "CARGO_HTTP_CAINFO", "npm_config_cafile"} {
		if vars[n] != "/etc/ssl/certs/ca-certificates.crt" {
			t.Errorf("%s = %q", n, vars[n])
		}
	}
	env := map[string]string{"SSL_CERT_FILE": "/my/bundle.pem", "OTHER": "x", "PIP_CERT": ""}
	vars, warns = CertEnv(env)
	if _, ok := vars["SSL_CERT_FILE"]; ok {
		t.Error("the user's SSL_CERT_FILE was overridden")
	}
	if _, ok := vars["PIP_CERT"]; ok {
		t.Error("the user's empty PIP_CERT was overridden")
	}
	if len(vars) != 7 || len(warns) != 2 {
		t.Errorf("got %d variables and %d warnings", len(vars), len(warns))
	}
	if !strings.Contains(warns[0], "PIP_CERT") || !strings.Contains(warns[1], "SSL_CERT_FILE") {
		t.Errorf("warnings: %v", warns)
	}
	if env["SSL_CERT_FILE"] != "/my/bundle.pem" || len(env) != 3 {
		t.Error("CertEnv changed its input")
	}
	// A warning never repeats the user's value.
	for _, w := range warns {
		if strings.Contains(w, "/my/bundle.pem") {
			t.Error("a warning repeats the value")
		}
	}
}
