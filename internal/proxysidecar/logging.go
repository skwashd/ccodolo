package proxysidecar

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// Log writes the proxy's lines in the format of internal/logline, which the
// git gateway uses as well. It holds names and numbers and a path that has been
// redacted (logline.RedactPath), never a request line, a header, a body or a
// query value: iron-proxy's own log has full URLs, and that is discarded (see
// FilterIronLog). Safe for concurrent use. A nil Log writes nothing.
type Log struct {
	w      *logline.Writer
	policy atomic.Value // string
	redact atomic.Pointer[func([]byte) []byte]
	// skip, when set, reports a decision that is not logged. It is set once,
	// before the decision service starts: the proxy leaves its own probe out.
	skip func(decisiond.Observation) bool
}

// LogOptions are the settings of a Log that the proxy's main sets.
type LogOptions struct {
	Session string
	// Now is the clock. Nil is time.Now.
	Now func() time.Time
	// MaxBytes is the size of the file at which writing stops, and Size is what
	// the file already holds. Zero MaxBytes is logline.DefaultMaxBytes.
	MaxBytes, Size int64
	// Window is how long repeats of a refusal are joined. Zero is a minute.
	Window time.Duration
}

// NewLog makes a Log. A nil clock is time.Now.
func NewLog(w io.Writer, now func() time.Time) *Log {
	return NewLogWith(w, LogOptions{Now: now})
}

// NewLogWith makes a Log from options.
func NewLogWith(w io.Writer, o LogOptions) *Log {
	l := &Log{}
	l.policy.Store("")
	l.w = logline.NewWriter(w, logline.Options{
		Session: o.Session, Now: o.Now, MaxBytes: o.MaxBytes, Size: o.Size, Window: o.Window,
		Policy: func() string { s, _ := l.policy.Load().(string); return s },
		Redact: func(b []byte) []byte {
			if f := l.redact.Load(); f != nil {
				return (*f)(b)
			}
			return b
		},
	})
	return l
}

// SetPolicy records the digest of the loaded policy, which each line carries.
func (l *Log) SetPolicy(p *netpolicy.Policy) {
	if l == nil || p == nil {
		return
	}
	l.policy.Store(p.Digest())
}

// SetSecrets sets the secrets that are taken out of every line before it is
// written.
func (l *Log) SetSecrets(s *netpolicy.SecretSet) {
	if l == nil {
		return
	}
	f := s.Redact
	l.redact.Store(&f)
}

// Close writes the joined refusals that are waiting.
func (l *Log) Close() {
	if l != nil {
		l.w.Close()
	}
}

// Run flushes the joined refusals every few seconds until ctx ends.
func (l *Log) Run(ctx context.Context) {
	if l != nil {
		l.w.Run(ctx)
	}
}

// Full reports whether the file reached its size.
func (l *Log) Full() bool { return l != nil && l.w.Full() }

func (l *Log) write(v logline.Line) {
	if l == nil {
		return
	}
	l.w.Write(v)
}

// Event logs a line of the proxy itself, such as its start and its end.
func (l *Log) Event(msg string) { l.write(logline.Line{Kind: logline.KindProxy, Msg: msg}) }

// Decision logs one decision of the decision service: the host and port that
// were checked, the method, the path (redacted), the code, the rule that
// decided, the name of the variable when the decision is about a secret, and the
// time. It has no query value, header or body.
func (l *Log) Decision(o decisiond.Observation) {
	if l != nil && l.skip != nil && l.skip(o) {
		return
	}
	d := o.Decision
	line := logline.Line{
		Kind: logline.KindDecision, Action: logline.ActionHTTP, Inspected: logline.InspectedFull,
		Method: o.Method, Code: string(d.Code), Decision: logline.DecisionRefused,
		Host: d.Host, Port: d.Port, Rule: d.Rule,
		// The name of the variable, from the user's own config. Never a value.
		Secret: d.Secret,
		Lists:  d.Lists,
		MS:     float64(o.Duration.Microseconds()) / 1000,
	}
	if d.Allow {
		line.Decision = logline.DecisionAllowed
	}
	if j := d.Judge; j != nil {
		// Numbers, flags and a keyed hash: nothing of the request. See logline.Line.
		line.Judged, line.JudgeScore, line.JudgeMS = j.Asked, j.Score, j.Milliseconds
		line.HasQuery, line.HasBody, line.URLMAC = j.HasQuery, j.HasBody, j.MAC
	}
	line.BodyUnreadable = d.Unreadable
	if d.NotFullyChecked || d.Unreadable {
		line.Inspected = logline.InspectedPart
	}
	if l != nil {
		var redact func([]byte) []byte
		if f := l.redact.Load(); f != nil {
			redact = *f
		}
		line.Path = logline.RedactPath(o.Target, o.InAllow, redact)
	}
	l.write(line)
}

// TCP logs one raw connection: the host and port of its entry, the bytes each
// way and the time. Nothing is inspected, so there is nothing else to log.
func (l *Log) TCP(e rawtcp.Event) {
	line := logline.Line{
		Kind: logline.KindTCP, Action: logline.ActionTCP, Inspected: logline.InspectedNone,
		Entry: e.Number, MS: float64(e.Duration.Microseconds()) / 1000,
		Host: e.Host, Port: e.Port, Reason: e.Reason,
		Decision: logline.DecisionRefused,
	}
	if e.Result == "connected" {
		line.Decision = logline.DecisionAllowed
		line.BytesSent, line.BytesReceived = e.BytesIn, e.BytesOut
	}
	if e.Result == "failed" {
		line.Decision = "failed"
	}
	l.write(line)
}

var urlPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"']+`)

// redact replaces every URL in a text, because an error from iron-proxy can quote
// the URL of a request, with its path and query.
func redact(s string) string { return urlPattern.ReplaceAllString(s, "<url>") }

// FilterIronLog reads iron-proxy's log, which is JSON lines on its standard
// error, until r ends. It discards each line that records a request, because
// those have full URLs. A request that failed on its way to the upstream is
// kept as "upstream_error" with the host, the status and the error, which is
// how a refusal by the list of private ranges shows. Anything else is a line of
// iron-proxy about itself, and is kept with its level and message, and its
// error with every URL taken out.
func FilterIronLog(r io.Reader, l *Log) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		// The reader must never stop while the child is alive: iron-proxy blocks
		// on its next write if nothing drains its standard error. A line over
		// MaxIronLogLine is read to its end and dropped, with one line in the log
		// that says so and holds none of it.
		line, tooLong, err := readLine(br)
		if tooLong {
			l.write(logline.Line{Kind: logline.KindIronProxy, Msg: "a line of iron-proxy's log was too long and was dropped"})
		} else if len(line) > 0 {
			filterLine(line, l)
		}
		if err != nil {
			return
		}
	}
}

// MaxIronLogLine is the longest line of iron-proxy's log that is read.
const MaxIronLogLine = 1 << 20

// readLine reads one line. A line longer than MaxIronLogLine is consumed whole
// and not returned.
func readLine(br *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		part, isPrefix, rerr := br.ReadLine()
		if rerr != nil {
			return line, tooLong, rerr
		}
		if !tooLong {
			line = append(line, part...)
			if len(line) > MaxIronLogLine {
				line, tooLong = nil, true
			}
		}
		if !isPrefix {
			return line, tooLong, nil
		}
	}
}

func filterLine(raw []byte, l *Log) {
	{
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			l.write(logline.Line{Kind: logline.KindIronProxy, Msg: redact(truncate(string(raw), 300))})
			return
		}
		if a, ok := m["audit"].(map[string]any); ok {
			if a["action"] != "error" {
				return
			}
			v := logline.Line{Kind: logline.KindUpstreamError}
			if h, ok := a["host"].(string); ok {
				v.Host = hostOnly(h)
			}
			if s, ok := a["status_code"].(float64); ok {
				v.Status = int(s)
			}
			if e, ok := m["error"].(string); ok {
				v.Error = redact(truncate(e, 300))
			}
			l.write(v)
			return
		}
		v := logline.Line{Kind: logline.KindIronProxy}
		if s, ok := m["level"].(string); ok {
			v.Level = redact(truncate(s, 300))
		}
		if s, ok := m["msg"].(string); ok {
			v.Msg = redact(truncate(s, 300))
		}
		if e, ok := m["error"].(string); ok {
			v.Error = redact(truncate(e, 300))
		}
		l.write(v)
	}
}

// hostOnly keeps the host and port of what iron-proxy calls the host, and drops a user part and anything after the host.
func hostOnly(s string) string {
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	return truncate(s, 253)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
