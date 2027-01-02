package netpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SecretInput is one secret that the proxy sidecar is given, and what it needs
// to know about it. The values are the real ones: the set that is made from
// them lives only in the memory of the proxy sidecar. Name is the name of the
// variable, and is the only text of a secret that an error or a log line may
// carry.
type SecretInput struct {
	Name string
	// Value is the real value.
	Value []byte
	// Credential is true for a name in [network.credentials]. Its Placeholder is
	// what the agent holds, and Hosts are the only hosts that Placeholder may
	// go to, and those hosts are pinned to it. A secret that is not a credential
	// is a value that [secrets] fetched: the agent holds its Placeholder too, and
	// it may go to the hosts that the set was given with WithSwapPatterns, which
	// are not pinned. It has no Hosts of its own.
	Credential  bool
	Placeholder []byte
	Hosts       []string
}

// SecretSet is the secrets of a session, searched for in every request: the
// real value and the placeholder of each secret, each in all its forms (see
// secretForms). Every secret that the proxy holds has a placeholder, because the
// agent never has a real value. It holds real values in its tables, so it is built in the proxy sidecar from the
// load document, kept in memory, and never written, logged or put in the policy.
// It is safe for concurrent use, because nothing changes it after NewSecretSet.
//
// Its String, GoString and MarshalJSON give a count and nothing else, so a
// State that is printed or marshalled does not show a value.
type SecretSet struct {
	creds []credential
	// entries are what a pattern can be: the real value of a secret, or the
	// placeholder of one.
	entries []secretEntry
	auto    *automaton
	// owners maps a pattern id to the entries that have that form. Two entries
	// can have the same form only when they are the same bytes.
	owners    [][]int32
	plens     []int
	shortened []string
	// swap are the hosts that the placeholder of a secret that is not a
	// credential is swapped at, over TLS. They are fixed when the set is made,
	// like the hosts of a credential, and a reload does not change them.
	swap []Pattern
	// signing are the hosts that the proxy signs AWS requests for, fixed at load: see
	// SigningPatterns.
	signing []Pattern
	// slots limits how many bodies are unpacked at once.
	slots chan struct{}
}

type credential struct {
	name  string
	hosts []string
}

type secretKind uint8

const (
	// kindValue is the real value of a secret, a credential or not. The agent
	// never has one, so it is refused anywhere.
	kindValue secretKind = iota
	// kindPlaceholder is the placeholder of a credential: swapped at its own
	// hosts only, and those hosts are pinned.
	kindPlaceholder
	// kindHeldPlaceholder is the placeholder of a secret that [secrets] fetched and
	// that is not a credential: swapped at the hosts the user allowed, and
	// pinned nowhere.
	kindHeldPlaceholder
	// kindSigningID is the placeholder of AWS_ACCESS_KEY_ID when the proxy signs AWS
	// requests with the pair: it may be in the Authorization header of a request over TLS to
	// a host that is signed for, and nowhere else. See checkSecrets.
	kindSigningID
	// kindSigningSecret is the placeholder of AWS_SECRET_ACCESS_KEY. A correct client signs
	// with it and never sends it, so it is refused wherever it turns up.
	kindSigningSecret
)

type secretEntry struct {
	name string
	kind secretKind
	cred int // index in creds, or -1
	// raw is the text of a placeholder, for the header check. It is not secret: the
	// agent holds it. A value has none, and the tables hold its forms.
	raw []byte
}

// ErrSecretShort is returned by NewSecretSet for a secret whose value is shorter
// than MinSecretLen. A placeholder for it would be too short to tell from other
// text, and the agent must not be given the real value.
var ErrSecretShort = errors.New("the value is too short to be given a replacement")

// SetOption changes how NewSecretSet builds the set.
type SetOption func(*SecretSet)

// WithSwapPatterns gives the hosts at which the placeholder of a secret that is
// not a credential is swapped: see SwapPatterns. Without it, such a placeholder
// is swapped nowhere, and is refused wherever it turns up.
func WithSwapPatterns(p []Pattern) SetOption {
	return func(s *SecretSet) { s.swap = slices.Clone(p) }
}

// WithSigningPatterns gives the hosts at which the placeholder key ID of the AWS pair is accepted:
// see SigningPatterns. Without it the placeholder is refused everywhere.
func WithSigningPatterns(p []Pattern) SetOption {
	return func(s *SecretSet) { s.signing = slices.Clone(p) }
}

// NewSecretSet builds the set. Errors name a variable and never show a value.
// Every secret needs a placeholder, and a credential needs a host too. A
// placeholder may not be found inside its value or the other way round, or
// inside another secret's forms: a request that carries the placeholder must
// not be mistaken for one that carries the value. More than MaxSecrets secrets
// are refused, and the error names the ones that are over.
func NewSecretSet(in []SecretInput, opts ...SetOption) (*SecretSet, error) {
	s := &SecretSet{slots: make(chan struct{}, MaxUnpacking)}
	for _, o := range opts {
		o(s)
	}
	var patterns [][]byte
	index := map[string]int32{}
	addPatterns := func(entry int32, name string, value []byte) {
		w := windowOf(value)
		if len(w) < len(value) && !slices.Contains(s.shortened, name) {
			s.shortened = append(s.shortened, name)
		}
		for _, f := range secretForms(w) {
			id, ok := index[string(f)]
			if !ok {
				id = int32(len(patterns))
				index[string(f)] = id
				patterns = append(patterns, f)
				s.owners = append(s.owners, nil)
				s.plens = append(s.plens, len(f))
			}
			s.owners[id] = append(s.owners[id], entry)
		}
	}
	if len(in) > MaxSecrets {
		over := make([]string, 0, len(in)-MaxSecrets)
		for _, x := range in[MaxSecrets:] {
			over = append(over, x.Name)
		}
		return nil, fmt.Errorf("there are %d secrets, and the proxy can hold at most %d: %s would be over. Remove some from the [secrets] environment, or use --no-secrets", len(in), MaxSecrets, strings.Join(over, ", "))
	}
	names := map[string]bool{}
	for _, x := range in {
		if x.Name == "" {
			return nil, errors.New("a secret has no name")
		}
		if names[x.Name] {
			return nil, fmt.Errorf("the secret %s is given twice", x.Name)
		}
		names[x.Name] = true
		if len(x.Value) < MinSecretLen {
			return nil, fmt.Errorf("the value of %s: %w", x.Name, ErrSecretShort)
		}
		if len(x.Placeholder) < MinSecretLen {
			return nil, fmt.Errorf("the placeholder of %s is too short", x.Name)
		}
		if x.Credential && IsAWSSigningName(x.Name) {
			return nil, fmt.Errorf("the secret %s is marked as a credential, and the AWS names are signed with and are never credentials", x.Name)
		}
		if !x.Credential {
			phKind := kindHeldPlaceholder
			switch x.Name {
			case AWSAccessKeyIDName:
				phKind = kindSigningID
			case AWSSecretAccessKeyName:
				phKind = kindSigningSecret
			}
			s.entries = append(s.entries, secretEntry{name: x.Name, kind: kindValue, cred: -1})
			addPatterns(int32(len(s.entries)-1), x.Name, x.Value)
			s.entries = append(s.entries, secretEntry{name: x.Name, kind: phKind, cred: -1, raw: slices.Clone(x.Placeholder)})
			addPatterns(int32(len(s.entries)-1), x.Name, x.Placeholder)
			continue
		}
		if len(x.Hosts) == 0 {
			return nil, fmt.Errorf("the credential %s has no host", x.Name)
		}
		hosts := make([]string, 0, len(x.Hosts))
		for _, h := range x.Hosts {
			n, err := NormalizeHost(h)
			if err != nil || AddressLike(n) {
				return nil, fmt.Errorf("the credential %s has a host that is not a name", x.Name)
			}
			hosts = append(hosts, n)
		}
		slices.Sort(hosts)
		ci := len(s.creds)
		s.creds = append(s.creds, credential{name: x.Name, hosts: slices.Compact(hosts)})
		s.entries = append(s.entries, secretEntry{name: x.Name, kind: kindValue, cred: ci})
		addPatterns(int32(len(s.entries)-1), x.Name, x.Value)
		s.entries = append(s.entries, secretEntry{name: x.Name, kind: kindPlaceholder, cred: ci, raw: slices.Clone(x.Placeholder)})
		addPatterns(int32(len(s.entries)-1), x.Name, x.Placeholder)
	}
	// The proxy signs with the two AWS names together or not at all.
	if names[AWSAccessKeyIDName] != names[AWSSecretAccessKeyName] {
		missing := AWSSecretAccessKeyName
		if names[AWSSecretAccessKeyName] {
			missing = AWSAccessKeyIDName
		}
		return nil, fmt.Errorf("%s is held without %s: the proxy signs AWS requests with the two together", otherAWSName(missing), missing)
	}
	// A form that two entries share must mean the same thing for both. Two names
	// that hold the same token are fine, and so are two secrets that have the same
	// value. A placeholder is its own, and is never a value.
	for _, o := range s.owners {
		for _, e := range o[1:] {
			if s.entries[e].kind != s.entries[o[0]].kind || s.entries[e].kind != kindValue {
				return nil, fmt.Errorf("%s and %s share a form, so a request that has one cannot be told from a request that has the other. Remove one of them", s.entries[o[0]].name, s.entries[e].name)
			}
		}
	}
	if len(patterns) > 0 {
		s.auto = buildAutomaton(patterns)
		if n := s.TableBytes(); n > MaxTableBytes {
			return nil, fmt.Errorf("the secrets need a search table of %d MiB, and at most %d MiB is allowed", n>>20, MaxTableBytes>>20)
		}
	}
	return s, nil
}

// Len is the number of secrets in the set that are searched for.
func (s *SecretSet) Len() int {
	if s == nil {
		return 0
	}
	n := 0
	for _, e := range s.entries {
		if e.kind == kindValue {
			n++
		}
	}
	return n
}

// CredentialNames are the names of the credentials, in the order they were given.
func (s *SecretSet) CredentialNames() []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s.creds))
	for i, c := range s.creds {
		out[i] = c.name
	}
	return out
}

// String shows a count and nothing else.
func (s *SecretSet) String() string {
	return fmt.Sprintf("SecretSet(%d secrets)", s.Len())
}

// GoString is the same, so %#v does not print the tables.
func (s *SecretSet) GoString() string { return s.String() }

// MarshalJSON gives a count and nothing else, so a State is safe to marshal.
func (s *SecretSet) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Secrets int `json:"secrets"`
	}{s.Len()})
}

// hostIndex returns the credentials whose hosts include host.
func (s *SecretSet) credentialsFor(host string) []int {
	if s == nil {
		return nil
	}
	var out []int
	for i, c := range s.creds {
		if _, ok := slices.BinarySearch(c.hosts, host); ok {
			out = append(out, i)
		}
	}
	return out
}

// Match is a place in a text where a secret was found.
type Match struct {
	Name       string
	Start, End int
}

// Find returns every place in b where a secret occurs in any form, with the
// name of its variable, in the order of their ends. It is the search that the
// decision uses, and a log or a redaction can use it to take a value out of
// text before the text is written. It reads b, repeats nothing of it, and
// finds nothing in a text that has a form cut by an encoding it does not know.
func (s *SecretSet) Find(b []byte) []Match {
	if s == nil || s.auto == nil {
		return nil
	}
	var out []Match
	s.auto.scan(b, func(id int32, end int) {
		for _, e := range s.owners[id] {
			out = append(out, Match{Name: s.entries[e].name, Start: end - s.plens[id], End: end})
		}
	})
	return out
}

// Redact returns b with each occurrence of a secret, in any form, replaced by
// "[redacted NAME]", where NAME is the variable. It is for text that is about
// to be written, such as a log line. It never returns the secret, and returns b
// itself when there is nothing to take out.
func (s *SecretSet) Redact(b []byte) []byte {
	if s == nil || s.auto == nil {
		return b
	}
	spans := s.Find(b)
	if len(spans) == 0 {
		return b
	}
	slices.SortFunc(spans, func(a, c Match) int {
		if a.Start != c.Start {
			return a.Start - c.Start
		}
		return c.End - a.End
	})
	var sb strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.End <= pos {
			continue
		}
		start := max(sp.Start, pos)
		sb.Write(b[pos:start])
		sb.WriteString("[redacted " + sp.Name + "]")
		pos = sp.End
	}
	sb.Write(b[pos:])
	return []byte(sb.String())
}

// TableBytes is the size of the search table, for tests and for the launch to
// report. It is nodes times byte classes times four.
func (s *SecretSet) TableBytes() int {
	if s == nil || s.auto == nil {
		return 0
	}
	return len(s.auto.next) * 4
}

// The limits of the search. A value is searched for by a window of its bytes
// when it is longer than WindowBytes, at most MaxSecrets values are searched
// for, and the table has a size limit. Without them the table grew by about 23
// pattern bytes, and a full row, for each byte of a value: 50 KB of values (a few
// PEM keys) needed hundreds of megabytes and killed the proxy during load.
const (
	// WindowBytes is how much of a long value is searched for. Every form of a value
	// contains the same form of any window of it, because each form is made a
	// byte at a time (escapes, hex) or, for base64, is made at all three alignments
	// with the characters at the edges that depend on neighbours cut off. So a
	// request that carries the whole value, in any form, carries the window's form
	// and is found. A request that carries only the window is found too: that is a
	// leak of a part of the value, and is as unwanted. The window is from the middle,
	// because the start and the end of a key file are the same in every key.
	WindowBytes = 64
	// MaxSecrets is how many secrets one session holds. Each is searched for twice,
	// as its value and as its placeholder, and neither can be left out: a secret that
	// is not searched for is one that the agent could send anywhere, or one whose
	// placeholder is refused nowhere. So more than this stops the launch, and names
	// the ones over. The table that 64 secrets of the longest value need is a
	// small part of MaxTableBytes: see TestSecretSetOfTheMostSecretsFits.
	MaxSecrets = 64
	// MaxTableBytes is the size limit of the table.
	MaxTableBytes = 96 << 20
)

// windowOf returns the part of v that is searched for.
func windowOf(v []byte) []byte {
	if len(v) <= WindowBytes {
		return v
	}
	start := (len(v) - WindowBytes) / 2
	return v[start : start+WindowBytes]
}

// Shortened are the names of the values that are longer than WindowBytes, so a
// window of them is searched for and not the whole.
func (s *SecretSet) Shortened() []string {
	if s == nil {
		return nil
	}
	return slices.Clone(s.shortened)
}
