// Package events is the server's event bus and the list of its events.
//
// The bus (R-W2). There is one Bus per server. Kind.Publish holds the
// bus's mutex for three steps only: the closed check, the stamp (seq, ID,
// time) and a non-blocking send into a bounded channel. It never waits on
// a consumer, so the media path and the supervisors may publish freely.
// When the channel is full the event is dropped: it took a seq, so it
// counts as published and as dropped, and a receiver sees the gap. An
// event refused before the stamp (the bus has stopped, or the stream is no
// valid name) counts as dropped only. Bus.Run is the one goroutine that
// encodes each event once and hands it, with its bytes, to the handler,
// which must not block. At the end of Run's context the bus closes and
// what is queued still goes to the handler.
//
// One declaration per event (R-W3). Every event is a package-level
// Declare in types.go: its name (family.event, lower case), its help and
// its data struct. Declare panics at init on a bad or repeated name or a
// data type that is not a struct, so data always encodes as an object.
//
// No leak by construction (R-W6). A data struct holds only numbers,
// booleans, time.Time, URL (made only by RedactURL), Error (made only by
// ErrorOf or ErrorText, scrubbed and cut), strings tagged events:"plain"
// for names and fixed words, and slices and structs of these. The tests
// walk every declared data type and refuse anything else, and they list
// the plain strings, so adding one is a visible diff. The envelope's
// stream is a valid stream name or nothing.
package events
