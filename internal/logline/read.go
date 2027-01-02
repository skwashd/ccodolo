package logline

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

// The names of the files that the sidecars write, in a session's directory.
const (
	ProxyFile   = "proxy.log"
	GatewayFile = "git-gateway.log"
)

// KeepSessions is how many sessions' logs are kept.
const KeepSessions = 30

// sessionDir matches the name of a session's directory: eight hex digits, as
// docker.NewSessionID makes them.
var sessionDir = regexp.MustCompile(`^[0-9a-f]{8}$`)

// ValidSession reports whether id is a session id.
func ValidSession(id string) bool { return sessionDir.MatchString(id) }

// Session is one session's directory of log files.
type Session struct {
	ID  string
	Dir string
	// Modified is the newest change in the directory.
	Modified time.Time
}

// Files returns the paths of the log files that the session has.
func (s Session) Files() []string {
	var out []string
	for _, n := range []string{ProxyFile, GatewayFile} {
		p := filepath.Join(s.Dir, n)
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out
}

// Sessions lists the sessions in a project's logs directory, newest first. A
// name that is not a session id, and a link, are left out.
func Sessions(logsDir string) ([]Session, error) {
	ents, err := os.ReadDir(logsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, e := range ents {
		if !e.IsDir() || !ValidSession(e.Name()) {
			continue
		}
		s := Session{ID: e.Name(), Dir: filepath.Join(logsDir, e.Name())}
		if fi, err := os.Lstat(s.Dir); err != nil || !fi.IsDir() {
			continue
		} else {
			s.Modified = fi.ModTime()
		}
		for _, f := range s.Files() {
			if fi, err := os.Stat(f); err == nil && fi.ModTime().After(s.Modified) {
				s.Modified = fi.ModTime()
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Modified.Equal(out[j].Modified) {
			return out[i].Modified.After(out[j].Modified)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// Prune removes the directories of all but the keep newest sessions in
// logsDir, and returns their ids. The launch calls it: a sidecar writes only to
// its own session's directory, so it needs no right to delete anything else.
// Only a directory with a session id for a name is removed, and never a link. A
// session in running is never removed: it is ranked by when its file last
// changed, which is old for a session that has been quiet.
func Prune(logsDir string, keep int, running map[string]bool) ([]string, error) {
	all, err := Sessions(logsDir)
	if err != nil || len(all) <= keep {
		return nil, err
	}
	var removed []string
	var errs []error
	for _, s := range all[keep:] {
		if running[s.ID] {
			continue // a session that runs keeps its log, however old the file
		}
		if err := os.RemoveAll(s.Dir); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, s.ID)
	}
	return removed, errors.Join(errs...)
}

// MaxFileRead is the most that ReadFile reads of one file. The writer stops at 50
// MB, so more than this is a file that someone else wrote.
const MaxFileRead = 64 << 20

// ReadFile reads the lines of one log file. A line that is not a line of the
// log is skipped, and every text field is cleaned. session is filled in on a
// line that has none, from the name of the directory, because a sidecar that
// was not told its session leaves it empty. The file is opened with OpenRegular:
// a link, a FIFO or a device is refused, and a line with no end is dropped.
func ReadFile(path, session string) ([]Line, error) {
	f, err := OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Line
	fo := &Follower{session: session}
	if _, err := fo.read(io.LimitReader(f, MaxFileRead), func(l Line) { out = append(out, l) }); err != nil {
		return out, err
	}
	return out, nil
}

// Follower reads the lines that a file gains, from where it left off.
type Follower struct {
	Path string
	// Limit is the most that one call of Next reads. Zero is no limit. A
	// reader that runs often, such as the dashboard, sets it, and catches up over
	// several calls.
	Limit int64
	// LongLines counts the lines that were over MaxLineBytes and were dropped.
	// A line with no end is dropped as it is read, never held whole.
	LongLines int

	session  string
	off      int64
	partial  []byte
	skipping bool // in the middle of a line that is being dropped
}

// NewFollower follows path from its start. session is as in ReadFile.
func NewFollower(path, session string) *Follower { return &Follower{Path: path, session: session} }

// Next returns the lines that were added since the last call. A file that is
// not there yet is no lines. A file that is shorter than before was replaced,
// and is read from its start. A file that is not a regular file, or is a link, is
// an error, and is never read.
func (f *Follower) Next() ([]Line, error) {
	fh, err := OpenRegular(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	if fi, err := fh.Stat(); err == nil && fi.Size() < f.off {
		f.off, f.partial, f.skipping = 0, nil, false
	}
	if _, err := fh.Seek(f.off, io.SeekStart); err != nil {
		return nil, err
	}
	var r io.Reader = fh
	if f.Limit > 0 {
		r = io.LimitReader(fh, f.Limit)
	}
	var out []Line
	n, err := f.read(r, func(l Line) { out = append(out, l) })
	f.off += n
	return out, err
}

// read takes lines from r, and returns how many bytes it used. A last line
// with no newline is not used: the sidecar may be part way through writing it,
// and the next read starts at its beginning. A line over MaxLineBytes is dropped
// as it goes by, so that a line with no end cannot make the reader grow: what
// has gone by is used up, and the rest is dropped as it comes, up to its newline.
func (f *Follower) read(r io.Reader, emit func(Line)) (int64, error) {
	var n int64
	br := bufio.NewReaderSize(r, 64<<10)
	var lineBytes int64 // what the unfinished line has used so far, if it is kept
	f.partial = f.partial[:0]
	for {
		chunk, err := br.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			if f.skipping {
				n += int64(len(chunk))
				continue
			}
			lineBytes += int64(len(chunk))
			f.partial = append(f.partial, chunk...)
			if len(f.partial) > MaxLineBytes {
				f.skipping, f.partial = true, f.partial[:0]
				f.LongLines++
				n, lineBytes = n+lineBytes, 0
			}
			continue
		case errors.Is(err, io.EOF):
			if f.skipping {
				n += int64(len(chunk)) // still part of the long line
			}
			// Otherwise not a whole line, so none of it is used.
			f.partial = f.partial[:0]
			return n, nil
		case err != nil:
			return n, err
		}
		if f.skipping {
			n += int64(len(chunk))
			f.skipping = false
			f.partial = f.partial[:0]
			continue
		}
		n += lineBytes + int64(len(chunk))
		f.partial = append(f.partial, chunk...)
		if l, ok := Parse(bytes.TrimSpace(f.partial)); ok {
			if l.Session == "" {
				l.Session = f.session
			}
			emit(l)
		}
		lineBytes = 0
		f.partial = f.partial[:0]
	}
}

// Summary is what a reader wants to know about a session's log.
type Summary struct {
	// Refusals counts the requests that were refused, joined lines included.
	Refusals int
	// Leaks counts the likely leaks among them.
	Leaks int
	// Full is true when the file reached its size.
	Full bool
	// Policy is the digest on the last line that has one.
	Policy string
	// Last are the most recent refusals, oldest first.
	Last []Line
}

// Summarizer adds lines to a Summary. Last holds at most Keep lines.
type Summarizer struct {
	Keep int
	S    Summary
}

// Add counts one line.
func (s *Summarizer) Add(l Line) {
	if l.Policy != "" {
		s.S.Policy = l.Policy
	}
	if l.Kind == KindFull {
		s.S.Full = true
	}
	if !l.isRequest() || !l.Refused() {
		return
	}
	n := l.Times()
	s.S.Refusals += n
	if l.Leak() {
		s.S.Leaks += n
	}
	if s.Keep > 0 {
		s.S.Last = append(s.S.Last, l)
		if len(s.S.Last) > s.Keep {
			s.S.Last = s.S.Last[len(s.S.Last)-s.Keep:]
		}
	}
}

// ReadSession reads every file of a session's directory, in the order of
// their lines' times.
func ReadSession(s Session) ([]Line, error) {
	var out []Line
	var errs []error
	for _, f := range s.Files() {
		ls, err := ReadFile(f, s.ID)
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, ls...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time < out[j].Time })
	return out, errors.Join(errs...)
}
