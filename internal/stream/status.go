package stream

import (
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// View is what one generation serves. It is immutable; the supervisor swaps
// it.
type View struct {
	Gen     uint64                    // the generation, from 1; 0 between generations
	Outputs spec.Outputs              // the outputs that are on
	Single  map[string]*hub.Hub       // served name → the hub of HTTP-TS, RTMP, RTSP, SRT and push
	Packs   map[string]*live.Packager // served name → its packager; empty while neither HLS nor DASH is on and nothing is recorded
	Source  *hub.Hub                  // the source hub: copy://<name>
	Policy  string                    // the resolved spec's playback_policy; "" none
}

// The states of a stream.
const (
	stateStopped  = "stopped"  // no supervisor runs it
	stateStarting = "starting" // no input has been active in this generation
	stateRunning  = "running"  // an input is active
	stateNoInput  = "no_input" // an input was active and none is now
	stateBackoff  = "backoff"  // between generations after a failure
)

// statePushDisabled is the state of a push target that is switched off; the
// others are rtmppush's.
const statePushDisabled = "disabled"

// Status is a stream's state for the API.
type Status struct {
	Name string `json:"name"`
	// Title and Tags are the document's as a response shows them
	// (spec.Stream.Labels), for lists of streams; Manager fills them. The
	// description is in the document only.
	Title       string       `json:"title,omitempty"`
	Tags        []string     `json:"tags,omitempty"`
	State       string       `json:"state"`              // "stopped", "starting", "running", "no_input", "backoff"
	Template    string       `json:"template,omitempty"` // its document's template key, or the template of a runtime stream
	Runtime     bool         `json:"runtime,omitempty"`  // a runtime stream (R-TP16)
	Generation  uint64       `json:"generation"`
	Since       time.Time    `json:"since"`                   // when the generation started
	Restarts    uint64       `json:"restarts"`                // rebuilds after a failure
	Rebuilds    uint64       `json:"rebuilds"`                // rebuilds for an edit
	LastError   string       `json:"last_error,omitempty"`    // scrubbed; prefixed "input N: ", "inputs: ", "watermark: ", "transcoder: ", "thumbnailer: ", "dvr: " or "build: "
	LastErrorAt *time.Time   `json:"last_error_at,omitempty"` // when LastError was recorded
	Served      []string     `json:"served"`
	Outputs     spec.Outputs `json:"outputs"` // push URLs redacted
	// Sessions is the live play sessions by output, for each output that
	// is on. The supervisor leaves it nil; the server fills it (R-SE14).
	Sessions    map[string]int `json:"sessions"`
	Inputs      []string       `json:"inputs"`       // redacted
	ActiveInput int            `json:"active_input"` // -1 when none
	// PinnedInput is the input a manual switch pinned (ActivateInput): -1
	// when none, for a stream that is not running, and once input 0 is
	// active.
	PinnedInput int    `json:"pinned_input"`
	Switches    uint64 `json:"input_switches"`
	// InputStats has one entry per input, in Inputs' order; never nil.
	InputStats []InputStat `json:"input_stats"`
	Tracks     []Track     `json:"tracks"` // the source hub's live tracks
	Transcoder *Transcoder `json:"transcoder,omitempty"`
	Pushes     []Push      `json:"pushes,omitempty"`
	// Renditions are the running generation's rungs, in its ladder's order;
	// nil without a ladder.
	Renditions []Rendition `json:"renditions,omitempty"`
}

// Stopped reports whether no supervisor runs the stream (state "stopped").
func (st Status) Stopped() bool { return st.State == stateStopped }

// Track is one live track of a hub, with its rates; FPS, Width and Height
// are of video, Channels and SampleRate of audio.
type Track struct {
	Track       int     `json:"track"`
	Kind        string  `json:"kind"`
	Codec       string  `json:"codec"`
	Codecs      string  `json:"codecs,omitempty"`      // RFC 6381, of the config; absent until known
	BitrateKbps int     `json:"bitrate_kbps"`          // EWMA; 0 before two samples
	Width       int     `json:"width,omitempty"`       // from the config
	Height      int     `json:"height,omitempty"`      // from the config
	FPS         float64 `json:"fps,omitempty"`         // EWMA, 2 decimals; absent until measured
	Channels    int     `json:"channels,omitempty"`    // from the config
	SampleRate  int     `json:"sample_rate,omitempty"` // from the config
}

// Transcoder is the state of a stream's transcoder or thumbnailer.
type Transcoder struct {
	PID              int    `json:"pid"`
	Spawns           uint64 `json:"spawns"`
	Exits            uint64 `json:"exits"`
	EncoderFallbacks uint64 `json:"encoder_fallbacks"`
	BFramesCapped    uint64 `json:"bframes_capped"`
	EncoderRefusals  uint64 `json:"encoder_refusals"`
	Thumbnails       uint64 `json:"thumbnails"`
}

// Push is the state of one push.
type Push struct {
	ID        string `json:"id"` // the first 8 hex digits of a keyed tag of the stream's name and the URL (new at every start): the metrics' target label
	Name      string `json:"name,omitempty"`
	Target    string `json:"target"` // redacted
	State     string `json:"state"`  // the pusher's, or "disabled" for a target that is switched off
	Connects  uint64 `json:"connects"`
	Failures  uint64 `json:"failures"`
	LastError string `json:"last_error,omitempty"`
}

// snapshot is what Status and Collect read of the supervisor, taken under
// its lock. The generation's own counters are read after it.
type snapshot struct {
	sp                 spec.Stream
	g                  *generation
	pushes             []pushEntry
	backoff, stopped   bool
	restarts, rebuilds uint64
	operator           uint64
	lastErr            string
	lastErrAt          time.Time
}

func (s *Supervisor) snapshot() snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return snapshot{
		sp: s.spec, g: s.cur, pushes: s.pushes, backoff: s.backoff, stopped: s.stopped,
		restarts: s.restarts, rebuilds: s.rebuilds, operator: s.operator, lastErr: s.lastErr, lastErrAt: s.lastErrAt,
	}
}

// state derives the stream's state. With a generation it comes from the
// pipeline, not from the hub: Hub.Live stays true once a keyframe was
// written, whatever happens to the input.
func (n snapshot) state(active int) string {
	switch {
	case n.stopped:
		return stateStopped
	case n.g == nil && n.backoff:
		return stateBackoff
	case n.g == nil:
		return stateStarting
	case active >= 0:
		return stateRunning
	case n.g.active.Load():
		return stateNoInput
	default:
		return stateStarting
	}
}

// pipeStats returns the generation's pipeline counters; without a
// generation no input is active.
func (n snapshot) pipeStats() pipeline.Stats {
	if n.g == nil {
		return pipeline.Stats{Active: -1}
	}
	return n.g.pipe.Stats()
}

// state returns the stream's state alone, for the manager's count.
func (s *Supervisor) state() string {
	n := s.snapshot()
	return n.state(n.pipeStats().Active)
}

// Status returns the stream's state. It is safe from any goroutine.
func (s *Supervisor) Status() Status {
	n := s.snapshot()
	ps := n.pipeStats()
	red := n.sp.Redacted()
	st := Status{
		Name:        s.name,
		State:       n.state(ps.Active),
		Restarts:    n.restarts,
		Rebuilds:    n.rebuilds,
		LastError:   n.lastErr,
		Served:      n.sp.Served(),
		Outputs:     red.Out(),
		Inputs:      inputsOf(red),
		ActiveInput: ps.Active,
		PinnedInput: -1,
		Switches:    ps.Switches,
		Tracks:      []Track{},
	}
	if n.lastErr != "" {
		at := n.lastErrAt
		st.LastErrorAt = &at
	}
	g := n.g
	if g == nil {
		st.InputStats = idleInputs(len(n.sp.Inputs))
		return st
	}
	st.Generation, st.Since = g.n, g.since
	st.PinnedInput = g.pipe.Pinned()
	st.InputStats = inputStatsFor(sourcesOf(n.sp), g.pipe.InputStats())
	st.Tracks = tracksOf(g.source)
	tr, ok := g.child()
	if ok {
		st.Transcoder = &Transcoder{
			PID: tr.PID, Spawns: tr.spawns, Exits: tr.exits,
			EncoderFallbacks: tr.Child.EncoderFallbacks, BFramesCapped: tr.Child.BFramesCapped,
			EncoderRefusals: tr.EncoderRefusals, Thumbnails: tr.thumbnails,
		}
	}
	// The transcoder's own spawns: a thumbnailer's are not the rungs'.
	st.Renditions = renditionsOf(g, tr.Spawns)
	for _, e := range n.pushes {
		push := Push{ID: e.id, Name: e.name, Target: e.target, State: statePushDisabled}
		if e.run != nil {
			p := e.run.p.Stats()
			push.State, push.Connects, push.Failures, push.LastError = string(p.State), p.Connects, p.Failures, p.LastError
		}
		st.Pushes = append(st.Pushes, push)
	}
	return st
}

func kindName(k media.Kind) string {
	switch k {
	case media.KindVideo:
		return "video"
	case media.KindAudio:
		return "audio"
	default:
		return "unknown"
	}
}

// childStats are the counters of a generation's transcoder and thumbnailer
// together: a stream has a transcoder, a thumbnailer, or (a ladder that only
// copies, with a thumbnail) both, and then only the thumbnailer has a child.
type childStats struct {
	transcode.Stats        // the transcoder's; zero without a ladder
	ladder          bool   // the stream has a transcoder
	up              bool   // a child is running
	spawns, exits   uint64 // of both
	thumbnails      uint64 // shots made, by either
	thumbsFailed    uint64 // shots that could not be made, by either
}

// child returns the generation's transcoder and thumbnailer counters; ok is
// false for a stream with neither.
func (g *generation) child() (childStats, bool) {
	var c childStats
	if g.tr == nil && g.nailer == nil {
		return c, false
	}
	if g.tr != nil {
		c.Stats = g.tr.Stats()
		c.ladder = true
		c.up = c.PID != 0
		c.spawns, c.exits = c.Spawns, c.Exits
		c.thumbnails, c.thumbsFailed = c.Child.Thumbnails, c.Child.ThumbnailsFailed
	}
	if g.nailer != nil {
		n := g.nailer.Stats()
		// The thumbnailer reports no PID: its child runs between a spawn and
		// the exit that follows it.
		c.up = c.up || n.Spawns > n.Exits
		c.spawns += n.Spawns
		c.exits += n.Exits
		c.thumbnails += n.Shots
		c.thumbsFailed += n.Failed
	}
	return c, true
}

// Shot returns the stream's latest thumbnail and when it arrived; ok is
// false while there is none, and for a stream without a thumbnail.
func (s *Supervisor) Shot() (shot picture.Shot, at time.Time, ok bool) {
	s.mu.Lock()
	g := s.cur
	s.mu.Unlock()
	if g == nil || g.shot == nil {
		return picture.Shot{}, time.Time{}, false
	}
	return g.shot()
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Collect writes the stream's series, each with stream=<name>. The series
// of the stream itself are always written, but for the input's SRTP
// counters, which are written while the active reader has them and count
// from zero for every reader: the series starts again at each failover and
// reopen. Those of its inputs, tracks, hubs, packagers, transcoder and
// pushes are written only while a generation runs, and they count from
// zero in every generation.
func (s *Supervisor) Collect(w *metrics.Writer) {
	n := s.snapshot()
	ps := n.pipeStats()
	stream := metrics.L("stream", s.name)
	l := func(pairs ...string) []metrics.Label {
		out := []metrics.Label{stream}
		for i := 0; i+1 < len(pairs); i += 2 {
			out = append(out, metrics.L(pairs[i], pairs[i+1]))
		}
		return out
	}
	var gen uint64
	if n.g != nil {
		gen = n.g.n
	}
	w.Gauge("openstreamer_stream_up", "Whether the stream has an active input.", b2f(n.state(ps.Active) == stateRunning), stream)
	w.Gauge("openstreamer_stream_generation", "The generation the stream serves, 0 between generations.", float64(gen), stream)
	const restarts = "Rebuilds of the stream, by reason."
	w.Counter("openstreamer_stream_restarts_total", restarts, float64(n.restarts), l("reason", "failure")...)
	w.Counter("openstreamer_stream_restarts_total", restarts, float64(n.rebuilds), l("reason", "edit")...)
	w.Counter("openstreamer_stream_restarts_total", restarts, float64(n.operator), l("reason", restartOperator)...)
	w.Gauge("openstreamer_stream_active_input", "The index of the active input, -1 when none.", float64(ps.Active), stream)
	w.Counter("openstreamer_stream_input_switches_total", "Switches of the active input.", float64(ps.Switches), stream)
	w.Counter("openstreamer_stream_input_eof_total", "Inputs that ended and were restarted.", float64(s.eofs.Load()), stream)
	w.Counter("openstreamer_stream_unmapped_frames_total", "Frames of input tracks outside the layout.", float64(ps.Unmapped), stream)
	w.Counter("openstreamer_stream_drift_breaks_total", "Timeline breaks made for clock drift.", float64(ps.Clock.DriftBreaks), stream)
	// The active reader's SRTP counters, while it has them: an RTSP pull with
	// an SRTP media. They are the reader's own, so the series counts from
	// zero for every reader.
	const srtpDropped = "RTP and RTCP packets of the active input's SRTP media dropped, by reason: " +
		"auth failed authentication, which includes a packet too malformed to carry a tag, an authentic packet " +
		"of a ninth SSRC, a complete plain SR or RR on an SRTP track and RTCP sent as the reader's own SSRC; " +
		"replay was a replay. It counts from zero for every reader: it starts again at each failover and reopen."
	if v, ok := ps.Input["srtp_auth_failures"]; ok {
		w.Counter("openstreamer_stream_input_srtp_dropped_total", srtpDropped, float64(v), l("reason", "auth")...)
	}
	if v, ok := ps.Input["srtp_replays"]; ok {
		w.Counter("openstreamer_stream_input_srtp_dropped_total", srtpDropped, float64(v), l("reason", "replay")...)
	}
	g := n.g
	if g == nil {
		return
	}
	v := s.View()
	if v.Gen != g.n {
		// Between the snapshot and here the generation ended, or it is not
		// published yet: its hubs and packagers are not served.
		v = &View{}
	}
	for _, name := range slices.Sorted(maps.Keys(v.Single)) {
		w.Gauge("openstreamer_hub_subscribers", "Subscribers of a served hub.", float64(len(v.Single[name].Stats())), l("name", name)...)
	}
	const packErrs = "Packager errors, by kind."
	for _, name := range slices.Sorted(maps.Keys(v.Packs)) {
		p := v.Packs[name]
		w.Counter("openstreamer_packager_errors_total", packErrs, float64(p.Errors()), l("name", name, "kind", "mux")...)
		w.Counter("openstreamer_packager_errors_total", packErrs, float64(p.CodecErrors()), l("name", name, "kind", "codec")...)
		w.Counter("openstreamer_packager_errors_total", packErrs, float64(p.FallbackAnchors()), l("name", name, "kind", "anchor")...)
	}
	for _, name := range slices.Sorted(maps.Keys(v.Packs)) {
		rungs := v.Packs[name].Rungs()
		for _, track := range slices.Sorted(maps.Keys(rungs)) {
			w.Counter("openstreamer_packager_rung_gaps_total", "Segments an ABR presentation packaged without a rung.",
				float64(rungs[track].Gaps), l("name", name, "track", strconv.Itoa(track))...)
		}
	}
	collectStats(w, l, g)
	if c, ok := g.child(); ok {
		collectChild(w, l, g, c)
	}
	// A target that is switched off has no series: a push_up of 0 is a push
	// that should publish and does not.
	var runs []*pushRun
	for _, e := range n.pushes {
		if e.run != nil {
			runs = append(runs, e.run)
		}
	}
	pushes := make([]rtmppush.Stats, len(runs))
	for i, r := range runs {
		pushes[i] = r.p.Stats()
		w.Gauge("openstreamer_push_up", "Whether the push is publishing.", b2f(pushes[i].State == rtmppush.StatePublishing), l("target", r.id)...)
	}
	for _, f := range []struct {
		name, help string
		get        func(rtmppush.Stats) uint64
	}{
		{"openstreamer_push_connects_total", "Publishes the push target accepted.", func(p rtmppush.Stats) uint64 { return p.Connects }},
		{"openstreamer_push_failures_total", "Push connections and attempts that failed.", func(p rtmppush.Stats) uint64 { return p.Failures }},
		{"openstreamer_push_republishes_total", "Push connections published again for a codec change.", func(p rtmppush.Stats) uint64 { return p.Republishes }},
		{"openstreamer_push_messages_total", "RTMP messages written to the push target.", func(p rtmppush.Stats) uint64 { return p.Messages }},
		{"openstreamer_push_resyncs_total", "Deliveries to the push that reported lost frames.", func(p rtmppush.Stats) uint64 { return p.Resyncs }},
	} {
		for i, r := range runs {
			w.Counter(f.name, f.help, float64(f.get(pushes[i])), l("target", r.id)...)
		}
	}
}

// collectChild writes the transcoder families: those of the child for any
// stream with a transcoder or a thumbnailer, the rest for a ladder only.
func collectChild(w *metrics.Writer, l func(...string) []metrics.Label, g *generation, c childStats) {
	w.Gauge("openstreamer_transcoder_up", "Whether the transcoder child is running.", b2f(c.up), l()...)
	w.Counter("openstreamer_transcoder_spawns_total", "Transcoder children started.", float64(c.spawns), l()...)
	w.Counter("openstreamer_transcoder_exits_total", "Transcoder children that exited or failed to start.", float64(c.exits), l()...)
	if c.ladder {
		w.Counter("openstreamer_transcoder_losses_total", "Losses on the transcoder's source subscription.", float64(c.Losses), l()...)
		w.Counter("openstreamer_transcoder_frames_in_total", "Frames the transcoder read from the source.", float64(c.FramesIn), l()...)
		for i, n := range c.FramesOut {
			if i < len(g.labels) {
				w.Counter("openstreamer_transcoder_frames_out_total", "Frames written to a rendition.", float64(n), l("rendition", g.labels[i])...)
			}
		}
		const dropped = "Frames the transcoder dropped, by reason."
		for _, d := range []struct {
			reason string
			n      uint64
		}{
			{"before_key", c.DroppedBeforeKey},
			{"merge", c.MergeDropped},
			{"oversize", c.Oversize},
			{"presentation", c.PresentationDropped},
		} {
			w.Counter("openstreamer_transcoder_dropped_frames_total", dropped, float64(d.n), l("reason", d.reason)...)
		}
		w.Counter("openstreamer_transcoder_encoder_fallbacks_total", "Rungs that fell back to the software encoder.",
			float64(c.Child.EncoderFallbacks), l()...)
		w.Counter("openstreamer_transcoder_bframes_capped_total",
			"Rungs whose B-frames were lowered to what the GPU's NVENC encodes.", float64(c.Child.BFramesCapped), l()...)
		w.Counter("openstreamer_transcoder_encoder_refusals_total",
			"Transcoder children that ended because a no_fallback rendition could not open its encoder.",
			float64(c.EncoderRefusals), l()...)
		const mediaErrs = "Media errors the transcoder child reported, by kind."
		for _, e := range []struct {
			kind string
			n    uint64
		}{
			{"audio_corrupt", c.Child.AudioCorrupt},
			{"video_corrupt", c.Child.VideoCorrupt},
			{"audio_dropped", c.Child.AudioDropped},
			{"reanchors", c.Child.Reanchors},
			{"dropped_tracks", c.Child.DroppedTracks},
		} {
			w.Counter("openstreamer_transcoder_media_errors_total", mediaErrs, float64(e.n), l("kind", e.kind)...)
		}
	}
	const thumbs = "Thumbnails, by result."
	w.Counter("openstreamer_transcoder_thumbnails_total", thumbs, float64(c.thumbnails), l("result", "ok")...)
	w.Counter("openstreamer_transcoder_thumbnails_total", thumbs, float64(c.thumbsFailed), l("result", "failed")...)
}
