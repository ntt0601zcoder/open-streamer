package soak

import "errors"

// errPending is what a function panics with whose lane has not merged yet.
// The lane is in a comment at each. This file goes with the last of them.
var errPending = errors.New("soak: this function is not written yet")
