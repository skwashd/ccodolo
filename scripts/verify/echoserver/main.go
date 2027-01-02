// Command echoserver is a listener that answers, for scripts/verify.sh. A check that
// says "the agent cannot reach this" proves nothing unless the listener is alive, and a
// listener that never answers, or that closes at once, looks the same as one that is blocked.
// This one listens on every address, on one port for both TCP and UDP, prints the port on
// its first line of standard output, answers each TCP connection with a short HTTP reply and
// closes it, and sends each UDP packet back to its sender. A script runs it for the whole
// of a session, and proves that it answers from the machine itself before it says that an
// agent could not reach it.
//
// With -say it answers each TCP connection with that text and not with the HTTP reply. That
// is the receiver of a tcp entry, which a check reads one letter from.
//
// With -ask ADDRESS:PORT it is the other end: it connects, prints what it is sent, and
// says why on standard error when it gets nothing. A check uses it to prove that a
// receiver answers on this machine, with a reason when it does not.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"time"
)

const httpReply = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"

func main() {
	say := flag.String("say", "", "what to answer a TCP connection with (default: a short HTTP reply)")
	ask := flag.String("ask", "", "connect to ADDRESS:PORT, print what it sends, and listen on nothing")
	flag.Parse()
	if *ask != "" {
		os.Exit(askOnce(*ask))
	}
	reply := httpReply
	if *say != "" {
		reply = *say
	}
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	port := l.Addr().(*net.TCPAddr).Port
	u, err := net.ListenPacket("udp", fmt.Sprintf(":%d", port))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(port)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := u.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = u.WriteTo(buf[:n], from)
		}
	}()
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			_, _ = c.Write([]byte(reply))
			_ = c.Close()
		}()
	}
}

// askOnce connects to the address, prints up to 64 bytes of what it is sent, and returns
// the exit status: 0 when something came.
func askOnce(address string) int {
	c, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect:", err)
		return 1
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	if n == 0 {
		fmt.Fprintln(os.Stderr, "connected, and read nothing:", err)
		return 1
	}
	fmt.Printf("%s\n", buf[:n])
	return 0
}
