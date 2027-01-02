package gitkey

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/secrets"
)

const (
	// maxKeyBytes is the biggest key file ccodolo reads. A real private key is
	// a few kilobytes. Anything near a megabyte is some other file.
	maxKeyBytes = 1 << 20

	// passphraseTries is how many times a passphrase is asked for.
	passphraseTries = 3

	opPrefix = "op://"
)

// ErrNoTerminal is what a Prompt returns when there is no terminal to ask on.
// Load turns it into a message that says what to do.
var ErrNoTerminal = errors.New("no terminal to ask for a passphrase on")

// Prompt asks the person for a key's passphrase, without echo. It is called at
// most three times for one key, and only when the key needs a passphrase. A nil
// Prompt is the same as one that returns ErrNoTerminal. The caller owns the
// returned bytes in the sense that Load clears them after use.
type Prompt func() ([]byte, error)

// Load reads the private key that ref names and returns it in memory.
//
// ref is what [git] key or signing_key holds: an "op://..." reference to
// 1Password, or a path on the host that is absolute or starts with "~".
//
// An op:// reference needs the ccodolo-1password build. A default build returns
// the same "install the ccodolo-1password build" error that [secrets] gives,
// so a caller can check early with CheckBuild.
//
// A key with a passphrase is decrypted in memory with the passphrase that
// prompt returns, after three tries at most. The Key holds the key without it.
//
// Errors name ref and the problem, and say what to do. They never hold the key,
// the file's content or a parser's message, because parsers sometimes quote
// their input.
func Load(ctx context.Context, ref string, prompt Prompt) (*Key, error) {
	return defaultLoader.load(ctx, ref, prompt)
}

// CheckBuild reports early whether this build of ccodolo can read ref at all.
// Only an op:// reference can fail it, in a build without 1Password support. It
// reads nothing and starts nothing.
func CheckBuild(ref string) error {
	if !strings.HasPrefix(ref, opPrefix) {
		return nil
	}
	if _, err := secrets.Lookup(onePasswordProvider); err != nil {
		return fmt.Errorf("[git] key %s: %w", ref, err)
	}
	return nil
}

const onePasswordProvider = "1password"

// loader holds what a test replaces.
type loader struct {
	checkBuild    func(ref string) error
	resolveSecret func(ctx context.Context, provider, ref string) (string, error)
	userHomeDir   func() (string, error)
}

var defaultLoader = loader{
	checkBuild:    CheckBuild,
	resolveSecret: secrets.ResolveSecret,
	userHomeDir:   os.UserHomeDir,
}

func (l loader) load(ctx context.Context, ref string, prompt Prompt) (*Key, error) {
	if strings.TrimSpace(ref) == "" {
		return nil, errors.New("the git key is empty: set key to an op:// reference or the path of a private key file")
	}
	var data []byte
	var err error
	if strings.HasPrefix(ref, opPrefix) {
		data, err = l.readOnePassword(ctx, ref)
	} else {
		data, err = l.readFile(ref)
	}
	if err != nil {
		return nil, err
	}
	defer zero(data)
	return parse(ref, data, prompt)
}

func (l loader) readOnePassword(ctx context.Context, ref string) ([]byte, error) {
	if err := l.checkBuild(ref); err != nil {
		return nil, err
	}
	value, err := l.resolveSecret(ctx, onePasswordProvider, ref)
	if err != nil {
		return nil, fmt.Errorf("reading %s from 1Password: %w", ref, err)
	}
	if value == "" {
		return nil, fmt.Errorf("%s is empty in 1Password: point key at the private key field of an SSH Key item", ref)
	}
	// The SDK gives a string, which cannot be cleared. This copy can.
	return []byte(value), nil
}

func (l loader) readFile(ref string) ([]byte, error) {
	if strings.HasSuffix(strings.ToLower(ref), ".pub") {
		return nil, fmt.Errorf("%s is a public key: drop the .pub ending to name the private key file", ref)
	}
	path, err := l.expand(ref)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("the key file %s does not exist: check key in [git]", ref)
		case errors.Is(err, fs.ErrPermission):
			return nil, fmt.Errorf("ccodolo cannot read the key file %s: check who owns it and who may read it", ref)
		}
		return nil, fmt.Errorf("the key file %s cannot be opened: check key in [git]", ref)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("the key file %s cannot be read: check key in [git]", ref)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory: key must name the private key file", ref)
	}
	if info.Size() > maxKeyBytes {
		return nil, fmt.Errorf("%s is bigger than %d KB, so it is not an SSH private key: check key in [git]", ref, maxKeyBytes/1024)
	}
	// The limit applies again here in case the file grew after Stat, or Stat
	// said nothing useful about a special file.
	data, err := io.ReadAll(io.LimitReader(f, maxKeyBytes+1))
	if err != nil {
		zero(data)
		return nil, fmt.Errorf("the key file %s cannot be read: check key in [git]", ref)
	}
	if len(data) > maxKeyBytes {
		zero(data)
		return nil, fmt.Errorf("%s is bigger than %d KB, so it is not an SSH private key: check key in [git]", ref, maxKeyBytes/1024)
	}
	return data, nil
}

// expand turns "~" and "~/..." into a path under the home directory. Other
// forms stay as they are. "~user" is not supported: config validation only
// allows "~" and "~/", and an absolute path does not need it.
func (l loader) expand(ref string) (string, error) {
	if ref != "~" && !strings.HasPrefix(ref, "~/") && !strings.HasPrefix(ref, `~\`) {
		return ref, nil
	}
	home, err := l.userHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("cannot find your home directory to read %s: use an absolute path in key", ref)
	}
	return filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(ref[1:], `\`, "/"))), nil
}

// parse turns file or 1Password content into a Key. It never puts data, or
// anything a parser says about it, in an error.
func parse(ref string, data []byte, prompt Prompt) (*Key, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, notAKey(ref, data)
	}
	defer clear(block.Bytes)

	switch block.Type {
	case "PUBLIC KEY", "RSA PUBLIC KEY":
		return nil, fmt.Errorf("%s holds a public key: key needs the private key", ref)
	case "ENCRYPTED PRIVATE KEY":
		return nil, fmt.Errorf("%s is an encrypted PKCS#8 key, which ccodolo cannot read: remove the passphrase with 'ssh-keygen -p -f <file>', or use an OpenSSH format key", ref)
	case "OPENSSH PRIVATE KEY":
		if t := openSSHKeyType(block.Bytes); strings.HasPrefix(t, "sk-") {
			return nil, hardwareKey(ref, t)
		}
	case "RSA PRIVATE KEY", "EC PRIVATE KEY", "PRIVATE KEY":
	default:
		return nil, fmt.Errorf("%s holds a %s block, not a private key ccodolo can read: use an OpenSSH, PKCS#1, SEC1 or PKCS#8 private key", ref, strings.ToLower(sanitizeLabel(block.Type, 32)))
	}

	raw, err := ssh.ParseRawPrivateKey(data)
	if err != nil {
		var missing *ssh.PassphraseMissingError
		if !errors.As(err, &missing) {
			return nil, unreadable(ref)
		}
		raw, err = withPassphrase(ref, data, prompt)
		if err != nil {
			return nil, err
		}
	}
	return finish(ref, raw)
}

// withPassphrase asks for a passphrase until the key opens or the tries run
// out. A wrong passphrase and a damaged key give the same answer from the
// parser, so after the last try the error mentions both.
func withPassphrase(ref string, data []byte, prompt Prompt) (any, error) {
	if prompt == nil {
		return nil, noTerminal(ref)
	}
	for try := 1; try <= passphraseTries; try++ {
		pass, err := prompt()
		if err != nil {
			zero(pass)
			if errors.Is(err, ErrNoTerminal) {
				return nil, noTerminal(ref)
			}
			return nil, fmt.Errorf("could not read the passphrase for %s: %w", ref, err)
		}
		raw, err := ssh.ParseRawPrivateKeyWithPassphrase(data, pass)
		zero(pass)
		if err == nil {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("the passphrase for %s was not accepted after %d tries: check it, or that the key file is not damaged", ref, passphraseTries)
}

// finish checks the key's type and builds the Key.
func finish(ref string, raw any) (*Key, error) {
	// Hold the key as a value. The parser gives ed25519 as a pointer.
	if p, ok := raw.(*ed25519.PrivateKey); ok {
		raw = *p
	}
	defer func() {
		if k, ok := raw.(ed25519.PrivateKey); ok {
			zero(k)
		}
	}()

	signer, ok := raw.(crypto.Signer)
	if !ok {
		return nil, unsupportedType(ref)
	}
	pub, err := ssh.NewPublicKey(signer.Public())
	if err != nil {
		return nil, unsupportedType(ref)
	}
	block, err := ssh.MarshalPrivateKey(raw, "")
	if err != nil {
		return nil, unsupportedType(ref)
	}
	return newKey(block, pub), nil
}

func unsupportedType(ref string) error {
	return fmt.Errorf("%s is a kind of key ccodolo cannot use: use an Ed25519, ECDSA or RSA key", ref)
}

func unreadable(ref string) error {
	return fmt.Errorf("%s looks like a private key but could not be read: the file may be damaged, or in a format ccodolo does not support. Use an OpenSSH, PKCS#1, SEC1 or PKCS#8 key", ref)
}

func noTerminal(ref string) error {
	return fmt.Errorf("%s has a passphrase and there is no terminal to ask for it: run ccodolo from a terminal, or use a key without a passphrase", ref)
}

func hardwareKey(ref, keyType string) error {
	return fmt.Errorf("%s is a hardware backed %s key. The private half cannot leave the device, so ccodolo cannot use it, and a key in the Secure Enclave is the same. Use a software key", ref, keyType)
}

// notAKey says what a file with no PEM block probably is.
func notAKey(ref string, data []byte) error {
	text := strings.TrimSpace(string(firstLine(data)))
	switch {
	case isPublicKeyLine(text):
		return fmt.Errorf("%s holds a public key: key needs the private key", ref)
	case strings.HasPrefix(text, "PuTTY-User-Key-File"):
		return fmt.Errorf("%s is a PuTTY key: export it in OpenSSH format first (PuTTYgen, Conversions, Export OpenSSH key)", ref)
	}
	return fmt.Errorf("%s is not a private key file: key must name a file that starts with -----BEGIN ... PRIVATE KEY-----", ref)
}

func firstLine(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	}
	if len(b) > 64 {
		b = b[:64]
	}
	return b
}

// isPublicKeyLine is true for an authorized_keys line. It looks at the first
// word only, and nothing from the line is ever put in a message.
func isPublicKeyLine(line string) bool {
	word, _, _ := strings.Cut(line, " ")
	return strings.HasPrefix(word, "ssh-") || strings.HasPrefix(word, "ecdsa-sha2-") ||
		strings.HasPrefix(word, "sk-ssh-") || strings.HasPrefix(word, "sk-ecdsa-")
}

// sanitizeLabel keeps a PEM label short and printable before it is shown. A
// label comes from the file, so it is not trusted.
func sanitizeLabel(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= max {
			break
		}
		if r >= ' ' && r < 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// openSSHKeyType reads the key type from the public half of an OpenSSH private
// key, which is not encrypted even when the private half is. It returns "" for
// anything it cannot read. The parser in x/crypto cannot read an sk- key, so
// this finds one first and names it.
func openSSHKeyType(der []byte) string {
	const magic = "openssh-key-v1\x00"
	if !bytes.HasPrefix(der, []byte(magic)) {
		return ""
	}
	rest := der[len(magic):]
	// ciphername, kdfname, kdfoptions, then the number of keys, then the first public key.
	for range 3 {
		if _, rest = nextString(rest); rest == nil {
			return ""
		}
	}
	if len(rest) < 4 {
		return ""
	}
	rest = rest[4:]
	blob, rest := nextString(rest)
	if rest == nil {
		return ""
	}
	// The first string of a public key blob is its type.
	name, rest := nextString(blob)
	if rest == nil || len(name) > 64 {
		return ""
	}
	return sanitizeLabel(string(name), 64)
}

// nextString reads one SSH string. It returns a nil rest for a short buffer.
func nextString(b []byte) (s, rest []byte) {
	if len(b) < 4 {
		return nil, nil
	}
	n := binary.BigEndian.Uint32(b)
	if uint64(n) > uint64(len(b)-4) {
		return nil, nil
	}
	return b[4 : 4+n], b[4+n:]
}
