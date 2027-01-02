package main

import "errors"

// signMode is what a call of ccodolo-ssh-sign asks for.
type signMode int

const (
	// modeSign is "-Y sign": the one thing this program does itself.
	modeSign signMode = iota
	// modeOther is anything else, such as "-Y verify". It goes to ssh-keygen.
	modeOther
)

var errSignUsage = errors.New("-Y sign needs the file to sign as its last argument")

// parseSign reads the arguments git gives gpg.ssh.program. For signing, git
// (2.47, recorded in the tests) writes:
//
//	-Y sign -n git -f <key file> -U <buffer file>
//
// The buffer file is the last argument, and the position of -U is not relied
// on. The key file is not read: the gateway signs with its own key.
func parseSign(args []string) (signMode, string, error) {
	mode, signAt := modeOther, 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-Y" {
			if args[i+1] == "sign" {
				mode, signAt = modeSign, i+1
			}
			break
		}
	}
	if mode != modeSign {
		return modeOther, "", nil
	}
	last := args[len(args)-1]
	if len(args)-1 <= signAt || last == "" || last[0] == '-' {
		return modeSign, "", errSignUsage
	}
	return modeSign, last, nil
}
