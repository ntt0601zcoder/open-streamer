//go:build unix

package ingest

import (
	"net"
	"runtime"
	"syscall"
)

// effectiveReadBuffer returns the socket's receive buffer in the unit it is
// asked for, or 0 when it cannot be read. Linux reports twice what it gave
// (socket(7)), the half of it for its own bookkeeping.
func effectiveReadBuffer(pc *net.UDPConn) uint64 {
	rc, err := pc.SyscallConn()
	if err != nil {
		return 0
	}
	var v int
	_ = rc.Control(func(fd uintptr) {
		v, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	})
	if runtime.GOOS == "linux" {
		v /= 2
	}
	return uint64(max(v, 0))
}
