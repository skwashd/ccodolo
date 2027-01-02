// Command proxycheck is the Go half of the proxy checks in
// scripts/verify.sh container.
//
//	proxycheck load -inside IP -ca-cert FILE -key-marker FILE [-allow HOST]...
//	    prints the document for "ccodolo-proxy load" on standard output. It writes
//	    the public certificate of the CA to the first file, and one line of the
//	    private key, which can be searched for, to the second.
//	proxycheck pin -arch ARCH
//	    prints the pinned iron-proxy for ARCH as name=value lines, from internal/ironpin.
//	proxycheck listeners -inside IP
//	    reads the contents of /proc/net/tcp, a line with "---", and /proc/net/udp
//	    on standard input, and checks that the proxy listens where it should and
//	    nowhere else. It exits non-zero and says what is wrong if not.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/ironpin"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: proxycheck load|listeners ...")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "load":
		err = load(os.Args[2:])
	case "pin":
		err = pin(os.Args[2:])
	case "listeners":
		err = listeners(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "proxycheck:", err)
		os.Exit(1)
	}
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func load(args []string) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	inside := fs.String("inside", "", "the proxy's address on the inside network")
	certFile := fs.String("ca-cert", "", "write the CA certificate here")
	markerFile := fs.String("key-marker", "", "write one line of the CA key here")
	var allow list
	fs.Var(&allow, "allow", "an entry of allow")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pol, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: allow})
	if err != nil {
		return err
	}
	pj, err := pol.Marshal()
	if err != nil {
		return err
	}
	ca, err := netca.Generate(time.Now())
	if err != nil {
		return err
	}
	if err := os.WriteFile(*certFile, ca.CertPEM, 0o644); err != nil {
		return err
	}
	lines := strings.Split(string(ca.KeyPEM), "\n")
	if err := os.WriteFile(*markerFile, []byte(lines[1]+"\n"), 0o600); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(proxywire.LoadRequest{
		Kind: proxywire.KindLoad, Version: proxywire.Version, Project: "verify", Policy: pj,
		InsideIP: *inside, CACert: string(ca.CertPEM), CAKey: string(ca.KeyPEM),
	})
}

func pin(args []string) error {
	fs := flag.NewFlagSet("pin", flag.ContinueOnError)
	arch := fs.String("arch", "", "amd64 or arm64")
	if err := fs.Parse(args); err != nil {
		return err
	}
	a, ok := ironpin.Archives[*arch]
	if !ok {
		return fmt.Errorf("no pinned iron-proxy for %q", *arch)
	}
	fmt.Printf("version=%s\nurl=%s/%s\narchive_sha256=%s\nbinary_sha256=%s\nimage=%s@%s\n", ironpin.Version, ironpin.ReleaseURL, a.Name, a.SHA256, a.Binary, ironpin.Image, ironpin.ImageDigest)
	return nil
}

func listeners(args []string) error {
	fs := flag.NewFlagSet("listeners", flag.ContinueOnError)
	inside := fs.String("inside", "", "the proxy's address on the inside network")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ia, err := netip.ParseAddr(*inside)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, p := range []int{proxywire.HTTPPort, proxywire.HTTPSPort, proxywire.LifelinePort, proxywire.RawTCPPort} {
		want["tcp "+ia.String()+":"+strconv.Itoa(p)] = true
	}
	want["udp "+ia.String()+":"+strconv.Itoa(proxywire.DNSPort)] = true
	for _, p := range []int{proxywire.InternalHTTPPort, proxywire.InternalHTTPSPort, proxywire.MetricsPort} {
		want["tcp 127.0.0.1:"+strconv.Itoa(p)] = true
	}
	var got []string
	proto, state := "tcp", "0A"
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "---" {
			proto, state = "udp", "07"
			continue
		}
		f := strings.Fields(line)
		if len(f) < 4 || f[0] == "sl" || f[3] != state {
			continue
		}
		// 127.0.0.11 is Docker's own DNS server for the container, which Docker puts in the
		// container's network namespace on a network that the user made. It is not the proxy's.
		if strings.HasPrefix(hexAddr(f[1]), "127.0.0.11:") {
			continue
		}
		got = append(got, proto+" "+hexAddr(f[1]))
	}
	sort.Strings(got)
	var bad []string
	for _, g := range got {
		if !want[g] {
			bad = append(bad, "listens on "+g+", which is not on the list")
		}
		delete(want, g)
	}
	for w := range want {
		bad = append(bad, "does not listen on "+w)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		return fmt.Errorf("%s (found: %s)", strings.Join(bad, "; "), strings.Join(got, ", "))
	}
	return nil
}

// hexAddr turns "0100007F:1F90" into "127.0.0.1:8080". An IPv6 socket is left in
// hex, and is not on the list.
func hexAddr(s string) string {
	ip, port, _ := strings.Cut(s, ":")
	p, _ := strconv.ParseUint(port, 16, 16)
	if len(ip) != 8 {
		return "[" + ip + "]:" + strconv.Itoa(int(p))
	}
	var b [4]byte
	for i := 0; i < 4; i++ {
		v, _ := strconv.ParseUint(ip[i*2:i*2+2], 16, 8)
		b[3-i] = byte(v)
	}
	return netip.AddrFrom4(b).String() + ":" + strconv.Itoa(int(p))
}
