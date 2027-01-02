package gitgateway

import (
	_ "embed"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

// knownHosts is the host keys of the forges that ship with ccodolo, one
// "host type base64" line each. The source of each is in the file.
//
//go:embed known_hosts.txt
var knownHosts string

var (
	shippedOnce sync.Once
	shipped     map[string][]ssh.PublicKey
	shippedErr  error
)

// ShippedHostKeys returns the pinned keys of each known forge, by lower case
// host name. The caller must not change the result.
func ShippedHostKeys() (map[string][]ssh.PublicKey, error) {
	shippedOnce.Do(func() {
		shipped = make(map[string][]ssh.PublicKey)
		for n, line := range strings.Split(knownHosts, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			host, key, ok := strings.Cut(line, " ")
			if !ok {
				shippedErr = fmt.Errorf("known_hosts.txt line %d: no key", n+1)
				return
			}
			pk, err := parseHostKey(key)
			if err != nil {
				shippedErr = fmt.Errorf("known_hosts.txt line %d: %w", n+1, err)
				return
			}
			host = strings.ToLower(host)
			shipped[host] = append(shipped[host], pk)
		}
	})
	return shipped, shippedErr
}

// parseHostKey reads "<type> <base64>" with an optional comment, as
// ssh-keyscan prints it. ParseAuthorizedKey would also take options in front
// of the type, which a host key never has.
func parseHostKey(s string) (ssh.PublicKey, error) {
	typ, _, ok := strings.Cut(strings.TrimSpace(s), " ")
	if !ok {
		return nil, fmt.Errorf("a host key looks like \"<type> <base64>\"")
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil {
		return nil, fmt.Errorf("a host key looks like \"<type> <base64>\"")
	}
	if pk.Type() != typ {
		return nil, fmt.Errorf("a host key starts with its type")
	}
	return pk, nil
}

// hostKeyAlgorithms names the signature algorithms for the pinned keys, so the
// forge offers one of them and not one that is not pinned.
func hostKeyAlgorithms(keys []ssh.PublicKey) []string {
	var algs []string
	add := func(a ...string) {
		for _, x := range a {
			found := false
			for _, y := range algs {
				found = found || x == y
			}
			if !found {
				algs = append(algs, x)
			}
		}
	}
	for _, k := range keys {
		switch k.Type() {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		default:
			add(k.Type())
		}
	}
	return algs
}
