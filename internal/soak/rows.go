package soak

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// RowKind is what sort of thing a row is, which decides what counts as its
// evidence.
type RowKind uint8

// The kinds of row.
const (
	RowInput    RowKind = iota // an input kind, judged by its stream and its players
	RowOutput                  // a long-lived player
	RowFeature                 // a feature of the server, by its own checks
	RowSchedule                // an operation or a window that the timetable runs
	RowMeasure                 // a reading of the server, the host or the tool
)

// rowKindNames are the kinds' texts, by value.
var rowKindNames = [...]string{RowInput: "input", RowOutput: "output", RowFeature: "feature", RowSchedule: "schedule", RowMeasure: "measure"}

// String returns "input", "output", "feature", "schedule" or "measure".
func (k RowKind) String() string {
	if int(k) < len(rowKindNames) {
		return rowKindNames[k]
	}
	return fmt.Sprintf("RowKind(%d)", uint8(k))
}

// Row is one thing the soak runs or reads.
type Row struct {
	ID   string
	Kind RowKind
	// Every is the row's cadence; 0 for a row without one: an input, a
	// feature that is judged all the time, conform-wrap, srt-rekey,
	// planned-restart.
	Every time.Duration
	What  string
	// Streams are the streams the row needs, sorted; empty for a row that
	// touches none or all of them, which no missing stream makes inactive.
	Streams []string
	// Toggle: its operations alternate between two states.
	Toggle bool
}

// rowTable is the Rows table but for the player rows, which Rows makes from
// playerTable.
var rowTable = []Row{
	// One row for each input kind, judged by its stream's state and players.
	{ID: "in-rtmp", Kind: RowInput, Streams: []string{"s-rtmp"}, What: "an RTMP listen input"},
	{ID: "in-rtmps", Kind: RowInput, Streams: []string{"s-rtmps"}, What: "an RTMP listen input over TLS"},
	{ID: "in-rtsp", Kind: RowInput, Streams: []string{"s-rtsp"}, What: "an RTSP pull"},
	{ID: "in-hls", Kind: RowInput, Streams: []string{"s-hls"}, What: "an HLS pull"},
	{ID: "in-srt-listener", Kind: RowInput, Streams: []string{"abr-sw", "s-srtl"}, What: "SRT listener inputs"},
	{ID: "in-srt-caller", Kind: RowInput, Streams: []string{"s-srtc"}, What: "an SRT caller input"},
	{ID: "in-udp", Kind: RowInput, Streams: []string{"s-udp"}, What: "MPEG-TS over UDP"},
	{ID: "in-rtp", Kind: RowInput, Streams: []string{"s-rtp"}, What: "MPEG-TS over RTP"},
	{ID: "in-httpts", Kind: RowInput, Streams: []string{"s-httpts"}, What: "MPEG-TS over HTTPS, the certificate not checked"},
	{ID: "in-vod", Kind: RowInput, Streams: []string{"s-vod"}, What: "a looping VOD file"},
	{ID: "in-copy", Kind: RowInput, Streams: []string{"s-fo", "s-vod"}, What: "another stream, by copy"},
	{ID: "in-copy-av1", Kind: RowInput, Streams: []string{"abr-nv", "s-av1"}, What: "an AV1 rendition of another stream, by copy"},

	{ID: "abr-x264", Kind: RowFeature, Streams: []string{"abr-sw"}, What: "the software ladder, x264 and x265, and its child"},
	{ID: "abr-nvenc", Kind: RowFeature, Streams: []string{"abr-nv"}, What: "the NVENC ladder, H.264 and H.265 with AV1 in software, its child and its sessions"},
	{ID: "abr-churn", Kind: RowFeature, Streams: []string{"abr-churn"}, What: "the ladder that is rebuilt, and its children"},
	{ID: "abr-loop", Kind: RowFeature, Streams: []string{"abr-loop"}, What: "the ladder on a looping file, which nothing rebuilds, and its child"},
	{ID: "thumbnail", Kind: RowFeature, Every: time.Hour, Streams: []string{"abr-sw"}, What: "the age of the thumbnail of abr-sw"},
	{ID: "watermark", Kind: RowFeature, Every: time.Hour, Streams: []string{"abr-sw"}, What: "no watermark error in the status of abr-sw and of abr-nv"},
	{ID: "dvr", Kind: RowFeature, Every: time.Hour, Streams: []string{"s-fo"}, What: "the recording's size and gaps, and a playback of 10 minutes of it"},
	{ID: "dvr-ladder", Kind: RowFeature, Every: time.Hour, Streams: []string{"abr-loop"}, What: "the recording of abr-loop: its first rendition alone, its span and gaps, and a playback of 2 minutes of it"},
	{ID: "settings", Kind: RowFeature, Every: time.Hour, Streams: []string{"abr-loop", "s-rtsp"}, What: "settings read back where they show: the placed watermark and the live window of abr-loop, and the named and the disabled push of s-rtsp"},
	{ID: "play-token", Kind: RowFeature, Streams: []string{"abr-sw"}, What: "play tokens, and a play without one refused"},
	{ID: "policy", Kind: RowFeature, Every: time.Hour, Streams: []string{"s-rtmp", "s-srtc"}, What: "the plays that the playback policies refuse and admit, and their counts"},
	{ID: "webhook-http", Kind: RowFeature, What: "every event of the feed reaches the receiver, signed and with its header"},
	{ID: "webhook-file", Kind: RowFeature, What: "the file target, which stays bounded"},
	{ID: "event-feed", Kind: RowFeature, What: "one subscription to the live events for the whole run"},
	{ID: "sessions", Kind: RowFeature, Every: SampleEvery, What: "the sessions route against the players and the metrics, and the live statistics against the load"},
	{ID: "auth", Kind: RowFeature, Every: time.Hour, What: "an API request without credentials refused"},
	{ID: "sign-ins", Kind: RowFeature, Every: time.Hour, What: "the standing sign-ins: one in use admitted, one left idle and one past its life refused, a token that is none refused, and how many are live"},

	{ID: "failover", Kind: RowSchedule, Every: 2 * time.Hour, Streams: []string{"s-fo", "s-vod"}, What: "the primary paused for 3 minutes: the switch and the fail-back, then a manual switch and its release"},
	{ID: "flap", Kind: RowSchedule, Every: 24 * time.Hour, Streams: []string{"s-fo", "s-vod"}, What: "the primary stopped and started every 10 s for 2 minutes"},
	{ID: "storm", Kind: RowSchedule, Every: 6 * time.Hour, What: "every long-lived player reconnects at once, beside 30 short sessions for each protocol"},
	{ID: "edit-outputs", Kind: RowSchedule, Every: 30 * time.Minute, Streams: []string{"s-srtl"}, Toggle: true, What: "an output toggled, and the denied user agent of the policy soak-rules"},
	{ID: "edit-live", Kind: RowSchedule, Every: time.Hour, Streams: []string{"abr-sw", "s-vod"}, Toggle: true, What: "the audio language of s-vod and the watermark text of abr-sw"},
	{ID: "edit-timeout", Kind: RowSchedule, Every: 2 * time.Hour, Streams: []string{"s-udp"}, Toggle: true, What: "the input timeout of s-udp, which reopens nothing"},
	{ID: "edit-meta", Kind: RowSchedule, Every: time.Hour, Streams: []string{"s-rtmp"}, Toggle: true, What: "the title, the description and the tags of s-rtmp, which touch nothing that runs"},
	{ID: "edit-rebuild", Kind: RowSchedule, Every: 3 * time.Hour, Streams: []string{"abr-churn", "s-httpts"}, Toggle: true, What: "the layout of s-httpts, and every 6 hours the bitrate of abr-churn: rebuilds"},
	{ID: "template-rebuild", Kind: RowSchedule, Every: time.Hour, Streams: []string{"s-tpl"}, Toggle: true, What: "a template edited through the whole config, which rebuilds its stream"},
	{ID: "config-put", Kind: RowSchedule, Every: 10 * time.Minute, What: "the config written back as it is"},
	{ID: "reload", Kind: RowSchedule, Every: 10 * time.Minute, What: "a reload of the unchanged config file"},
	{ID: "asset-refresh", Kind: RowSchedule, Every: 2 * time.Hour, Streams: []string{"abr-nv"}, Toggle: true, What: "the watermark image replaced, alternating two"},
	{ID: "stream-churn", Kind: RowSchedule, Every: time.Hour, Streams: []string{"s-churn"}, What: "a stream deleted and made again, then a looping file added above its input"},
	{ID: "runtime-churn", Kind: RowSchedule, Every: 15 * time.Minute, What: "a publisher for 4 minutes: a runtime stream made, then reaped"},
	{ID: "session-kick", Kind: RowSchedule, Every: 15 * time.Minute, Streams: []string{"abr-sw"}, What: "a session with a token of its own kicked, then refused while it is held"},
	{ID: "restart-stream", Kind: RowSchedule, Every: time.Hour, Streams: []string{"s-churn"}, What: "s-churn restarted by an editor"},
	{ID: "sign-in", Kind: RowSchedule, Every: 30 * time.Minute, What: "a sign-in, a request with its token, a sign-out, and the token refused after it"},
	{ID: "sign-in-revoke", Kind: RowSchedule, Every: 24 * time.Hour, What: "a user's password hash replaced: its sign-ins end, and another user's go on"},
	{ID: "player-limit", Kind: RowSchedule, Every: 24 * time.Hour, Streams: []string{"s-vod"}, What: "SRT players of s-vod up to the limit of one stream, and the next one refused"},
	{ID: "listener-move", Kind: RowSchedule, Every: 24 * time.Hour, Streams: []string{"s-rtmp", "s-rtmps", "s-rtp"}, What: "the RTSPS listener moved to the spare port, closed, and opened again where it was"},
	{ID: "log-level", Kind: RowSchedule, Every: 24 * time.Hour, What: "the log level set to warn for a minute, by an edit and a reload, and back"},
	{ID: "cli-token", Kind: RowSchedule, Every: 24 * time.Hour, Streams: []string{"s-srtc"}, What: "a policy token signed by openstreamer sign-token, and a play with it"},
	{ID: "srt-rekey", Kind: RowSchedule, Streams: []string{"s-srtc"}, What: "the session of out-srt-long across each change of its SRT key"},
	{ID: "churn-players", Kind: RowSchedule, Every: time.Minute, What: "one output read for 10 to 15 s under the conform rules"},
	{ID: "conform-long", Kind: RowSchedule, Every: 30 * time.Minute, What: "two windows of 120 s under the conform rules, each output in turn"},
	{ID: "conform-wrap", Kind: RowSchedule, What: "a window of 120 s across each wrap of the output time"},
	{ID: "decode-probe", Kind: RowSchedule, Every: 15 * time.Minute, What: "ffmpeg decodes 20 s of two outputs, in turn, and measures sound against picture"},
	{ID: "docs", Kind: RowSchedule, Every: time.Hour, What: "pages of the documentation site and its search index"},
	{ID: "console-read", Kind: RowSchedule, Every: time.Hour, What: "the console's page and its assets"},
	{ID: "console-tab", Kind: RowSchedule, Every: 10 * time.Minute, What: "the console open in a browser for a day and across the planned restart"},
	{ID: "planned-restart", Kind: RowSchedule, What: "the restart of the epilogue"},

	{ID: "heartbeat", Kind: RowMeasure, Every: SampleEvery, What: "a sample, whatever fails"},
	{ID: "process", Kind: RowMeasure, Every: SampleEvery, What: "the server's memory, CPU, threads and descriptors"},
	{ID: "children", Kind: RowMeasure, Every: SampleEvery, What: "the same of its transcoder children"},
	{ID: "series", Kind: RowMeasure, Every: SampleEvery, What: "the metrics, and how many series there are"},
	{ID: "disk", Kind: RowMeasure, Every: SampleEvery, What: "the free space of the state directory's filesystem"},
	{ID: "host", Kind: RowMeasure, Every: SampleEvery, What: "the host's CPU, memory and load"},
	{ID: "gpu", Kind: RowMeasure, Every: time.Minute, What: "the NVENC sessions"},
	{ID: "clock", Kind: RowMeasure, Every: time.Minute, What: "NTP, and wall time against monotonic time"},
	{ID: "tool", Kind: RowMeasure, Every: SampleEvery, What: "the soak tool's own memory, CPU and goroutines"},
	{ID: "snapshot", Kind: RowMeasure, Every: 5 * time.Minute, What: "every series of the metrics"},
	{ID: "secret-scan", Kind: RowMeasure, Every: time.Hour, What: "the journal, the API's bodies, the events and the soak's own records, searched for secrets"},
}

// Rows are all the rows, the player rows included, sorted by ID. The caller
// owns the result.
func Rows() []Row {
	out := make([]Row, 0, len(rowTable)+len(playerTable))
	for _, r := range rowTable {
		r.Streams = slices.Clone(r.Streams)
		out = append(out, r)
	}
	for _, p := range playerTable {
		out = append(out, Row{
			ID: p.Row, Kind: RowOutput, Every: SampleEvery, Streams: p.streams(),
			What: "a long-lived player of " + p.Stream + ", " + p.Output,
		})
	}
	slices.SortFunc(out, func(a, b Row) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// RowByID returns the row with that ID.
func RowByID(id string) (Row, bool) {
	rows := Rows()
	i, ok := slices.BinarySearchFunc(rows, id, func(r Row, id string) int { return cmp.Compare(r.ID, id) })
	if !ok {
		return Row{}, false
	}
	return rows[i], true
}

// Active reports whether every stream that r needs is in p.
func (p Plan) Active(r Row) bool {
	for _, s := range r.Streams {
		if !slices.Contains(p.Streams, s) {
			return false
		}
	}
	return true
}
