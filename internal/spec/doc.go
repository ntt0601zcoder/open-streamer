// Package spec is the stream document: what an operator writes to describe
// one stream (its inputs, its ladder, its outputs), how that document is
// decoded and validated, and how two versions of it differ.
//
// The package is pure data. It imports the standard library, the YAML
// library (dvr.renditions is a word or a list) and pure packages of
// internal/, starts no goroutines and holds no state. Every field carries a
// yaml tag equal to its json tag, so a stream reads the same in the config
// file and in the API.
//
// Validate checks the shape of a document: names, counts, lengths and the
// choices the product offers, the DVR's retention, size cap and renditions
// included. Ranges the transcoder owns (presets, B-frames, sample rates,
// opacity, the thumbnail's fields) are left to the stream manager's check.
//
// Diff sorts an edit into one of four classes, by how much of the stream it
// touches: none, outputs only, live (the inputs, the watermark, the audio
// gain, the audio language, the live segments or the DVR, applied to the
// running pipeline) and rebuild.
// Recorded tells whether a document asks for a recording. Assets names the
// asset files a document refers to: the watermark's image or font.
//
// A document's secrets are the credentials inside its input and push URLs,
// the values of its inputs' headers and outputs.srt_passphrase. They are
// write-only: Redacted is the view every response shows, with each secret
// replaced by the mask xxxxx, and Unmask resolves a document that was
// written back with masks in it against the stored one. A mask stands only
// for a stored URL of the same stream and the same list whose redacted form
// equals the sent text, so changing anything around a mask (host, port,
// user, path) needs the secret typed again. Masks of one form that stand for
// several stored values are resolved by order of occurrence when their
// counts are equal, and refused otherwise (KeepSecrets); among pushes, a
// target's name comes before the order, and an edit that would switch one of
// them on and another off is refused when its names or entries may have
// moved (KeepPushes). A header's mask stands only for a header of the same
// name of a stored input with the same URL, so changing the URL needs the
// headers typed again (KeepHeaders). Validate refuses a mask wherever it is
// left, so one is never stored.
package spec
