// Command ccodolo-git-gateway is the git sidecar. "serve" opens the control
// socket and waits for settings. "load" sends it the settings from standard
// input. See internal/gitgateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/gitgateway"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/logline"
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
		err = load(os.Args[2:], os.Stdin, os.Stdout)
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "ccodolo-git-gateway:", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: ccodolo-git-gateway serve [-socket PATH] [-log-dir DIR] [-session ID] [-cache-dir DIR]")
	_, _ = fmt.Fprintln(w, "       ccodolo-git-gateway load [-socket PATH] < settings.json")
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socket := fs.String("socket", gitwire.SocketPath, "control socket")
	logDir := fs.String("log-dir", "", "write the log to DIR/git-gateway.log instead of standard output")
	session := fs.String("session", "", "the session id that each line of the log carries")
	cacheDir := fs.String("cache-dir", "", "where the copy of the bad site and repository lists is, read only")
	loadWait := fs.Duration("load-wait", 0, "how long to wait for settings, and then for the lifeline (default 2m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var logw io.Writer = os.Stdout
	var logSize int64
	if *logDir != "" {
		f, size, err := logline.OpenFile(*logDir, logline.GatewayFile)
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
	gw := gitgateway.New(gitgateway.Options{
		Log:          logw,
		Session:      *session,
		LogSize:      logSize,
		Public:       &gitgateway.HTTPPublicChecker{},
		LoadWait:     *loadWait,
		LifelineWait: *loadWait,
		CacheDir:     *cacheDir,
	})
	err = gw.Run(ctx, ln)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func load(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	socket := fs.String("socket", gitwire.SocketPath, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return ctlsock.Send(context.Background(), *socket, in, out)
}
