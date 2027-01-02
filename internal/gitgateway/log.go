package gitgateway

import (
	"io"
	"net"
	"strconv"

	"github.com/skwashd/ccodolo/internal/logline"
)

// Entry is one line of the log. It never holds a token, a key, a user name or
// the command the client sent. Host and Repository are only set once they
// have been checked.
type Entry struct {
	Time       string `json:"time"`
	Action     string `json:"action"`
	Host       string `json:"host,omitempty"`
	Repository string `json:"repository,omitempty"`
	Result     string `json:"result"`
	Reason     string `json:"reason,omitempty"`
	// Key, Kind, PayloadSHA256 and Subject are for a signature. Key is the
	// SHA256 fingerprint of the public key that signed. PayloadSHA256 is the
	// SHA256 of the text that was signed. It is not the object id: the id
	// of the signed commit holds the signature, which the gateway has not
	// seen. Subject has control characters removed and is cut short. The
	// text itself is never logged.
	Key           string `json:"key,omitempty"`
	Kind          string `json:"kind,omitempty"`
	PayloadSHA256 string `json:"payload_sha256,omitempty"`
	Subject       string `json:"subject,omitempty"`
	// Lists is the version of the bad site and repository lists, on a refusal that a list
	// made.
	Lists string `json:"lists,omitempty"`
}

// Result values for Entry.
const (
	ResultAllowed = "allowed"
	ResultRefused = "refused"
)

// logger writes Entry values in the format of internal/logline, which the proxy
// sidecar writes as well, so one reader reads both.
type logger struct {
	w *logline.Writer
}

func newLogger(w io.Writer, o logline.Options) *logger {
	if w == nil {
		return &logger{}
	}
	return &logger{w: logline.NewWriter(w, o)}
}

// event writes a line of the gateway itself: what it loaded.
func (l *logger) event(msg string) {
	if l == nil || l.w == nil {
		return
	}
	l.w.Write(logline.Line{Kind: logline.KindProxy, Msg: msg})
}

func (l *logger) close() {
	if l != nil {
		l.w.Close()
	}
}

func (l *logger) write(e Entry) {
	if l == nil || l.w == nil {
		return
	}
	line := logline.Line{
		Kind: logline.KindDecision, Action: e.Action, Inspected: logline.InspectedFull,
		Decision: e.Result, Reason: e.Reason, Repository: e.Repository,
		Key: e.Key, SignKind: e.Kind, PayloadSHA256: e.PayloadSHA256, Subject: e.Subject, Lists: e.Lists,
	}
	switch e.Action {
	case "fetch":
		line.Action = logline.ActionGitFetch
	case "push":
		line.Action = logline.ActionGitPush
	}
	if host := logline.Clean(e.Host, 300); host != "" {
		line.Host = host
		if h, p, err := net.SplitHostPort(host); err == nil {
			if n, err := strconv.Atoi(p); err == nil {
				line.Host, line.Port = h, n
			}
		}
	}
	switch e.Action {
	case "connect", "channel", "session", "lfs", "command":
		// Refused before a command was read, or without being run.
		line.Inspected = logline.InspectedNone
	}
	l.w.Write(line)
}
