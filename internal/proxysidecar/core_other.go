//go:build !unix

package proxysidecar

// noCoreDumps does nothing off Unix. The proxy sidecar runs on Linux, and this is
// here so that the package builds everywhere.
func noCoreDumps() error { return nil }
