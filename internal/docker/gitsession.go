package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// GitSessionVar names the variable that carries the session token. The agent
// gets it as a bare -e NAME, and the value goes in the environment of the CLI.
// The name avoids KEY, SECRET and TOKEN, which an agent can filter out of the
// commands it runs. ccodolo-agent reads the others from PID 1 when one is
// missing.
const GitSessionVar = "CCODOLO_GIT_SESSION"

// gatewayLogDir is where the sidecar's log directory appears in the gateway.
const gatewayLogDir = "/var/log/ccodolo"

// cleanupTimeout bounds the removal of a session's pieces after a failure or
// Ctrl+C. It uses its own context, because the one it follows has ended.
const cleanupTimeout = 30 * time.Second

// GitSessionSpec is what a launch gives StartGit.
type GitSessionSpec struct {
	// ID is the session id, from NewSessionID.
	ID string
	// Project is the project's name, for the label on the gateway.
	Project string
	// Image is the gateway image, already resolved, pulled and checked.
	Image string
	// LogDir is the project's sidecar/logs directory on the host, which the
	// gateway writes its log to. It is the only mount.
	LogDir string
	// CacheDir is the project's sidecar/cache directory, which the gateway reads the bad
	// site and repository lists from, read only. Empty means no lists: the gateway then
	// has no extra argument and no extra mount.
	CacheDir string
	// Doc is the document that "load" reads: the settings and the key. The
	// caller makes it and clears it after StartGit returns. It is only ever
	// the standard input of one call.
	Doc []byte
}

// GitSession is a running git gateway and the network it is on.
type GitSession struct {
	b Backend
	// ID, Network and Gateway are the session id and the names of the
	// network and the container.
	ID      string
	Network string
	Gateway string
	// Address is the gateway's IPv4 address on the network.
	Address string
	// Reply is what "load" said: the session's host key, and the public key
	// that signs.
	Reply gitwire.LoadReply

	once sync.Once
	err  error
}

// StartGit creates the session's network, starts the gateway on it, finds its
// address and sends it the settings. When it returns an error everything it
// made is gone: it stops the gateway and removes the network, on a failure and
// on Ctrl+C alike.
func (b Backend) StartGit(ctx context.Context, spec GitSessionSpec) (*GitSession, error) {
	s := &GitSession{
		b:       b,
		ID:      spec.ID,
		Network: SidecarName(RoleNetwork, spec.ID),
		Gateway: SidecarName(RoleGitGateway, spec.ID),
	}
	if err := b.CreateNetwork(ctx, spec.ID); err != nil {
		// Ctrl+C can land after the runtime made the network but before it
		// answered, so a cancel also removes it. Any other failure made nothing,
		// or a half made network that the next launch's cleanup removes.
		if ctx.Err() != nil {
			_ = s.Stop()
		}
		return nil, fmt.Errorf("creating the session network: %w", err)
	}
	fail := func(err error) (*GitSession, error) {
		_ = s.Stop()
		return nil, err
	}

	if err := b.StartSidecar(ctx, gatewayStartSpec(spec.ID, spec.Project, spec.Image, s.Network, spec.LogDir, spec.CacheDir)); err != nil {
		return fail(fmt.Errorf("starting the git gateway: %w", err))
	}
	addr, err := b.SidecarAddress(ctx, s.Gateway, s.Network)
	if err != nil {
		return fail(fmt.Errorf("starting the git gateway: %w", err))
	}
	s.Address = addr

	reply, err := b.loadGateway(ctx, s.Gateway, spec.Doc)
	if err != nil {
		return fail(err)
	}
	s.Reply = reply
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return s, nil
}

// Stop stops the gateway and removes the network. It is safe to call more than
// once, and it runs on a context of its own, so Ctrl+C cannot cut it short.
// The gateway also stops itself when the agent's lifeline closes, so this is
// for the launch that fails before the agent starts. It returns the error of
// the network's removal, if any.
func (s *GitSession) Stop() error {
	s.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		s.b.StopSidecar(ctx, RoleGitGateway, s.ID)
		s.err = s.b.RemoveNetwork(ctx, s.ID)
	})
	return s.err
}

// RunExtras returns what the agent container needs: the network, the address
// of the lifeline and of the gateway, the gateway's host key, and the session
// token as a secret, so it reaches the agent as a bare -e NAME.
func (s *GitSession) RunExtras(token string) *RunExtras {
	return &RunExtras{
		Network: s.Network,
		Env: []string{
			"CCODOLO_LIFELINE=" + net.JoinHostPort(s.Address, strconv.Itoa(gitwire.LifelinePort)),
			"CCODOLO_GIT_GATEWAY=" + net.JoinHostPort(s.Address, strconv.Itoa(gitwire.SSHPort)),
			"CCODOLO_GIT_HOST=" + s.Reply.HostKey,
		},
		Secrets: []secrets.Var{{Name: GitSessionVar, Value: token}},
		Session: s.ID,
	}
}

// ListsCacheDir is where a sidecar has the project's sidecar/cache directory: the copy of
// the bad site and repository lists. The gateway has it read only, and the proxy has it
// writable, because it refreshes the lists.
const ListsCacheDir = "/var/cache/ccodolo"

// gatewayStartSpec is the gateway's container on network. It is the same with
// [network] on and off: only the network differs.
func gatewayStartSpec(id, project, image, network, logDir, cacheDir string) SidecarSpec {
	spec := SidecarSpec{
		Role:    RoleGitGateway,
		ID:      id,
		Project: project,
		Image:   image,
		Network: network,
		Args:    []string{"-log-dir", gatewayLogDir, "-session", id},
		Mounts:  []SidecarMount{{Host: logDir, Container: gatewayLogDir}},
		Tmpfs:   []SidecarTmpfs{{Path: gitwire.RunDir, UID: sidecarUID, GID: sidecarUID, Mode: "0700"}},
	}
	if cacheDir != "" {
		// The gateway only reads the lists. It has no refresh: a long session keeps the copy it
		// started with.
		spec.Args = append(spec.Args, "-cache-dir", ListsCacheDir)
		spec.Mounts = append(spec.Mounts, SidecarMount{Host: cacheDir, Container: ListsCacheDir, ReadOnly: true})
	}
	return spec
}

// loadGateway sends the gateway its settings and reads its answer. The answer
// has to be of this ccodolo's interface version and has to give a host key. The
// error says nothing about the document.
func (b Backend) loadGateway(ctx context.Context, name string, doc []byte) (gitwire.LoadReply, error) {
	var reply gitwire.LoadReply
	out, err := b.Load(ctx, name, gitwire.BinaryPath, doc)
	if err != nil {
		return reply, fmt.Errorf("sending the git gateway its settings: %w", err)
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return reply, errors.New("the git gateway's answer could not be read")
	}
	if reply.Version != gitwire.Version {
		return reply, fmt.Errorf("the git gateway speaks interface version %d and this ccodolo speaks %d. Use a gateway image from the same release", reply.Version, gitwire.Version)
	}
	if reply.HostKey == "" {
		return reply, errors.New("the git gateway gave no host key")
	}
	return reply, nil
}
