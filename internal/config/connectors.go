package config

import (
	"fmt"
	"slices"
	"strings"
)

// AccountConnectors is the account_connectors value: true (all connectors),
// false (none) or a list of connector names. Written as a list, an empty list
// means none, like false. Both go through Save and Load unchanged.
type AccountConnectors struct {
	// All is true for `account_connectors = true`.
	All bool
	// Names is non-nil exactly when the value was written as a list; it may
	// be empty.
	Names []string
}

// ConnectorsAll returns the value `true`.
func ConnectorsAll() *AccountConnectors { return &AccountConnectors{All: true} }

// ConnectorsNone returns the value `false`.
func ConnectorsNone() *AccountConnectors { return &AccountConnectors{} }

// ConnectorsList returns a list value. An empty or nil list is written as [].
func ConnectorsList(names ...string) *AccountConnectors {
	return &AccountConnectors{Names: append([]string{}, names...)}
}

// IsAll reports whether the value is true. It is safe on a nil pointer.
func (c *AccountConnectors) IsAll() bool { return c != nil && c.All }

// IsList reports whether the value was written as a list, empty or not.
func (c *AccountConnectors) IsList() bool { return c != nil && c.Names != nil }

// List returns the names of a list value, nil for true, false and a nil
// pointer. The slice is the caller's to keep.
func (c *AccountConnectors) List() []string {
	if c == nil || c.Names == nil {
		return nil
	}
	return slices.Clone(c.Names)
}

func (c *AccountConnectors) clone() *AccountConnectors {
	if c == nil {
		return nil
	}
	out := &AccountConnectors{All: c.All}
	if c.Names != nil {
		out.Names = slices.Clone(c.Names)
	}
	return out
}

// UnmarshalTOML accepts a bool or an array of strings.
func (c *AccountConnectors) UnmarshalTOML(data any) error {
	switch v := data.(type) {
	case bool:
		*c = AccountConnectors{All: v}
		return nil
	case []any:
		names := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return fmt.Errorf("account_connectors entries must be strings, got %T", item)
			}
			names = append(names, s)
		}
		*c = AccountConnectors{Names: names}
		return nil
	default:
		return fmt.Errorf("account_connectors must be true, false or an array of strings, got %T", data)
	}
}

// MarshalTOML writes true, false or an array of strings. The encoder treats a
// marshaler as a plain value, so the key is written before any table.
func (c AccountConnectors) MarshalTOML() ([]byte, error) {
	switch {
	case c.Names != nil:
		return []byte("[" + quoteList(c.Names) + "]"), nil
	case c.All:
		return []byte("true"), nil
	default:
		return []byte("false"), nil
	}
}

// ConnectorOrigin returns the origin of the i-th connector name, defaulting to
// OriginProject when origins were never populated: see MCPOrigin.
func (cfg *Config) ConnectorOrigin(i int) StepOrigin {
	if i < 0 || i >= len(cfg.ConnectorOrigins) {
		return OriginProject
	}
	return cfg.ConnectorOrigins[i]
}

// mergeConnectors applies the account_connectors merge table. The result and
// its origins never share memory with the inputs.
func mergeConnectors(global, project *AccountConnectors) (*AccountConnectors, []StepOrigin) {
	if project == nil {
		out := global.clone()
		return out, originsOf(out, OriginGlobal)
	}
	if project.All || len(project.Names) == 0 {
		// true, false and [] keep the project's own form.
		return project.clone(), nil
	}
	out := &AccountConnectors{Names: make([]string, 0, len(project.Names))}
	var origins []StepOrigin
	if global.IsList() {
		for _, n := range global.Names {
			out.Names = append(out.Names, n)
			origins = append(origins, OriginGlobal)
		}
	}
	for _, n := range project.Names {
		if global.IsList() && slices.Contains(global.Names, n) {
			continue
		}
		out.Names = append(out.Names, n)
		origins = append(origins, OriginProject)
	}
	return out, origins
}

func originsOf(c *AccountConnectors, o StepOrigin) []StepOrigin {
	if c == nil || len(c.Names) == 0 {
		return nil
	}
	out := make([]StepOrigin, len(c.Names))
	for i := range out {
		out[i] = o
	}
	return out
}

// claudeAIPrefix starts the name of a connector as the agent lists it; the
// config takes the name without it.
const claudeAIPrefix = "claude.ai "

func validateConnectors(c *AccountConnectors) error {
	if c == nil {
		return nil
	}
	if err := validateNameList("account_connectors", c.Names); err != nil {
		return err
	}
	for _, n := range c.Names {
		if strings.HasPrefix(n, claudeAIPrefix) {
			return fmt.Errorf("account_connectors entry %q: drop the %q prefix", n, strings.TrimSpace(claudeAIPrefix))
		}
		if n != strings.TrimSpace(n) {
			return fmt.Errorf("account_connectors entry %q has leading or trailing whitespace", n)
		}
	}
	return nil
}
