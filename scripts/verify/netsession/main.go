// Command netsession starts the sidecars of a session with [network] the way a
// launch does, for scripts/verify.sh container, and leaves them running. It
// uses the real code of internal/docker (StartNetwork, with the real argv and
// the real load documents), so the container checks exercise what a launch
// runs. It never starts the agent: the script does that with the output.
//
//	netsession start <flags>
//	    -dir DIR           where it writes session.sh and agent.env
//	    -ca-dir DIR        the project's CA directory (the image was built with its certificate)
//	    -image IMAGE       the proxy image
//	    -runtime docker|apple   the default is docker. With apple, AGENT_NET holds the flags of an
//	                       agent that starts through the route lock, and LOCK_ARGS the arguments
//	                       of the lock up to its "--", for scripts/verify.sh apple
//	    -unknown deny|judge|allow
//	    -judge-url URL -purpose TEXT -judge-key-env NAME   with -unknown judge: the judge, as [network.judge] url, the
//	                       purpose, and the variable that holds the key (read from the environment, and sent to the
//	                       proxy only). A judge on host.docker.internal gives the proxy --add-host, as a launch does.
//	    -allow a,b         entries of allow
//	    -tcp a:1,b:2       entries of tcp
//	    -ports 3000,8081:8080
//	    -logs-in DIR       make the session's log directory DIR/<id>, as a launch does, so that
//	                       ccodolo net finds the session. The default is DIR/logs of -dir
//	    -cred NAME=host+host a name in [network.credentials]. The real value is read from the
//	                       environment variable NAME, as a launch reads it, and goes to the proxy
//	                       only. agent.env gets the placeholder. Repeat the flag for more.
//	    -secret NAME       a secret that [secrets] fetched, which is not a credential: its value is read
//	                       from the environment variable NAME and goes to the proxy only, and agent.env
//	                       gets a replacement token. It is swapped at the hosts that -allow names.
//	    -list-host a,b -list-url x/y,z/w   bad site and repository lists, as a launch keeps them: written to DIR/cache,
//	                       mounted into the proxy writable and into the gateway read only. A URL is a key
//	                       (host/path). The hosts of the policy's [[git.hosts]] are the gateway's -host.
//	    -gateway-image IMAGE -key KEYFILE -host NAME -hostkey "ssh-ed25519 AAAA..."
//	                       with these the git gateway is started too, as [git] does
//	    writes DIR/session.sh, which the script sources (NETWORK_IN, NETWORK_OUT,
//	    PROXY, HOLDER, GATEWAY, FIRST, AGENT_NET), and DIR/agent.env, which is a
//	    docker --env-file for the agent container: the lifeline, the proof's
//	    variable, the certificate variables and, with a gateway, its variables and
//	    the session token. The token is in a file here because this is a test:
//	    ccodolo itself never writes it down.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/gitkey"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/judge"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/netcred"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/rawtcp"
	"github.com/skwashd/ccodolo/internal/secrets"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "execargv" {
		if err := execargv(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "netsession:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "start" {
		fmt.Fprintln(os.Stderr, "usage: netsession start <flags> | netsession execargv [-lockdir DIR] KIND ID [ARG...]")
		os.Exit(2)
	}
	if err := start(os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "netsession:", err)
		os.Exit(1)
	}
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func start(args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	dir := fs.String("dir", "", "output directory")
	caDir := fs.String("ca-dir", "", "the project's CA directory")
	image := fs.String("image", "", "proxy image")
	runtime := fs.String("runtime", "docker", "docker or apple")
	unknown := fs.String("unknown", "deny", "deny or allow")
	allow := fs.String("allow", "", "entries of allow")
	tcp := fs.String("tcp", "", "entries of tcp")
	ports := fs.String("ports", "", "ports")
	logsIn := fs.String("logs-in", "", "make the session's log directory in DIR, as a launch does")
	gwImage := fs.String("gateway-image", "", "gateway image, to start the git gateway as well")
	keyFile := fs.String("key", "", "private key file, for the gateway")
	host := fs.String("host", "forge", "forge host name")
	hostKey := fs.String("hostkey", "", "forge host key")
	listHost := fs.String("list-host", "", "hosts on the bad site list")
	listURL := fs.String("list-url", "", "URL keys on the bad site list")
	judgeURL := fs.String("judge-url", "", "the judge's URL, with -unknown judge")
	purpose := fs.String("purpose", "Triage and refine tickets.", "the purpose, with -unknown judge")
	judgeKeyEnv := fs.String("judge-key-env", "", "the variable that holds the judge's key")
	var creds credFlags
	fs.Var(&creds, "cred", "NAME=host+host, a credential: the value is read from the variable NAME")
	var fetched nameFlags
	fs.Var(&fetched, "secret", "NAME, a secret that [secrets] fetched: the value is read from the variable NAME")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	rt, err := docker.ParseRuntime(*runtime)
	if err != nil {
		return err
	}

	in := netpolicy.Input{Agent: "claude", Unknown: *unknown, Allow: split(*allow), TCP: split(*tcp), Credentials: creds.m}
	if *unknown == "judge" {
		in.JudgeURL, in.Purpose = *judgeURL, *purpose
	}
	policy, err := netpolicy.Build(in)
	if err != nil {
		return err
	}
	policyJSON, err := policy.Marshal()
	if err != nil {
		return err
	}
	layout, err := rawtcp.LayoutOf(proxywire.TCPEntries(&policy))
	if err != nil {
		return err
	}
	var tcpIPs []netip.Addr
	for _, e := range policy.TCP {
		if e.IP {
			a, err := netip.ParseAddr(e.Host)
			if err != nil {
				return err
			}
			tcpIPs = append(tcpIPs, a)
		}
	}
	var portMaps []docker.PortMap
	var published []int
	for _, e := range split(*ports) {
		p, err := config.ParsePort(e)
		if err != nil {
			return err
		}
		portMaps = append(portMaps, docker.PortMap{Host: p.Host, Container: p.Container})
		published = append(published, p.Container)
	}
	var vars []secrets.Var
	for _, n := range fetched {
		vars = append(vars, secrets.Var{Name: n, Value: os.Getenv(n), Source: "netsession"})
	}
	bundle, err := netcred.Collect(creds.m, nil, vars, os.Getenv, netcred.DefaultSource)
	if err != nil {
		return err
	}
	defer bundle.Wipe()
	wire := make([]proxywire.SecretValue, len(bundle.Secrets))
	for i, s := range bundle.Secrets {
		wire[i] = proxywire.SecretValue{Name: s.Name, Credential: s.Credential, Value: s.Value, Placeholder: s.Placeholder}
	}
	ca, err := netca.Ensure(*caDir, nil)
	if err != nil {
		return err
	}
	defer ca.Wipe()

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	id, err := docker.NewSessionID(nil)
	if err != nil {
		return err
	}
	logDir := filepath.Join(*dir, "logs")
	if *logsIn != "" {
		logDir = filepath.Join(*logsIn, id)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(logDir, 0o777); err != nil { //nolint:gosec // a test directory that the sidecars' user must write
		return err
	}

	var ref *blocklist.Ref
	cacheDir := ""
	if *listHost != "" || *listURL != "" {
		l, err := blocklist.Compile(blocklist.Entries{Hosts: split(*listHost), URLs: split(*listURL)})
		if err != nil {
			return err
		}
		cacheDir = filepath.Join(*dir, "cache")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(cacheDir, 0o777); err != nil { //nolint:gosec // a test directory that the sidecars' user must write
			return err
		}
		sources := []string{"https://lists.example.com/verify.txt"}
		file := blocklist.FileName(sources, l.Version)
		if err := blocklist.WriteFile(filepath.Join(cacheDir, file), l); err != nil {
			return err
		}
		ref = &blocklist.Ref{File: file, Version: l.Version, Sources: sources}
	}

	var judgeKey []byte
	if *unknown == "judge" && *judgeKeyEnv != "" {
		judgeKey = []byte(os.Getenv(*judgeKeyEnv))
		defer clear(judgeKey)
	}
	spec := docker.NetSessionSpec{
		ID: id, ProxyImage: *image, LogDir: logDir, CacheDir: cacheDir, TCPIPs: tcpIPs, Layout: layout, Ports: portMaps,
		LoadProxy: func(inside, outside string) ([]byte, error) {
			return proxywire.EncodeLoadSecrets(proxywire.LoadRequest{
				Project: "verify", Policy: policyJSON, InsideIP: inside, OutsideIP: outside, Ports: published, CACert: string(ca.CertPEM), Lists: ref, JudgeKey: judgeKey,
			}, ca.KeyPEM, wire)
		},
	}
	if *unknown == "judge" {
		reach, err := judge.CheckURL(ctx, *judgeURL, judge.SystemResolver)
		if err != nil {
			return err
		}
		if reach.HostGateway {
			spec.ProxyAddHosts = []string{docker.HostGatewayAddHost}
		}
	}
	if *gwImage != "" {
		key, err := gitkey.Load(ctx, *keyFile, nil)
		if err != nil {
			return err
		}
		defer key.Zero()
		doc, err := gitwire.EncodeLoad(gitwire.LoadRequest{
			Version: gitwire.Version, Token: token, Sign: true, Email: "dave@example.com",
			Hosts: []gitwire.Host{{Host: *host, HostKey: *hostKey, Push: []string{"owner/app"}}},
			Lists: ref,
		}, key.PrivatePEM(), nil)
		if err != nil {
			return err
		}
		defer clear(doc)
		spec.GatewayImage, spec.GitDoc = *gwImage, doc
	}

	s, err := docker.NewBackend(rt).StartNetwork(ctx, spec)
	if err != nil {
		return err
	}
	extras := s.RunExtras(token)
	var lines []string
	lines = append(lines, extras.Env...)
	for _, v := range extras.Secrets {
		lines = append(lines, v.Name+"="+v.Value)
	}
	for _, v := range bundle.AgentVars(vars) {
		lines = append(lines, v.Name+"="+v.Value)
	}
	for _, name := range netca.Vars() {
		lines = append(lines, name+"="+netca.BundlePath)
	}
	sort.Strings(lines)
	if err := os.WriteFile(filepath.Join(*dir, "agent.env"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	// The address is the one a launch gives the agent. Without it the runtime picks one, and
	// it can pick the first address of the network, which must stay empty.
	agentNet := "--network " + s.Inside
	if s.Agent != "" {
		agentNet += " --ip " + s.Agent
	}
	agentNet += " --dns " + s.ProxyInside
	if s.Holder != "" {
		agentNet = "--network container:" + s.Holder
	}
	lockArgs := ""
	if rt == docker.RuntimeApple {
		// The agent starts as root through the route lock, in /, and the lock makes it coder.
		agentNet += " " + strings.Join(s.LockContainerArgs(), " ") + " -w /"
		lockArgs = strings.Join(s.LockArgs("/workspace"), " ")
	}
	session := fmt.Sprintf("NETWORK_IN=%s\nNETWORK_OUT=%s\nPROXY=%s\nHOLDER=%s\nGATEWAY=%s\nFIRST=%s\nSUBNET=%s\nPROXY_IN=%s\nGATEWAY_IN=%s\nAGENT_NET=%q\nLOCK_ARGS=%q\nTOKEN=%s\n",
		s.Inside, s.Outside, s.Proxy, s.Holder, s.Gateway, s.First, s.Subnet, s.ProxyInside, s.GatewayInside, agentNet, lockArgs, token)
	if err := os.WriteFile(filepath.Join(*dir, "session.sh"), []byte(session), 0o600); err != nil {
		return err
	}
	for _, w := range s.ProxyReply.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	return nil
}

// nameFlags is the repeated -secret flag: a variable name.
type nameFlags []string

func (n *nameFlags) String() string { return strings.Join(*n, ",") }

func (n *nameFlags) Set(v string) error {
	if v == "" {
		return fmt.Errorf("-secret wants a variable name")
	}
	*n = append(*n, v)
	return nil
}

// credFlags is the repeated -cred flag: NAME=host+host.
type credFlags struct{ m map[string][]string }

func (c *credFlags) String() string { return "" }

func (c *credFlags) Set(v string) error {
	name, hosts, ok := strings.Cut(v, "=")
	if !ok || name == "" || hosts == "" {
		return fmt.Errorf("-cred wants NAME=host+host, not %q", v)
	}
	if c.m == nil {
		c.m = map[string][]string{}
	}
	c.m[name] = strings.Split(hosts, "+")
	return nil
}

// execargv prints, one argument to a line, the argv after "container" that ccodolo would build
// to start a command in the agent's container on Apple's runtime, so that scripts/verify.sh
// apple runs exactly what a person or the dashboard would run. -lockdir is the container's
// workspace when the container has the route lock. An interactive exec has -it, which needs a
// terminal that the script has not got, so it is printed with -i.
//
//	plain ID [ARG...]            the shell of --exec and the dashboard, then the arguments
//	windows ID                   the dashboard's list of tmux windows
//	capture ID TARGET            a pane's text
//	kill ID SESSION WINDOW       dismisses a window
//	task ID NAME COMMAND         a background command in the tasks session
func execargv(args []string) error {
	fs := flag.NewFlagSet("execargv", flag.ContinueOnError)
	lockDir := fs.String("lockdir", "", "the workspace of a container that has the lock")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: execargv [-lockdir DIR] KIND ID [ARG...]")
	}
	t := docker.ExecTarget{Runtime: docker.RuntimeApple, LockDir: *lockDir}
	kind, id, more := rest[0], rest[1], rest[2:]
	var argv []string
	switch kind {
	case "plain":
		argv = append(docker.PlainShellArgs(t, id), more...)
	case "windows":
		argv = docker.ListWindowsArgs(t, id)
	case "capture":
		if len(more) != 1 {
			return fmt.Errorf("capture needs a target")
		}
		argv = docker.CaptureArgs(t, id, more[0])
	case "kill":
		if len(more) != 2 {
			return fmt.Errorf("kill needs a session and a window")
		}
		argv = docker.KillWindowArgs(t, id, more[0], more[1])
	case "task":
		if len(more) != 2 {
			return fmt.Errorf("task needs a name and a command")
		}
		argv = docker.TaskArgs(t, id, more[0], more[1], false)
	default:
		return fmt.Errorf("unknown kind %q", kind)
	}
	for _, a := range argv {
		if a == "-it" {
			a = "-i"
		}
		fmt.Println(a)
	}
	return nil
}
