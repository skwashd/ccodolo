// Package ctlsock is the control socket of a sidecar. The host sends settings
// and secrets to a running sidecar as one JSON document on the standard input
// of "exec -i <sidecar> <program> load". The program writes it to a Unix
// socket in the container, and the main process keeps it in memory. Nothing
// is in argv, in the environment, or in "inspect".
//
// The package knows nothing about what the document means. A sidecar calls
// Serve with a function that checks and applies it, and its load command calls
// Send.
//
// The socket takes one document. Whether that one is good or bad, a second is
// refused, and a bad one ends Serve with an error, so a sidecar with a broken
// load stops instead of running half set up.
package ctlsock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

// MaxDocument is the largest document either side accepts.
const MaxDocument = 1 << 20

// IOTimeout is how long one side may take to send the document, or the other
// to read it, and the same for the reply. It does not cover the time that the
// sidecar takes to apply the document.
const IOTimeout = 10 * time.Second

// ReplyTimeout is how long Send waits for the reply once the document is sent:
// the time that a sidecar may take to apply it. The proxy's load looks names
// up, asks the judge a question and waits for iron-proxy, each with a limit of
// its own, and together they are about 20 seconds. A reply that came after the
// client gave up would be lost, with the settings loaded: the launch would try
// again, be told that they are already loaded, and stop with a timeout that
// names no cause.
const ReplyTimeout = 30 * time.Second

// The limits as variables, so a test can shorten them.
var (
	ioTimeout    = IOTimeout
	replyTimeout = ReplyTimeout
)

// ErrRefused is what Send returns when the sidecar refused the document. The
// reason comes from the sidecar and never holds a secret.
var ErrRefused = errors.New("the sidecar refused the settings")

type envelope struct {
	OK    bool            `json:"ok"`
	Reply json.RawMessage `json:"reply,omitempty"`
	Error string          `json:"error,omitempty"`
}

// ErrNotTheLoad is what a handler returns, wrapped or not, for a document that
// is not the first one that it waits for: a status query, or a reload that
// arrives before the settings. The client gets the error, the document does not
// use up the one chance to load, and the sidecar goes on waiting.
var ErrNotTheLoad = errors.New("not the settings document")

// Handler checks and applies one document. The reply is encoded as JSON for
// the client. An error is sent to the client as text, so it must not hold a
// secret. It also ends Serve.
type Handler func(doc []byte) (reply any, err error)

// Listen opens the socket at path. Its directory is created with mode 0700, or
// set to 0700 if it was more open, before the socket exists, so no other user
// can reach the socket in the moment between listen and chmod. The socket has
// mode 0600 as well, so only the user of the process can load. A stale
// socket at path is replaced, and anything else there is an error.
func Listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create the control socket directory: %w", err)
	}
	dir := filepath.Dir(path)
	if fi, err := os.Stat(dir); err != nil {
		return nil, err
	} else if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("the control socket directory is open to other users and cannot be closed: %w", err)
		}
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve takes one document from the socket and gives it to handle. A second
// document, from any client, is refused with an error and never reaches
// handle. Serve keeps answering until ctx ends, so that refusal is a message
// and not a failed connection. It returns ctx's error then, and returns handle's
// error at once if handle refuses the document, so a sidecar with a broken
// load stops. A connection that sends nothing in IOTimeout, or too much, is
// dropped and does not use up the one chance.
func Serve(ctx context.Context, ln net.Listener, handle Handler) error {
	return ServeWithReload(ctx, ln, handle, nil)
}

// ServeWithReload is Serve for a sidecar whose settings can change while it
// runs. The first document goes to load, and is handled as in Serve. Each
// later document goes to reload. A reload that fails is answered with its
// error and does not end ServeWithReload: the sidecar keeps what it had, which
// is the safe side. A nil reload refuses every later document.
func ServeWithReload(ctx context.Context, ln net.Listener, handle, reload Handler) error {
	defer func() { _ = ln.Close() }()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	loaded := false
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		used, err := serveOne(conn, handle, reload, loaded)
		loaded = loaded || used
		if err != nil {
			return err
		}
	}
}

// serveOne reports used when handle has run on a whole document.
func serveOne(conn net.Conn, handle, reload Handler, loaded bool) (used bool, err error) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(ioTimeout))
	doc, rerr := io.ReadAll(io.LimitReader(conn, MaxDocument+1))
	defer clear(doc)
	if rerr != nil || len(doc) > MaxDocument || len(doc) == 0 {
		return false, nil
	}
	// The handler has no limit here: it has its own. The limit for the reply
	// starts when there is a reply to write, so a load that takes longer than
	// ioTimeout is still answered.
	var env envelope
	if loaded && reload != nil {
		env = answer(reload, doc)
	} else if loaded {
		env = envelope{Error: "the settings are already loaded, and a second load is refused"}
	} else {
		used = true
		reply, herr := handle(doc)
		if errors.Is(herr, ErrNotTheLoad) {
			used = false
			env = envelope{Error: herr.Error()}
		} else if herr != nil {
			err = herr
			env = envelope{Error: herr.Error()}
		} else if raw, merr := json.Marshal(reply); merr != nil {
			err = errors.New("the reply could not be encoded")
			env = envelope{Error: err.Error()}
		} else {
			env = envelope{OK: true, Reply: raw}
		}
	}
	out, _ := json.Marshal(env)
	_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
	_, _ = conn.Write(append(out, '\n'))
	if err != nil {
		time.Sleep(RefusalGrace)
	}
	return used, err
}

// RefusalGrace is how long a sidecar that refused its settings waits before it stops, so that
// the client has read the refusal, printed it and exited. A refused load stops the sidecar, and
// the client is a process in the same container: on a runtime that ends the container the moment
// its first process exits (Apple's, which runs it in a VM), the client was killed before it
// printed the refusal, and the launch saw a killed command and no reason. The client closes its
// writing side when it has sent the document, so the socket cannot say when it has read the reply:
// the wait is a fixed time.
const RefusalGrace = 500 * time.Millisecond

// Send reads one document from in, sends it to the socket at path, and writes
// the reply to out, followed by a line feed. It returns an error that wraps
// ErrRefused when the sidecar refused the document.
func Send(ctx context.Context, path string, in io.Reader, out io.Writer) error {
	doc, err := io.ReadAll(io.LimitReader(in, MaxDocument+1))
	defer clear(doc)
	if err != nil {
		return fmt.Errorf("read the settings: %w", err)
	}
	if len(doc) > MaxDocument {
		return errors.New("the settings are too large")
	}
	if len(bytes.TrimSpace(doc)) == 0 {
		return errors.New("no settings on standard input")
	}
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, IOTimeout)
	defer cancel()
	conn, err := d.DialContext(dctx, "unix", path)
	if err != nil {
		return fmt.Errorf("connect to the control socket: %w", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
	if _, err := conn.Write(doc); err != nil {
		return fmt.Errorf("send the settings: %w", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		if err := cw.CloseWrite(); err != nil {
			return fmt.Errorf("send the settings: %w", err)
		}
	}
	// The sidecar applies the document before it answers: see ReplyTimeout.
	_ = conn.SetReadDeadline(time.Now().Add(replyTimeout))
	raw, err := io.ReadAll(io.LimitReader(conn, MaxDocument))
	if err != nil {
		return fmt.Errorf("read the reply (the sidecar may still be applying the settings): %w", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return errors.New("the control socket gave no usable reply")
	}
	if !env.OK {
		return fmt.Errorf("%w: %s", ErrRefused, env.Error)
	}
	_, err = out.Write(append(bytes.TrimSpace(env.Reply), '\n'))
	return err
}

// answer runs a handler whose failure does not end the server, and turns its
// result into the reply.
func answer(h Handler, doc []byte) envelope {
	reply, err := h(doc)
	if err != nil {
		return envelope{Error: err.Error()}
	}
	raw, err := json.Marshal(reply)
	if err != nil {
		return envelope{Error: "the reply could not be encoded"}
	}
	return envelope{OK: true, Reply: raw}
}
