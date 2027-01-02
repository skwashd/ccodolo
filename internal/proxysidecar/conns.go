package proxysidecar

import (
	"encoding/binary"
	"strings"
	"sync"
)

// ConnSet is the connections that are open through the proxy's listeners for
// inspected traffic, by the host that each asked for. iron-proxy has no way to
// close a connection that is already open: it decides each request, but a
// stream, a WebSocket or a pooled connection that an allowed request opened
// goes on after the host is denied. The agent's side of every such connection
// ends in a Front, so that is where it can be closed.
type ConnSet struct {
	mu sync.Mutex
	m  map[*trackedConn]struct{}
	// gen counts the sweeps. A connection records the count when it is added.
	gen int
}

type trackedConn struct {
	host  string // "" when the server name could not be read
	port  int
	gen   int // the sweeps that had happened when it was added
	close func()
}

// add registers a connection and returns the function that forgets it.
func (s *ConnSet) add(host string, port int, closeFn func()) (forget func()) {
	t := &trackedConn{host: host, port: port, close: closeFn}
	s.mu.Lock()
	t.gen = s.gen
	if s.m == nil {
		s.m = map[*trackedConn]struct{}{}
	}
	s.m[t] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.m, t)
		s.mu.Unlock()
	}
}

// HostPort is the host and port that a connection asked for.
type HostPort struct {
	Host string
	Port int
}

// Sweep is what a reload does to the connections, with the set held: no
// connection can be added while it runs, so none is missed. before is asked about
// each open host and port first, swap changes the policy, and then each
// connection whose host before let through and after refuses is closed. It returns
// what was closed, and how many open connections had no host that could be read.
// A connection that is added once Sweep returns is held back until it is in the
// set (see Front), so its first request is decided by the new policy.
func (s *ConnSet) Sweep(before func(HostPort) bool, swap func(), after func(HostPort) bool) (closed map[HostPort]int, unmatched int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	was := map[HostPort]bool{}
	for t := range s.m {
		if t.host == "" {
			unmatched++
			continue
		}
		hp := HostPort{t.host, t.port}
		if _, ok := was[hp]; !ok {
			was[hp] = before(hp)
		}
	}
	swap()
	closed = map[HostPort]int{}
	for t := range s.m {
		hp := HostPort{t.host, t.port}
		if t.host != "" && was[hp] && !after(hp) {
			t.close()
			closed[hp]++
		}
	}
	return closed, unmatched
}

// maxHelloRecord is the longest TLS record that is read to find the server
// name. A real ClientHello is a few hundred bytes to a few kilobytes.
const maxHelloRecord = 16 << 10

// serverName reads the server name from a TLS record that starts a handshake.
// It returns "" when the record is not a ClientHello that fits in one record
// and names a host. The name is checked to be a plain host name, because it is
// what the agent chose.
func serverName(record []byte) string {
	// record header: type 22, version, length. Then the handshake header.
	if len(record) < 9 || record[0] != 0x16 || record[5] != 0x01 {
		return ""
	}
	b := record[9:]
	skip := func(n int) bool {
		if len(b) < n {
			return false
		}
		b = b[n:]
		return true
	}
	// version, random
	if !skip(2 + 32) {
		return ""
	}
	// session id, cipher suites, compression
	for _, width := range []int{1, 2, 1} {
		if len(b) < width {
			return ""
		}
		n := int(b[0])
		if width == 2 {
			n = int(binary.BigEndian.Uint16(b))
		}
		if !skip(width + n) {
			return ""
		}
	}
	if len(b) < 2 {
		return ""
	}
	extLen := int(binary.BigEndian.Uint16(b))
	b = b[2:]
	if extLen > len(b) {
		return ""
	}
	b = b[:extLen]
	for len(b) >= 4 {
		typ, n := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[2:]))
		b = b[4:]
		if n > len(b) {
			return ""
		}
		data := b[:n]
		b = b[n:]
		if typ != 0 { // server_name
			continue
		}
		if len(data) < 5 || data[2] != 0 {
			return ""
		}
		nameLen := int(binary.BigEndian.Uint16(data[3:]))
		if 5+nameLen > len(data) || nameLen == 0 || nameLen > 253 {
			return ""
		}
		return plainHost(string(data[5 : 5+nameLen]))
	}
	return ""
}

// plainHost returns the name in lower case if it is made of letters, digits,
// dots and hyphens only, and "" otherwise.
func plainHost(s string) string {
	s = strings.TrimSuffix(strings.ToLower(s), ".")
	for _, c := range []byte(s) {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_'
		if !ok {
			return ""
		}
	}
	return s
}
