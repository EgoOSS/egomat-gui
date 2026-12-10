//go:build !linux

package main

import (
	"errors"
	"os"
)

// openPTY reports that conflict asking through a pty is not supported on
// this platform. Jobs with --on-conflict ask fail with this message up
// front instead of silently skipping every conflicting file.
func openPTY() (master, slave *os.File, err error) {
	return nil, nil, errors.New("no pseudo-terminal support on this platform")
}
