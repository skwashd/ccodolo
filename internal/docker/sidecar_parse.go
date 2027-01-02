package docker

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// This file reads what each runtime prints. The parsers are pure, with
// recorded output as test data.
//
// Docker's shapes are the ones in its API documentation (ContainerInspect and
// NetworkInspect): State.Running, NetworkSettings.Networks[name].IPAddress,
// and for a network Name, Created, Labels and Containers.
//
// Apple's come from the Codable types of github.com/apple/container, which are
// the same at tags 1.2.0 to 1.8.0: `container inspect` and `container ls
// --format json` print ManagedContainer ({id, configuration, status}), with
// status holding {state, networks, startedDate}. An attachment has network,
// hostname and ipv4Address, a CIDR such as "192.168.64.3/24". `container
// network list --format json` prints NetworkResource ({id, configuration,
// status}) with name, creationDate (ISO 8601) and labels in the configuration.
// The testdata files were written from those definitions: they were not
// recorded on a Mac, and the launch on Apple's runtime has not been run.

// containerState is what a launch needs to know about one sidecar.
type containerState struct {
	Running bool
	// State is the runtime's own word: Docker's State.Status (created, running,
	// paused, restarting, removing, exited, dead) or Apple's RuntimeStatus
	// (unknown, stopped, running, stopping).
	State string
	// Addresses maps a network name to the container's IPv4 address on it,
	// with no prefix length.
	Addresses map[string]string
}

// parseDockerContainerInspect reads `docker container inspect <name>`.
func parseDockerContainerInspect(out []byte) (containerState, error) {
	var raw []struct {
		State struct {
			Status  string `json:"Status"`
			Running bool   `json:"Running"`
		} `json:"State"`
		NetworkSettings struct {
			Networks map[string]struct {
				IPAddress string `json:"IPAddress"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return containerState{}, fmt.Errorf("reading the container's details: %w", err)
	}
	if len(raw) != 1 {
		return containerState{}, fmt.Errorf("reading the container's details: want one container, got %d", len(raw))
	}
	st := containerState{Running: raw[0].State.Running, Addresses: map[string]string{}}
	st.State = raw[0].State.Status
	if st.State == "" {
		st.State = map[bool]string{true: "running", false: "exited"}[st.Running]
	}
	for name, n := range raw[0].NetworkSettings.Networks {
		if n.IPAddress != "" {
			st.Addresses[name] = n.IPAddress
		}
	}
	return st, nil
}

// appleAttachment is one network interface of an Apple container. Releases
// before 1.0 named the address field "address", and it is kept as a fallback.
type appleAttachment struct {
	Network     string `json:"network"`
	IPv4Address string `json:"ipv4Address"`
	Address     string `json:"address"`
}

// appleContainer is one container in `container inspect` and `container ls
// --format json`. status is an object in current releases and a bare string in
// older ones, and the attachments are in status.networks, with a fallback to a
// top level networks array.
type appleContainer struct {
	Configuration struct {
		ID     string            `json:"id"`
		Labels map[string]string `json:"labels"`
	} `json:"configuration"`
	Status   appleFullStatus   `json:"status"`
	Networks []appleAttachment `json:"networks"`
}

type appleFullStatus struct {
	State    string
	Networks []appleAttachment
}

func (s *appleFullStatus) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, &s.State)
	}
	var obj struct {
		State    string            `json:"state"`
		Networks []appleAttachment `json:"networks"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	s.State, s.Networks = obj.State, obj.Networks
	return nil
}

// attachments returns every attachment of the container.
func (c appleContainer) attachments() []appleAttachment {
	return append(append([]appleAttachment(nil), c.Status.Networks...), c.Networks...)
}

// addressOf returns the IPv4 address of an attachment without its prefix.
func (a appleAttachment) addressOf() string {
	s := a.IPv4Address
	if s == "" {
		s = a.Address
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr().String()
	}
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.String()
	}
	return ""
}

// parseAppleContainerInspect reads `container inspect <name>`.
func parseAppleContainerInspect(out []byte) (containerState, error) {
	var raw []appleContainer
	if err := json.Unmarshal(out, &raw); err != nil {
		return containerState{}, fmt.Errorf("reading the container's details: %w", err)
	}
	if len(raw) != 1 {
		return containerState{}, fmt.Errorf("reading the container's details: want one container, got %d", len(raw))
	}
	st := containerState{Running: raw[0].Status.State == "running", Addresses: map[string]string{}}
	st.State = raw[0].Status.State
	for _, a := range raw[0].attachments() {
		if addr := a.addressOf(); addr != "" && a.Network != "" {
			st.Addresses[a.Network] = addr
		}
	}
	return st, nil
}

// stopped reports whether the container is in a state that does not lead to
// running: Docker's exited, dead and removing, and Apple's stopped and
// stopping. Every other state (created, restarting, paused, unknown, and a
// state this code has not heard of) may still become running, so a caller
// waits through it.
func (s containerState) stopped() bool {
	switch s.State {
	case "exited", "dead", "removing", "stopped", "stopping":
		return true
	}
	return false
}

// parseContainerInspect picks the parser for rt.
func parseContainerInspect(rt Runtime, out []byte) (containerState, error) {
	if rt == RuntimeApple {
		return parseAppleContainerInspect(out)
	}
	return parseDockerContainerInspect(out)
}

// netInfo is one network, as far as the stale network cleanup needs.
type netInfo struct {
	Name   string
	Labels map[string]string
	// Created is zero when the runtime did not say, and a network of unknown
	// age is never removed.
	Created time.Time
	// Containers is how many containers are attached.
	Containers int
}

// parseDockerNetworks reads `docker network inspect <ids>`.
func parseDockerNetworks(out []byte) ([]netInfo, error) {
	var raw []struct {
		Name       string                     `json:"Name"`
		Created    string                     `json:"Created"`
		Labels     map[string]string          `json:"Labels"`
		Containers map[string]json.RawMessage `json:"Containers"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("reading the networks: %w", err)
	}
	nets := make([]netInfo, 0, len(raw))
	for _, n := range raw {
		created, _ := time.Parse(time.RFC3339Nano, n.Created)
		nets = append(nets, netInfo{Name: n.Name, Labels: n.Labels, Created: created, Containers: len(n.Containers)})
	}
	return nets, nil
}

// parseAppleNetworks reads `container network list --format json` and, for
// which networks have containers, `container ls -a --format json`.
func parseAppleNetworks(networksOut, containersOut []byte) ([]netInfo, error) {
	var rawNets []struct {
		ID            string `json:"id"`
		Configuration struct {
			Name         string            `json:"name"`
			CreationDate string            `json:"creationDate"`
			Labels       map[string]string `json:"labels"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(networksOut, &rawNets); err != nil {
		return nil, fmt.Errorf("reading the networks: %w", err)
	}
	var rawContainers []appleContainer
	if err := json.Unmarshal(containersOut, &rawContainers); err != nil {
		return nil, fmt.Errorf("reading the containers: %w", err)
	}
	attached := map[string]int{}
	for _, c := range rawContainers {
		seen := map[string]bool{}
		for _, a := range c.attachments() {
			if !seen[a.Network] {
				seen[a.Network] = true
				attached[a.Network]++
			}
		}
	}
	nets := make([]netInfo, 0, len(rawNets))
	for _, n := range rawNets {
		name := n.Configuration.Name
		if name == "" {
			name = n.ID
		}
		created, _ := time.Parse(time.RFC3339Nano, n.Configuration.CreationDate)
		nets = append(nets, netInfo{Name: name, Labels: n.Configuration.Labels, Created: created, Containers: attached[name]})
	}
	return nets, nil
}

// StaleNetworkAge is how old an empty network of ours must be before a launch
// removes it. Another launch may have just made one, and its gateway is not
// up yet.
const StaleNetworkAge = 10 * time.Minute

// staleNetworks returns the names of the networks to remove: it has our role
// label and our name prefix, no container is on it, and it is older than
// minAge at now. A network without our label is never touched, and neither is
// one of unknown age. now is a parameter so a test can pass a clock.
func staleNetworks(nets []netInfo, now time.Time, minAge time.Duration) []string {
	var stale []string
	for _, n := range nets {
		if n.Labels[LabelRole] != RoleNetwork || !strings.HasPrefix(n.Name, SidecarName(RoleNetwork, "")) {
			continue
		}
		if n.Containers > 0 || n.Created.IsZero() || now.Sub(n.Created) <= minAge {
			continue
		}
		stale = append(stale, n.Name)
	}
	sort.Strings(stale)
	return stale
}
