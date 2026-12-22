package events

import "time"

// The data structs of R-W5. Every field is a number, a boolean, a
// time.Time, a URL, an Error or a string tagged events:"plain" (R-W6). A
// struct that holds a slice has an owned method (owner), which
// TestSlicesOwned checks.

// None is the data of an event without data; it encodes as {}.
type None struct{}

// ServerInfo is server.started's data.
type ServerInfo struct {
	Version string `json:"version" events:"plain"`
}

// Applied is config.applied's data.
type Applied struct {
	Source          string   `json:"source" events:"plain"` // api or file
	ETag            string   `json:"etag" events:"plain"`
	RestartRequired []string `json:"restart_required" events:"plain"` // config keys
}

func (a Applied) owned() any {
	a.RestartRequired = cloneStrings(a.RestartRequired)
	return a
}

// Failure is the data of a failed reload: config.reload_failed and
// tls.reload_failed.
type Failure struct {
	Error Error `json:"error"`
}

// Cert is tls.reloaded's data.
type Cert struct {
	NotAfter time.Time `json:"not_after"`
	Names    []string  `json:"names" events:"plain"` // the certificate's DNS names
}

func (c Cert) owned() any {
	c.Names = cloneStrings(c.Names)
	return c
}

// Created is stream.created's data. Runtime and Template are set for a
// runtime stream (R-TP10): one an auto-publish made from that template,
// which exists in memory only.
type Created struct {
	Disabled bool   `json:"disabled"`
	Runtime  bool   `json:"runtime,omitempty"`
	Template string `json:"template,omitempty" events:"plain"` // a config template's name
}

// Deleted is stream.deleted's data: {} for a stream of the config; for a
// runtime stream, Runtime and why it ended (Reason: idle, replaced,
// template_removed or limit).
type Deleted struct {
	Runtime bool   `json:"runtime,omitempty"`
	Reason  string `json:"reason,omitempty" events:"plain"` // a fixed list
}

// Updated is stream.updated's data.
type Updated struct {
	Applied string `json:"applied" events:"plain"` // metadata, outputs, live, rebuild, stopped or started
}

// Restarted is stream.restarted's data.
type Restarted struct {
	Reason string `json:"reason" events:"plain"` // a fixed list: operator
}

// StreamFailure is stream.failed's data.
type StreamFailure struct {
	Error     Error  `json:"error"`
	Restarts  uint64 `json:"restarts"`
	RetryInMS int64  `json:"retry_in_ms"`
}

// Input is input.active's data.
type Input struct {
	Input int `json:"input"`
	URL   URL `json:"url"`
}

// Switch is input.switched's data. From is -1 when the input that was
// active was removed by an edit; URL is To's. Reason is why the switch
// happened: failover, failback, manual or edit.
type Switch struct {
	From   int    `json:"from"`
	To     int    `json:"to"`
	URL    URL    `json:"url"`
	Reason string `json:"reason" events:"plain"` // a fixed list: failover, failback, manual, edit
}

// InputFailure is input.failed's data.
type InputFailure struct {
	Input  int   `json:"input"`
	URL    URL   `json:"url"`
	Error  Error `json:"error"`
	Active bool  `json:"active"`
}

// Child is transcoder.started's data.
type Child struct {
	Child  string `json:"child" events:"plain"` // transcoder or thumbnailer
	PID    int    `json:"pid"`
	Spawns uint64 `json:"spawns"`
}

// ChildExit is transcoder.exited's data. PID is 0 when the child failed
// to start.
type ChildExit struct {
	Child string `json:"child" events:"plain"` // transcoder or thumbnailer
	PID   int    `json:"pid"`
	Error Error  `json:"error"`
}

// Push is push.connected's data.
type Push struct {
	Push   string `json:"push" events:"plain"` // the push ID
	Target URL    `json:"target"`
}

// PushFailure is push.failed's data.
type PushFailure struct {
	Push   string `json:"push" events:"plain"` // the push ID
	Target URL    `json:"target"`
	Error  Error  `json:"error"`
}

// Test is webhook.test's data.
type Test struct {
	Target string `json:"target" events:"plain"` // the webhook target's name
}

// Session is a play or publish session (M6.4's R-SE12, R-TP15):
// session.started's data.
// Every string is plain: none is ever a secret. Remote is ip:port, or the
// IP alone for an inferred session and an address from X-Forwarded-For.
// Country is the country of the address when the session started, an ISO
// 3166-1 alpha-2 code, left out when it is not known.
type Session struct {
	ID             string    `json:"id" events:"plain"`
	Direction      string    `json:"direction" events:"plain"` // play or publish (R-TP15)
	Served         string    `json:"served" events:"plain"`
	Output         string    `json:"output" events:"plain"`
	Remote         string    `json:"remote" events:"plain"`
	Country        string    `json:"country,omitempty" events:"plain"`
	Secure         bool      `json:"secure"`
	Transport      string    `json:"transport,omitempty" events:"plain"`
	SRTP           bool      `json:"srtp,omitempty"`
	Inferred       bool      `json:"inferred,omitempty"`
	Timeshift      bool      `json:"timeshift,omitempty"`
	Authorized     bool      `json:"authorized"`
	TokenID        string    `json:"token_id,omitempty" events:"plain"`
	TokenExpiresAt time.Time `json:"token_expires_at,omitzero"`
	StartedAt      time.Time `json:"started_at"`
}

// SessionEnd is session.ended's data: the session, why it ended (the
// output's own end reason, or kicked, token_expired, auth, policy,
// listener_closed, idle or shutdown), the bytes written and how long it
// lasted.
type SessionEnd struct {
	Session
	Reason     string `json:"reason" events:"plain"`
	Bytes      uint64 `json:"bytes"`
	DurationMS int64  `json:"duration_ms"`
}

// Refusal is session.refused's data: a refused play request. Remote is
// the client's IP alone, and Country its country as in Session. Reason is
// one of missing, invalid, expired, held, ip_denied, ip_not_allowed,
// country_denied, country_not_allowed, user_agent_denied,
// user_agent_not_allowed, domain_not_allowed, geoip_unavailable and
// unknown_policy, or a player limit's address_limit, stream_limit and
// server_limit; Policy is the stream's playback_policy, or "". Nothing of
// the token, the User-Agent or the Referer is in it.
type Refusal struct {
	Served    string `json:"served" events:"plain"`
	Output    string `json:"output" events:"plain"`
	Remote    string `json:"remote" events:"plain"`
	Country   string `json:"country,omitempty" events:"plain"`
	Timeshift bool   `json:"timeshift,omitempty"`
	Reason    string `json:"reason" events:"plain"`
	Policy    string `json:"policy" events:"plain"`
}

// RecordingEnd is recording.stopped's data: why the recording's session
// ended, as dvr's Feed.Close returned it: dvr_off, stream_restarted,
// stream_stopped or server_stopped (M6.2's R-DV24).
type RecordingEnd struct {
	Reason string `json:"reason" events:"plain"`
}

// RecordingDrop is recording.dropped's data: why the recording dropped a
// segment, queue or write (M6.2's R-DV24).
type RecordingDrop struct {
	Reason string `json:"reason" events:"plain"`
}

// The events of R-W5.
var (
	ServerStarted = Declare[ServerInfo]("server.started",
		"The server started; it precedes every loaded stream's stream.started.")
	ServerStopping = Declare[None]("server.stopping",
		"The server's stop began.")
	ConfigApplied = Declare[Applied]("config.applied",
		"A changed config text was applied, from the API or the file.")
	ConfigReloadFailed = Declare[Failure]("config.reload_failed",
		"A config reload failed.")
	TLSReloaded = Declare[Cert]("tls.reloaded",
		"A new TLS certificate was taken.")
	TLSReloadFailed = Declare[Failure]("tls.reload_failed",
		"Reading the TLS certificate failed (once per distinct error).")
	StreamCreated = Declare[Created]("stream.created",
		"A stream was created.")
	StreamUpdated = Declare[Updated]("stream.updated",
		"A stream was edited, with what was applied.")
	StreamDeleted = Declare[Deleted]("stream.deleted",
		"A stream was deleted.")
	StreamStarted = Declare[None]("stream.started",
		"A stream's supervisor started.")
	StreamStopped = Declare[None]("stream.stopped",
		"A stream's supervisor stopped: deleted, disabled or shutdown.")
	StreamFailed = Declare[StreamFailure]("stream.failed",
		"A stream's generation failed or could not be built; it restarts after a backoff.")
	StreamRestarted = Declare[Restarted]("stream.restarted",
		"An operator restarted a stream: its generation is built again from the same config.")
	InputActive = Declare[Input]("input.active",
		"An input became active, other than by a switch.")
	InputSwitched = Declare[Switch]("input.switched",
		"The stream switched to another input.")
	InputFailed = Declare[InputFailure]("input.failed",
		"An input failed.")
	TranscoderStarted = Declare[Child]("transcoder.started",
		"A transcoder or thumbnailer child started; spawns above 1 is a respawn.")
	TranscoderExited = Declare[ChildExit]("transcoder.exited",
		"A transcoder or thumbnailer child exited with an error.")
	PushConnected = Declare[Push]("push.connected",
		"An RTMP push was accepted by its target.")
	PushFailed = Declare[PushFailure]("push.failed",
		"An RTMP push failed; it retries after a backoff.")
	WebhookTest = Declare[Test]("webhook.test",
		"A test event sent to one webhook target, outside the sequence.")
)

// The recordings' events (M6.2's R-DV24).
var (
	RecordingStarted = Declare[None]("recording.started",
		"A stream's recording began a session.")
	RecordingStopped = Declare[RecordingEnd]("recording.stopped",
		"A stream's recording ended a session, with why.")
	RecordingDropped = Declare[RecordingDrop]("recording.dropped",
		"A stream's recording dropped a segment: once per run of drops, at its first.")
)

// The play sessions' events (M6.4's R-SE18): an opt-in family, which the
// pattern "*" and a target without an events filter do not receive.
var (
	SessionStarted = DeclareOptIn[Session]("session.started", "A play session began.")
	SessionEnded   = DeclareOptIn[SessionEnd]("session.ended", "A play session ended.")
	SessionRefused = DeclareOptIn[Refusal]("session.refused", "A play request was refused.")
)
