//go:build !linux

package proxysidecar

// HardenProcess turns off core dumps where it can. Only Linux has the dumpable
// flag.
func HardenProcess() error { return noCoreDumps() }
