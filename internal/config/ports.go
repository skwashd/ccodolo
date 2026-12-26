package config

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

// Port is one entry of ports: a port in the container and the port on the
// host's loopback address that reaches it.
type Port struct {
	Host      int
	Container int
}

var portRegexp = regexp.MustCompile(`^([0-9]{1,5})(?::([0-9]{1,5}))?$`)

// ParsePort reads "1234" or "1235:1234" (host, then container). An address or
// a protocol is an error: ports are TCP, on localhost only.
func ParsePort(entry string) (Port, error) {
	m := portRegexp.FindStringSubmatch(entry)
	if m == nil {
		return Port{}, fmt.Errorf(`invalid ports entry %q: must be "1234", or "1235:1234" for host port 1235 to container port 1234. Ports are published on localhost only, so an entry cannot name an address`, entry)
	}
	host, _ := strconv.Atoi(m[1])
	container := host
	if m[2] != "" {
		container, _ = strconv.Atoi(m[2])
	}
	for _, n := range []int{host, container} {
		if n < 1 || n > 65535 {
			return Port{}, fmt.Errorf("invalid ports entry %q: a port must be between 1 and 65535", entry)
		}
	}
	return Port{Host: host, Container: container}, nil
}

func validatePorts(ports []string) error {
	seen := make(map[int]string)
	for _, entry := range ports {
		p, err := ParsePort(entry)
		if err != nil {
			return err
		}
		if other, ok := seen[p.Host]; ok {
			return fmt.Errorf("ports entries %q and %q use the same host port", other, entry)
		}
		seen[p.Host] = entry
	}
	return nil
}

// mergePorts returns the global entries, then the project's. A project entry
// replaces a global one that has the same host or container port. As with
// mcp, a project list that is present but empty turns the global list off.
func mergePorts(global, project []string) []string {
	if project == nil {
		return slices.Clone(global)
	}
	if len(project) == 0 {
		return []string{}
	}
	var merged []string
	for _, g := range global {
		if !slices.ContainsFunc(project, func(p string) bool { return portsClash(g, p) }) {
			merged = append(merged, g)
		}
	}
	return append(merged, project...)
}

// portsClash reports whether two entries share a host or a container port. An
// entry that does not parse clashes with nothing, so Validate still sees it.
func portsClash(a, b string) bool {
	pa, errA := ParsePort(a)
	pb, errB := ParsePort(b)
	return errA == nil && errB == nil && (pa.Host == pb.Host || pa.Container == pb.Container)
}
