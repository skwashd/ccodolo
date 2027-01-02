// Command judgeserver is a fake judge for scripts/verify.sh container: the
// /v1/systemone API of Strands Decider, with a score that comes from a rule and not from
// a model. A request whose URL ends in /ok scores 0.97, and any other 0.05. It never
// starts or downloads a model.
//
//	judgeserver -listen 0.0.0.0:0 -port-file FILE
//
// It listens on every address of the host by default, because the proxy sidecar reaches it
// as host.docker.internal. The agent must not be able to reach it, and the container check
// shows that it cannot. It is for a test. Do not run it anywhere else.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
)

var urlLine = regexp.MustCompile(`(?m)^url: (\S+)$`)

func main() {
	listen := flag.String("listen", "0.0.0.0:0", "address to listen on")
	portFile := flag.String("port-file", "", "write the port here")
	flag.Parse()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "judgeserver:", err)
		os.Exit(1)
	}
	if *portFile != "" {
		port := ln.Addr().(*net.TCPAddr).Port
		if err := os.WriteFile(*portFile, []byte(strconv.Itoa(port)+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "judgeserver:", err)
			os.Exit(1)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/systemone", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var req struct {
			State string `json:"state"`
		}
		if r.Method != http.MethodPost || json.Unmarshal(body, &req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		score := 0.05
		if m := urlLine.FindStringSubmatch(req.State); m != nil && len(m[1]) >= 3 && m[1][len(m[1])-3:] == "/ok" {
			score = 0.97
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"model":"fake","answers":{"allow":{"type":"noul","noul":%v}},"usage":{"input_tokens":1,"output_tokens":1}}`, score)
	})
	if err := (&http.Server{Handler: mux}).Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, "judgeserver:", err)
		os.Exit(1)
	}
}
