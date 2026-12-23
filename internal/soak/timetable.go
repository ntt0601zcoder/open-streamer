package soak

import (
	"maps"
	"time"
)

// Cadence is one line of the timetable. Its row starts at every multiple of
// Every since midnight UTC, plus Offset.
type Cadence struct {
	Row           string
	Every, Offset time.Duration
	Length        time.Duration // nominal, from its start to its end: the unit of op-leak ends on it
	Busy          time.Duration // from its start, how long a heartbeat can show its sessions, its runtime stream or its planned window
}

// PublisherRun is how long a publisher of runtime-churn publishes.
const PublisherRun = 4 * time.Minute

const (
	// cadenceRequest is the nominal length of an operation that is one or two
	// requests to the API.
	cadenceRequest = 5 * time.Second
	// cadenceInferred is how long the server shows an HLS or DASH session after its
	// last request: its idle timeout of 30 s, and a sweep of 1 s.
	cadenceInferred = 31 * time.Second
	// checksAt and checksRun are the hourly checks, one after another: their
	// start in the hour, and how long their sessions show.
	checksAt  = 54*time.Minute + 40*time.Second
	checksRun = 50 * time.Second
	// dailyAt is the minute of the operations that run once a day, each in an
	// hour of its own: the one of storm and flap, whose beats no unit of
	// op-leak ends on.
	dailyAt = 46*time.Minute + 30*time.Second
)

// Timetable is every row with a cadence that the scheduler or the run
// itself starts. conform-long has two lines, one for each of its windows.
// srt-rekey has none: the packets of its session start it.
//
// A heartbeat at second :20 to :29 of a minute is a quiet beat, the only
// one op-leak reads. The operations start at second :30, and what each
// leaves behind is gone by the quiet beats that another row's unit ends on;
// TestTimetableQuietBeats holds the table to it.
func Timetable() []Cadence {
	at := func(m, s int) time.Duration { return time.Duration(m)*time.Minute + time.Duration(s)*time.Second }
	return []Cadence{
		// The reaper ends the runtime stream at most 36 s after its publisher:
		// an idle timeout of 30 s, a pass every 5 s, and the status read each second.
		{Row: "runtime-churn", Every: 15 * time.Minute, Offset: at(0, 30), Length: PublisherRun + 36*time.Second, Busy: PublisherRun + 36*time.Second},
		{Row: "config-put", Every: 10 * time.Minute, Offset: at(1, 30), Length: cadenceRequest},
		{Row: "reload", Every: 10 * time.Minute, Offset: at(2, 30), Length: cadenceRequest},
		{Row: "snapshot", Every: 5 * time.Minute, Offset: at(3, 30), Length: cadenceRequest},
		{Row: "decode-probe", Every: 15 * time.Minute, Offset: at(4, 25), Length: 30 * time.Second, Busy: 30*time.Second + cadenceInferred},
		{Row: "edit-rebuild", Every: 3 * time.Hour, Offset: at(6, 30), Length: cadenceRequest, Busy: 30 * time.Second},
		{Row: "edit-timeout", Every: 2 * time.Hour, Offset: at(7, 30), Length: cadenceRequest},
		{Row: "asset-refresh", Every: 2 * time.Hour, Offset: time.Hour + at(7, 30), Length: cadenceRequest},
		// Its victim's session, then the check that it stays refused for 60 s.
		{Row: "session-kick", Every: 15 * time.Minute, Offset: at(9, 30), Length: 80 * time.Second, Busy: 80 * time.Second},
		{Row: "edit-outputs", Every: 30 * time.Minute, Offset: at(13, 30), Length: cadenceRequest, Busy: 30 * time.Second},
		{Row: "conform-long", Every: 30 * time.Minute, Offset: at(15, 25), Length: 2 * time.Minute, Busy: 2*time.Minute + cadenceInferred},
		{Row: "failover", Every: 2 * time.Hour, Offset: at(15, 30), Length: 225 * time.Second, Busy: 270 * time.Second},
		{Row: "conform-long", Every: 30 * time.Minute, Offset: at(17, 25), Length: 2 * time.Minute, Busy: 2*time.Minute + cadenceInferred},
		// Three requests and a refused fourth, with the API alone: at :26:30
		// and :56:30, the one pair of minutes whose two beats no other row
		// shows in and in which no other operation starts.
		{Row: "sign-in", Every: 30 * time.Minute, Offset: at(26, 30), Length: cadenceRequest},
		{Row: "edit-live", Every: time.Hour, Offset: at(27, 30), Length: cadenceRequest},
		{Row: "edit-meta", Every: time.Hour, Offset: at(28, 30), Length: cadenceRequest},
		{Row: "stream-churn", Every: time.Hour, Offset: at(37, 30), Length: 22 * time.Second, Busy: 52 * time.Second},
		// The bursts last 60 s and their last sessions 2 s; those of HLS and
		// DASH show until about :48:03, and the beat after that is kept clear too.
		{Row: "storm", Every: 6 * time.Hour, Offset: 3*time.Hour + at(46, 30), Length: 62 * time.Second, Busy: 2 * time.Minute},
		{Row: "flap", Every: 24 * time.Hour, Offset: 4*time.Hour + at(46, 30), Length: 2 * time.Minute, Busy: 165 * time.Second},
		// The listener is away from its port for 60 s, and the players of
		// out-rtsps are back within 30 s of its return.
		{Row: "listener-move", Every: 24 * time.Hour, Offset: 5*time.Hour + dailyAt, Length: 75 * time.Second, Busy: 2 * time.Minute},
		{Row: "sign-in-revoke", Every: 24 * time.Hour, Offset: 6*time.Hour + dailyAt, Length: 15 * time.Second},
		// 48 callers that start over 15 s and stay 25 s each, and one more at
		// second 19, when all of them are there.
		{Row: "player-limit", Every: 24 * time.Hour, Offset: 7*time.Hour + dailyAt, Length: 45 * time.Second, Busy: 50 * time.Second},
		// Two edits, and after each 10 s and a minute of the journal.
		{Row: "log-level", Every: 24 * time.Hour, Offset: 8*time.Hour + dailyAt, Length: 150 * time.Second},
		{Row: "cli-token", Every: 24 * time.Hour, Offset: 10*time.Hour + dailyAt, Length: 15 * time.Second, Busy: 20 * time.Second},
		// The hourly checks run one after another, so each shows what they all leave.
		{Row: "thumbnail", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "watermark", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "dvr", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "dvr-ladder", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "settings", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "auth", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "sign-ins", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "policy", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "docs", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "console-read", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "secret-scan", Every: time.Hour, Offset: checksAt, Length: checksRun, Busy: checksRun},
		{Row: "template-rebuild", Every: time.Hour, Offset: at(57, 30), Length: cadenceRequest, Busy: 30 * time.Second},
		// s-churn has no player: only its state shows the restart.
		{Row: "restart-stream", Every: time.Hour, Offset: at(58, 30), Length: cadenceRequest, Busy: 30 * time.Second},
		// 15 s and up to 5 s for the reader to end; gone by second :16.
		{Row: "churn-players", Every: time.Minute, Offset: at(0, 25), Length: 20 * time.Second, Busy: 20*time.Second + cadenceInferred},
	}
}

// QuietBeat reports whether a heartbeat at that time is a quiet one: second
// :20 of its minute, or the time until the next heartbeat.
func QuietBeat(at time.Time) bool {
	s := at.Second()
	return s >= 20 && s < 30
}

// EndsAgree reports whether two heartbeats can be the two ends of a unit of
// op-leak: both read the status and the sessions, and both saw the same
// stream names, runtime streams included, and the same play sessions.
func EndsAgree(a, b Sample) bool {
	if a.APIErr != "" || b.APIErr != "" || a.Sessions == nil || b.Sessions == nil {
		return false
	}
	return maps.Equal(streamNames(a), streamNames(b)) && maps.Equal(a.Sessions, b.Sessions)
}

// streamNames are the names of the streams that s lists.
func streamNames(s Sample) map[string]bool {
	out := make(map[string]bool, len(s.Streams))
	for _, st := range s.Streams {
		out[st.Name] = true
	}
	return out
}
