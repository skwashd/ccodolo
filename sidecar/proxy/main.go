// Command ccodolo-proxy is the proxy sidecar. "serve" opens the control
// socket and waits for settings. "load" sends it the settings from standard
// input, and "reload" a new policy. See internal/proxysidecar.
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
	"path/filepath"
	"syscall"

	"github.com/skwashd/ccodolo/internal/ctlsock"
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
	_, _ = fmt.Fprintln(w, "usage: ccodolo-proxy serve [-socket PATH] [-log-dir DIR]")
	_, _ = fmt.Fprintln(w, "       ccodolo-proxy load [-socket PATH] < settings.json")
	_, _ = fmt.Fprintln(w, "       ccodolo-proxy reload [-socket PATH] < policy.json")
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socket := fs.String("socket", proxywire.SocketPath, "control socket")
	logDir := fs.String("log-dir", "", "write the log to DIR/proxy.log instead of standard output")
	loadWait := fs.Duration("load-wait", 0, "how long to wait for settings, and then for the lifeline (default 2m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var logw io.Writer = os.Stdout
	if *logDir != "" {
		f, err := os.OpenFile(filepath.Join(*logDir, "proxy.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("open the log: %w", err)
		}
		defer func() { _ = f.Close() }()
		logw = f
	}
	ln, err := ctlsock.Listen(*socket)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := proxysidecar.HardenProcess(); err != nil {
		return fmt.Errorf("harden the process: %w", err)
	}
	p := proxysidecar.New(proxysidecar.Options{Log: logw, LoadWait: *loadWait, LifelineWait: *loadWait})
	err = p.Run(ctx, ln)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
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
