//go:build secrets_1password && !darwin

package secrets

import "context"

// checkSDKLibrary checks nothing outside macOS. The SDK's library check is a
// macOS concern: only there is the release build signed with library
// validation turned off (see onepassword_library_darwin.go).
func checkSDKLibrary(context.Context) (string, error) { return "", nil }

// explainLibraryLoad is never reached outside macOS, because checkSDKLibrary
// returns no path; explainError's table covers these platforms.
func explainLibraryLoad(_ string, err error) error { return err }
