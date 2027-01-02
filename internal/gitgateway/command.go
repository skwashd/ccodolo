package gitgateway

import (
	"errors"
	"strings"
)

// Service is the half of git that a command runs.
type Service int

const (
	// UploadPack is a fetch or a clone: the forge sends objects.
	UploadPack Service = iota + 1
	// ReceivePack is a push: the forge takes objects.
	ReceivePack
)

// Program is the name that git, and so the forge, knows the service by.
func (s Service) Program() string {
	switch s {
	case UploadPack:
		return "git-upload-pack"
	case ReceivePack:
		return "git-receive-pack"
	}
	return ""
}

// Action is "fetch" or "push", as the log and the messages say it.
func (s Service) Action() string {
	if s == ReceivePack {
		return "push"
	}
	return "fetch"
}

// Command is a parsed git command: a service and one path.
type Command struct {
	Service Service
	Path    string
}

var (
	// ErrLFS means the command was git-lfs-authenticate or git-lfs-transfer.
	ErrLFS = errors.New("git lfs over ssh")
	// ErrCommand means the string is not exactly a git fetch or push.
	ErrCommand = errors.New("not a git fetch or push command")
)

const (
	maxCommand = 4096
	maxPath    = 1024
)

// ParseCommand reads the command that git sends over SSH. It accepts exactly
// one of these, with one space between the parts and nothing after:
//
//	git-upload-pack PATH
//	git-receive-pack PATH
//	git upload-pack PATH
//	git receive-pack PATH
//
// PATH is in single quotes, as git writes it (a quote becomes quote, backslash,
// quote, quote, and a bang becomes quote, backslash, bang, quote), or bare when
// it holds only letters, digits and . _ / -. Anything else
// is ErrCommand, or ErrLFS for the two LFS commands. The path is also
// refused when it is empty, starts with "-", or holds "..", "~", a control
// character or a byte that is not ASCII.
//
// The result is for checking. A caller never passes the string on: it builds a
// new command with UpstreamCommand once the repository is allowed.
func ParseCommand(s string) (Command, error) {
	if len(s) == 0 || len(s) > maxCommand {
		return Command{}, ErrCommand
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return Command{}, ErrCommand
		}
	}
	word, rest, ok := strings.Cut(s, " ")
	if !ok {
		if word == "git-lfs-authenticate" || word == "git-lfs-transfer" {
			return Command{}, ErrLFS
		}
		return Command{}, ErrCommand
	}
	var svc Service
	switch word {
	case "git-upload-pack":
		svc = UploadPack
	case "git-receive-pack":
		svc = ReceivePack
	case "git-lfs-authenticate", "git-lfs-transfer":
		return Command{}, ErrLFS
	case "git":
		sub, after, ok := strings.Cut(rest, " ")
		if !ok {
			return Command{}, ErrCommand
		}
		switch sub {
		case "upload-pack":
			svc = UploadPack
		case "receive-pack":
			svc = ReceivePack
		case "lfs-authenticate", "lfs-transfer":
			return Command{}, ErrLFS
		default:
			return Command{}, ErrCommand
		}
		rest = after
	default:
		return Command{}, ErrCommand
	}
	path, err := parseArgument(rest)
	if err != nil {
		return Command{}, err
	}
	if !plausiblePath(path) {
		return Command{}, ErrCommand
	}
	return Command{Service: svc, Path: path}, nil
}

func plausiblePath(p string) bool {
	switch {
	case p == "", len(p) > maxPath:
		return false
	case p[0] == '-':
		return false
	case strings.Contains(p, ".."), strings.Contains(p, "~"):
		return false
	}
	return true
}

// parseArgument reads one shell word and nothing after it.
func parseArgument(s string) (string, error) {
	if s == "" {
		return "", ErrCommand
	}
	if s[0] != '\'' {
		for i := 0; i < len(s); i++ {
			if !bareByte(s[i]) {
				return "", ErrCommand
			}
		}
		return s, nil
	}
	var b strings.Builder
	i := 0
	for {
		// s[i] is an opening quote.
		end := strings.IndexByte(s[i+1:], '\'')
		if end < 0 {
			return "", ErrCommand
		}
		b.WriteString(s[i+1 : i+1+end])
		i += end + 2 // past the closing quote
		if i == len(s) {
			return b.String(), nil
		}
		// Git joins pieces as '\'' and '\!'.
		if i+2 < len(s) && s[i] == '\\' && (s[i+1] == '\'' || s[i+1] == '!') && s[i+2] == '\'' {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		return "", ErrCommand
	}
}

func bareByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '.' || c == '_' || c == '/' || c == '-'
}

// UpstreamCommand builds the command for the forge from the parsed parts. It
// is the only command the gateway ever sends. It refuses a path with any byte
// outside the ones a repository name can hold, so the result needs no quoting
// beyond the single quotes it adds.
func UpstreamCommand(c Command) (string, error) {
	if c.Service.Program() == "" || !plausiblePath(c.Path) {
		return "", ErrCommand
	}
	for i := 0; i < len(c.Path); i++ {
		if !bareByte(c.Path[i]) {
			return "", ErrCommand
		}
	}
	return c.Service.Program() + " '" + c.Path + "'", nil
}
