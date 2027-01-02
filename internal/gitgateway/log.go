package gitgateway

import (
	"encoding/json"
	"io"
	"sync"
	"time"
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
}

// Result values for Entry.
const (
	ResultAllowed = "allowed"
	ResultRefused = "refused"
)

type logger struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
}

func (l *logger) write(e Entry) {
	if l == nil || l.w == nil {
		return
	}
	e.Time = l.now().UTC().Format(time.RFC3339Nano)
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.w.Write(append(b, '\n'))
}
