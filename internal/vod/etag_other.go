//go:build !unix

package vod

import (
	"encoding/binary"
	"os"
)

// ETag returns the entity tag of the file fi describes (R-V14): the first
// 32 hex digits of SHA-256 over its size and modification time in
// nanoseconds, quoted.
func ETag(fi os.FileInfo) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[0:], uint64(fi.Size()))
	binary.BigEndian.PutUint64(b[8:], uint64(fi.ModTime().UnixNano()))
	return tagOf(b[:])
}
