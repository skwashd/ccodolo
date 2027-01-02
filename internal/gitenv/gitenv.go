// Package gitenv builds the git settings that ccodolo gives the agent's
// container through GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n and GIT_CONFIG_VALUE_n.
//
// There is one list for a launch. The entries that cover a repository file
// (Kiro and Antigravity) and the entries for the git identity and for signing
// come from different places, and two separate counts would make git read one
// set and drop the other without an error. Env takes both, and the
// [environment] count they continue, and returns one consistent set.
//
// The entries override .git/config: git reads the environment last, as the
// "command" scope. That matters for gpg.ssh.program, because a repository
// set up for 1Password can name a program that is not in the container.
package gitenv

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Entry is one git setting: a key such as "user.email" and its value.
type Entry [2]string

// CountVar is the variable that holds the number of entries.
const CountVar = "GIT_CONFIG_COUNT"

// Prefix starts every variable this package sets.
const Prefix = "GIT_CONFIG_"

// SignProgram is where the image keeps the signing program: the helper
// ccodolo-agent, linked under this name. Git calls it as gpg.ssh.program.
const SignProgram = "/usr/local/bin/ccodolo-ssh-sign"

// Settings are the identity and signing settings of one launch.
type Settings struct {
	// Name and Email become user.name and user.email. The gateway signs only
	// for Email.
	Name, Email string
	// Sign says whether commits and tags are signed. With false, only the
	// identity is set.
	Sign bool
	// PublicKey is the public key that signs, as an authorized_keys line. It
	// comes from the gateway's reply, and is only needed when Sign is true.
	PublicKey string
	// Program is gpg.ssh.program. Empty means SignProgram. Only tests set it.
	Program string
}

// Entries returns the settings as git entries.
func (s Settings) Entries() ([]Entry, error) {
	for _, v := range []string{s.Name, s.Email, s.PublicKey, s.Program} {
		if strings.ContainsAny(v, "\x00\n\r") {
			return nil, errors.New("a git setting holds a newline or NUL byte")
		}
	}
	out := []Entry{{"user.name", s.Name}, {"user.email", s.Email}}
	if !s.Sign {
		return out, nil
	}
	if !strings.HasPrefix(s.PublicKey, "ssh-") && !strings.HasPrefix(s.PublicKey, "ecdsa-") {
		return nil, errors.New("signing is on, but there is no public key to sign with")
	}
	program := s.Program
	if program == "" {
		program = SignProgram
	}
	return append(out,
		Entry{"gpg.format", "ssh"},
		Entry{"gpg.ssh.program", program},
		// key:: is git's form for a public key in the setting itself, so no
		// key file is needed.
		Entry{"user.signingkey", "key::" + s.PublicKey},
		Entry{"commit.gpgsign", "true"},
		Entry{"tag.gpgsign", "true"},
	), nil
}

// Env returns the variables to add to the container's environment. environment
// is the [environment] table: when it sets GIT_CONFIG_COUNT, the entries here
// continue from that count, and the user's own entries are not in the result.
// covered are the entries that cover a repository file, and s the identity
// and signing settings, which may be nil. With neither there is nothing to
// add and the result is nil.
func Env(environment map[string]string, covered []Entry, s *Settings) (map[string]string, error) {
	entries := append([]Entry(nil), covered...)
	if s != nil {
		more, err := s.Entries()
		if err != nil {
			return nil, err
		}
		entries = append(entries, more...)
	}
	if len(entries) == 0 {
		return nil, nil
	}
	n := 0
	if v, ok := environment[CountVar]; ok {
		var err error
		n, err = strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("[environment] %s must be a non-negative integer: ccodolo adds git config entries after it", CountVar)
		}
	}
	env := make(map[string]string, 2*len(entries)+1)
	for _, e := range entries {
		env[Prefix+"KEY_"+strconv.Itoa(n)] = e[0]
		env[Prefix+"VALUE_"+strconv.Itoa(n)] = e[1]
		n++
	}
	env[CountVar] = strconv.Itoa(n)
	return env, nil
}

// IsOurs reports whether name is a variable that Env sets.
func IsOurs(name string) bool { return strings.HasPrefix(name, Prefix) }
