//go:build unix

package webhook

import "syscall"

// nonblock opens a file target non-blocking, so a FIFO at its path cannot
// hang the worker before the open's Stat refuses it (N11).
const nonblock = syscall.O_NONBLOCK
