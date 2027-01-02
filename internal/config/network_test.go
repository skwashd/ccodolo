package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

func fptr(f float64) *float64 { return &f }

func netOn() *NetworkConfig { return &NetworkConfig{Unknown: "deny"} }

func TestNetworkEnabled(t *testing.T) {
	for name, tc := range map[string]struct {
		n    *NetworkConfig
		want bool
	}{
		"nil":                {nil, false},
		"empty":              {&NetworkConfig{}, false},
		"unknown":            {netOn(), true},
		"unknown, on":        {&NetworkConfig{Unknown: "allow", Enabled: bptr(true)}, true},
		"unknown, off":       {&NetworkConfig{Unknown: "deny", Enabled: bptr(false)}, false},
		"allow no unknown":   {&NetworkConfig{Allow: []string{"a.example.com"}}, false},
		"only the image":     {&NetworkConfig{ProxyImage: "mirror.example.com/proxy"}, false},
		"enabled, no switch": {&NetworkConfig{Enabled: bptr(true)}, false},
	} {
		if got := (&Config{Network: tc.n}).NetworkEnabled(); got != tc.want {
			t.Errorf("%s: NetworkEnabled = %v, want %v", name, got, tc.want)
		}
	}
}

func TestMergeNetworkAbsentStaysAbsent(t *testing.T) {
	m := Merge(&Config{}, &Config{})
	if m.Network != nil || m.NetworkOrigins != nil {
		t.Errorf("network = %+v, origins = %+v", m.Network, m.NetworkOrigins)
	}
}

func TestMergeNetworkSingleValuesAndUnions(t *testing.T) {
	g := &Config{Network: &NetworkConfig{
		Unknown: "deny", Purpose: "global", ProxyImage: "mirror.example.com/proxy",
		Allow: []string{"@github", "Docs.Example.com"}, TCP: []string{"10.20.0.15:5432"}, Deny: []string{"gist.github.com"},
		AllowRuntimeSocket: bptr(true), Judge: &NetworkJudge{URL: "http://global:8000", Threshold: fptr(0.8)},
	}}
	p := &Config{Network: &NetworkConfig{
		Unknown: "judge", Purpose: "project",
		Allow: []string{"docs.example.com.", "@npm"}, TCP: []string{"10.20.0.15:5432", "db.example.com:5432"}, Deny: []string{"*.evil.example.com"},
		AllowRuntimeSocket: bptr(false), Judge: &NetworkJudge{Threshold: fptr(1)},
	}}
	m := Merge(g, p)
	n := m.Network
	if n.Unknown != "judge" || n.Purpose != "project" || n.ProxyImage != "mirror.example.com/proxy" {
		t.Errorf("single values: %+v", n)
	}
	if n.RuntimeSocketAllowed() {
		t.Error("the project's allow_runtime_socket should win")
	}
	if !slices.Equal(n.Allow, []string{"@github", "Docs.Example.com", "@npm"}) {
		t.Errorf("allow = %v: a duplicate in another spelling is one entry", n.Allow)
	}
	if !slices.Equal(n.TCP, []string{"10.20.0.15:5432", "db.example.com:5432"}) || !slices.Equal(n.Deny, []string{"gist.github.com", "*.evil.example.com"}) {
		t.Errorf("tcp = %v, deny = %v", n.TCP, n.Deny)
	}
	if n.Judge.URL != "http://global:8000" || n.JudgeThreshold() != 1 {
		t.Errorf("judge = %+v", n.Judge)
	}
	for i, want := range []StepOrigin{OriginGlobal, OriginGlobal, OriginProject} {
		if got := m.NetworkListOrigin("allow", i); got != want {
			t.Errorf("allow[%d] origin = %s", i, got)
		}
	}
	if m.NetworkOrigin("unknown") != OriginProject || m.NetworkOrigin("proxy_image") != OriginGlobal || m.NetworkOrigin("judge.url") != OriginGlobal {
		t.Errorf("origins = %+v", m.NetworkOrigins.Fields)
	}
}

func TestMergeNetworkCredentialsByName(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}, "NPM_TOKEN": {"registry.npmjs.org"}}}}
	p := &Config{Network: &NetworkConfig{Credentials: map[string][]string{"GH_TOKEN": {"api.github.com"}, "OTHER": {"x.example.com"}}}}
	m := Merge(g, p).Network.Credentials
	want := map[string][]string{"GH_TOKEN": {"api.github.com"}, "NPM_TOKEN": {"registry.npmjs.org"}, "OTHER": {"x.example.com"}}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("credentials = %v", m)
	}
}

func TestMergeNetworkEnabledFalseTurnsGlobalOff(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"docs.example.com"}}}
	p := &Config{Network: &NetworkConfig{Enabled: bptr(false)}}
	m := Merge(g, p)
	if m.NetworkEnabled() {
		t.Error("the project turned it off")
	}
	if err := ValidateMerged(m); err != nil {
		t.Error(err)
	}
}

func TestMergeNetworkSharesNothing(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"a.example.com"}, Credentials: map[string][]string{"T": {"a.example.com"}}, Judge: &NetworkJudge{Threshold: fptr(0.5)}}}
	m := Merge(g, &Config{})
	m.Network.Allow[0] = "changed"
	m.Network.Credentials["T"][0] = "changed"
	*m.Network.Judge.Threshold = 0.1
	if g.Network.Allow[0] != "a.example.com" || g.Network.Credentials["T"][0] != "a.example.com" || *g.Network.Judge.Threshold != 0.5 {
		t.Errorf("merge shares memory with its input: %+v", g.Network)
	}
}

// deny wins in the policy that a merge feeds, in either order of the files.
func TestMergedDenyWinsInThePolicy(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"docs.example.com", "@github"}, TCP: []string{"10.20.0.15:5432"}}}
	p := &Config{Network: &NetworkConfig{Deny: []string{"docs.example.com", "github.com", "10.20.0.15"}}}
	for name, merged := range map[string]*Config{"global allows": Merge(g, p), "project allows": Merge(p, g)} {
		if err := ValidateMerged(merged); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		in, err := merged.NetworkInput()
		if err != nil {
			t.Fatal(err)
		}
		pol, err := netpolicy.Build(in)
		if err != nil {
			t.Fatal(err)
		}
		if pol.AllowsHost("docs.example.com") || pol.AllowsHost("github.com") || !pol.AllowsHost("api.github.com") || len(pol.TCP) != 0 {
			t.Errorf("%s: policy = %+v", name, pol)
		}
	}
}

func TestValidateNetwork(t *testing.T) {
	for name, tc := range map[string]struct {
		n    NetworkConfig
		want string
	}{
		"ok":                    {NetworkConfig{Unknown: "deny", Allow: []string{"@github", "docs.example.com", "api.example.com:8443", "*.example.org"}, TCP: []string{"db.example.com:5432", "10.0.0.5:5432"}, Deny: []string{"gist.github.com", "10.0.0.5"}}, ""},
		"bad unknown":           {NetworkConfig{Unknown: "block"}, `"deny", "judge" or "allow"`},
		"capital unknown":       {NetworkConfig{Unknown: "Deny"}, `"deny", "judge" or "allow"`},
		"allow wildcard on tld": {NetworkConfig{Unknown: "deny", Allow: []string{"*.com"}}, "public suffix"},
		"allow amazonaws":       {NetworkConfig{Unknown: "deny", Allow: []string{"*.compute.amazonaws.com"}}, "customers of AWS"},
		"allow ip":              {NetworkConfig{Unknown: "deny", Allow: []string{"10.0.0.5"}}, "tcp"},
		"allow numeric":         {NetworkConfig{Unknown: "deny", Allow: []string{"127.1"}}, "tcp"},
		"allow scheme":          {NetworkConfig{Unknown: "deny", Allow: []string{"https://example.com"}}, "scheme"},
		"allow unknown preset":  {NetworkConfig{Unknown: "deny", Allow: []string{"@nope"}}, "no such preset"},
		"tcp no port":           {NetworkConfig{Unknown: "deny", TCP: []string{"db.example.com"}}, "needs a port"},
		"tcp ssh":               {NetworkConfig{Unknown: "deny", TCP: []string{"git.example.com:22"}}, "[[git.hosts]]"},
		"tcp ipv6":              {NetworkConfig{Unknown: "deny", TCP: []string{"[::1]:5432"}}, "IPv6"},
		"deny wildcard tld":     {NetworkConfig{Unknown: "deny", Deny: []string{"*.com"}}, "public suffix"},
		"credential name":       {NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"bad-name": {"a.example.com"}}}, "must match"},
		"credential aws":        {NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"AWS_SECRET_ACCESS_KEY": {"a.example.com"}}}, "AWS tools sign"},
		"credential wildcard":   {NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"T": {"*.example.com"}}}, "wildcard"},
		"credential ip":         {NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"T": {"10.0.0.5"}}}, "IP address"},
		"bad image":             {NetworkConfig{ProxyImage: "bad image"}, "proxy_image"},
		"image with dash":       {NetworkConfig{ProxyImage: "-v"}, "proxy_image"},
		"purpose newline":       {NetworkConfig{Unknown: "deny", Purpose: "a\nb"}, "purpose"},
		"threshold zero":        {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{Threshold: fptr(0)}}, "over 0"},
		"threshold over one":    {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{Threshold: fptr(1.01)}}, "over 0"},
		"threshold one":         {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{Threshold: fptr(1)}}, ""},
		"judge url ftp":         {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: "ftp://x.example.com"}}, "judge"},
		"judge url no host":     {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: "http://"}}, "judge"},
		"judge url bad port":    {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: "http://x.example.com:99999"}}, "judge"},
		"judge url user":        {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: "http://user:pw@x.example.com"}}, "a user name, a password"},
		"judge url ok":          {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: "https://judge.example.com:8443/x"}}, ""},
		"judge key name":        {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{Key: "JUDGE_API_KEY"}}, ""},
		"judge key not a name":  {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{Key: "sk-live-abc123"}}, "NAME of a variable"},
		"judge key with space":  {NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{Key: "A B"}}, "NAME of a variable"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Validate(&Config{Network: &tc.n})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// No message repeats a URL, an image reference or an entry that could hold a
// secret.
func TestNetworkErrorsNeverShowValues(t *testing.T) {
	for name, n := range map[string]NetworkConfig{
		"judge url":   {Unknown: "deny", Judge: &NetworkJudge{URL: "ftp://tok3n@x.example.com/?key=s3cr3t"}},
		"judge user":  {Unknown: "deny", Judge: &NetworkJudge{URL: "http://user:s3cr3t@x.example.com"}},
		"judge port":  {Unknown: "deny", Judge: &NetworkJudge{URL: "http://x.example.com:s3cr3t"}},
		"image":       {ProxyImage: "user:s3cr3t@registry.example.com/x"},
		"allow url":   {Unknown: "deny", Allow: []string{"https://user:s3cr3t@example.com"}},
		"tcp url":     {Unknown: "deny", TCP: []string{"user:s3cr3t@example.com:5432"}},
		"deny query":  {Unknown: "deny", Deny: []string{"example.com?token=s3cr3t"}},
		"credentials": {Unknown: "deny", Credentials: map[string][]string{"T": {"https://user:s3cr3t@example.com"}}},
	} {
		err := Validate(&Config{Network: &n})
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "tok3n") {
			t.Errorf("%s: the error shows the value: %v", name, err)
		}
	}
}

func TestValidateNetworkWithoutUnknown(t *testing.T) {
	for name, tc := range map[string]struct {
		n    *NetworkConfig
		want string
	}{
		"allow":              {&NetworkConfig{Allow: []string{"a.example.com"}}, "sets allow but has no unknown"},
		"several":            {&NetworkConfig{TCP: []string{"a.example.com:5432"}, Deny: []string{"b.example.com"}, Purpose: "x"}, "tcp, deny, purpose"},
		"credentials":        {&NetworkConfig{Credentials: map[string][]string{"T": {"a.example.com"}}}, "credentials"},
		"judge":              {&NetworkConfig{Judge: &NetworkJudge{URL: "http://x.example.com"}}, "judge"},
		"runtime socket":     {&NetworkConfig{AllowRuntimeSocket: bptr(true)}, "allow_runtime_socket"},
		"only the image":     {&NetworkConfig{ProxyImage: "mirror.example.com/proxy"}, ""},
		"only enabled":       {&NetworkConfig{Enabled: bptr(true)}, ""},
		"turned off":         {&NetworkConfig{Enabled: bptr(false), Allow: []string{"a.example.com"}}, ""},
		"enabled false only": {&NetworkConfig{Enabled: bptr(false)}, ""},
	} {
		err := ValidateMerged(&Config{Network: tc.n})
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
}

// One file needs nothing from the other.
func TestValidateNetworkOneFileNeedsNothingFromTheOther(t *testing.T) {
	project := &Config{Network: &NetworkConfig{Allow: []string{"docs.example.com"}}}
	if err := Validate(project); err != nil {
		t.Errorf("a project with allow and no unknown is valid on its own: %v", err)
	}
	if err := ValidateMerged(Merge(&Config{}, project)); err == nil {
		t.Error("allow with no unknown anywhere should stop")
	}
	global := &Config{Network: &NetworkConfig{Unknown: "deny"}}
	if err := ValidateMerged(Merge(global, project)); err != nil {
		t.Errorf("the global switch covers the project's allow: %v", err)
	}
}

func TestValidateNetworkJudge(t *testing.T) {
	for name, tc := range map[string]struct {
		n    *NetworkConfig
		want string
	}{
		"no judge":    {&NetworkConfig{Unknown: "judge", Purpose: "x"}, "no [network.judge] url"},
		"no url":      {&NetworkConfig{Unknown: "judge", Purpose: "x", Judge: &NetworkJudge{Threshold: fptr(0.5)}}, "no [network.judge] url"},
		"no purpose":  {&NetworkConfig{Unknown: "judge", Judge: &NetworkJudge{URL: "http://j.example.com"}}, "no purpose"},
		"complete":    {&NetworkConfig{Unknown: "judge", Purpose: "x", Judge: &NetworkJudge{URL: "http://j.example.com"}}, ""},
		"deny, extra": {&NetworkConfig{Unknown: "deny", Purpose: "x", Judge: &NetworkJudge{URL: "http://j.example.com"}}, ""},
	} {
		err := ValidateMerged(&Config{Network: tc.n})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
	// The url may come from the global file and the purpose from the project.
	g := &Config{Network: &NetworkConfig{Judge: &NetworkJudge{URL: "http://j.example.com"}}}
	p := &Config{Network: &NetworkConfig{Unknown: "judge", Purpose: "x"}}
	if err := ValidateMerged(Merge(g, p)); err != nil {
		t.Error(err)
	}
}

func TestValidateNetworkTCPAndAllowOverlap(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"db.example.com:5432"}}}
	p := &Config{Network: &NetworkConfig{TCP: []string{"DB.example.com:5432"}}}
	err := ValidateMerged(Merge(g, p))
	if err == nil || !strings.Contains(err.Error(), "in tcp") || !strings.Contains(err.Error(), "in allow") {
		t.Errorf("error = %v", err)
	}
	// Another port is another entry.
	p.Network.TCP = []string{"db.example.com:5433"}
	if err := ValidateMerged(Merge(g, p)); err != nil {
		t.Error(err)
	}
	// An entry in one file is the same.
	one := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"db.example.com:5432"}, TCP: []string{"db.example.com:5432"}}}
	if err := ValidateMerged(one); err == nil {
		t.Error("one file with both should stop")
	}
}

// The same entry in allow and deny of one file is refused, however it is
// spelled, and it is only caught per file: a project may deny what the
// global file allows.
func TestAllowAndDenyInOneFile(t *testing.T) {
	same := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"Docs.Example.com"}, Deny: []string{"docs.example.com."}}}
	for name, c := range map[string]*Config{"allow and deny": same} {
		err := ValidateNetworkFiles(c, &Config{})
		if err == nil || !strings.Contains(err.Error(), "in allow and in deny") || !strings.Contains(err.Error(), "global config") {
			t.Errorf("%s as the global file: %v", name, err)
		}
		err = ValidateNetworkFiles(&Config{}, c)
		if err == nil || !strings.Contains(err.Error(), "project config") {
			t.Errorf("%s as the project file: %v", name, err)
		}
	}
	for _, pair := range [][2]string{{"@github", "@github"}, {"*.example.org", "*.example.org"}, {"example.com:8443", "example.com:8443"}} {
		c := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{pair[0]}, Deny: []string{pair[1]}}}
		if ValidateNetworkFiles(c, &Config{}) == nil {
			t.Errorf("%v: accepted", pair)
		}
	}
	// A carve out is a different entry, so it is fine.
	carve := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"*.example.org", "@github"}, Deny: []string{"private.example.org", "gist.github.com", "example.org"}}}
	if err := ValidateNetworkFiles(carve, &Config{}); err != nil {
		t.Error(err)
	}
	// tcp that deny refuses, in one file.
	tcp := &Config{Network: &NetworkConfig{Unknown: "deny", TCP: []string{"db.example.com:5432"}, Deny: []string{"db.example.com"}}}
	if err := ValidateNetworkFiles(tcp, &Config{}); err == nil || !strings.Contains(err.Error(), "in tcp") {
		t.Errorf("tcp and deny: %v", err)
	}
	// Across files it is legitimate, and the merged check does not fire.
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"docs.example.com"}, TCP: []string{"db.example.com:5432"}}}
	p := &Config{Network: &NetworkConfig{Deny: []string{"docs.example.com", "db.example.com"}}}
	if err := ValidateNetworkFiles(g, p); err != nil {
		t.Error(err)
	}
	if err := ValidateMerged(Merge(g, p)); err != nil {
		t.Errorf("a project that denies a global allow: %v", err)
	}
	if err := ValidateMerged(Merge(p, g)); err != nil {
		t.Errorf("a global deny of a project allow: %v", err)
	}
}

func credCfg(creds map[string][]string) *NetworkConfig {
	return &NetworkConfig{Unknown: "deny", Allow: []string{"@github", "@npm"}, Credentials: creds}
}

// A name in [network.credentials] and in passthrough_vars or [environment]
// stops the launch, inside one file and between two, and the message names the
// files and no value.
func TestCredentialClashes(t *testing.T) {
	creds := map[string][]string{"GH_TOKEN": {"github.com"}}
	cases := map[string]struct {
		global, project *Config
		wantAll         []string
	}{
		"passthrough, same file (project)": {&Config{}, &Config{Network: credCfg(creds), PassthroughVars: []string{"GH_TOKEN"}}, []string{"passthrough_vars (project config)", "[network.credentials] (project config)"}},
		"passthrough, same file (global)":  {&Config{Network: credCfg(creds), PassthroughVars: []string{"GH_TOKEN"}}, &Config{}, []string{"passthrough_vars (global config)", "(global config)"}},
		"global passthrough, project cred": {&Config{PassthroughVars: []string{"GH_TOKEN"}}, &Config{Network: credCfg(creds)}, []string{"[network.credentials] (project config)", "passthrough_vars (global config)"}},
		"project passthrough, global cred": {&Config{Network: credCfg(creds)}, &Config{PassthroughVars: []string{"GH_TOKEN"}}, []string{"[network.credentials] (global config)", "passthrough_vars (project config)"}},
		"environment, same file":           {&Config{}, &Config{Network: credCfg(creds), Environment: map[string]string{"GH_TOKEN": "x"}}, []string{"[environment] (project config)"}},
		"global environment, project cred": {&Config{Environment: map[string]string{"GH_TOKEN": "x"}}, &Config{Network: credCfg(creds)}, []string{"[environment] (global config)", "[network.credentials] (project config)"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateMerged(Merge(tc.global, tc.project))
			if err == nil || !strings.Contains(err.Error(), "Remove it from one of them") {
				t.Fatalf("error = %v", err)
			}
			for _, w := range tc.wantAll {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error lacks %q: %v", w, err)
				}
			}
		})
	}
	// Without origins, the message still stops the launch.
	err := ValidateMerged(&Config{Network: credCfg(creds), PassthroughVars: []string{"GH_TOKEN"}})
	if err == nil || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Errorf("no origins: %v", err)
	}
	// A different name is fine.
	if err := ValidateMerged(&Config{Network: credCfg(creds), PassthroughVars: []string{"OTHER"}, Environment: map[string]string{"X": "y"}}); err != nil {
		t.Error(err)
	}
	// A section that is turned off needs nothing.
	off := credCfg(creds)
	off.Enabled = bptr(false)
	if err := ValidateMerged(&Config{Network: off, PassthroughVars: []string{"GH_TOKEN"}}); err != nil {
		t.Error(err)
	}
}

func TestCredentialHostsMustBeCovered(t *testing.T) {
	for name, tc := range map[string]struct {
		n    *NetworkConfig
		cfg  Config
		want string
	}{
		"covered by a preset":          {credCfg(map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}}), Config{}, ""},
		"covered by the agent":         {&NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"ANTHROPIC_API_KEY": {"api.anthropic.com"}}}, Config{Agent: "claude"}, ""},
		"agent default":                {&NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"K": {"api.anthropic.com"}}}, Config{}, ""},
		"connector host, off":          {&NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"K": {"mcp-proxy.anthropic.com"}}}, Config{}, "does not cover"},
		"connector host, on":           {&NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"K": {"mcp-proxy.anthropic.com"}}}, Config{AccountConnectors: ConnectorsAll()}, ""},
		"covered by mcp":               {&NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"K": {"mcp.example.com"}}}, Config{MCP: []string{"r"}, MCPServers: map[string]MCPServer{"r": {URL: "https://mcp.example.com/x"}}}, ""},
		"covered by a wildcard":        {&NetworkConfig{Unknown: "deny", Allow: []string{"*.example.org"}, Credentials: map[string][]string{"K": {"a.example.org"}}}, Config{}, ""},
		"covered on a port":            {&NetworkConfig{Unknown: "deny", Allow: []string{"api.example.org:8443"}, Credentials: map[string][]string{"K": {"api.example.org"}}}, Config{}, ""},
		"not covered":                  {credCfg(map[string][]string{"T": {"evil.example.com"}}), Config{}, "evil.example.com, which allow does not cover"},
		"unknown allow does not cover": {&NetworkConfig{Unknown: "allow", Credentials: map[string][]string{"T": {"x.example.com"}}}, Config{}, "does not cover"},
		"denied":                       {&NetworkConfig{Unknown: "deny", Allow: []string{"@github"}, Deny: []string{"api.github.com"}, Credentials: map[string][]string{"T": {"api.github.com"}}}, Config{}, "does not cover"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.Network = tc.n
			err := ValidateMerged(&cfg)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestMissingCredentialValues(t *testing.T) {
	set := map[string]bool{"A": true, "C": true}
	has := func(n string) bool { return set[n] }
	if got := MissingCredentialValues([]string{"C", "B", "A", "D", "B"}, has); !slices.Equal(got, []string{"B", "D"}) {
		t.Errorf("missing = %v", got)
	}
	if err := CheckCredentialValues([]string{"A", "C"}, has); err != nil {
		t.Error(err)
	}
	err := CheckCredentialValues([]string{"D", "B"}, has)
	if err == nil || !strings.Contains(err.Error(), "B, D") {
		t.Errorf("error = %v", err)
	}
	if err := CheckCredentialValues(nil, has); err != nil {
		t.Error(err)
	}
	n := &NetworkConfig{Credentials: map[string][]string{"B": {"x.example.com"}, "A": {"x.example.com"}}}
	if got := n.CredentialNames(); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("names = %v", got)
	}
	var none *NetworkConfig
	if none.CredentialNames() != nil || none.On() || none.JudgeThreshold() != DefaultJudgeThreshold {
		t.Error("a nil section is safe")
	}
}

func TestNetworkSaveAndLoad(t *testing.T) {
	cfg := &Config{Agent: "claude", Network: &NetworkConfig{
		Enabled: bptr(true), Unknown: "judge",
		Allow: []string{"@github", "docs.example.com"}, TCP: []string{"10.20.0.15:5432"}, Deny: []string{"gist.github.com"},
		AllowRuntimeSocket: bptr(false), Purpose: "Triage and refine tickets.",
		ProxyImage:  "artifactory.example.com/docker-remote/skwashd/ccodolo-proxy",
		Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}},
		Judge:       &NetworkJudge{URL: "http://host.docker.internal:8000", Threshold: fptr(1)},
	}}
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, cfg) {
		t.Errorf("round trip differs\n got: %+v\nwant: %+v", got.Network, cfg.Network)
	}
}

// A config without [network] is saved byte for byte as it was before the
// section existed, and a section that has only proxy_image is not on.
func TestSaveWithoutNetworkIsUnchanged(t *testing.T) {
	tmux := true
	cfg := &Config{
		Agent: "claude", Runtime: "docker", Tmux: &tmux,
		Tools:           map[string]string{"python": "3.12"},
		Volumes:         []Volume{{Host: "/a", Container: "/b"}},
		Environment:     map[string]string{"A": "b"},
		PassthroughVars: []string{"X"}, Ports: []string{"80"}, MCP: []string{},
	}
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	// Captured before the [network] section was added.
	want := "agent = \"claude\"\nruntime = \"docker\"\ntmux = true\npassthrough_vars = [\"X\"]\nports = [\"80\"]\nmcp = []\n\n[tools]\n  python = \"3.12\"\n\n[build]\n\n[[volumes]]\n  host = \"/a\"\n  container = \"/b\"\n\n[environment]\n  A = \"b\"\n"
	if string(got) != want {
		t.Errorf("saved config changed:\n%q\nwant\n%q", got, want)
	}
	cfg.Network = &NetworkConfig{ProxyImage: "mirror.example.com/proxy"}
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path)
	if !strings.Contains(string(got), "[network]") || !strings.Contains(string(got), `proxy_image = "mirror.example.com/proxy"`) || cfg.NetworkEnabled() {
		t.Errorf("a section with only the image:\n%s", got)
	}
}

func TestLoadNetworkFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	text := `[network]
unknown = "judge"
allow = ["@github", "docs.example.com", "api.example.com:8443"]
tcp = ["primary.db.example.com:5432", "10.20.0.15:5432"]
deny = ["gist.github.com"]
purpose = "Triage and refine tickets."
proxy_image = "artifactory.example.com/docker-remote/skwashd/ccodolo-proxy"

[network.credentials]
GH_TOKEN = ["github.com", "api.github.com"]

[network.judge]
url = "http://host.docker.internal:8000"
threshold = 0.9
`
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.Network
	if n.Unknown != "judge" || len(n.Allow) != 3 || len(n.TCP) != 2 || n.Credentials["GH_TOKEN"][1] != "api.github.com" || n.JudgeThreshold() != 0.9 || n.Judge.URL == "" {
		t.Errorf("network = %+v", n)
	}
	if err := ValidateMerged(cfg); err != nil {
		t.Error(err)
	}
	// An unknown key in [network] is an error, not silently dropped.
	if err := os.WriteFile(path, []byte("[network]\nunknwon = \"deny\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFile(path); err == nil || !strings.Contains(err.Error(), "unknwon") {
		t.Errorf("unknown key error = %v", err)
	}
}

// Load catches what a merge would hide, on every path that uses it.
func TestLoadCatchesAllowAndDenyInOneFile(t *testing.T) {
	bad := "[network]\nunknown = \"deny\"\nallow = [\"docs.example.com\"]\ndeny = [\"docs.example.com\"]\n"
	for _, where := range []string{"global", "project"} {
		t.Run(where, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			project := filepath.Join(home, ".ccodolo", "projects", "demo")
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, "ccodolo.toml")
			if where == "global" {
				path = filepath.Join(home, ".ccodolo", "ccodolo.toml")
				if err := os.WriteFile(filepath.Join(project, "ccodolo.toml"), []byte("agent = \"claude\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(project)
			if err == nil || !strings.Contains(err.Error(), "in allow and in deny") || !strings.Contains(err.Error(), where+" config") {
				t.Errorf("Load error = %v", err)
			}
		})
	}
}

// proxy_image takes what gateway_image takes: one function checks both.
func TestProxyImageValidatedLikeGatewayImage(t *testing.T) {
	for _, ref := range []string{"registry.example.com:5000/path/name", "mirror.example.com/proxy:1.2", "artifactory.example.com/docker-remote/skwashd/ccodolo-proxy", "name@sha256:" + strings.Repeat("a", 64)} {
		if validImageRef(ref) != (Validate(&Config{Network: &NetworkConfig{ProxyImage: ref}}) == nil) {
			t.Errorf("proxy_image and validImageRef disagree on %q", ref)
		}
	}
	for _, ref := range []string{"has space", "-flag", "reg/UPPER", "a\nb", "http://x"} {
		if Validate(&Config{Network: &NetworkConfig{ProxyImage: ref}}) == nil {
			t.Errorf("proxy_image %q accepted", ref)
		}
	}
}

func TestNetworkInputIsPure(t *testing.T) {
	cfg := &Config{Agent: "copilot", Network: &NetworkConfig{Unknown: "deny", Allow: []string{"a.example.com"}, Judge: &NetworkJudge{URL: "http://j.example.com", Threshold: fptr(0.7)}},
		MCP: []string{"remote", "local", GitHubMCPServer, "missing"}, MCPServers: map[string]MCPServer{"remote": {URL: "https://m.example.com/x"}, "local": {Command: "x"}}}
	in, err := cfg.NetworkInput()
	if err != nil {
		t.Fatal(err)
	}
	if in.Agent != "copilot" || in.Hosts.Observed || in.Connectors || in.JudgeThreshold != 0.7 || in.JudgeURL == "" {
		t.Errorf("input = %+v", in)
	}
	if len(in.MCPServers) != 2 || in.MCPServers[0] != (netpolicy.MCPServer{Name: "remote", URL: "https://m.example.com/x"}) || in.MCPServers[1].URL != "" {
		t.Errorf("mcp servers = %+v", in.MCPServers)
	}
	cfg.Agent = "nope"
	if _, err := cfg.NetworkInput(); err == nil {
		t.Error("an unknown agent should fail")
	}
	cfg.Agent = ""
	if in, _ := cfg.NetworkInput(); in.Agent != "claude" || !in.Hosts.Observed {
		t.Errorf("the default agent is claude: %+v", in)
	}
}

// A project removes a global credential with an empty list, as push = [] does
// for a git host. Anywhere else an empty list is an error.
func TestProjectRemovesGlobalCredential(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"@github", "@npm"}, Credentials: map[string][]string{"GH_TOKEN": {"github.com"}, "NPM_TOKEN": {"registry.npmjs.org"}}}}
	p := &Config{Network: &NetworkConfig{Credentials: map[string][]string{"GH_TOKEN": {}}, Deny: []string{"github.com"}}}
	if err := ValidateNetworkFiles(g, p); err != nil {
		t.Fatal(err)
	}
	m := Merge(g, p)
	if !reflect.DeepEqual(m.Network.Credentials, map[string][]string{"NPM_TOKEN": {"registry.npmjs.org"}}) {
		t.Errorf("credentials = %v", m.Network.Credentials)
	}
	if err := ValidateMerged(m); err != nil {
		t.Errorf("a project that removes a credential and denies its host: %v", err)
	}
	if !slices.Equal(m.NetworkOrigins.RemovedCredentials["GH_TOKEN"], []string{"github.com"}) {
		t.Errorf("origins = %+v", m.NetworkOrigins)
	}
	// Removing the only one leaves none.
	only := &Config{Network: &NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"GH_TOKEN": {"api.github.com"}}}}
	m = Merge(only, &Config{Network: &NetworkConfig{Credentials: map[string][]string{"GH_TOKEN": {}}}})
	if m.Network.Credentials != nil || m.NetworkOrigins.Credentials != nil {
		t.Errorf("credentials = %v", m.Network.Credentials)
	}
	// Nothing to remove, or an empty list in the global file, is an error that says why.
	for name, c := range map[string][2]*Config{
		"no global":    {{}, p},
		"other global": {{Network: &NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"OTHER": {"a.example.com"}}}}, p},
		"global empty": {{Network: &NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"GH_TOKEN": {}}}}, &Config{}},
	} {
		err := ValidateNetworkFiles(c[0], c[1])
		if err == nil || !strings.Contains(err.Error(), "has no hosts") || !strings.Contains(err.Error(), "GH_TOKEN") {
			t.Errorf("%s: ValidateNetworkFiles = %v", name, err)
		}
	}
	// A path that only merges still refuses an empty list nothing removed.
	if err := ValidateMerged(Merge(&Config{}, &Config{Network: &NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"GH_TOKEN": {}}}})); err == nil || !strings.Contains(err.Error(), "has no hosts") {
		t.Errorf("ValidateMerged = %v", err)
	}
	// A project file on its own is valid: it needs the global file only to mean something.
	if err := Validate(p); err != nil {
		t.Error(err)
	}
}

func TestWriteAnnotatedShowsRemovedCredential(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"@github"}, Credentials: map[string][]string{"GH_TOKEN": {"github.com"}, "NPM_TOKEN": {"registry.npmjs.org"}}}}
	p := &Config{Network: &NetworkConfig{Credentials: map[string][]string{"GH_TOKEN": {}}}}
	var b strings.Builder
	if err := WriteAnnotated(&b, g, p, Merge(g, p)); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, `# GH_TOKEN removed by the project (global: ["github.com"])`) || !strings.Contains(out, `NPM_TOKEN = ["registry.npmjs.org"]  # global`) || strings.Contains(out, "GH_TOKEN = [") {
		t.Errorf("dump:\n%s", out)
	}
}

// Build runs whenever the section is on, so a remote server url that gives no
// host is a warning in both cases and never stops a launch.
func TestMCPURLWithoutHostNeverStops(t *testing.T) {
	for name, creds := range map[string]map[string][]string{"no credential": nil, "with a credential": {"GH_TOKEN": {"github.com"}}} {
		cfg := &Config{
			MCP:        []string{"r"},
			MCPServers: map[string]MCPServer{"r": {URL: "$MCP_URL"}},
			Network:    &NetworkConfig{Unknown: "deny", Allow: []string{"@github"}, Credentials: creds},
		}
		if err := ValidateMerged(cfg); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		in, _ := cfg.NetworkInput()
		p, err := netpolicy.Build(in)
		if err != nil || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "mcp server r") || strings.Contains(p.Warnings[0], "MCP_URL") {
			t.Errorf("%s: warnings = %v, %v", name, p.Warnings, err)
		}
	}
}

// A credential name that is not a name is not shown, in case it is a token.
func TestInvalidCredentialNameNotShown(t *testing.T) {
	err := Validate(&Config{Network: &NetworkConfig{Unknown: "deny", Credentials: map[string][]string{"ghp_live-token-value": {"github.com"}}}})
	if err == nil || strings.Contains(err.Error(), "ghp_") || !strings.Contains(err.Error(), "[network.credentials]") || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Errorf("error = %v", err)
	}
	err = Validate(&Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"ghp_abc123"}}})
	if err == nil || strings.Contains(err.Error(), "ghp_") {
		t.Errorf("allow error = %v", err)
	}
	err = Validate(&Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"docs.example.com/path"}}})
	if err == nil || !strings.Contains(err.Error(), "leave off the path") {
		t.Errorf("a mistyped host: %v", err)
	}
}

func TestJudgeURLRefusesQueryAndFragment(t *testing.T) {
	for _, u := range []string{"http://j.example.com/?key=s3cr3t", "http://j.example.com/#s3cr3t", "http://j.example.com/x?", "http://u:s3cr3t@j.example.com"} {
		err := Validate(&Config{Network: &NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: u}}})
		if err == nil || strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "[secrets]") {
			t.Errorf("%s: error = %v", u, err)
		}
	}
}

func TestDumpJudgeURL(t *testing.T) {
	if dumpJudgeURL("http://host.docker.internal:8000/x") != "http://host.docker.internal:8000/x" || dumpJudgeURL("") != "" {
		t.Error("a plain URL is printed")
	}
	for _, u := range []string{"http://u:s3cr3t@x.example.com", "http://x.example.com/?k=s3cr3t", "http://x.example.com/#s3cr3t", "http://x.example.com/?"} {
		if got := dumpJudgeURL(u); got != judgeURLHidden {
			t.Errorf("dumpJudgeURL(%q) = %q", u, got)
		}
	}
}

// The judge's key is a name. A name that is also a variable that reaches the agent is a mistake that would
// hand the key to it, and the error names the variable and the list, never a value.
func TestJudgeKeyClashes(t *testing.T) {
	judge := func() *NetworkConfig {
		return &NetworkConfig{Unknown: "judge", Purpose: "x", Judge: &NetworkJudge{URL: "https://judge.example.com", Key: "JUDGE_API_KEY"}}
	}
	for name, tc := range map[string]struct {
		cfg  Config
		want string
	}{
		"passthrough": {Config{PassthroughVars: []string{"JUDGE_API_KEY"}}, "passthrough_vars"},
		"environment": {Config{Environment: map[string]string{"JUDGE_API_KEY": "x"}}, "[environment]"},
		"credentials": {Config{}, "[network.credentials]"},
		"none":        {Config{PassthroughVars: []string{"OTHER"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc.cfg.Network = judge()
			if tc.want == "[network.credentials]" {
				tc.cfg.Network.Credentials = map[string][]string{"JUDGE_API_KEY": {"api.example.com"}}
				tc.cfg.Network.Allow = []string{"api.example.com"}
			}
			err := ValidateMerged(&tc.cfg)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "JUDGE_API_KEY") {
				t.Errorf("err = %v", err)
			}
		})
	}
	// With unknown = "deny" the key is not used, so it clashes with nothing.
	c := Config{PassthroughVars: []string{"JUDGE_API_KEY"}, Network: judge()}
	c.Network.Unknown = "deny"
	if err := ValidateMerged(&c); err != nil {
		t.Errorf("a key that is not used: %v", err)
	}
}

func TestJudgeKeyMergesAndIsDumped(t *testing.T) {
	g := Config{Network: &NetworkConfig{Unknown: "deny", Judge: &NetworkJudge{URL: "https://j.example.com", Key: "G_KEY"}}}
	p := Config{Network: &NetworkConfig{Judge: &NetworkJudge{Key: "P_KEY"}}}
	m := Merge(&g, &p)
	if m.Network.Judge.Key != "P_KEY" || m.NetworkOrigin("judge.key") != OriginProject {
		t.Errorf("key = %q from %s", m.Network.Judge.Key, m.NetworkOrigin("judge.key"))
	}
	if m := Merge(&g, &Config{}); m.Network.Judge.Key != "G_KEY" || m.NetworkOrigin("judge.key") != OriginGlobal {
		t.Errorf("key = %q from %s", m.Network.Judge.Key, m.NetworkOrigin("judge.key"))
	}
}

// proxy_memory is read like the top level memory key, replaces the global value, does
// not turn [network] on, and cannot be under the proxy's baseline.
func TestProxyMemory(t *testing.T) {
	for _, ok := range []string{"501m", "3g", "4gb", "4341M", "1048576k"} {
		if err := Validate(&Config{Network: &NetworkConfig{ProxyMemory: ok}}); err != nil {
			t.Errorf("proxy_memory %q: %v", ok, err)
		}
	}
	for v, want := range map[string]string{
		"4":                     "must be a number with a k, m, or g suffix",
		"4 g":                   "must be a number",
		"-1g":                   "must be a number",
		"500m":                  "under 501 MiB",
		"1g500":                 "must be a number",
		"1k":                    "A proxy that runs out of memory is killed, and the session loses its web access",
		"99999999999999999999g": "must be a number",
	} {
		err := Validate(&Config{Network: &NetworkConfig{ProxyMemory: v}})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("proxy_memory %q: error %v, want it to say %q", v, err, want)
		}
	}
	// The same value is valid for memory and for proxy_memory, apart from the floor.
	for _, v := range []string{"4g", "512M", "4gb", "x", "4", "1.5g"} {
		if ValidMemory(v) != (Validate(&Config{Memory: v}) == nil) {
			t.Errorf("memory and ValidMemory disagree on %q", v)
		}
	}
	// It does not turn [network] on, and needs no unknown.
	cfg := &Config{Network: &NetworkConfig{ProxyMemory: "4g"}}
	if cfg.NetworkEnabled() {
		t.Error("proxy_memory turned [network] on")
	}
	if err := ValidateMerged(cfg); err != nil {
		t.Errorf("proxy_memory alone is refused: %v", err)
	}
	// The project replaces the global value, and the dump says where it came from.
	g := &Config{Network: &NetworkConfig{Unknown: "deny", ProxyMemory: "3g"}}
	p := &Config{Network: &NetworkConfig{ProxyMemory: "4g"}}
	m := Merge(g, p)
	if m.Network.ProxyMemory != "4g" || m.NetworkOrigins.Fields["proxy_memory"] != OriginProject {
		t.Errorf("merged = %q from %v", m.Network.ProxyMemory, m.NetworkOrigins.Fields["proxy_memory"])
	}
	if m := Merge(g, &Config{}); m.Network.ProxyMemory != "3g" || m.NetworkOrigins.Fields["proxy_memory"] != OriginGlobal {
		t.Errorf("kept = %q from %v", m.Network.ProxyMemory, m.NetworkOrigins.Fields["proxy_memory"])
	}
}

func TestMemoryBytes(t *testing.T) {
	for v, want := range map[string]int64{"1k": 1 << 10, "512M": 512 << 20, "4gb": 4 << 30, "501m": 501 << 20} {
		if got, ok := MemoryBytes(v); !ok || got != want {
			t.Errorf("MemoryBytes(%q) = %d, %v, want %d", v, got, ok, want)
		}
	}
	for _, v := range []string{"", "4", "g", "4x", "99999999999999999999g", "9999999999999g"} {
		if _, ok := MemoryBytes(v); ok {
			t.Errorf("MemoryBytes(%q) accepted", v)
		}
	}
}

// max_connections is a whole number from 8 to 128, with 0 (unset) meaning the default of 64. It
// replaces the global value, shows its origin in dump, does not turn [network] on, and can
// be set with no unknown.
func TestMaxConnections(t *testing.T) {
	for _, ok := range []int{0, 8, 16, 64, 128} {
		if err := Validate(&Config{Network: &NetworkConfig{MaxConnections: ok}}); err != nil {
			t.Errorf("max_connections %d: %v", ok, err)
		}
	}
	for _, bad := range []int{-64, -1, 1, 7, 129, 256, 100000} {
		err := Validate(&Config{Network: &NetworkConfig{MaxConnections: bad}})
		if err == nil || !strings.Contains(err.Error(), "max_connections") {
			t.Errorf("max_connections %d: error %v", bad, err)
		}
	}
	if err := Validate(&Config{Network: &NetworkConfig{MaxConnections: 7}}); err == nil || !strings.Contains(err.Error(), "from 8 to 128") {
		t.Errorf("a number under the least: %v", err)
	}
	// It is read from TOML, and does not turn [network] on or need unknown.
	cfg := &Config{Network: &NetworkConfig{MaxConnections: 16}}
	if cfg.NetworkEnabled() {
		t.Error("max_connections turned [network] on")
	}
	if err := ValidateMerged(cfg); err != nil {
		t.Errorf("max_connections alone is refused: %v", err)
	}
	if cfg.Network.Connections() != 16 || (*NetworkConfig)(nil).Connections() != 0 || (&NetworkConfig{}).Connections() != 0 {
		t.Error("Connections")
	}
	// The project replaces the global value, and the dump says where it came from.
	g := &Config{Network: &NetworkConfig{Unknown: "deny", MaxConnections: 16}}
	p := &Config{Network: &NetworkConfig{MaxConnections: 32}}
	m := Merge(g, p)
	if m.Network.MaxConnections != 32 || m.NetworkOrigins.Fields["max_connections"] != OriginProject {
		t.Errorf("merged = %d from %v", m.Network.MaxConnections, m.NetworkOrigins.Fields["max_connections"])
	}
	if m := Merge(g, &Config{}); m.Network.MaxConnections != 16 || m.NetworkOrigins.Fields["max_connections"] != OriginGlobal {
		t.Errorf("kept = %d from %v", m.Network.MaxConnections, m.NetworkOrigins.Fields["max_connections"])
	}
	if m := Merge(&Config{}, p); m.Network.MaxConnections != 32 {
		t.Errorf("project alone = %d", m.Network.MaxConnections)
	}
	var b strings.Builder
	if err := WriteAnnotated(&b, g, &Config{}, Merge(g, &Config{})); err != nil || !strings.Contains(b.String(), "max_connections = 16  # global") {
		t.Errorf("dump: %v\n%s", err, b.String())
	}
	// Unset it is not written.
	b.Reset()
	g2 := &Config{Network: &NetworkConfig{Unknown: "deny"}}
	if err := WriteAnnotated(&b, g2, &Config{}, Merge(g2, &Config{})); err != nil || strings.Contains(b.String(), "max_connections") {
		t.Errorf("dump with none: %v\n%s", err, b.String())
	}
}

// Only the names that sign and are never sent are refused as credentials, and the message says
// where the key pair can go. A bearer token is not.
func TestAWSSigningVars(t *testing.T) {
	for _, n := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		if !IsAWSSigningVar(n) {
			t.Errorf("%s is not refused", n)
		}
		if err := Validate(&Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"a.example.com"}, Credentials: map[string][]string{n: {"a.example.com"}}}}); err == nil {
			t.Errorf("%s was accepted as a credential", n)
		} else if !strings.Contains(err.Error(), "[secrets]") || !strings.Contains(err.Error(), "AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY") {
			t.Errorf("the message for %s does not point to [secrets] for the key pair: %v", n, err)
		}
	}
	for _, n := range []string{"AWS_BEARER_TOKEN_BEDROCK", "AWS_REGION", "AWS_PROFILE"} {
		if IsAWSSigningVar(n) {
			t.Errorf("%s is refused", n)
		}
	}
	cfg := &Config{Network: &NetworkConfig{Unknown: "deny", Allow: []string{"bedrock-runtime.us-east-1.amazonaws.com"}, Credentials: map[string][]string{"AWS_BEARER_TOKEN_BEDROCK": {"bedrock-runtime.us-east-1.amazonaws.com"}}}}
	if err := Validate(cfg); err != nil {
		t.Errorf("a bearer token as a credential: %v", err)
	}
}
