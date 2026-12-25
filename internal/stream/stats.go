package stream

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
)

// sampleEvery is the period of Manager.Run's sampler: every running
// stream's rates are fed once per tick.
const sampleEvery = time.Second

// sourceHub is the hub label of the source hub's track series.
const sourceHub = "source"

// InputStat is one input's statistics in a Status.
type InputStat struct {
	Index       int          `json:"index"`        // in inputs
	State       string       `json:"state"`        // "active", "standby", "opening", "backoff" or "idle"
	BitrateKbps int          `json:"bitrate_kbps"` // media payload read, EWMA; 0 before two samples
	Errors      []InputError `json:"errors"`       // its latest failures, oldest first; never nil
	// PacketLoss is the open reader's loss counts, while it measures them.
	PacketLoss *PacketLoss `json:"packet_loss,omitempty"`
}

// InputError is one failure of an input: scrubbed, then bounded.
type InputError struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

// PacketLoss is what an input's open connection lost and received.
type PacketLoss struct {
	Lost     uint64 `json:"lost"`
	Received uint64 `json:"received"`
}

// Rendition is one rung of the running generation's ladder in a Status.
type Rendition struct {
	Name              string   `json:"name"`                          // served: <stream>_<label>
	Label             string   `json:"label"`                         // the rung's
	TargetBitrateKbps int      `json:"target_bitrate_kbps,omitempty"` // the rung's bitrate_kbps; 0 for a copy rung
	BitrateKbps       int      `json:"bitrate_kbps"`                  // measured over every track of the rung's hub
	FPS               float64  `json:"fps,omitempty"`                 // of its video track, once measured
	Speed             *float64 `json:"speed"`                         // media seconds per wall second; nil until known
	Restarts          uint64   `json:"restarts"`                      // respawns of the stream's one transcoder child
	Codecs            string   `json:"codecs,omitempty"`              // RFC 6381, video then audio, as the HLS master's CODECS; absent while either is unknown (codecsOf)
	Tracks            []Track  `json:"tracks"`
}

// rung is one rung of a generation's ladder, recorded by build and never
// changed: Status and Sample read the generation's rungs, never the spec's
// ladder, which an edit replaces before the generation it built is gone.
type rung struct {
	label, served string
	target        int // the rung's bitrate_kbps; 0 for a copy rung
	hub           *hub.Hub
}

// Sample feeds the rates of the running generation: its pipeline's inputs,
// its source hub and each rung's hub. It does nothing between generations;
// a hub closed meanwhile ignores it. It is safe from any goroutine.
func (s *Supervisor) Sample(now time.Time) {
	s.mu.Lock()
	g := s.cur
	s.mu.Unlock()
	if g == nil {
		return
	}
	g.pipe.Sample(now)
	g.source.Sample(now)
	for _, r := range g.rungs {
		r.hub.Sample(now)
	}
}

// kbps rounds a rate in kilobits per second.
func kbps(x float64) int { return int(math.Round(x)) }

// round2 rounds x to 2 decimals.
func round2(x float64) float64 { return math.Round(x*100) / 100 }

// idleInputs returns one idle entry per input of a stream without a
// generation.
func idleInputs(n int) []InputStat {
	out := make([]InputStat, n)
	for i := range out {
		out[i] = InputStat{Index: i, State: string(pipeline.InputIdle), Errors: []InputError{}}
	}
	return out
}

// inputStatsFor returns one entry per input of srcs, the spec's. While an
// edit is applied the generation's pipeline still has the old inputs, whose
// statistics ins are: each entry takes those of the first input of its
// source that no earlier one took, as the pipeline will match them, and an
// input the pipeline does not have yet is idle.
func inputStatsFor(srcs []ingest.Input, ins []pipeline.InputStat) []InputStat {
	out := idleInputs(len(srcs))
	taken := make([]bool, len(ins))
	for i, src := range srcs {
		for j, in := range ins {
			if !taken[j] && in.Source.SameSource(src) {
				out[i], taken[j] = inputStatsOf(in, i), true
				break
			}
		}
	}
	return out
}

// inputStatsOf converts the pipeline's statistics of input i.
func inputStatsOf(in pipeline.InputStat, i int) InputStat {
	out := InputStat{
		Index: i, State: string(in.State), BitrateKbps: kbps(in.BitrateKbps),
		Errors: make([]InputError, len(in.Errors)),
	}
	for j, e := range in.Errors {
		out.Errors[j] = InputError{At: e.At, Message: e.Message}
	}
	if in.Loss {
		out.PacketLoss = &PacketLoss{Lost: in.Lost, Received: in.Received}
	}
	return out
}

// trackOf converts one live track of a hub: its rate always, the picture
// and frame rate of video, the sampling of audio.
func trackOf(tc hub.TrackConfig) Track {
	t := Track{Track: tc.Track, Kind: kindName(tc.Kind), Codec: "unknown", Codecs: tc.Codecs, BitrateKbps: kbps(tc.BitrateKbps)}
	if tc.Config != nil {
		t.Codec = tc.Config.Codec.String()
	}
	switch tc.Kind {
	case media.KindVideo:
		t.FPS = round2(tc.FPS)
		if tc.Config != nil {
			t.Width, t.Height = tc.Config.Width, tc.Config.Height
		}
	case media.KindAudio:
		if tc.Config != nil {
			t.Channels, t.SampleRate = tc.Config.Channels, tc.Config.SampleRate
		}
	}
	return t
}

// tracksOf converts the live tracks of h; never nil.
func tracksOf(h *hub.Hub) []Track {
	tcs := h.TrackConfigs()
	out := make([]Track, 0, len(tcs))
	for _, tc := range tcs {
		out = append(out, trackOf(tc))
	}
	return out
}

// codecsOf joins the codecs strings of a rung's tracks, given in track
// order, as the CMAF master playlist does for its variant: the lowest video
// track's, then the lowest audio track's. It is "" while either is unknown:
// a string that left one out would claim a player needs less than it does.
func codecsOf(tcs []hub.TrackConfig) string {
	var out []string
	for _, kind := range []media.Kind{media.KindVideo, media.KindAudio} {
		i := slices.IndexFunc(tcs, func(tc hub.TrackConfig) bool { return tc.Kind == kind })
		if i < 0 {
			continue
		}
		if tcs[i].Codecs == "" {
			return ""
		}
		out = append(out, tcs[i].Codecs)
	}
	return strings.Join(out, ",")
}

// renditionsOf returns the rungs of g, in its ladder's order, nil without
// a ladder. spawns is the transcoder's: one child encodes every rung, so
// each rung shows its respawns.
func renditionsOf(g *generation, spawns uint64) []Rendition {
	if len(g.rungs) == 0 {
		return nil
	}
	restarts := max(spawns, 1) - 1
	out := make([]Rendition, len(g.rungs))
	for i, r := range g.rungs {
		rd := Rendition{Name: r.served, Label: r.label, TargetBitrateKbps: r.target, Restarts: restarts}
		tcs := r.hub.TrackConfigs()
		rd.Codecs = codecsOf(tcs)
		rd.Tracks = make([]Track, 0, len(tcs))
		bits, fpsSeen := 0.0, false
		for _, tc := range tcs {
			bits += tc.BitrateKbps
			if tc.Kind == media.KindVideo && !fpsSeen {
				rd.FPS, fpsSeen = round2(tc.FPS), true
			}
			rd.Tracks = append(rd.Tracks, trackOf(tc))
		}
		rd.BitrateKbps = kbps(bits)
		if v, ok := r.hub.Speed(); ok {
			speed := round2(v)
			rd.Speed = &speed
		}
		out[i] = rd
	}
	return out
}

// collectStats writes the input and track series of g: the totals of every
// input index, which a live edit of the inputs does not move, the loss counts
// of each whose open reader measures them, and the tracks of the source hub
// and of each rung's hub. A rung labelled like the source hub has no track
// series: its series would be the source's.
func collectStats(w *metrics.Writer, l func(...string) []metrics.Label, g *generation) {
	ins := g.pipe.InputStats()
	const (
		inBytes    = "Media payload bytes the inputs at each index delivered, in this generation."
		inFrames   = "Frames the inputs at each index delivered, in this generation."
		inLost     = "Packets the input's open reader lost: SRT packets dropped as never delivered in time, or RTP sequence-number gaps. It counts from zero for every reader."
		inReceived = "Packets the input's open reader received: unique SRT packets delivered, or RTP packets. It counts from zero for every reader."
	)
	for i, in := range ins {
		input := strconv.Itoa(i)
		w.Counter("openstreamer_stream_input_bytes_total", inBytes, float64(in.IndexBytes), l("input", input)...)
		w.Counter("openstreamer_stream_input_frames_total", inFrames, float64(in.IndexFrames), l("input", input)...)
		if in.Loss {
			w.Counter("openstreamer_stream_input_packets_lost_total", inLost, float64(in.Lost), l("input", input)...)
			w.Counter("openstreamer_stream_input_packets_received_total", inReceived, float64(in.Received), l("input", input)...)
		}
	}
	type hubTracks struct {
		name string
		tcs  []hub.TrackConfig
	}
	hubs := []hubTracks{{sourceHub, g.source.TrackConfigs()}}
	for _, r := range g.rungs {
		if r.label != sourceHub {
			hubs = append(hubs, hubTracks{r.label, r.hub.TrackConfigs()})
		}
	}
	const (
		trBytes  = "Media payload bytes written to a track of a hub."
		trFrames = "Frames written to a track of a hub."
	)
	for _, h := range hubs {
		for _, tc := range h.tcs {
			labels := l("hub", h.name, "track", strconv.Itoa(tc.Track), "kind", kindName(tc.Kind))
			w.Counter("openstreamer_track_bytes_total", trBytes, float64(tc.Bytes), labels...)
			w.Counter("openstreamer_track_frames_total", trFrames, float64(tc.Frames), labels...)
		}
	}
}
