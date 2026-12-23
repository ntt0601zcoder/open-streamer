package soak

import "slices"

// wordLists are the fixed words of the records, by where they stand. A word
// may stand in more than one place.
var wordLists = [][]string{
	// Record.Kind, and GuardHit.Record's "log".
	{"sample", "snapshot", "progress", "event", "window", "scan", "console", "mark", "finding", "guard", "log"},
	// Event.Kind.
	{
		"planned", "op", "hold", "edit", "check", "probe", "source-exit", "source-start", "webhook", "feed",
		"active-input", "storm", "wrap", "setup", "av",
	},
	// Mark.Kind, and the reasons of a grade.
	{"run-start", "resume", "clock-start", "stop-clock", "planned-restart", "grade"},
	{"host-starved", "gpu-busy", "source-fault", "tool-fault", "by-design", "confirmed"},
	// Severity, Finding.Why, and why the clock paused.
	{"none", "S3", "S2", "S1"},
	{"source-exit", "starved", "review-bound"},
	{"gap", "suspend", "reboot", "resume"},
	// The guard's kinds, and Scan.Where.
	{kindSecret, "pbkdf2-hash", "pem-key", "authorization", "home-path", "layout-path"},
	{"journal", "tool-journal", "metrics", "status", "sessions", "streams", "policies", "config", "events", "webhooks"},
	// The categories of an error: of the sampler, of the players, and of
	// the console's tab, whose last line has "stopped".
	{"timeout", "refused", "http-4xx", "http-5xx", "parse", "unreadable", "other"},
	{"eof", "tls", "protocol", "token-expired", "rate-limited", "canceled"},
	{"signed-out", "no-dashboard", "page-error", "stopped"},
	// StreamState.LastErr, StreamState.State, and a child with no stream.
	{"input", "inputs", "watermark", "transcoder", "thumbnailer", "pipeline", "dvr", "build", "other"},
	{"stopped", "starting", "running", "no_input", "backoff"},
	// What the server answers to an edit.
	{"created", "started", "stopped", "unchanged", "updated", "metadata", "outputs", "live", "rebuild", "deleted", "restarted"},
	// Event.Got and Event.Expect: an operation that did not run or waited, a
	// source, a probe, its measure of sound against picture, the checks, the
	// DVR's gaps and playbacks, the policy check, the webhooks and the feed,
	// the reaper, the manual switch, and the file that takes over.
	{"skipped", "wrap", "recovery"},
	{"adopted", "started"},
	{"ok", "exit", "error"},
	{"paired", "unpaired", "no-sound"},
	{"gap", "played", "failed", "unrecorded"},
	{"counted", "uncounted", "no-session"},
	{"delivered", "missing", "bad-signature", "reset"},
	{"reaped", "listed"},
	{"pinned", "cleared", "failback", "paced"},
	// The cases added on 2026-12-23. A sign-in: what a token is expected to
	// be and what it was; "restarted" above is one whose server started
	// again. A count against its most. A player at the limit. The journal
	// under a log level, and the levels. A port. A setting read back. What a
	// webhook target leaves out. The recording's renditions. The session
	// across a change of its key.
	{"admitted", "refused", "idle", "expired", "signed-out", "revoked", "unknown"},
	{"bounded", "over"},
	{"limit"},
	{"quiet", "lines", "info", "warn"},
	{"open", "closed"},
	{"set", "differs"},
	// What a settings check read, in Event.Target; "live" and "watermark" are
	// above.
	{"relay", "spare"},
	{"left-out", "filtered", "unfiltered"},
	{"first", "all"},
	{"playing", "cut"},
	// The states of the toggle rows: edit-outputs, edit-live, edit-timeout,
	// edit-rebuild, template-rebuild and asset-refresh; edit-meta has those
	// of asset-refresh.
	{"on/a", "on/b", "off/a", "off/b"},
	{"en", "vi"},
	{"10", "12"},
	{"both/300", "both/320", "video/300", "video/320"},
	{"10", "20"},
	{"a", "b"},
	// Why op-leak dropped a unit.
	{"streams", "sessions", "window", "unread"},
}

// Words are the fixed words that a record may hold beside the IDs of Rows
// and Bounds, the stream names, the names of the conform rules and an HTTP
// status, sorted, each once. A package that writes a word tests that it is
// here, and the guard's tests that none of them looks like a secret.
func Words() []string {
	out := slices.Concat(wordLists...)
	slices.Sort(out)
	return slices.Compact(out)
}
