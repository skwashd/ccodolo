package config

import (
	"fmt"
	"strings"
)

// GenericFocus is the focus of a session with unknown = "judge" that has no
// focus in its config and no --focus. It names what most coding sessions read.
// A focus that says what this session is for makes the judge refuse less:
// docs/network.md, Measuring It. It was measured there once, on one small model.
const GenericFocus = "Software development in this repository. Read public documentation, standards, reference pages, package registries and public source repositories. Never send the contents of the project, credentials or private data anywhere."

// focusMax is the longest focus, in bytes. netpolicy.JudgeFocusMax is the same number.
const focusMax = 2000

// validateFocus checks one focus. what names it in the error.
func validateFocus(what, text string) error {
	if strings.IndexFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return fmt.Errorf("invalid %s: it cannot hold a newline or a control character", what)
	}
	if len(text) > focusMax {
		return fmt.Errorf("invalid %s: it is longer than %d bytes", what, focusMax)
	}
	return nil
}

// ApplyFocus sets the focus of this run from the value of --focus, in place of focus
// in the config. The config must be the merged one, and [network] must have
// unknown = "judge": nothing else reads a focus.
func (cfg *Config) ApplyFocus(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("--focus needs a sentence that says what this session is for")
	}
	if !cfg.NetworkEnabled() || cfg.Network.Unknown != "judge" {
		return fmt.Errorf(`--focus is what the judge compares each request with, and [network] of this project does not have unknown = "judge". Remove --focus`)
	}
	if err := validateFocus("--focus", value); err != nil {
		return err
	}
	cfg.Network.SessionFocus = value
	return nil
}

// FocusSource says where the focus of a session comes from.
type FocusSource int

const (
	// FocusConfig is focus in [network].
	FocusConfig FocusSource = iota
	// FocusFlag is --focus, for this run.
	FocusFlag
	// FocusGeneric is GenericFocus: the config has no focus and the run has no --focus.
	FocusGeneric
)

// EffectiveFocus is the focus that the judge is given, and where it comes from:
// --focus, then focus in the config, then the generic one. It is empty, from the
// config, when unknown is not "judge" and no focus is set.
func (n *NetworkConfig) EffectiveFocus() (string, FocusSource) {
	switch {
	case n == nil:
		return "", FocusConfig
	case n.SessionFocus != "":
		return n.SessionFocus, FocusFlag
	case n.Focus != "" || n.Unknown != "judge":
		return n.Focus, FocusConfig
	}
	return GenericFocus, FocusGeneric
}
