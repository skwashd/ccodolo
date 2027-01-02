// Command lifeline is a stand in for a sidecar's port 7000, for
// scripts/verify.sh container. It listens on every interface, prints the port
// on its first line of standard output, and appends "open" and "closed" to the
// file named by its first argument as connections come and go. It holds each
// connection until the other end closes it, as a sidecar does.
package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"sync"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: lifeline <events-file>")
		os.Exit(2)
	}
	events, err := os.OpenFile(os.Args[1], os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(l.Addr().(*net.TCPAddr).Port)

	var mu sync.Mutex
	record := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintln(events, s)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		record("open")
		go func() {
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
			record("closed")
		}()
	}
}
