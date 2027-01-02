package proxysidecar

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// Log writes one JSON line for each event, to the proxy's log. It holds names
// and numbers, never a request line, a header, a body, a path or a query: iron-proxy's own
// log has full URLs, and that is discarded (see FilterIronLog). Safe for
// concurrent use. A nil Log writes nothing.
type Log struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
}

// NewLog makes a Log. A nil clock is time.Now.
func NewLog(w io.Writer, now func() time.Time) *Log {
	if now == nil {
		now = time.Now
	}
	return &Log{w: w, now: now}
}

func (l *Log) write(v map[string]any) {
	if l == nil || l.w == nil {
		return
	}
	v["time"] = l.now().UTC().Format(time.RFC3339Nano)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return
	}
	l.mu.Lock()
	_, _ = l.w.Write(buf.Bytes())
	l.mu.Unlock()
}

// Event logs a line of the proxy itself, such as its start and its end.
func (l *Log) Event(msg string) { l.write(map[string]any{"kind": "proxy", "msg": msg}) }

// Decision logs one decision of the decision service: the host and port that
// were checked, the method, the code, the rule that decided, the name of the
// variable when the decision is about a secret, and the time. It
// has no path, query, header or body.
func (l *Log) Decision(o decisiond.Observation) {
	d := o.Decision
	v := map[string]any{
		"kind": "decision", "allow": d.Allow, "code": string(d.Code),
		"method": o.Method, "ms": float64(o.Duration.Microseconds()) / 1000,
	}
	if d.Host != "" {
		v["host"] = d.Host
	}
	if d.Port != 0 {
		v["port"] = d.Port
	}
	if d.Rule != "" {
		v["rule"] = d.Rule
	}
	if d.Secret != "" {
		// The name of the variable, from the user's own config. Never a value.
		v["secret"] = d.Secret
	}
	if d.NotFullyChecked || d.Unreadable {
		v["not_fully_checked"] = true
	}
	if d.Unreadable {
		// Its own reason: the body was whole, and its coding could not be read.
		v["body_unreadable"] = true
	}
	l.write(v)
}

// TCP logs one raw connection: the host and port of its entry, the bytes each
// way and the time. Nothing is inspected, so there is nothing else to log.
func (l *Log) TCP(e rawtcp.Event) {
	v := map[string]any{"kind": "tcp", "result": e.Result, "entry": e.Number, "ms": float64(e.Duration.Microseconds()) / 1000}
	if e.Host != "" {
		v["host"], v["port"] = e.Host, e.Port
	}
	if e.Reason != "" {
		v["reason"] = e.Reason
	}
	if e.Result == "connected" {
		v["bytes_in"], v["bytes_out"] = e.BytesIn, e.BytesOut
	}
	l.write(v)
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
			l.write(map[string]any{"kind": "iron-proxy", "msg": "a line of iron-proxy's log was too long and was dropped"})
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
			l.write(map[string]any{"kind": "iron-proxy", "msg": redact(truncate(string(raw), 300))})
			return
		}
		if a, ok := m["audit"].(map[string]any); ok {
			if a["action"] != "error" {
				return
			}
			v := map[string]any{"kind": "upstream_error"}
			if h, ok := a["host"].(string); ok {
				v["host"] = hostOnly(h)
			}
			if s, ok := a["status_code"].(float64); ok {
				v["status"] = int(s)
			}
			if e, ok := m["error"].(string); ok {
				v["error"] = redact(truncate(e, 300))
			}
			l.write(v)
			return
		}
		v := map[string]any{"kind": "iron-proxy"}
		for _, k := range []string{"level", "msg"} {
			if s, ok := m[k].(string); ok {
				v[k] = redact(truncate(s, 300))
			}
		}
		if e, ok := m["error"].(string); ok {
			v["error"] = redact(truncate(e, 300))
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
