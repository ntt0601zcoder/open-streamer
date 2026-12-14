//go:build unix

package vod

import (
	"encoding/binary"
	"os"
	"syscall"
)

// ETag returns the entity tag of the file fi describes (R-V14): the first
// 32 hex digits of SHA-256 over its device, inode, size and modification
// time in nanoseconds, quoted. A rename gives a new inode, so a replacement
// always changes it.
func ETag(fi os.FileInfo) string {
	var b [32]byte
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		binary.BigEndian.PutUint64(b[0:], uint64(st.Dev)) //nolint:unconvert // Dev is not uint64 everywhere
		binary.BigEndian.PutUint64(b[8:], uint64(st.Ino)) //nolint:unconvert // nor is Ino
	}
	binary.BigEndian.PutUint64(b[16:], uint64(fi.Size()))
	binary.BigEndian.PutUint64(b[24:], uint64(fi.ModTime().UnixNano()))
	return tagOf(b[:])
}
