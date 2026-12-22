//go:build libav

// Package native is the transcoder's media pipeline: it decodes each source
// track once with libavcodec, optionally deinterlaces it with libavfilter's
// bwdif, optionally draws a watermark on the decoded
// picture with libavfilter (text through drawtext and an embedded DejaVu
// Sans, read from a file so that operator text never enters a graph
// string), scales and encodes a ladder whose rungs are H.264 (libx264),
// H.265 (libx265, 8 or 10-bit) or AV1 (libsvtav1), each also by NVENC where
// the GPU encodes the codec, in the profiles, levels and presets of
// internal/codecs, and re-encodes or drops audio, keeping every rung
// keyframe-aligned with the source. It uses cgo through go-astiav and builds
// only with the build tag libav, against FFmpeg 8.1 (scripts/ffmpeg-dev.sh).
package native
