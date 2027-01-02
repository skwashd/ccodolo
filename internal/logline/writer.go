package logline

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"sync"
	"time"
)

// Defaults of a Writer.
const (
	// DefaultMaxBytes is the size at which a file stops: 50 MB.
	DefaultMaxBytes = 50 << 20
	// DefaultWindow is how long repeats of one refusal are joined.
	DefaultWindow = time.Minute
	// fullReserve is kept free for the line that says the file is full.
	fullReserve = 2048
	// maxPending is how many different refusals are held for joining. A refusal
	// beyond it is written as it is, so the agent cannot make the writer grow
	// by sending a different path each time.
	maxPending = 1024
)

// Options are the settings of a Writer.
type Options struct {
	// Session is stamped on each line that has none.
	Session string
	// Policy gives the digest of the loaded policy, stamped on each line.
	Policy func() string
	// Now is the clock. Nil is time.Now.
	Now func() time.Time
	// Redact takes the secrets out of text. Nil leaves it as it is.
	Redact func([]byte) []byte
	// MaxBytes is the size of the file at which writing stops. Zero means
	// DefaultMaxBytes.
	MaxBytes int64
	// Size is the number of bytes already in the file.
	Size int64
	// Window is how long repeats are joined. Zero means DefaultWindow.
	Window time.Duration
}

// Writer writes lines to a file as JSON, one for each. It is safe for
// concurrent use, and a nil Writer writes nothing.
//
// A refusal that repeats within the window is joined: the first is written at
// once, so the user sees it, and the ones after it are counted and written as
// one more line when the window ends or the Writer is closed. When the file
// reaches its size, one line says so and later lines are dropped. The
// decisions themselves are not affected.
type Writer struct {
	mu      sync.Mutex
	w       io.Writer
	o       Options
	size    int64
	full    bool
	pending map[string]*pend
}

type pend struct {
	line  Line
	start time.Time
	extra int
}

// NewWriter makes a Writer on w.
func NewWriter(w io.Writer, o Options) *Writer {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.Window <= 0 {
		o.Window = DefaultWindow
	}
	return &Writer{w: w, o: o, size: o.Size, pending: map[string]*pend{}}
}

// SetRedact sets the function that takes secrets out of text. The proxy calls
// it when its secrets are known, which is after the Writer was made.
func (w *Writer) SetRedact(f func([]byte) []byte) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.o.Redact = f
	w.mu.Unlock()
}

// SetPolicy sets the function that gives the digest of the loaded policy.
func (w *Writer) SetPolicy(f func() string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.o.Policy = f
	w.mu.Unlock()
}

// Full reports whether the file reached its size.
func (w *Writer) Full() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.full
}

// Write cleans, stamps and writes one line.
func (w *Writer) Write(l Line) {
	if w == nil || w.w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.o.Now()
	w.expire(now, false)
	l.Time = now.UTC().Format(time.RFC3339Nano)
	if l.Session == "" {
		l.Session = w.o.Session
	}
	if w.o.Policy != nil {
		l.Policy = w.o.Policy()
	}
	w.clean(&l)

	if l.isRequest() && l.Refused() {
		k := joinKey(l)
		if p, ok := w.pending[k]; ok {
			p.extra++
			return
		}
		if len(w.pending) < maxPending {
			w.pending[k] = &pend{line: l, start: now}
		}
	}
	w.emit(l)
}

// clean takes secrets out of every text field, and then control characters, and
// then secrets again: an escape sequence in the middle of a secret hides it
// from the first pass and not from the second.
func (w *Writer) clean(l *Line) {
	if w.o.Redact != nil {
		l.redactFields(func(s string) string { return string(w.o.Redact([]byte(s))) })
	}
	l.Sanitize()
	if w.o.Redact != nil {
		l.redactFields(func(s string) string { return string(w.o.Redact([]byte(s))) })
	}
}

// joinIgnored are the fields of Line that do not make two refusals different.
// Every other field does: two refusals that differ in it are two lines, because
// a reader who saw one line with a count would lose what the other said (the
// repository that was pushed to, the name of the secret, what was signed). A
// field added to Line is in the key until it is listed here, and a test fails
// until it is placed on one side or the other.
//
//	Time, Count, Repeat   are the line's own time and count
//	Session, Policy       are the same for every line of a session, or change
//	                      with a reload, which does not make a refusal another
//	BytesSent, BytesReceived, MS, JudgeMS   are measures of one request, not what it was
var joinIgnored = map[string]bool{
	"Time": true, "Count": true, "Repeat": true, "Session": true, "Policy": true,
	"BytesSent": true, "BytesReceived": true, "MS": true, "JudgeMS": true,
}

// joinKey is what makes two refusals the same: every field of the line that is
// not in joinIgnored.
func joinKey(l Line) string {
	v := reflect.ValueOf(&l).Elem()
	for i := range v.NumField() {
		if joinIgnored[v.Type().Field(i).Name] {
			v.Field(i).SetZero()
		}
	}
	b, _ := json.Marshal(l)
	return string(b)
}

// expire writes the joined line of each refusal whose window ended, or of all of
// them when all is set.
func (w *Writer) expire(now time.Time, all bool) {
	for k, p := range w.pending {
		if !all && now.Sub(p.start) < w.o.Window {
			continue
		}
		delete(w.pending, k)
		if p.extra == 0 {
			continue
		}
		l := p.line
		l.Time = now.UTC().Format(time.RFC3339Nano)
		l.Count, l.Repeat = p.extra, true
		l.BytesSent, l.BytesReceived = 0, 0
		if w.o.Policy != nil {
			l.Policy = w.o.Policy()
		}
		w.emit(l)
	}
}

// Flush writes the joined lines whose window ended.
func (w *Writer) Flush() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.expire(w.o.Now(), false)
	w.mu.Unlock()
}

// Close writes every joined line that is waiting. It does not close the file.
func (w *Writer) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.expire(w.o.Now(), true)
	w.mu.Unlock()
}

// Run flushes every few seconds until ctx ends, and then closes.
func (w *Writer) Run(ctx context.Context) {
	if w == nil {
		return
	}
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			w.Flush()
		case <-ctx.Done():
			w.Close()
			return
		}
	}
}

// emit encodes one line and writes it unless the file is full. It holds mu.
func (w *Writer) emit(l Line) {
	if w.full {
		return
	}
	b := encode(l)
	if b == nil {
		return
	}
	if w.size+int64(len(b)) > w.o.MaxBytes-fullReserve {
		w.full = true
		note := Line{
			Time: w.o.Now().UTC().Format(time.RFC3339Nano), Kind: KindFull, Session: w.o.Session,
			Msg: "the log reached its size limit, so later lines are not written. Requests are decided as before",
		}
		if nb := encode(note); nb != nil {
			n, _ := w.w.Write(nb)
			w.size += int64(n)
		}
		return
	}
	n, _ := w.w.Write(b)
	w.size += int64(n)
}

func encode(l Line) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(l) != nil {
		return nil
	}
	return buf.Bytes()
}
