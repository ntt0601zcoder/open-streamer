package sample

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"syscall"
)

// failure is a failed read, as its category. It is what the package keeps of
// an error, whose text may quote a URL, a path or a line of the server.
type failure string

// The categories.
const (
	failTimeout    failure = "timeout"
	failRefused    failure = "refused"
	failClient     failure = "http-4xx"
	failServer     failure = "http-5xx"
	failParse      failure = "parse"
	failUnreadable failure = "unreadable"
	failOther      failure = "other"
)

func (f failure) Error() string { return string(f) }

// Category is the fixed word that a record holds for a failed read:
// "timeout", "refused", "http-4xx", "http-5xx", "parse", "unreadable" (a
// file) or "other", and "" for nil.
func Category(err error) string {
	if err == nil {
		return ""
	}
	return string(failed(err))
}

// failed is err as its category alone.
func failed(err error) failure {
	var f failure
	if errors.As(err, &f) {
		return f
	}
	var timeout net.Error // a deadline of the context, of a socket or of the client
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return failTimeout
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return failRefused
	}
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	if errors.As(err, &syntax) || errors.As(err, &typ) {
		return failParse
	}
	var path *fs.PathError
	if errors.As(err, &path) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return failUnreadable
	}
	return failOther
}
