package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/skwashd/ccodolo/internal/lifeline"
)

// startLifeline listens on addr for the agent's lifeline: the first connection
// is held, and end is called when it closes, or with an error when none comes
// in wait. It returns once it is listening. The holder calls it when the
// forwarder is listening, so that the agent, whose hold waits for this
// address, starts only when the forwarder is there.
func startLifeline(ctx context.Context, addr string, wait time.Duration, end func(error)) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("cannot listen for the lifeline on %s: %w", addr, err)
	}
	h := lifeline.New()
	go h.Serve(ln)
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go func() {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-h.Done():
			end(nil)
			return
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !h.Held() {
			end(errors.New("no lifeline connection arrived in " + wait.String()))
			return
		}
		select {
		case <-h.Done():
			end(nil)
		case <-ctx.Done():
		}
	}()
	return nil
}
