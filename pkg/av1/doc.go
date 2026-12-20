// Package av1 is the module's own reader of AV1 (AOMedia Video 1) bitstreams
// in the low-overhead format: it splits a temporal unit into its OBUs
// (AV1 5.3), parses a sequence header OBU (AV1 5.5) into the facts a
// container and a player need, tells a temporal unit that starts a shown key
// frame from the first bits of its frame header (KeyFrame), prints the RFC 6381 codecs string of
// AV1-ISOBMFF ("Codecs Parameter String"), and writes the
// AV1CodecConfigurationRecord of an `av1C` box.
//
// The parser reads encoder output and is written for hostile input: every
// size is checked against the input before it is used, nothing is
// allocated from a length read from the bitstream, and a malformed OBU
// returns an error instead of panicking. The OBUs Split returns alias its
// input.
//
// The package uses the standard library and mp4ff's AV1 configuration
// record only, and never imports a package under internal/.
package av1
