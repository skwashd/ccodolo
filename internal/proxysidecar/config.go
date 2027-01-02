package proxysidecar

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// IronConfig is the config file of iron-proxy, for the keys that ccodolo
// writes. Every key was read in internal/config/config.go and the transform in
// internal/transform/grpc/grpc.go at the pinned version (see IronProxy), and
// iron-proxy refuses a key it does not know, so a mistake stops it at start.
//
// It is written as JSON. iron-proxy reads YAML, and JSON is YAML, so no YAML
// library is needed here. It holds paths and addresses and no secret: the CA key
// is a file in a tmpfs, and nothing else is secret.
type IronConfig struct {
	DNS        IronDNS         `json:"dns"`
	Proxy      IronProxyConfig `json:"proxy"`
	TLS        IronTLS         `json:"tls"`
	Transforms []IronTransform `json:"transforms"`
	Metrics    IronMetrics     `json:"metrics"`
	Log        IronLog         `json:"log"`
}

// IronDNS is the DNS server. With no passthrough and no upstream resolver, it
// answers every name with ProxyIP and forwards nothing, so a lookup cannot
// carry data out. Records are the answers that differ.
type IronDNS struct {
	Listen  string `json:"listen"`
	ProxyIP string `json:"proxy_ip"`
	// UpstreamResolver is where iron-proxy looks names up when it connects out. It is
	// set in tests only: the config of a real session leaves it out, and
	// iron-proxy uses the system resolver.
	UpstreamResolver string       `json:"upstream_resolver,omitempty"`
	Records          []IronRecord `json:"records,omitempty"`
}

// IronRecord is a static DNS record.
type IronRecord struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

// IronProxyConfig is the "proxy" block.
type IronProxyConfig struct {
	HTTPListen          string `json:"http_listen"`
	HTTPSListen         string `json:"https_listen"`
	MaxRequestBodyBytes int64  `json:"max_request_body_bytes"`
	// UpstreamResponseHeaderTimeout is how long iron-proxy waits for the
	// headers of a reply. The default is 30 seconds, which cuts off a slow model
	// reply.
	UpstreamResponseHeaderTimeout string   `json:"upstream_response_header_timeout"`
	UpstreamDenyCIDRs             []string `json:"upstream_deny_cidrs"`
}

// IronTLS is the TLS block. The mode is "mitm": it terminates TLS with leaf
// certificates signed by the CA, so the decision service sees the request.
type IronTLS struct {
	Mode                string `json:"mode"`
	CACert              string `json:"ca_cert"`
	CAKey               string `json:"ca_key"`
	CertCacheSize       int    `json:"cert_cache_size"`
	LeafCertExpiryHours int    `json:"leaf_cert_expiry_hours"`
}

// IronTransform is one transform of the pipeline. A "grpc" transform has Config,
// and a "secrets" transform has Secrets, which are written under config.secrets.
type IronTransform struct {
	Name    string         `json:"name"`
	Config  IronGRPCConfig `json:"config"`
	Secrets []IronSecret   `json:"-"`
	AWS     *IronAWSAuth   `json:"-"`
}

// MarshalJSON writes the config of the transform that the name says.
func (t IronTransform) MarshalJSON() ([]byte, error) {
	if t.Name == "aws_auth" && t.AWS != nil {
		return json.Marshal(struct {
			Name   string      `json:"name"`
			Config IronAWSAuth `json:"config"`
		}{Name: t.Name, Config: *t.AWS})
	}
	if t.Name == "secrets" {
		return json.Marshal(struct {
			Name   string `json:"name"`
			Config struct {
				Secrets []IronSecret `json:"secrets"`
			} `json:"config"`
		}{Name: t.Name, Config: struct {
			Secrets []IronSecret `json:"secrets"`
		}{t.Secrets}})
	}
	type plain IronTransform
	return json.Marshal(plain(t))
}

// IronAWSAuth is the config of iron-proxy's aws_auth transform, with static keys. It was read in
// internal/transform/awsauth of the pinned iron-proxy, and run: see iron_aws_test.go. The AWS SDK
// in the container signs with placeholder keys, and the transform reads the region and service from
// the credential scope, takes the placeholder signature off and signs again with the real pair,
// which it reads from variables of its own environment, like the secrets transform. It has no
// session token in this mode. Each rule is one host that the user allowed, or a wildcard of theirs on an AWS domain, with its port,
// over TLS only: a request to any other host is left as it is, signature and all.
type IronAWSAuth struct {
	AccessKeyID     IronSource `json:"access_key_id"`
	SecretAccessKey IronSource `json:"secret_access_key"`
	Rules           []IronRule `json:"rules"`
}

// IronSecret is one entry of the secrets transform, in replace mode. iron-proxy
// reads the real value from the variable named in Source, in its own
// environment, and swaps ProxyValue for it in the headers of a request that
// arrived inside TLS for one of Rules. It is read in internal/transform/secrets
// of the pinned iron-proxy, and run: see the tests in iron_secrets_test.go. The
// config holds the placeholder, which is not secret, and never the real value.
type IronSecret struct {
	Source  IronSource  `json:"source"`
	Rules   []IronRule  `json:"rules"`
	Replace IronReplace `json:"replace"`
}

// IronSource is where iron-proxy reads a secret: a variable of its environment.
type IronSource struct {
	Type string `json:"type"`
	Var  string `json:"var"`
}

// IronRule is a host that a swap applies to, over TLS only. A credential's rule
// has no port, so it holds for the host on any port that the proxy accepts. The
// rule of a secret with no host list of its own has the port of the entry of
// allow that it comes from. Host is a name, or a glob such as "*.example.com":
// iron-proxy reads that as every subdomain at any depth and the domain itself
// (hostmatch.MatchGlob), which is wider by the domain itself than an entry of allow
// is. The decision service refuses the placeholder at a host that no entry names
// before iron-proxy sees it, so the extra reach is closed there.
type IronRule struct {
	Host       string `json:"host"`
	RequireTLS bool   `json:"require_tls"`
	Ports      []int  `json:"ports,omitempty"`
}

// IronReplace is the replace mode: the text to look for in every header, and
// nowhere else. match_body, match_path and match_query are off, so a
// placeholder anywhere but a header is never swapped, and the decision
// service refuses it. require is off, so a request with no placeholder passes.
type IronReplace struct {
	ProxyValue string `json:"proxy_value"`
}

// IronGRPCConfig is the config of the grpc transform.
type IronGRPCConfig struct {
	Name            string `json:"name"`
	Target          string `json:"target"`
	SendRequestBody bool   `json:"send_request_body"`
}

// IronMetrics is the metrics listener, which iron-proxy opens on every address
// when it is not set.
type IronMetrics struct {
	Listen string `json:"listen"`
}

// IronLog is the log block.
type IronLog struct {
	Level string `json:"level"`
}

// Ports are the ports of one proxy. Production uses Default. A test passes
// others.
type Ports struct {
	DNS, HTTP, HTTPS, Lifeline, RawTCP, Metrics int
	InternalHTTP, InternalHTTPS                 int
}

// DefaultPorts are the fixed ports of proxywire.
func DefaultPorts() Ports {
	return Ports{
		DNS: 53, HTTP: 80, HTTPS: 443, Lifeline: 7000, RawTCP: rawtcp.Port, Metrics: 9090,
		InternalHTTP: 7080, InternalHTTPS: 7443,
	}
}

// Reserved are the ports that a published port or an inspected port cannot be.
func (p Ports) Reserved() []int {
	return []int{p.DNS, p.HTTP, p.HTTPS, p.Lifeline, p.RawTCP, p.Metrics, p.InternalHTTP, p.InternalHTTPS}
}

// ConfigParams is everything that the config of iron-proxy depends on.
type ConfigParams struct {
	InsideIP netip.Addr
	Ports    Ports
	// CACert and CAKey are paths of files in the tmpfs.
	CACert, CAKey string
	// DecisionSocket is the Unix socket of the decision service.
	DecisionSocket string
	Records        []rawtcp.Record
	// UpstreamResolver is for tests. See IronDNS.
	UpstreamResolver string
	// Carved are the addresses of private web hosts that the user listed with
	// their port. They come out of the refused ranges.
	Carved []netip.Addr
	// AWS, when set, is the key pair that iron-proxy signs AWS requests with.
	AWS *AWSSign
	// Swaps are the credentials that iron-proxy swaps. With none, the config has no
	// secrets transform, and is what it was before credentials.
	Swaps []Swap
}

const (
	// ResponseHeaderTimeout is iron-proxy's upstream_response_header_timeout.
	ResponseHeaderTimeout = "10m"
	// certCacheSize and leafExpiryHours bound the certificates iron-proxy
	// keeps: one for each host name that the agent contacts, for a day.
	certCacheSize   = 500
	leafExpiryHours = 24
)

// BuildConfig makes the config of iron-proxy. It is pure.
func BuildConfig(p ConfigParams) IronConfig {
	inside := p.InsideIP.String()
	cfg := IronConfig{
		DNS: IronDNS{
			Listen:           hostPort(inside, p.Ports.DNS),
			ProxyIP:          inside,
			UpstreamResolver: p.UpstreamResolver,
		},
		Proxy: IronProxyConfig{
			// iron-proxy listens on loopback. The proxy's own listeners on the
			// inside address pass to these, and that is where the limit on
			// connections is.
			HTTPListen:                    hostPort("127.0.0.1", p.Ports.InternalHTTP),
			HTTPSListen:                   hostPort("127.0.0.1", p.Ports.InternalHTTPS),
			MaxRequestBodyBytes:           decisiond.MaxRequestBodyBytes,
			UpstreamResponseHeaderTimeout: ResponseHeaderTimeout,
			UpstreamDenyCIDRs:             DenyCIDRsExcept(p.Carved),
		},
		TLS: IronTLS{
			Mode:                "mitm",
			CACert:              p.CACert,
			CAKey:               p.CAKey,
			CertCacheSize:       certCacheSize,
			LeafCertExpiryHours: leafExpiryHours,
		},
		Transforms: []IronTransform{{
			Name: "grpc",
			Config: IronGRPCConfig{
				Name:   "ccodolo",
				Target: "unix://" + p.DecisionSocket,
				// The body is what the git rules and the secret matching read.
				SendRequestBody: true,
			},
		}},
		// Loopback, because iron-proxy listens on every address when it is
		// not set. The management API is off when it has no listen address,
		// and this config has none.
		Metrics: IronMetrics{Listen: hostPort("127.0.0.1", p.Ports.Metrics)},
		Log:     IronLog{Level: "info"},
	}
	if len(p.Swaps) > 0 {
		// After the decision service, so that it sees the placeholder and never the
		// real value. Transforms run in this order.
		cfg.Transforms = append(cfg.Transforms, swapTransform(p.Swaps))
	}
	if p.AWS != nil && len(p.AWS.Patterns) > 0 {
		// After the decision service, which decides whether the host is allowed before
		// anything is signed, and after the secrets transform, so that a token that it swaps
		// into a header is signed with the rest. aws_auth takes the Authorization header off
		// and writes its own, so the two never write the same header.
		cfg.Transforms = append(cfg.Transforms, awsTransform(*p.AWS))
	}
	for _, r := range p.Records {
		cfg.DNS.Records = append(cfg.DNS.Records, IronRecord{Name: r.Name, Type: "A", Value: r.IP})
	}
	return cfg
}

func hostPort(host string, port int) string { return host + ":" + strconv.Itoa(port) }

// Marshal writes the config as indented JSON, with a line feed at the end.
func (c IronConfig) Marshal() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(c); err != nil {
		return nil, fmt.Errorf("encode the iron-proxy config: %w", err)
	}
	return buf.Bytes(), nil
}

// Swap is a credential that iron-proxy swaps: the variable of its environment
// that holds the real value, the placeholder in the agent's hands, and the
// hosts.
type Swap struct {
	// Var is the name of the variable in iron-proxy's environment: see SwapVar.
	Var         string
	Placeholder string
	// Hosts are a credential's own hosts, on any port. Patterns are where a secret
	// with no list of its own is swapped: a host or a wildcard, each with a port.
	// A swap has one of the two.
	Hosts    []string
	Patterns []netpolicy.Pattern
}

// SwapVar is the name of the variable that holds the real value of the i-th
// credential in iron-proxy's environment. It is not the name of the user's
// variable, because that could be PATH or SSL_CERT_FILE, and iron-proxy reads
// both.
func SwapVar(i int) string { return "CCODOLO_CRED_" + strconv.Itoa(i) }

// swapTransform makes the secrets transform of iron-proxy for swaps.
func swapTransform(swaps []Swap) IronTransform {
	t := IronTransform{Name: "secrets"}
	for _, s := range swaps {
		e := IronSecret{
			Source:  IronSource{Type: "env", Var: s.Var},
			Replace: IronReplace{ProxyValue: s.Placeholder},
		}
		for _, h := range s.Hosts {
			e.Rules = append(e.Rules, IronRule{Host: h, RequireTLS: true})
		}
		for _, p := range s.Patterns {
			host := p.Host
			if p.Wildcard {
				host = "*." + host
			}
			e.Rules = append(e.Rules, IronRule{Host: host, RequireTLS: true, Ports: []int{p.Port}})
		}
		t.Secrets = append(t.Secrets, e)
	}
	return t
}

// AWSSign is the key pair that iron-proxy signs AWS requests with: the variables of its
// environment that hold the real key ID and secret access key (not the user's names, see
// SwapVar), and the hosts that it signs for: netpolicy.SigningPatterns.
type AWSSign struct {
	KeyIDVar, SecretVar string
	Patterns            []netpolicy.Pattern
}

// awsTransform makes the aws_auth transform of iron-proxy for s.
func awsTransform(s AWSSign) IronTransform {
	a := &IronAWSAuth{
		AccessKeyID:     IronSource{Type: "env", Var: s.KeyIDVar},
		SecretAccessKey: IronSource{Type: "env", Var: s.SecretVar},
	}
	for _, p := range s.Patterns {
		host := p.Host
		if p.Wildcard {
			// iron-proxy's "*.name" also matches name itself and the hosts that a wildcard of allow
			// does not name. The decision service refuses the placeholder at those first.
			host = "*." + host
		}
		a.Rules = append(a.Rules, IronRule{Host: host, RequireTLS: true, Ports: []int{p.Port}})
	}
	return IronTransform{Name: "aws_auth", AWS: a}
}
