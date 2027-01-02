package gitgateway

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

var upstreamShape = regexp.MustCompile(`^git-(upload|receive)-pack '[A-Za-z0-9._/-]+'$`)

func TestParseCommand(t *testing.T) {
	ok := []struct {
		in   string
		want Command
	}{
		{`git-upload-pack 'owner/app.git'`, Command{UploadPack, "owner/app.git"}},
		{`git-receive-pack 'owner/app.git'`, Command{ReceivePack, "owner/app.git"}},
		{`git upload-pack 'owner/app.git'`, Command{UploadPack, "owner/app.git"}},
		{`git receive-pack 'owner/app.git'`, Command{ReceivePack, "owner/app.git"}},
		{`git-upload-pack '/owner/app.git'`, Command{UploadPack, "/owner/app.git"}},
		{`git-upload-pack 'group/sub/app'`, Command{UploadPack, "group/sub/app"}},
		{`git-upload-pack owner/app.git`, Command{UploadPack, "owner/app.git"}},
		{`git-upload-pack 'a'\''b/c'`, Command{UploadPack, "a'b/c"}},
		{`git-upload-pack 'a'\!'b/c'`, Command{UploadPack, "a!b/c"}},
		{`git-upload-pack 'a/b'\'''`, Command{UploadPack, "a/b'"}},
	}
	for _, tt := range ok {
		got, err := ParseCommand(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("ParseCommand(%q) = %+v, %v; want %+v", tt.in, got, err, tt.want)
		}
	}

	bad := []string{
		``, ` `, `git-upload-pack`, `git-upload-pack `, `git-upload-pack ''`,
		`git-upload-pack 'owner/app.git'; id`,
		`git-upload-pack 'owner/app.git' && id`,
		`git-upload-pack 'owner/app.git' 'x'`,
		`git-upload-pack 'owner/app.git`,
		`git-upload-pack owner/app.git; id`,
		`git-upload-pack $(id)`,
		"git-upload-pack `id`",
		`git-upload-pack owner/app.git|id`,
		`git-upload-pack  'owner/app.git'`,
		` git-upload-pack 'owner/app.git'`,
		`git-upload-pack 'owner/app.git' `,
		"git-upload-pack 'owner/app.git'\n",
		"git-upload-pack 'owner/\x00app.git'",
		"git-upload-pack 'owner/\tapp.git'",
		"git-upload-pack 'owner/app\u00e9.git'",
		`git-upload-pack 'owner/../app.git'`,
		`git-upload-pack '..'`,
		`git-upload-pack '~/app.git'`,
		`git-upload-pack '~user/app.git'`,
		`git-upload-pack '-owner/app.git'`,
		`git-upload-pack '--help'`,
		`git-upload-pack "owner/app.git"`,
		`GIT-UPLOAD-PACK 'owner/app.git'`,
		`git-upload-archive 'owner/app.git'`,
		`git-upload-pack-x 'owner/app.git'`,
		`git upload-pack`,
		`git upload-pack  'a/b'`,
		`git foo 'a/b'`,
		`git 'upload-pack' 'a/b'`,
		`git-upload-pack 'a'\'x'`,
		`git-upload-pack 'a'\x'b'`,
		`git-upload-pack 'a'x`,
		`ls`,
		`sh -c id`,
		`scp -t /tmp`,
		`git-upload-pack '` + strings.Repeat("a", 2000) + `'`,
		strings.Repeat("a", 5000),
	}
	for _, in := range bad {
		if got, err := ParseCommand(in); err == nil {
			t.Errorf("ParseCommand(%q) = %+v, want an error", in, got)
		}
	}

	for _, in := range []string{
		`git-lfs-authenticate 'owner/app.git' download`, `git-lfs-authenticate 'owner/app.git' upload`,
		`git-lfs-transfer 'owner/app.git' download`, `git lfs-authenticate 'a/b' download`, `git-lfs-authenticate`,
	} {
		if _, err := ParseCommand(in); !errors.Is(err, ErrLFS) {
			t.Errorf("ParseCommand(%q) error = %v, want ErrLFS", in, err)
		}
	}
}

func TestUpstreamCommand(t *testing.T) {
	got, err := UpstreamCommand(Command{ReceivePack, "/Owner/App.git"})
	if err != nil || got != `git-receive-pack '/Owner/App.git'` {
		t.Errorf("got %q, %v", got, err)
	}
	for _, c := range []Command{
		{UploadPack, "a'b/c"}, {UploadPack, "a!b/c"}, {UploadPack, "a b/c"}, {UploadPack, "a;b/c"},
		{UploadPack, "$(id)/x"}, {UploadPack, ""}, {UploadPack, "-a/b"}, {UploadPack, "a/../b"},
		{0, "a/b"}, {Service(9), "a/b"},
	} {
		if got, err := UpstreamCommand(c); err == nil {
			t.Errorf("UpstreamCommand(%+v) = %q, want an error", c, got)
		}
	}
}

// FuzzParseCommand checks what the gateway relies on whatever the client
// sends: nothing is accepted that holds a control character, "..", "~", a
// leading "-" or a byte outside ASCII, and a command that is built from a
// parse is itself parsed back to the same parts.
func FuzzParseCommand(f *testing.F) {
	for _, s := range []string{
		`git-upload-pack 'owner/app.git'`, `git-receive-pack '/owner/app'`, `git upload-pack 'a/b'`,
		`git-upload-pack 'a'\''b/c'`, `git-upload-pack 'a'\!'b/c'`, `git-upload-pack owner/app`,
		`git-upload-pack 'owner/app.git'; id`, `git-upload-pack '../x'`, `git-upload-pack '~x/y'`,
		`git-lfs-authenticate 'a/b' download`, `git-upload-pack '-x/y'`, "git-upload-pack 'a\x00b/c'",
		`git-upload-pack 'a'\'`, `git-upload-pack ''\'''`, `git  upload-pack 'a/b'`, ``,
		`git-upload-pack 'a/b' 'c/d'`, `git-upload-pack "a/b"`, `git-upload-pack $(id)`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		c, err := ParseCommand(s)
		if err != nil {
			if c != (Command{}) {
				t.Fatalf("an error came with a command: %+v", c)
			}
			return
		}
		if c.Service != UploadPack && c.Service != ReceivePack {
			t.Fatalf("bad service %d", c.Service)
		}
		if c.Path == "" || len(c.Path) > maxPath || c.Path[0] == '-' || strings.Contains(c.Path, "..") || strings.Contains(c.Path, "~") {
			t.Fatalf("accepted a path that must be refused: %q from %q", c.Path, s)
		}
		for i := 0; i < len(c.Path); i++ {
			if c.Path[i] < 0x20 || c.Path[i] >= 0x7f {
				t.Fatalf("accepted a path with byte %#x from %q", c.Path[i], s)
			}
		}
		if strings.ContainsAny(s, "\x00\r\n\t") {
			t.Fatalf("accepted a command with a control character: %q", s)
		}
		up, err := UpstreamCommand(c)
		if err != nil {
			return // a path that holds a quote or a bang is never sent
		}
		if !upstreamShape.MatchString(up) {
			t.Fatalf("the upstream command %q needs quoting", up)
		}
		back, err := ParseCommand(up)
		if err != nil || back != c {
			t.Fatalf("%q built from %+v parses as %+v, %v", up, c, back, err)
		}
	})
}
