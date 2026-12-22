// Command ostranscoder is the per-stream transcoder child that
// internal/transcode spawns: it decodes the source once and encodes a
// ladder through libavcodec (internal/transcode/native), each rung in its
// codec, profile and level: H.264 with libx264, H.265 with libx265 (Main,
// or 10-bit Main 10), AV1 with libsvtav1, or each with NVENC. An NVENC rung
// that asks for more B-frames than the GPU encodes for the codec gets the
// most it does, counted in Stats.BFramesCapped. One that fails to open
// falls back to the codec's software encoder, unless the rung sets
// NoFallback: the build then fails, and the fatal Error carries Code
// ErrorEncoderRefused and the rung. A rung slower than the source leaves
// pictures out evenly; one faster encodes at the source's rate. The rungs
// key at the pictures whose Frame sets ForceKey, whatever their rate. With a
// deinterlace mode, bwdif deinterlaces each decoded picture once, before the
// thumbnail, the watermark and the rungs. An AV1 source is decoded with
// libdav1d.
//
// It needs cgo and FFmpeg 8.1 and builds only with the build tag libav
// (make ostranscoder bundles it with its libraries); without the tag it is a
// stub that prints "ostranscoder: built without -tags libav" and exits 2,
// whatever its arguments, -probe font included: the server reads 2 as no
// verdict.
//
// Usage:
//
//	ostranscoder               serves the wire protocol on fd 3, a Unix socket
//	ostranscoder -version      prints "ostranscoder wire <N> libavcodec <x.y.z>"
//	ostranscoder -probe nvenc  opens and closes an NVENC encoder: prints
//	                           "nvenc: ok" and exits 0, or "nvenc: <error>"
//	                           and exits 3
//	ostranscoder -probe nvenc h264|h265|av1
//	                           does the same, then opens and closes the
//	                           codec's own NVENC encoder: prints "nvenc <codec>:
//	                           ok, max b-frames <n>", the B-frames it opens
//	                           with (3 means at least 3), and exits 0, or
//	                           "nvenc <codec>: <error>" and exits 4 when
//	                           the GPU has no encoder of the codec, 3
//	                           otherwise
//	ostranscoder -probe encoders
//	                           prints "encoders:" and the libavcodec names
//	                           of the rendition encoders it has, among
//	                           libx264 libx265 libsvtav1 h264_nvenc
//	                           hevc_nvenc av1_nvenc, in that order, on one
//	                           line, opening none, and exits 0
//	ostranscoder -probe font FILE
//	                           reads at most 24 MiB + 1 byte of FILE, checks
//	                           it as the server does, then draws text with
//	                           it as a watermark would: prints "font: ok"
//	                           and exits 0, or one line "font: <reason>",
//	                           without FILE's path, and exits 3
//
// On fd 3 it writes Hello, reads Configure, then turns every Frame into
// encoded frames and, when Configure asks for a thumbnail, Shot messages
// (from keys alone when there are no rungs), drains on Discontinuity,
// swaps the watermark at the next picture on SetWatermark (one it cannot
// take is fatal), moves to another audio gain over the next audio frame on
// SetAudioGain, and writes Stats every second. A watermark's font is
// written to the child's private temp directory, where drawtext reads it;
// fontconfig is given no font, so a font FreeType refuses fails the
// watermark instead of being drawn in a system font. A shot that cannot be made
// is counted in Stats.ThumbnailsFailed, never fatal; from keys alone that is
// a key that gives no picture, while a damaged key the decoder conceals
// still gives a shot. It exits 0 after flushing on Stop or EOF from the
// host, 1 after writing a fatal Error, and 2 on bad usage. libav logs go to
// stderr at warning level, each line prefixed "[<context> @ <address>]" and
// a repeated one written again, and so does SVT-AV1's own log (SVT_LOG=2)
// unless the environment sets SVT_LOG. An encoder open whose libav log
// says that an option is unknown or invalid fails, so an option an encoder
// would only warn about is never ignored.
//
// With glibc it keeps malloc to one arena, set before main (arenas.go),
// unless the environment sets MALLOC_ARENA_MAX or glibc.malloc.arena_max in
// GLIBC_TUNABLES to a number above zero, and it gives the memory of each
// drained build back to the system. Its memory so stays where its first
// dozen epochs put it, whatever the number of epochs and of processors. A
// build is drained by the first frame of another epoch, by a Discontinuity
// and by Stop, never by silence: while the host sends nothing, the child
// keeps its build and what the build holds.
package main
