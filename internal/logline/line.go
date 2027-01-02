// Package logline is the one format of the log that the sidecars write and
// that `ccodolo net log`, `ccodolo net status` and the dashboard read. It
// imports nothing heavy, so both sidecars can use it.
//
// The text in a line comes from the agent: a host, a path, a method. It is
// redacted and cleaned of control characters before it is written, and it is
// cleaned again when it is read, because the file is read in a terminal.
package logline

import (
	"encoding/json"
	"strings"
	"time"
)

// The actions of a request line.
const (
	ActionHTTP     = "http"
	ActionTCP      = "tcp"
	ActionGitFetch = "git-fetch"
	ActionGitPush  = "git-push"
	ActionSign     = "sign"
)

// The decisions.
const (
	DecisionAllowed = "allowed"
	DecisionRefused = "refused"
)

// How much of a request was read: all of it, the start of it (a body that may
// have been cut), or none (a raw connection, which is not inspected).
const (
	InspectedFull = "full"
	InspectedPart = "part"
	InspectedNone = "none"
)

// The kinds of line. A request line has KindDecision. The others are about the
// sidecar itself.
const (
	KindDecision      = "decision"
	KindTCP           = "tcp"
	KindUpstreamError = "upstream_error"
	KindProxy         = "proxy"
	KindIronProxy     = "iron-proxy"
	// KindFull is the one line that says the file reached its size limit.
	KindFull = "log_full"
	// KindBudget is what the budget has counted for one registered domain (Host),
	// or for all of them (Msg "total"), so far: Counted bytes in Requests
	// requests, of which Refused were refused. It holds numbers and a domain, and
	// no text of a request. Each line is the whole count and not a step, so the
	// last line of a domain is its total.
	KindBudget = "budget"
)

// CodeSecretLeak is the reason code of a likely leak. It is netpolicy's
// secret_leak, written here so this package does not import netpolicy.
const CodeSecretLeak = "secret_leak"

// Line is one line of the log. Every field is omitted when it is empty. No
// field holds a body, a header value, a query value or a secret.
type Line struct {
	Time    string `json:"time"`
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
	// Policy is the digest of the policy that was loaded when the line was
	// written: the same digest that `net status` compares.
	Policy    string `json:"policy,omitempty"`
	Inspected string `json:"inspected,omitempty"`
	Action    string `json:"action,omitempty"`
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port,omitempty"`
	Method    string `json:"method,omitempty"`
	// Path has every query value dropped, and is empty for a host that is not
	// in allow. See RedactPath.
	Path     string `json:"path,omitempty"`
	Decision string `json:"decision,omitempty"`
	// Code is a reason code of netpolicy (not_allowed, secret_leak...). Reason
	// is a fixed phrase, which the git gateway uses.
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
	// BytesSent is what the agent sent. BytesReceived is what came back.
	BytesSent     int64 `json:"bytes_sent,omitempty"`
	BytesReceived int64 `json:"bytes_received,omitempty"`
	// Counted, Requests and Rejected are the numbers of a KindBudget line.
	Counted  int `json:"counted,omitempty"`
	Requests int `json:"requests,omitempty"`
	Rejected int `json:"rejected,omitempty"`
	// Count and Repeat: a line with Repeat set stands for Count more refusals,
	// like the one before it, in the minute after it.
	Count  int  `json:"count,omitempty"`
	Repeat bool `json:"repeat,omitempty"`

	Rule string `json:"rule,omitempty"`
	// BodyUnreadable is true when the body was whole but in a coding the search
	// could not read. It is written together with Inspected "part".
	BodyUnreadable bool    `json:"body_unreadable,omitempty"`
	Secret         string  `json:"secret,omitempty"`
	MS             float64 `json:"ms,omitempty"`
	Entry          int     `json:"entry,omitempty"`

	// Lists is the version of the bad site and repository lists, on a refusal that a
	// list made. The proxy and the git gateway write the same version for the same copy.
	Lists string `json:"lists,omitempty"`

	// Fields of a request that went to the judge (unknown = "judge"), and only of one that did:
	// Judged is true when the judge was asked over the network, and false for an answer from
	// its memory. JudgeScore is the number it gave, and is left out when it is 0 or there was
	// none. JudgeMS is how long the question took. HasQuery and HasBody say whether the
	// request had a query and a body, and URLMAC is a keyed hash of the whole URL, cut to 8
	// bytes: the key is made for the session and never written, so a line says only that two
	// requests of one session had the same URL. None of them holds a part of the request.
	Judged     bool    `json:"judged,omitempty"`
	JudgeScore float64 `json:"judge_score,omitempty"`
	JudgeMS    float64 `json:"judge_ms,omitempty"`
	HasQuery   bool    `json:"has_query,omitempty"`
	HasBody    bool    `json:"has_body,omitempty"`
	URLMAC     string  `json:"url_mac,omitempty"`

	// Fields of the git gateway.
	Repository    string `json:"repository,omitempty"`
	Key           string `json:"key,omitempty"`
	SignKind      string `json:"sign_kind,omitempty"`
	PayloadSHA256 string `json:"payload_sha256,omitempty"`
	Subject       string `json:"subject,omitempty"`

	// Fields of a line about a sidecar.
	Msg    string `json:"msg,omitempty"`
	Level  string `json:"level,omitempty"`
	Error  string `json:"error,omitempty"`
	Status int    `json:"status,omitempty"`
}

// Refused reports whether the line is a refusal.
func (l Line) Refused() bool { return l.Decision == DecisionRefused }

// Leak reports whether the line is a likely leak of a secret.
func (l Line) Leak() bool { return l.Code == CodeSecretLeak }

// Times returns how many requests the line stands for.
func (l Line) Times() int {
	if l.Count > 1 || (l.Count == 1 && l.Repeat) {
		return l.Count
	}
	return 1
}

// Parsed is the time of the line, or the zero time.
func (l Line) Parsed() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, l.Time)
	return t
}

// MaxLineBytes is the longest line that a reader takes. The writer's lines are
// far shorter: every field is cut.
const MaxLineBytes = 16 << 10

// Field limits, in bytes.
const (
	maxHost = 253 + 6
	maxWord = 64
	maxPath = 200
	maxText = 300
)

// Sanitize cleans every text field in place: control characters and terminal
// escape sequences are removed and each field is cut. The writer calls it
// before a line is written and a reader calls it on every line it reads, so a
// file that someone else wrote is cleaned too.
func (l *Line) Sanitize() {
	c := func(s *string, n int) { *s = Clean(*s, n) }
	c(&l.Time, maxWord)
	c(&l.Kind, maxWord)
	c(&l.Session, maxWord)
	c(&l.Policy, maxWord)
	c(&l.Inspected, maxWord)
	c(&l.Action, maxWord)
	c(&l.Host, maxHost)
	c(&l.Method, maxWord)
	c(&l.Path, maxPath)
	c(&l.Decision, maxWord)
	c(&l.Code, maxWord)
	c(&l.Reason, maxText)
	c(&l.Rule, maxText)
	c(&l.Secret, maxWord)
	c(&l.Lists, maxWord)
	c(&l.URLMAC, maxWord)
	c(&l.Repository, maxText)
	c(&l.Key, maxWord)
	c(&l.SignKind, maxWord)
	c(&l.PayloadSHA256, maxWord)
	c(&l.Subject, maxText)
	c(&l.Msg, maxText)
	c(&l.Level, maxWord)
	c(&l.Error, maxText)
}

// redactFields runs f over every text field that can hold something the agent
// wrote.
func (l *Line) redactFields(f func(string) string) {
	for _, s := range []*string{&l.Host, &l.Method, &l.Path, &l.Reason, &l.Rule, &l.Repository, &l.Subject, &l.Msg, &l.Error, &l.Action, &l.Code} {
		*s = f(*s)
	}
}

// Parse reads one line of a log. A line that is not JSON of this form, or is
// too long, is not a Line, and ok is false. The result is sanitized.
func Parse(b []byte) (l Line, ok bool) {
	if len(b) == 0 || len(b) > MaxLineBytes {
		return Line{}, false
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return Line{}, false
	}
	l.Sanitize()
	return l, true
}

// Clean removes terminal escape sequences and control characters from s, and
// cuts it to n bytes. See the notes on what it removes in clean.go.
func Clean(s string, n int) string {
	s = strings.ToValidUTF8(s, "?")
	return cut(strip(s), n)
}

// isRequest is true for a line about one request or connection, as against a
// line about the sidecar.
func (l Line) isRequest() bool { return l.Kind == KindDecision || l.Kind == KindTCP }

// IsRequest reports whether the line is about one request or connection.
func (l Line) IsRequest() bool { return l.isRequest() }
