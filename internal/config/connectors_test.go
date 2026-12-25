package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestAccountConnectorsSaveLoad(t *testing.T) {
	tests := []struct {
		name string
		in   *AccountConnectors
		line string
	}{
		{"missing", nil, ""},
		{"true", ConnectorsAll(), "account_connectors = true"},
		{"false", ConnectorsNone(), "account_connectors = false"},
		{"empty list", ConnectorsList(), "account_connectors = []"},
		{"names", ConnectorsList("HubSpot", "Gmail 72fb64fa", `Odd "name"`), `account_connectors = ["HubSpot", "Gmail 72fb64fa", "Odd \"name\""]`},
	}
	for _, tt := range tests {
		for _, withTables := range []bool{false, true} {
			t.Run(tt.name+map[bool]string{false: "", true: " with tables"}[withTables], func(t *testing.T) {
				in := &Config{AccountConnectors: tt.in}
				if withTables {
					in.Tools = map[string]string{"python": ""}
					in.MCPServers = map[string]MCPServer{"x": {Command: "x"}}
				}
				path := filepath.Join(t.TempDir(), "ccodolo.toml")
				if err := Save(in, path); err != nil {
					t.Fatal(err)
				}
				data, _ := readTestFile(t, path)
				if tt.in == nil {
					if strings.Contains(data, "account_connectors") {
						t.Errorf("a missing value was written:\n%s", data)
					}
				} else {
					i := strings.Index(data, tt.line)
					if i < 0 {
						t.Fatalf("file lacks %q:\n%s", tt.line, data)
					}
					if table := strings.Index(data, "\n["); table >= 0 && i > table {
						t.Errorf("key is after the first table:\n%s", data)
					}
				}
				got, err := loadFile(path)
				if err != nil {
					t.Fatalf("%v\n%s", err, data)
				}
				if !reflect.DeepEqual(got.AccountConnectors, tt.in) {
					t.Errorf("got %#v, want %#v\n%s", got.AccountConnectors, tt.in, data)
				}
				if withTables && (got.Tools["python"] != "" || got.MCPServers["x"].Command != "x") {
					t.Errorf("tables were damaged:\n%s", data)
				}
			})
		}
	}
}

func TestAccountConnectorsDecodeErrors(t *testing.T) {
	for name, src := range map[string]string{
		"string":      `account_connectors = "all"`,
		"number":      `account_connectors = 1`,
		"mixed array": `account_connectors = ["a", 1]`,
		"bool array":  `account_connectors = [true]`,
	} {
		t.Run(name, func(t *testing.T) {
			var cfg Config
			_, err := toml.Decode(src, &cfg)
			if err == nil || !strings.Contains(err.Error(), "account_connectors") {
				t.Errorf("got %v, want an error naming account_connectors", err)
			}
		})
	}
}

func TestAccountConnectorsHelpersNilSafe(t *testing.T) {
	var c *AccountConnectors
	if c.IsAll() || c.IsList() || c.List() != nil {
		t.Error("nil pointer is not off")
	}
	l := ConnectorsList("a")
	l.List()[0] = "changed"
	if l.Names[0] != "a" {
		t.Error("List returned the backing array")
	}
}

func TestMergeAccountConnectors(t *testing.T) {
	tests := []struct {
		name            string
		global, project *AccountConnectors
		want            *AccountConnectors
		origins         []StepOrigin
	}{
		{"both missing", nil, nil, nil, nil},
		{"global true, project missing", ConnectorsAll(), nil, ConnectorsAll(), nil},
		{"global false, project missing", ConnectorsNone(), nil, ConnectorsNone(), nil},
		{"global empty, project missing", ConnectorsList(), nil, ConnectorsList(), nil},
		{"global names, project missing", ConnectorsList("a", "b"), nil, ConnectorsList("a", "b"), []StepOrigin{OriginGlobal, OriginGlobal}},
		{"missing, project false", nil, ConnectorsNone(), ConnectorsNone(), nil},
		{"names, project false", ConnectorsList("a"), ConnectorsNone(), ConnectorsNone(), nil},
		{"true, project false", ConnectorsAll(), ConnectorsNone(), ConnectorsNone(), nil},
		{"names, project empty", ConnectorsList("a"), ConnectorsList(), ConnectorsList(), nil},
		{"true, project empty", ConnectorsAll(), ConnectorsList(), ConnectorsList(), nil},
		{"missing, project true", nil, ConnectorsAll(), ConnectorsAll(), nil},
		{"false, project true", ConnectorsNone(), ConnectorsAll(), ConnectorsAll(), nil},
		{"names, project true", ConnectorsList("a"), ConnectorsAll(), ConnectorsAll(), nil},
		{"names, project names", ConnectorsList("a", "b"), ConnectorsList("c", "b"), ConnectorsList("a", "b", "c"),
			[]StepOrigin{OriginGlobal, OriginGlobal, OriginProject}},
		{"empty, project names", ConnectorsList(), ConnectorsList("c"), ConnectorsList("c"), []StepOrigin{OriginProject}},
		{"true, project names", ConnectorsAll(), ConnectorsList("c"), ConnectorsList("c"), []StepOrigin{OriginProject}},
		{"false, project names", ConnectorsNone(), ConnectorsList("c"), ConnectorsList("c"), []StepOrigin{OriginProject}},
		{"missing, project names", nil, ConnectorsList("c"), ConnectorsList("c"), []StepOrigin{OriginProject}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, p := tt.global.clone(), tt.project.clone()
			merged := Merge(&Config{AccountConnectors: g}, &Config{AccountConnectors: p})
			if !reflect.DeepEqual(merged.AccountConnectors, tt.want) {
				t.Errorf("got %#v, want %#v", merged.AccountConnectors, tt.want)
			}
			if len(merged.ConnectorOrigins) != len(tt.origins) {
				t.Fatalf("origins %v, want %v", merged.ConnectorOrigins, tt.origins)
			}
			for i, o := range tt.origins {
				if got := merged.ConnectorOrigin(i); got != o {
					t.Errorf("origin %d: got %s, want %s", i, got, o)
				}
			}
			// No aliasing: change the result, the inputs stay as they were.
			if ac := merged.AccountConnectors; ac != nil {
				if ac == g || ac == p {
					t.Error("Merge returned a pointer into an input")
				}
				for i := range ac.Names {
					ac.Names[i] = "changed"
				}
				ac.All = !ac.All
			}
			if !reflect.DeepEqual(g, tt.global) || !reflect.DeepEqual(p, tt.project) {
				t.Errorf("Merge changed an input: %#v %#v", g, p)
			}
		})
	}
}

func TestValidateAccountConnectors(t *testing.T) {
	tests := []struct {
		name  string
		value *AccountConnectors
		want  string
	}{
		{"missing", nil, ""},
		{"true", ConnectorsAll(), ""},
		{"empty list", ConnectorsList(), ""},
		{"names with spaces", ConnectorsList("Gmail 72fb64fa", "Google Calendar", "claude.ai"), ""},
		{"empty entry", ConnectorsList("a", " "), "empty entry in account_connectors"},
		{"duplicate", ConnectorsList("a", "b", "a"), `duplicate account_connectors entry "a"`},
		{"prefix", ConnectorsList("claude.ai HubSpot"), "drop the"},
		{"leading space", ConnectorsList(" HubSpot"), "whitespace"},
		{"trailing space", ConnectorsList("HubSpot\t"), "whitespace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(&Config{AccountConnectors: tt.value})
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
}
