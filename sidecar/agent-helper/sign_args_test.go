package main

import "testing"

func TestParseSign(t *testing.T) {
	cases := []struct {
		name string
		args []string
		mode signMode
		file string
		bad  bool
	}{
		// What git 2.47 passes: see TestGitArgvForSigning in internal/gitgateway.
		{"git's form", []string{"-Y", "sign", "-n", "git", "-f", "/tmp/.git_signing_key_tmpA", "-U", "/tmp/.git_signing_buffer_tmpB"}, modeSign, "/tmp/.git_signing_buffer_tmpB", false},
		{"-U in another place", []string{"-U", "-Y", "sign", "-n", "git", "/tmp/buf"}, modeSign, "/tmp/buf", false},
		{"verify goes to ssh-keygen", []string{"-Y", "verify", "-n", "git", "-f", "signers", "-I", "me", "-s", "sig"}, modeOther, "", false},
		{"find-principals", []string{"-Y", "find-principals", "-f", "signers", "-s", "sig"}, modeOther, "", false},
		{"no -Y at all", []string{"-l", "-f", "key"}, modeOther, "", false},
		{"nothing", nil, modeOther, "", false},
		{"-Y sign with no file", []string{"-Y", "sign"}, modeSign, "", true},
		{"-Y sign ending in a flag", []string{"-Y", "sign", "-n", "git", "-U"}, modeSign, "", true},
		{"-Y sign ending in an empty argument", []string{"-Y", "sign", "-n", "git", ""}, modeSign, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode, file, err := parseSign(tc.args)
			if (err != nil) != tc.bad || mode != tc.mode || file != tc.file {
				t.Errorf("parseSign(%q) = %v, %q, %v", tc.args, mode, file, err)
			}
		})
	}
}
