package embedded

import "embed"

//go:embed Dockerfile.tmpl
var DockerfileTemplate []byte

//go:embed all:dotfiles
var Dotfiles embed.FS

//go:embed all:scripts
var Scripts embed.FS

// Terminfo holds terminal descriptions compiled into the image with tic.
// The host's TERM is forwarded into the container, and tmux refuses to start
// or attach for a terminal it has no entry for; Debian's ncurses lacks
// Ghostty's xterm-ghostty.
//
//go:embed terminfo
var Terminfo embed.FS

// LockScript is scripts/lock.sh, the route lock of Apple's runtime.
func LockScript() []byte {
	data, err := Scripts.ReadFile("scripts/lock.sh")
	if err != nil {
		panic(err) // the file is embedded: this is a build error
	}
	return data
}
