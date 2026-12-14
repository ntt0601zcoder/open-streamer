//go:build unix

package server

import (
	"errors"
	"os"
	"strings"
	"syscall"
)

// canSegv is whether the probe stand-in can die by a signal.
const canSegv = true

// dieBySegv replaces the process with a shell that kills itself with
// SIGSEGV: the Go runtime ignores a SIGSEGV sent by kill, so the process
// must not be a Go one when it arrives.
func dieBySegv() {
	_ = syscall.Exec("/bin/sh", []string{"sh", "-c", "kill -SEGV $$"}, os.Environ())
	os.Exit(1)
}

// processGone reports whether no process has the PID.
func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// openSockets returns the sockets the process holds open, each by the name
// its descriptor links to (on Linux "socket:[inode]", which is one socket's
// for as long as it lives). ok is false where /dev/fd does not tell: it
// cannot be read, or its entries are no links.
func openSockets() (socks map[string]bool, ok bool) {
	es, err := os.ReadDir("/dev/fd")
	if err != nil {
		return nil, false
	}
	socks = map[string]bool{}
	for _, e := range es {
		target, err := os.Readlink("/dev/fd/" + e.Name())
		if err != nil {
			continue // closed since, or no link
		}
		ok = true
		if strings.HasPrefix(target, "socket:") {
			socks[target] = true
		}
	}
	return socks, ok
}
