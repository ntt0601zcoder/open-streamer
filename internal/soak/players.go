package soak

import (
	"slices"
	"time"
)

// PlayerSpec is one long-lived player.
type PlayerSpec struct {
	Row, Stream string
	// Output is what the player plays and how: "hls-ts", "hls-cmaf",
	// "dash", "httpts", "rtmp", "rtsp", "rtsp-udp", "srt", "https", "rtmps",
	// "rtsps", or "push" for the server's push, read from MediaMTX.
	Output string
	// Token: it plays with a token that the server mints. PolicyToken: with
	// a token of the policy soak-token, which the tool signs itself
	// (policy.Sign, two hours; HeldTokenLife for a row of HeldRows).
	// Passphrase: with the SRT output passphrase.
	Token, PolicyToken, Passphrase bool
}

// playerTable is the Players table. The stream soak-push is MediaMTX's, not
// the server's.
var playerTable = []PlayerSpec{
	{Row: "out-hls-ts", Stream: "s-rtmp", Output: "hls-ts"},
	{Row: "out-hls-cmaf", Stream: "s-rtmp", Output: "hls-cmaf"},
	{Row: "out-dash", Stream: "s-rtmp", Output: "dash"},
	{Row: "out-httpts", Stream: "s-rtmp", Output: "httpts"},
	{Row: "out-rtmp", Stream: "s-rtmp", Output: "rtmp"},
	{Row: "out-rtsp", Stream: "s-rtmp", Output: "rtsp"},
	{Row: "out-srt", Stream: "s-rtmp", Output: "srt"},
	{Row: "out-rtsp-udp", Stream: "s-rtp", Output: "rtsp-udp"},
	{Row: "out-srt-pass", Stream: "s-srtc", Output: "srt", PolicyToken: true, Passphrase: true},
	{Row: heldRow, Stream: "s-srtc", Output: "srt", PolicyToken: true, Passphrase: true},
	{Row: "out-https", Stream: "s-rtmps", Output: "https"},
	{Row: "out-rtmps", Stream: "s-rtmps", Output: "rtmps"},
	{Row: "out-rtsps", Stream: "s-rtmps", Output: "rtsps"},
	{Row: "out-push", Stream: pushStream, Output: "push"},
	{Row: "out-abr-sw", Stream: "abr-sw", Output: "hls-ts", Token: true},
	{Row: "out-abr-nv", Stream: "abr-nv", Output: "hls-ts"},
	{Row: "out-abr-cmaf", Stream: "abr-nv", Output: "hls-cmaf"},
	{Row: "play-s-hls", Stream: "s-hls", Output: "dash"},
	{Row: "play-s-rtsp", Stream: "s-rtsp", Output: "dash"},
	{Row: "play-s-srtl", Stream: "s-srtl", Output: "hls-ts"},
	{Row: "play-s-vod", Stream: "s-vod", Output: "hls-cmaf"}, // its master names the audio language
	{Row: "play-s-fo", Stream: "s-fo", Output: "hls-ts"},
	{Row: "play-s-tpl", Stream: "s-tpl", Output: "hls-ts"},
	{Row: "play-abr-churn", Stream: "abr-churn", Output: "hls-ts"},
	{Row: "play-abr-loop", Stream: "abr-loop", Output: "hls-ts"},
	{Row: "play-s-av1", Stream: "s-av1", Output: "dash"},
	{Row: "play-s-udp", Stream: "s-udp", Output: "httpts"},
	{Row: "play-s-httpts", Stream: "s-httpts", Output: "rtmp"},
}

// pushStream is where s-rtsp's push arrives, on MediaMTX, and pushRow the
// player of it. heldRow is the player whose one session lasts the run.
const (
	pushStream = "soak-push"
	pushRow    = "out-push"
	heldRow    = "out-srt-long"
)

// HeldTokenLife is the life of the policy token of a row of HeldRows: longer
// than any run, since a session ends when its token does.
const HeldTokenLife = 30 * 24 * time.Hour

// SRTKeyPackets is how many packets the sender of an SRT connection with a
// passphrase sends under one key, those it sends again included. Packets
// and not bytes: the server ends a packet with each frame, so the mean one
// is a quarter short, and how short depends on the source.
//
// SRTKeyMargin is how far the change may lie from where Progress.Packets
// puts it: the packets that never arrived, the wait for the answer to the
// next key, and the time between two reports. The k-th change of a session
// falls within SRTKeyMargin of k times SRTKeyPackets.
const (
	SRTKeyPackets = 1 << 24
	SRTKeyMargin  = 1 << 16
)

// HeldRows are the player rows whose session nothing of the soak ends:
// storm does not drop them, and their token outlives the run. Each holds
// its SRT connection until the sender has changed its key, which the row
// srt-rekey reads.
func HeldRows() []string { return []string{heldRow} }

// copies are the streams that read another stream of the server with a
// copy:// input, and which one. A row that plays the first needs both.
var copies = map[string]string{
	"abr-churn": "s-rtmp",
	"abr-nv":    "abr-sw",
	"s-av1":     "abr-nv",
	"s-fo":      "s-vod",
	"s-tpl":     "s-vod",
}

// streams are the streams that p needs, sorted.
func (p PlayerSpec) streams() []string {
	if p.Stream == pushStream {
		return []string{"s-rtsp"} // the stream that pushes
	}
	out := []string{p.Stream}
	if from, ok := copies[p.Stream]; ok {
		out = append(out, from)
	}
	slices.Sort(out)
	return out
}

// SessionOutput is the output's name in the sessions route, and "" for
// "push", which has no session on this server.
func (p PlayerSpec) SessionOutput() string {
	switch p.Output {
	case "hls-ts", "hls-cmaf", "https":
		return "hls"
	case "rtmps":
		return "rtmp"
	case "rtsps", "rtsp-udp":
		return "rtsp"
	case "push":
		return ""
	}
	return p.Output // dash, httpts, rtmp, rtsp, srt
}

// Players are the long-lived players of p, those of an active row only, in
// the table's order.
func Players(p Plan) []PlayerSpec {
	var out []PlayerSpec
	for _, pl := range playerTable {
		if r, ok := RowByID(pl.Row); ok && p.Active(r) {
			out = append(out, pl)
		}
	}
	return out
}

// ConformRows are the player rows that churn-players and conform-long draw
// from, in the table's order: those of Players but out-push, whose packets
// are MediaMTX's and would be judged as the server's.
func ConformRows(p Plan) []string {
	var out []string
	for _, pl := range Players(p) {
		if pl.Row != pushRow {
			out = append(out, pl.Row)
		}
	}
	return out
}

// ProbeRows are the player rows that a decode probe can read, in the table's
// order: those of Players that play with no token and no passphrase. They
// are the probes' turn, and the rows whose sound is measured against their
// picture.
func ProbeRows(p Plan) []string {
	var out []string
	for _, pl := range Players(p) {
		if !pl.Token && !pl.PolicyToken && !pl.Passphrase {
			out = append(out, pl.Row)
		}
	}
	return out
}

// RelayRows are the rows of ProbeRows whose streams read MediaMTX, over RTSP
// or HLS, sorted. The relay places a publisher's sound late against its
// picture, so their bound is av-offset-relay, and their base in av-creep
// lasts one such pull. out-push is not one: its media passed MediaMTX twice,
// so it has av-offset-push and no av-creep.
func RelayRows() []string { return []string{"play-s-fo", "play-s-hls", "play-s-rtsp"} }

// WrapRows are the rows of 33-bit time whose stream is never rebuilt, so
// that each sees its output time wrap.
func WrapRows() []string {
	return []string{"out-hls-ts", "out-httpts", "out-srt", "out-abr-sw", "out-abr-nv", "play-s-fo"}
}

// RungFPS is the frame rate that a rendition should show in its stream's
// status: 12.5 for the three renditions made at half the rate, else 25.
func RungFPS(stream, rung string) float64 {
	switch stream + "/" + rung {
	case "abr-sw/360p", "abr-nv/240p", "abr-loop/144p":
		return 12.5
	}
	return 25
}

// ChurnPolicy is what a conform window of one row is told to expect.
type ChurnPolicy struct {
	Aligned           bool  // the variants of a master have aligned sequences
	TimeResets        bool  // media time may start again at a discontinuity
	LiveAudioLanguage bool  // the audio language is the value in force, from the scheduler
	MaxStartOffset    int64 // how far apart an epoch's tracks may start, in 90 kHz ticks; 0: conform's default, 3600
}

// relayStartOffset is the MaxStartOffset of a row whose stream reads
// MediaMTX over RTSP, 400 ms: the relay places a publisher's audio late
// against its video.
const relayStartOffset = 36000

// ChurnPolicyFor is the Churn options table: the policy of a player row, or
// of the rows dvr and dvr-ladder, the hourly playbacks of the recordings. A
// row that is not in the table has the zero policy.
func ChurnPolicyFor(row string) ChurnPolicy {
	var c ChurnPolicy
	for _, p := range playerTable {
		if p.Row == row {
			c.Aligned = p.SessionOutput() == "hls"
		}
	}
	switch row {
	case "play-s-tpl", "play-abr-churn", "play-abr-loop", "dvr-ladder":
		c.TimeResets = true
	case "play-s-vod":
		c.TimeResets, c.LiveAudioLanguage = true, true
	case "play-s-fo", "dvr":
		c.TimeResets, c.MaxStartOffset = true, relayStartOffset
	case "play-s-rtsp":
		c.MaxStartOffset = relayStartOffset
	}
	return c
}
