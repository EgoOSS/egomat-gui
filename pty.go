//go:build linux

package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// openPTY allocates a fresh pseudo-terminal pair. The window passes the
// slave to egomat as stdin so the CLI's conflict_ask sees a terminal
// (`-t 0`) and prints its per-file prompt to stderr — which stays a pipe
// the window keeps parsing. Neither end becomes a controlling terminal:
// both are opened with O_NOCTTY, so the child keeps running detached from
// any terminal session, exactly as it does without the pty.
func openPTY() (master, slave *os.File, err error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	fd := int(m.Fd())
	if err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		m.Close()
		return nil, nil, fmt.Errorf("unlock pty slave: %w", err)
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err != nil {
		m.Close()
		return nil, nil, fmt.Errorf("pty slave number: %w", err)
	}
	name := fmt.Sprintf("/dev/pts/%d", n)
	s, err := os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	// Check that the slave really is the one the master owns. The number
	// is read from the master before the slave is opened, so the window
	// confirms the pair instead of trusting the name it looked up. The
	// check reads the kernel's own name for the open file; when that is
	// not available the pair is used as it is.
	if link, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", int(s.Fd()))); err == nil && link != name {
		s.Close()
		m.Close()
		return nil, nil, fmt.Errorf("pty slave mismatch: expected %s, got %s", name, link)
	}
	return m, s, nil
}
