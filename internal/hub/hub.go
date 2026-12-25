// Package hub fans frames out to subscribers without ever blocking the writer.
//
// One Hub serves one (stream, rendition). Write hands each frame to every
// subscriber's bounded queue with a non-blocking send. A subscriber whose
// queue is full enters skip mode and resumes on whole GOPs, and the first
// frame it gets after a gap carries the number of frames it lost.
//
// # Live video tracks
//
// Stream time is the largest DTS written so far. A video track is
// live while stream time minus the DTS of that track's last frame is at most
// LiveWindow (10 s). A track that has sent nothing for longer than that has
// ended: it no longer holds audio back, and it no longer anchors the cache.
// It becomes live again with its next frame. TrackConfigs applies the same
// window to every track, audio included.
//
// # Gates
//
// Each subscriber gates each video track. A gated track drops frames until
// its next keyframe; after it, RASL frames are dropped until the track's
// first trailing picture: a non-RASL frame with PTS above the keyframe's,
// which opens the gate. Leading pictures are presented before their
// keyframe, so a RADL is delivered but leaves the gate in place. Frames
// that are not video (audio, or frames without a config) are delivered only
// when every live video track has had its keyframe delivered. A new subscriber starts
// with every video track gated, including tracks the hub has not seen yet,
// so it never gets a video frame before that track's keyframe.
//
// # Skip mode and Lost
//
// A failed send drops the frame, gates every video track again and puts the
// subscriber in skip mode. Skip mode ends at the next delivery, which carries
// Delivery.Lost: the failed send plus every frame the gates dropped in
// between. With a live video track that delivery is always a resume keyframe,
// so the gap is signalled exactly once, at a point where outputs can start a
// new epoch. Frames the gates drop after that delivery (RASL frames after the
// resume CRA, a second video track still waiting for its keyframe, audio held
// back for it) count in SubStats.Dropped but not in Lost, the same as frames
// gated after a subscribe or for a video track that is new to the
// subscriber; they never land mid-GOP as a spurious gap. A track that the
// subscriber was following stays open across a pause, so a track that comes
// back after ending is gated only for subscribers that skipped while it was
// away.
//
// # Cache
//
// With a live video track, the hub caches frames from the last keyframe of
// the lowest-numbered live video track (the anchor), capped at
// Options.GOPCacheFrames; a longer GOP empties the cache until the anchor's
// next keyframe, and a change of anchor empties it too. With no live video
// track, the cache holds the frames whose DTS is less than
// Options.AudioCacheTicks behind stream time. Subscribe replays the cache
// through the new subscriber's gates when it fits in the queue; otherwise
// the subscriber waits, gated, for the next keyframes. SubscribeLive never
// replays the cache.
//
// The hub starts no goroutines. Every state change and channel operation
// happens under one mutex, so Close never races a send.
package hub

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/meter"
)

// LiveWindow is how long, in stream time, a track stays live after its last
// frame.
const LiveWindow = 10 * media.ClockRate

const (
	defaultGOPCacheFrames  = 1500
	defaultAudioCacheTicks = media.ClockRate
	defaultQueue           = 1024
	maxAnchors             = 64
	// cachedHeadroom is the room SubscribeCached leaves past the cache, for
	// the frames written while the subscriber drains its replay.
	cachedHeadroom = 64
)

// Options tunes a Hub. Zero values select the defaults.
type Options struct {
	GOPCacheFrames  int   // 0 means 1500
	AudioCacheTicks int64 // audio-only streams: cache span; 0 means 90000 (1 s)
}

// Delivery is one frame handed to a subscriber. Lost is non-zero only on the
// first delivery after a failed send: the number of frames dropped for this
// subscriber since its previous delivery.
type Delivery struct {
	Frame media.Frame
	Lost  uint64
}

// SubStats counts one open subscriber's frames. Delivered includes frames
// replayed from the cache. Dropped counts written frames the subscriber did
// not get, for any reason: a full queue or a closed gate.
type SubStats struct {
	Name               string
	Delivered, Dropped uint64
}

// gate is one subscriber's state for one video track.
type gate uint8

const (
	gateKey  gate = iota // dropping frames until the next keyframe
	gateRASL             // keyframe delivered; dropping RASL frames until the first trailing picture
	gateOpen             // delivering every frame
)

// trackGate is one subscriber's gate for one video track, with the PTS of the
// keyframe that passed gateKey.
type trackGate struct {
	state  gate
	keyPTS int64
}

// videoTrack is the hub's view of one video track.
type videoTrack struct {
	lastDTS int64
}

// TrackConfig is the last config written on one live track, and the DTS of
// the track's last frame, so that a caller can tell a track that still flows
// from one that stopped inside LiveWindow. Bytes and Frames count what the
// track carried since the hub opened, frames written before its first config
// included; BitrateKbps (kilobits per second) and FPS are their rates as of
// the last Sample, 0 before two samples. Codecs is the RFC 6381 codecs string
// of Config (media.CodecString), "" when it cannot be made.
type TrackConfig struct {
	Track         int
	Kind          media.Kind
	Config        *media.TrackConfig
	LastDTS       int64
	Bytes, Frames uint64
	BitrateKbps   float64
	FPS           float64
	Codecs        string
}

// trackInfo is the hub's record of one track with a config, for
// TrackConfigs, which keeps in codecs the codecs string it made and in
// codecsOf the config it made it from (nil before the first).
type trackInfo struct {
	cfg      *media.TrackConfig
	lastDTS  int64
	codecs   string
	codecsOf *media.TrackConfig
}

// Hub fans frames out to subscribers. It is safe for concurrent use.
type Hub struct {
	gopCacheFrames  int
	audioCacheTicks int64

	done chan struct{} // closed by Close

	// codecString is media.CodecString; a test counts its calls.
	codecString func(*media.TrackConfig) (string, error)

	mu      sync.Mutex
	closed  bool
	subs    []*Sub
	video   map[int]*videoTrack
	tracks  map[int]*trackInfo // every track written with a config
	latest  int64              // stream time: the largest DTS written
	first   int64              // the first DTS written, for Speed
	started bool               // latest and first are set
	keyed   bool               // a video keyframe was written
	audio   bool               // an audio frame was written
	anchor  int                // track the cache is anchored on, or -1 for the audio cache
	cache   []media.Frame
	anchors []media.Anchor // oldest first, at most maxAnchors
	refused []string       // subscriber-name prefixes set by Refuse

	// The statistics (stats.go).
	counts    map[int]*trackCount // every track written, with or without a config
	speed     meter.EWMA
	sampled   bool // Sample ran
	sampledAt time.Time
}

// Sub is one subscriber. Its methods are safe for concurrent use.
type Sub struct {
	h    *Hub
	name string
	ch   chan Delivery

	// Guarded by h.mu.
	closed    bool
	gates     map[int]trackGate // video track → gate; a missing track is gateKey
	skipping  bool
	lost      uint64
	delivered uint64
	dropped   uint64
}

// New returns an empty hub.
func New(opt Options) *Hub {
	h := &Hub{
		gopCacheFrames:  opt.GOPCacheFrames,
		audioCacheTicks: opt.AudioCacheTicks,
		video:           map[int]*videoTrack{},
		tracks:          map[int]*trackInfo{},
		counts:          map[int]*trackCount{},
		anchor:          -1,
		done:            make(chan struct{}),
		codecString:     media.CodecString,
	}
	if h.gopCacheFrames <= 0 {
		h.gopCacheFrames = defaultGOPCacheFrames
	}
	if h.audioCacheTicks <= 0 {
		h.audioCacheTicks = defaultAudioCacheTicks
	}
	return h
}

// Write hands f to every subscriber. It never blocks on a subscriber, and it
// does nothing after Close.
func (h *Hub) Write(f media.Frame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.write(f)
}

// WriteAll is Write for each of frames in order, as one step: no Subscribe,
// Live, TrackConfigs or other call sees the hub between two of them. A
// writer hands it the frames that belong together, a Clock's release, so
// that a hub whose audio came first is never live on the audio alone while
// the keyframe of the same release is still to be written. Like Write, it
// never blocks on a subscriber and does nothing after Close; it does not
// keep the slice.
func (h *Hub) WriteAll(frames []media.Frame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, f := range frames {
		h.write(f)
	}
}

// write is Write's body. Called with h.mu held.
func (h *Hub) write(f media.Frame) {
	if h.closed {
		return
	}
	h.count(f)
	if !h.started {
		h.first = f.DTS
	}
	if !h.started || f.DTS > h.latest {
		h.latest = f.DTS
		h.started = true
	}
	if f.Config != nil {
		ti := h.tracks[f.Track]
		if ti == nil {
			ti = &trackInfo{}
			h.tracks[f.Track] = ti
		}
		ti.cfg, ti.lastDTS = f.Config, f.DTS
	}
	switch f.Kind() {
	case media.KindVideo:
		vt := h.video[f.Track]
		if vt == nil {
			vt = &videoTrack{}
			h.video[f.Track] = vt
		}
		vt.lastDTS = f.DTS
		h.keyed = h.keyed || f.Key
	case media.KindAudio:
		h.audio = true
	default:
	}
	h.updateCache(f)
	for _, s := range h.subs {
		h.offer(s, f)
	}
}

// Subscribe adds a subscriber with a queue of the given length (0 means
// 1024) and replays the cache into it when the cache fits. On a closed hub,
// or under a name Refuse refuses, it returns a subscriber whose channel is
// already closed.
func (h *Hub) Subscribe(name string, queue int) *Sub {
	if queue <= 0 {
		queue = defaultQueue
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.subscribe(name, queue, true)
}

// SubscribeLive is Subscribe without the cache replay: every video track
// starts gated at its next keyframe written after the call, and audio waits
// for them; on a hub with no live video track the subscriber starts at the
// next audio frame. Queue 0 means 1024.
func (h *Hub) SubscribeLive(name string, queue int) *Sub {
	if queue <= 0 {
		queue = defaultQueue
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.subscribe(name, queue, false)
}

// TrackConfigs returns, in track order, the last config written on each
// track whose last DTS is at most LiveWindow behind stream time. It does not
// depend on the cache. A closed hub has none. It makes a track's codecs
// string the first time it sees the track's config; Write never does.
func (h *Hub) TrackConfigs() []TrackConfig {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	var out []TrackConfig
	for id, ti := range h.tracks {
		if h.latest-ti.lastDTS <= LiveWindow {
			tc := TrackConfig{Track: id, Kind: ti.cfg.Codec.Kind(), Config: ti.cfg, LastDTS: ti.lastDTS, Codecs: h.codecsOf(ti)}
			if c := h.counts[id]; c != nil {
				tc.Bytes, tc.Frames = c.bytes, c.frames
				if r, ok := c.bits.Rate(); ok {
					tc.BitrateKbps = r / 1000
				}
				if r, ok := c.fps.Rate(); ok {
					tc.FPS = r
				}
			}
			out = append(out, tc)
		}
	}
	slices.SortFunc(out, func(a, b TrackConfig) int { return a.Track - b.Track })
	return out
}

// codecsOf returns the codecs string of ti's config, "" when it cannot be
// made, parsing a config once, a failure included. Called with h.mu held,
// from TrackConfigs only.
func (h *Hub) codecsOf(ti *trackInfo) string {
	if ti.codecsOf != ti.cfg {
		s, err := h.codecString(ti.cfg)
		if err != nil {
			s = ""
		}
		ti.codecs, ti.codecsOf = s, ti.cfg
	}
	return ti.codecs
}

// SubscribeCached is Subscribe with a queue of max(minQueue, cached frames +
// 64) (minQueue 0 means 1024), sized under the hub's lock, so the whole cache is
// always replayed with room for the frames that follow it.
func (h *Hub) SubscribeCached(name string, minQueue int) *Sub {
	if minQueue <= 0 {
		minQueue = defaultQueue
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.subscribe(name, max(minQueue, len(h.cache)+cachedHeadroom), true)
}

// Live reports whether the hub can start a subscriber: a video keyframe has
// been written since it opened, or, while it has seen no video, an audio
// frame. It is false once the hub is closed.
func (h *Hub) Live() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.closed && (h.keyed || h.audio && len(h.video) == 0)
}

// subscribe adds a subscriber with a queue of length queue, replaying the
// cache when replay is set and the cache fits. Called with h.mu held.
func (h *Hub) subscribe(name string, queue int, replay bool) *Sub {
	s := &Sub{h: h, name: name, ch: make(chan Delivery, queue), gates: map[int]trackGate{}}
	if h.closed || h.isRefused(name) {
		s.closed = true
		close(s.ch)
		return s
	}
	if replay && len(h.cache) <= queue {
		for _, f := range h.cache {
			if !h.admit(s, f) {
				continue
			}
			select {
			case s.ch <- Delivery{Frame: f}:
				s.delivered++
			default: // unreachable: the cache fits in the fresh queue
			}
		}
	}
	h.subs = append(h.subs, s)
	return s
}

// Refuse replaces the set of refused subscriber-name prefixes. Every open
// subscriber whose name starts with one of them is closed, as by Sub.Close,
// and a later Subscribe, SubscribeLive or SubscribeCached under such a name
// returns a closed Sub, as on a closed hub. Refuse() refuses nothing, and an
// empty prefix, which would match every name, is dropped. It returns the
// number of subscribers it closed.
func (h *Hub) Refuse(prefixes ...string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refused = slices.DeleteFunc(slices.Clone(prefixes), func(p string) bool { return p == "" })
	kept := h.subs[:0]
	for _, s := range h.subs {
		if h.isRefused(s.name) {
			s.closed = true
			close(s.ch)
			continue
		}
		kept = append(kept, s)
	}
	n := len(h.subs) - len(kept)
	clear(h.subs[len(kept):])
	h.subs = kept
	return n
}

// isRefused reports whether a subscriber named name is refused. Called with
// h.mu held.
func (h *Hub) isRefused(name string) bool {
	for _, p := range h.refused {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Stats returns the counters of every open subscriber, in subscription
// order.
func (h *Hub) Stats() []SubStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]SubStats, 0, len(h.subs))
	for _, s := range h.subs {
		out = append(out, SubStats{Name: s.name, Delivered: s.delivered, Dropped: s.dropped})
	}
	return out
}

// Close closes every subscriber's channel and drops the cache. Later Writes
// do nothing. Close is idempotent.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	close(h.done)
	for _, s := range h.subs {
		s.closed = true
		close(s.ch)
	}
	h.subs = nil
	h.resetCache()
}

// Done returns a channel that is closed when the hub closes; it is already
// closed for a closed hub.
func (h *Hub) Done() <-chan struct{} { return h.done }

// C returns the subscriber's delivery channel. It is closed by Close on the
// subscriber or the hub; deliveries already queued stay readable.
func (s *Sub) C() <-chan Delivery { return s.ch }

// Close removes the subscriber and closes its channel. It is idempotent.
func (s *Sub) Close() {
	h := s.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.ch)
	h.subs = slices.DeleteFunc(h.subs, func(x *Sub) bool { return x == s })
}

// offer delivers f to s, or drops it. Called with h.mu held.
func (h *Hub) offer(s *Sub, f media.Frame) {
	if !h.admit(s, f) {
		s.dropped++
		if s.skipping {
			s.lost++
		}
		return
	}
	select {
	case s.ch <- Delivery{Frame: f, Lost: s.lost}:
		s.delivered++
		s.lost = 0
		s.skipping = false
	default:
		s.dropped++
		s.lost++
		s.skipping = true
		clear(s.gates)
	}
}

// admit applies s's gates to f, advancing the gate of f's video track when f
// passes. Called with h.mu held.
func (h *Hub) admit(s *Sub, f media.Frame) bool {
	switch f.Kind() {
	case media.KindVideo:
		g := s.gates[f.Track]
		switch g.state {
		case gateKey:
			if !f.Key {
				return false
			}
			s.gates[f.Track] = trackGate{state: gateRASL, keyPTS: f.PTS}
		case gateRASL:
			if f.RASL {
				return false
			}
			if f.PTS > g.keyPTS {
				s.gates[f.Track] = trackGate{state: gateOpen}
			}
		case gateOpen:
		}
		return true
	case media.KindAudio:
		return h.videoStarted(s)
	default:
		return h.videoStarted(s)
	}
}

// videoStarted reports whether every live video track has had its keyframe
// delivered to s. Called with h.mu held.
func (h *Hub) videoStarted(s *Sub) bool {
	for id, vt := range h.video {
		if h.live(vt) && s.gates[id].state == gateKey {
			return false
		}
	}
	return true
}

func (h *Hub) live(vt *videoTrack) bool {
	return h.latest-vt.lastDTS <= LiveWindow
}

// updateCache adds f to the cache after Write recorded it. Called with h.mu
// held.
func (h *Hub) updateCache(f media.Frame) {
	anchor := -1
	for id, vt := range h.video {
		if h.live(vt) && (anchor < 0 || id < anchor) {
			anchor = id
		}
	}
	if anchor != h.anchor {
		h.anchor = anchor
		h.resetCache()
	}

	if anchor < 0 {
		h.cache = append(h.cache, f)
		n := 0
		for n < len(h.cache) && (h.latest-h.cache[n].DTS >= h.audioCacheTicks ||
			len(h.cache)-n > h.gopCacheFrames) {
			n++
		}
		h.dropCacheFront(n)
		return
	}

	switch {
	case f.Track == anchor && f.Kind() == media.KindVideo && f.Key:
		h.resetCache()
		h.cache = append(h.cache, f)
	case len(h.cache) == 0:
		// Waiting for the anchor's keyframe.
	case len(h.cache) >= h.gopCacheFrames:
		h.resetCache() // over-long GOP
	default:
		h.cache = append(h.cache, f)
	}
}

// resetCache empties the cache, releasing the frames it referenced.
func (h *Hub) resetCache() {
	clear(h.cache)
	h.cache = h.cache[:0]
}

// dropCacheFront removes the first n cached frames.
func (h *Hub) dropCacheFront(n int) {
	if n == 0 {
		return
	}
	m := copy(h.cache, h.cache[n:])
	clear(h.cache[m:])
	h.cache = h.cache[:m]
}

// SetAnchor records an epoch's wallclock anchor. The hub keeps the last 64;
// an anchor with an Epoch already held replaces that one.
func (h *Hub) SetAnchor(a media.Anchor) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.anchors {
		if h.anchors[i].Epoch == a.Epoch {
			h.anchors[i] = a
			return
		}
	}
	if len(h.anchors) >= maxAnchors {
		n := copy(h.anchors, h.anchors[1:])
		h.anchors = h.anchors[:n]
	}
	h.anchors = append(h.anchors, a)
}

// Anchor returns the anchor recorded for epoch, if the hub still holds it.
func (h *Hub) Anchor(epoch uint32) (media.Anchor, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.anchors {
		if a.Epoch == epoch {
			return a, true
		}
	}
	return media.Anchor{}, false
}
