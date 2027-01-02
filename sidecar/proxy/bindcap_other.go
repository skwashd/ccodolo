//go:build !linux

package main

import "errors"

// File capabilities are Linux's. The program is only ever built for Linux to
// run; this keeps the package building and its tests running elsewhere.
var errNotLinux = errors.New("file capabilities need Linux")

func setCapabilityAttr(string, []byte) error { return errNotLinux }

func getCapabilityAttr(string) ([]byte, error) { return nil, errNotLinux }

func processLimits() string { return "" }

func raiseBindCapability() (bool, error) { return false, nil }
