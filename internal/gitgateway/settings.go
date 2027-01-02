package gitgateway

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/gitrules"
	"github.com/skwashd/ccodolo/internal/gitwire"
)

// Settings is a LoadRequest after it has been checked. It lives in memory only.
// Its errors never hold the token or a key.
type Settings struct {
	tokenHash [sha256.Size]byte
	signer    ssh.Signer // signs in to the forges
	signing   ssh.Signer // signs commits
	signPub   string
	hostKey   ssh.Signer // this session's key for the agent's connection
	hostPub   string
	rules     gitrules.Rules
	pins      map[string][]ssh.PublicKey // by lower case Address
	sign      bool
	email     string
	// lists are the bad site and repository lists, or nil. Only the repositories
	// in them are used here.
	lists *blocklist.Set
}

// NewSettings checks req and makes this session's host key.
func NewSettings(req *gitwire.LoadRequest) (*Settings, error) {
	if req.Version != gitwire.Version {
		return nil, fmt.Errorf("interface version %d is not supported: this gateway speaks version %d", req.Version, gitwire.Version)
	}
	if err := validToken(req.Token); err != nil {
		return nil, err
	}
	s := &Settings{
		tokenHash: sha256.Sum256([]byte(req.Token)),
		sign:      req.Sign,
		email:     req.Email,
	}
	var err error
	if s.signer, err = parsePrivateKey("private_key", req.PrivateKey); err != nil {
		return nil, err
	}
	s.signing = s.signer
	if req.SigningKey != "" {
		if s.signing, err = parsePrivateKey("signing_key", req.SigningKey); err != nil {
			return nil, err
		}
	}
	if s.sign {
		// Every commit is refused when the address is not one that can sit in
		// a git identity, so a launch with such a setting stops here.
		if req.Email == "" || strings.ContainsAny(req.Email, "\n\r\x00") || gitrules.EmailProblem(req.Email) != "" {
			return nil, errors.New("sign is on, so email must be an address that git writes as it is: no leading or trailing space, no , : ; < > \" \\ ' at its ends, and no < or > in it")
		}
		s.signPub = authorizedLine(s.signing.PublicKey())
	}
	pins, rules, err := checkHosts(req.Hosts)
	if err != nil {
		return nil, err
	}
	s.pins, s.rules = pins, rules

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, errors.New("could not make a host key")
	}
	if s.hostKey, err = ssh.NewSignerFromKey(priv); err != nil {
		return nil, errors.New("could not make a host key")
	}
	s.hostPub = authorizedLine(s.hostKey.PublicKey())
	return s, nil
}

func authorizedLine(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func validToken(t string) error {
	if len(t) < gitwire.MinTokenLength || len(t) > gitwire.MaxTokenLine/2 {
		return fmt.Errorf("the session token must be %d to %d characters", gitwire.MinTokenLength, gitwire.MaxTokenLine/2)
	}
	for i := 0; i < len(t); i++ {
		if t[i] <= 0x20 || t[i] >= 0x7f {
			return errors.New("the session token must be printable ASCII with no space")
		}
	}
	return nil
}

// parsePrivateKey never puts the key, or the library's error about it, in its
// own error: the library can quote what it was given.
func parsePrivateKey(field, pemText string) (ssh.Signer, error) {
	if pemText == "" {
		return nil, fmt.Errorf("%s is empty", field)
	}
	b := []byte(pemText)
	defer clear(b)
	signer, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s is not an OpenSSH or PEM private key without a passphrase", field)
	}
	return signer, nil
}

func validHostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if net.ParseIP(h) != nil {
		return true
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !alnum(c) && c != '.' && c != '-' {
			return false
		}
	}
	return h[0] != '.' && h[0] != '-'
}

func checkHosts(hosts []gitwire.Host) (map[string][]ssh.PublicKey, gitrules.Rules, error) {
	shippedKeys, err := ShippedHostKeys()
	if err != nil {
		return nil, nil, err
	}
	pins := make(map[string][]ssh.PublicKey)
	var rules gitrules.Rules
	for _, h := range hosts {
		if !validHostName(h.Host) {
			return nil, nil, errors.New("a host in the settings is not a plain host name or IP address")
		}
		if h.Port < 0 || h.Port > 65535 {
			return nil, nil, fmt.Errorf("host %s has a port out of range", h.Host)
		}
		gh := gitrules.Host{Name: h.Host, Port: h.Port, Push: h.Push, Fetch: h.Fetch, Public: h.Public}
		addr := strings.ToLower(gh.Address())
		if _, dup := pins[addr]; dup {
			return nil, nil, fmt.Errorf("host %s is listed twice", addr)
		}
		for _, list := range [][]string{h.Push, h.Fetch} {
			for _, e := range list {
				if why := gitrules.CheckRepository(e); why != "" {
					return nil, nil, fmt.Errorf("host %s has a repository that is not valid: %s", addr, why)
				}
			}
		}
		switch {
		case h.HostKey != "":
			pk, err := parseHostKey(h.HostKey)
			if err != nil {
				return nil, nil, fmt.Errorf("host %s host_key: %w", addr, err)
			}
			pins[addr] = []ssh.PublicKey{pk}
		case gitrules.KnownForge(addr):
			pins[addr] = shippedKeys[addr]
			if len(pins[addr]) == 0 {
				return nil, nil, fmt.Errorf("no host key ships for %s: set host_key", addr)
			}
		default:
			return nil, nil, fmt.Errorf("host %s has no host key: set host_key", addr)
		}
		rules = append(rules, gh)
	}
	return pins, rules, nil
}

// checkToken compares in constant time. Hashing first hides the length.
func (s *Settings) checkToken(t string) bool {
	h := sha256.Sum256([]byte(t))
	return subtle.ConstantTimeCompare(h[:], s.tokenHash[:]) == 1
}

// hostKeyCallback accepts only the pinned keys of one host.
func hostKeyCallback(pins []ssh.PublicKey, mismatch *bool) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		for _, p := range pins {
			if bytes.Equal(p.Marshal(), key.Marshal()) {
				return nil
			}
		}
		*mismatch = true
		return errors.New("the host key is not the pinned key")
	}
}
