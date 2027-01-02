// Command ccodolo-proxy is the proxy sidecar. "serve" opens the control
// socket and waits for settings. "load" sends it the settings from standard
// input, and "reload" a new policy. "bind-capability" is for the image build:
// it lets iron-proxy and this program open low ports where the runtime has no
// other way. See internal/proxysidecar.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/proxysidecar"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "load":
		err = send(os.Args[2:], proxywire.KindLoad, os.Stdin, os.Stdout)
	case "reload":
		err = send(os.Args[2:], proxywire.KindReload, os.Stdin, os.Stdout)
	case "status":
		err = status(os.Args[2:], os.Stdout)
	case "bind-capability":
		err = bindCapabilityCmd(os.Args[2:], os.Stdout)
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "ccodolo-proxy:", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: ccodolo-proxy serve [-socket PATH] [-log-dir DIR] [-session ID] [-cache-dir DIR]")
	_, _ = fmt.Fprintln(w, "       ccodolo-proxy load [-socket PATH] < settings.json")
	_, _ = fmt.Fprintln(w, "       ccodolo-proxy reload [-socket PATH] < policy.json")
	_, _ = fmt.Fprintln(w, "       ccodolo-proxy status [-socket PATH]")
	_, _ = fmt.Fprintln(w, "       ccodolo-proxy bind-capability [-check] FILE...")
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socket := fs.String("socket", proxywire.SocketPath, "control socket")
	logDir := fs.String("log-dir", "", "write the log to DIR/proxy.log instead of standard output")
	session := fs.String("session", "", "the session id that each line of the log carries")
	cacheDir := fs.String("cache-dir", "", "where the copy of the bad site and repository lists is, and where a refresh keeps the new one")
	loadWait := fs.Duration("load-wait", 0, "how long to wait for settings, and then for the lifeline (default 2m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var logw io.Writer = os.Stdout
	var logSize int64
	if *logDir != "" {
		f, size, err := logline.OpenFile(*logDir, logline.ProxyFile)
		if err != nil {
			return fmt.Errorf("open the log: %w", err)
		}
		defer func() { _ = f.Close() }()
		logSize = size
		logw = f
	}
	ln, err := ctlsock.Listen(*socket)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Before anything listens and before iron-proxy starts: on Apple's runtime the right to
	// open ports 53, 80 and 443 comes from this program's file capability. See bindcap.go.
	if _, err := raiseBindCapability(); err != nil {
		return fmt.Errorf("raise the capability for low ports: %w", err)
	}
	if err := proxysidecar.HardenProcess(); err != nil {
		return fmt.Errorf("harden the process: %w", err)
	}
	p := proxysidecar.New(proxysidecar.Options{Log: logw, Session: *session, LogSize: logSize, LoadWait: *loadWait, LifelineWait: *loadWait, CacheDir: *cacheDir})
	err = p.Run(ctx, ln)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// status asks the running proxy what it has loaded and prints the reply.
func status(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	socket := fs.String("socket", proxywire.SocketPath, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return ctlsock.Send(context.Background(), *socket, bytes.NewReader(proxywire.StatusDocument()), out)
}

// send reads the document, checks that it is the kind this command is for, and
// sends it. A reload can never be taken for a load.
func send(args []string, kind string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet(kind, flag.ContinueOnError)
	socket := fs.String("socket", proxywire.SocketPath, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	doc, err := io.ReadAll(io.LimitReader(in, ctlsock.MaxDocument+1))
	defer clear(doc)
	if err != nil {
		return fmt.Errorf("read the settings: %w", err)
	}
	var peek struct {
		Kind string `json:"kind"`
	}
	// The message of the library can quote the document, so it is not shown.
	if json.Unmarshal(doc, &peek) != nil || peek.Kind != kind {
		return fmt.Errorf("the settings on standard input are not a %s document", kind)
	}
	return ctlsock.Send(context.Background(), *socket, bytes.NewReader(doc), out)
}
