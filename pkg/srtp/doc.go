// Package srtp is SRTP and SRTCP (RFC 3711) under one crypto suite,
// AES_CM_128_HMAC_SHA1_80: AES-128 in counter mode and HMAC-SHA1 cut to 80
// bits, with the RFC's key derivation, packet-index estimation and replay
// window, and the "a=crypto" attribute of SDP security descriptions
// (RFC 4568) that carries a master key.
//
// A Context protects and unprotects under one master key: no MKI, no rekey,
// and one key derivation (a key derivation rate of zero). It keeps state for
// each SSRC it sends as and for each SSRC it has authenticated a packet
// from, at most MaxSources of either, and its rollover counters start at
// zero, as SDES signals no other.
//
// A Keys and a Context never show their key: under every fmt verb, as
// String() and as a slog value they are "srtp.Keys(hidden)" and
// "srtp.Context(hidden)", they have no exported field, and no error of this
// package quotes its input. fmt reaches those methods only through an
// exported field or a pointer, so hold a Keys by pointer where it is a
// struct's unexported field. Never dereference a Context: its methods are on
// the pointer, and fmt.Sprintf("%v", *c) prints the session keys.
//
// The package is written from the two RFCs on the standard library alone and
// imports nothing from internal/.
package srtp
