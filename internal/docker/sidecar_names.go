package docker

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// The names and labels of the containers and networks that a sidecar session
// makes. See "Names and Shared Pieces" in plans/network-and-git/README.md.
//
// A sidecar name must never contain "ccodolo-": `docker ps --filter name=`
// matches any part of a name, so the dashboard's Lister would list the sidecar
// as a session, and --exec matches on that prefix. "ccodolosc-" does not
// contain it, and a test checks every name this file makes.
const (
	// SidecarNamePrefix starts the name of every sidecar container and network.
	SidecarNamePrefix = "ccodolosc-"

	// LabelRole says what a sidecar container or network is for, and
	// LabelSession ties the pieces of one launch together.
	LabelRole    = "ccodolo.role"
	LabelSession = "ccodolo.session"
)

// Roles are the values of LabelRole.
const (
	RoleGitGateway = "git-gateway"
	RoleProxy      = "proxy"
	RoleHolder     = "holder"
	RoleNetwork    = "network"
	// RoleAddr is the one shot container that adds the listed IP addresses to
	// the holder's loopback interface.
	RoleAddr = "addr"
)

// rolePart is the middle of a name: ccodolosc-<part>-<id>.
var rolePart = map[string]string{
	RoleGitGateway: "git",
	RoleProxy:      "proxy",
	RoleHolder:     "hold",
	RoleNetwork:    "net",
	RoleAddr:       "addr",
}

// SidecarName returns the name of the container or network with the given role
// for session id: ccodolosc-git-<id>, ccodolosc-proxy-<id>, ccodolosc-hold-<id>
// and ccodolosc-net-<id>.
func SidecarName(role, id string) string {
	part, ok := rolePart[role]
	if !ok {
		part = role
	}
	return SidecarNamePrefix + part + "-" + id
}

// NewSessionID returns 8 random hex digits, new for each launch. Two sessions
// of one project each have their own sidecars. r is crypto/rand.Reader unless
// a test gives another.
func NewSessionID(r io.Reader) (string, error) {
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", fmt.Errorf("making a session id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// sidecarLabels returns the --label flags for a sidecar container or network.
func sidecarLabels(role, id string) []string {
	return []string{
		"--label", LabelRole + "=" + role,
		"--label", LabelSession + "=" + id,
	}
}

// IsSidecarName reports whether name belongs to a sidecar.
func IsSidecarName(name string) bool {
	return strings.HasPrefix(strings.TrimPrefix(name, "/"), SidecarNamePrefix)
}

// isSessionName reports whether name is the name of a ccodolo session
// container, the ones the dashboard and --exec work with.
func isSessionName(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), containerNamePrefix)
}
