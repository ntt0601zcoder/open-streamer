//go:build !unix

package webhook

// nonblock is 0 where there is no O_NONBLOCK (N11).
const nonblock = 0
