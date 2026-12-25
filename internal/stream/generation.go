package stream

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// packQueue is a packager's subscription queue; the ABR packager's holds
// one per rendition and its own.
const packQueue = 1024

// errEnded is the failure of a part that returned without an error while
// its generation was live.
var errEnded = errors.New("ended")

// packSpec is one packager a generation runs while HLS or DASH is on, or
// while it records.
type packSpec struct {
	name  string // the served name
	hub   *hub.Hub
	abr   bool
	queue int
	// noTS: MPEG-TS carries no video of the hub (live.Options.NoTS).
	noTS bool
	// encodedKeys: every video key of the hub is an encoder's, so it starts
	// a closed GOP (live.Options.EncodedKeys).
	encodedKeys bool
}

// ladderPacks returns the packagers of a ladder: the ABR one of the
// presentation pres under the stream's name, then rendition i's on hubs[i].
// An AV1 rendition has no TS form, and the presentation none when every
// rung is AV1 (D7); a copy rung, whose codec only the source knows, counts
// as carried.
func ladderPacks(sp spec.Stream, pres *hub.Hub, hubs []*hub.Hub) []packSpec {
	// The presentation is without TS until a rung is carried, and has only
	// encoders' keys until a rung copies.
	abr := packSpec{name: sp.Name, hub: pres, abr: true, queue: packQueue * (len(hubs) + 1), noTS: true, encodedKeys: true}
	packs := append(make([]packSpec, 0, len(hubs)+1), abr)
	for i, r := range sp.Ladder() {
		c, _ := codecs.Of(r.Codec) // ladderOf has refused an unknown one
		ps := packSpec{
			name: sp.Name + "_" + r.Label, hub: hubs[i], queue: packQueue,
			noTS: !r.Copy && !ts.Carries(c), encodedKeys: !r.Copy,
		}
		packs[0].noTS = packs[0].noTS && ps.noTS
		packs[0].encodedKeys = packs[0].encodedKeys && ps.encodedKeys
		packs = append(packs, ps)
	}
	return packs
}

// segmentsOf returns what sp's live block asks of every packager
// (live.Options): the target and the wait for a keyframe in ticks, and the
// window. A recording's session is known by them before its packager starts.
//
// The wait is how long a segment may last before it is cut without a
// keyframe: 10 s, so that any source with a keyframe every 10 s is cut at
// one, and twice the target, since such a source's segment then ends less
// than one keyframe interval past the target. A keyframe interval of n
// seconds puts a key on the first frame at or past n s, so at 29.97 fps one
// of 10 s comes after 10 s: the wait is then at least the interval and 1 s
// (D3).
func segmentsOf(sp spec.Stream) (target int64, window int, wait int64) {
	l := sp.LiveOf()
	sec := max(10, 2*l.SegmentSec)
	if n := sp.VideoOf().KeyframeIntervalSec; n > 0 {
		sec = max(sec, n+1)
	}
	return int64(l.SegmentSec) * media.ClockRate, l.WindowSegments, int64(sec) * media.ClockRate
}

// packRun is a running packager.
type packRun struct {
	p      *live.Packager
	sub    *hub.Sub
	cancel context.CancelFunc
	done   chan struct{}
}

// pushRun is a running pusher.
type pushRun struct {
	id     string // pushID of its stream and URL
	p      *rtmppush.Pusher
	cancel context.CancelFunc
	done   chan struct{}
}

// pushEntry is one target of the spec's push list, as Status and Collect
// read it. run is nil for a target that is switched off: it has an ID and a
// state, and no pusher, no connection and no series.
type pushEntry struct {
	id, name, target string // target is the redacted URL
	run              *pushRun
}

// pushID is the label of a push target: the first 8 hex digits of
// redact.Tag of the stream's name, a zero byte and the URL. Two streams that
// push to the same URL have different labels, so a probe stream cannot test
// a guess of another stream's key against its label.
//
// The tag is keyed with a key that is random per process, since the URL
// holds a stream key and the label is in the metrics and the status: it
// shows nothing of the URL. It is the same for the same stream and URL
// within one process, and changes when the server restarts.
func pushID(stream, url string) string {
	return hex.EncodeToString(redact.Tag([]byte(stream + "\x00" + url))[:4])
}

// generation is one build of a stream: the source hub, the pipeline, the
// transcoder or thumbnailer, and the attached outputs. Everything but the
// outputs is fixed once build returns.
type generation struct {
	n       uint64
	started time.Time // by the supervisor's clock, for the 60 s rule
	since   time.Time // by the wall clock, for Status
	ctx     context.Context
	cancel  context.CancelFunc

	source *hub.Hub
	in     ingest.Env // what the pipeline opens its inputs with
	pipe   *pipeline.Pipeline
	tr     *transcode.Transcoder  // nil without a ladder
	nailer *transcode.Thumbnailer // nil unless the spec has a thumbnail and no child encodes
	shot   func() (picture.Shot, time.Time, bool)
	labels []string // the ladder's labels, in order
	rungs  []rung   // the ladder's rungs, in order; empty without a ladder

	single    map[string]*hub.Hub // served name → hub; never changed
	hubs      []*hub.Hub          // the distinct hubs of single
	packSpecs []packSpec
	active    atomic.Bool // an input has been active

	failed   chan struct{} // closed when a part ended while the generation was live
	failOnce sync.Once
	failPfx  string // set before failed is closed
	failErr  error

	rmu      sync.Mutex
	runners  []chan struct{} // one per run, closed when its function has returned
	pipeDone <-chan struct{}

	// The outputs: Run goroutine only.
	packs  map[string]*packRun         // by served name
	pushes map[string]*pushRun         // by URL
	ready  map[string]*rtmppush.Pusher // built with the generation, started at its first attach

	// The recording: Run goroutine only. feed is the session the packager
	// of the stream's name records to, nil while none; sink is what that
	// packager is handed for it (the feed, unless a test's seam wraps it).
	feed *dvr.Feed
	sink live.Sink
}

func newGeneration(ctx context.Context, n uint64, started time.Time) *generation {
	g := &generation{
		n: n, started: started, since: time.Now(),
		single: map[string]*hub.Hub{},
		failed: make(chan struct{}),
		packs:  map[string]*packRun{},
		pushes: map[string]*pushRun{},
		ready:  map[string]*rtmppush.Pusher{},
	}
	g.ctx, g.cancel = context.WithCancel(ctx)
	return g
}

// run starts f, one long-lived part of the generation, under the name it
// fails by. When f returns while the generation's context is live, whatever
// it returns, the generation has failed with "<name>: <err>": each part is
// meant to run for the generation's life. A return after the cancel is the
// part stopping as asked. The returned channel is closed when f has
// returned; teardown waits for every one.
func (g *generation) run(name string, f func(context.Context) error) <-chan struct{} {
	done := make(chan struct{})
	g.rmu.Lock()
	g.runners = append(g.runners, done)
	g.rmu.Unlock()
	go func() {
		defer close(done)
		err := f(g.ctx)
		if g.ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errEnded
		}
		g.failOnce.Do(func() {
			g.failPfx, g.failErr = name+": ", err
			close(g.failed)
		})
	}()
	return done
}

// failure returns what closed g.failed. Call it after failed is closed.
func (g *generation) failure() (prefix string, err error) { return g.failPfx, g.failErr }

// waitRunners waits for every function started by run.
func (g *generation) waitRunners() {
	g.rmu.Lock()
	runners := slices.Clone(g.runners)
	g.rmu.Unlock()
	for _, done := range runners {
		<-done
	}
}

// build makes the next generation from s.spec and starts its long-lived
// parts. On an error nothing is left running. It fails when something the
// spec names is no longer there (a watermark's asset is read again for
// every generation); any error of the constructors is handled the same way.
func (s *Supervisor) build(ctx context.Context) (*generation, error) {
	sp := s.spec
	g := newGeneration(ctx, s.gens+1, s.now())
	g.source = hub.New(hub.Options{})
	abandon := func(err error) (*generation, error) {
		g.cancel()
		g.source.Close()
		if g.tr != nil {
			closeHubs(g.tr)
		}
		return nil, err
	}
	layout, err := layoutOf(sp)
	if err != nil {
		return abandon(fmt.Errorf("layout: %w", err))
	}
	// alive reports whether an event of this generation still counts: a
	// part that is being stopped reports its child's end too.
	alive := func() bool { return g.ctx.Err() == nil }

	// The served hubs (R-D3).
	if sp.Ladder() == nil {
		g.single[sp.Name] = g.source
		g.hubs = []*hub.Hub{g.source}
		g.packSpecs = []packSpec{{name: sp.Name, hub: g.source, queue: packQueue}}
	} else {
		opt, err := ladderOf(sp, s.env)
		if err != nil {
			return abandon(fmt.Errorf("transcode: %w", err))
		}
		opt.OnEvent = s.childEvents("transcoder", alive)
		if g.tr, err = transcode.New(g.source, opt); err != nil {
			return abandon(err)
		}
		hubs := g.tr.Hubs()
		g.hubs = hubs
		g.single[sp.Name] = hubs[0]
		g.packSpecs = ladderPacks(sp, g.tr.Presentation(), hubs)
		for i, r := range sp.Ladder() {
			name := sp.Name + "_" + r.Label
			g.labels = append(g.labels, r.Label)
			target := r.BitrateKbps
			if r.Copy {
				target = 0
			}
			g.rungs = append(g.rungs, rung{label: r.Label, served: name, target: target, hub: hubs[i]})
			g.single[name] = hubs[i]
		}
		if opt.Thumbnail != nil {
			g.shot = g.tr.Shot
		}
	}
	if sp.Thumbnails() && g.shot == nil {
		opt := thumbnailerOf(sp, s.env)
		opt.OnEvent = s.childEvents("thumbnailer", alive)
		if g.nailer, err = transcode.NewThumbnailer(g.source, opt); err != nil {
			return abandon(err)
		}
		g.shot = g.nailer.Shot
	}
	for _, p := range sp.Outputs.Push {
		if p.Disabled {
			continue
		}
		pusher, err := rtmppush.New(g.single[sp.Name], p.URL, s.pushOptions(g, p.URL))
		if err != nil {
			return abandon(fmt.Errorf("push %s: %w", pushID(sp.Name, p.URL), err))
		}
		g.ready[p.URL] = pusher
	}
	g.in = ingest.Env{
		Lookup: s.env.Lookup, TLS: s.env.clients.tls, HTTP: s.env.clients.http,
		VOD:    s.env.vodMounts(), // the mounts in force at each pass's open, not at this build (R-V11)
		Stream: s.name,
		// A configured stream's publishers always need a token; a runtime
		// stream's follow its template's publish_auth, as it is at this
		// build (R-TP9).
		PublishRequired: s.env.publishRequired(),
		Publish:         s.env.Publish,
	}
	popt := pipeline.Options{
		Sources:  sourcesOf(sp),
		Env:      g.in,
		Open:     s.env.Open,
		Layout:   layout,
		EndOnEOF: false,
		// What InputStats records of each failure, as the log shows it.
		Scrub: logging.Scrub,
		OnEvent: func(ev pipeline.Event) {
			switch ev.Kind {
			case pipeline.EventActive:
				g.active.Store(true)
				s.inputActive(g, ev)
				// R-D7: a listed PID the PMT lacks is no error, so it is
				// said at debug as the input becomes active, by count and
				// index: no PID list and no URL. Stats takes the pipeline's
				// lock and the reader's, never s.mu; g.pipe is set before
				// Run starts.
				if n := g.pipe.Stats().Input["pids_absent"]; n > 0 {
					s.log.Debug("stream: listed pids absent from the PMT", "input", ev.Input, "count", n)
				}
			case pipeline.EventFailed:
				switch {
				case !alive():
				case errors.Is(ev.Err, io.EOF):
					// With EndOnEOF false, an input that reaches its end is
					// restarted by the pipeline: the stream working as
					// ruled (R-D5), counted and not shown as an error.
					s.eofs.Add(1)
				case errors.Is(ev.Err, vod.ErrIO):
					// R-V5: the error's text says only that the file system
					// failed; the operator's log gets the cause too, which
					// vod.Cause returns without a host path.
					s.fail(fmt.Sprintf("input %d: ", ev.Input), ev.Err)
					s.log.Warn("stream: input failed", "input", ev.Input, "err", ev.Err, "cause", vod.Cause(ev.Err))
					s.inputFailed(g, ev)
				case ev.Err != nil:
					s.fail(fmt.Sprintf("input %d: ", ev.Input), ev.Err)
					s.log.Warn("stream: input failed", "input", ev.Input, "err", ev.Err)
					s.inputFailed(g, ev)
				}
			case pipeline.EventDiscontinuity:
			}
		},
	}
	if s.env.Open != nil {
		// A test's reader is opened whatever its URL says.
		popt.Parse = func(url string) (ingest.Spec, error) {
			parsed, err := ingest.Parse(url)
			if err != nil {
				return ingest.Spec{}, nil //nolint:nilerr // Env.Open takes any URL
			}
			return parsed, nil
		}
	}
	g.pipe = pipeline.New(g.source, popt)

	// Nothing can fail from here on.
	s.gens = g.n
	if g.tr != nil {
		g.run("transcoder", g.tr.Run)
	}
	if g.nailer != nil {
		g.run("thumbnailer", g.nailer.Run)
	}
	g.pipeDone = g.run("pipeline", g.pipe.Run)
	s.mu.Lock()
	s.cur, s.pushes, s.backoff = g, nil, false
	s.mu.Unlock()
	return g, nil
}

// childEvents returns the OnEvent of the generation's transcoder or
// thumbnailer, child naming it: a child's exit with an error, while alive,
// is the stream's last error and transcoder.exited, the binary's path
// hidden in both (hideBinary); each start is transcoder.started, its
// spawns counted here, per child and generation.
func (s *Supervisor) childEvents(child string, alive func() bool) func(transcode.Event) {
	var spawns atomic.Uint64
	return func(ev transcode.Event) {
		switch ev.Kind {
		case transcode.EventSpawned:
			n := spawns.Add(1)
			events.TranscoderStarted.Publish(s.env.Events, s.name, events.Child{Child: child, PID: ev.PID, Spawns: n})
		case transcode.EventExited:
			if ev.Err != nil && alive() {
				s.fail(child+": ", ev.Err)
				events.TranscoderExited.Publish(s.env.Events, s.name,
					events.ChildExit{Child: child, PID: ev.PID, Error: events.ErrorText(s.hideBinary(ev.Err.Error()))})
			}
		case transcode.EventEpoch, transcode.EventLoss:
		}
	}
}

// inputURL returns input i of g's pipeline, redacted as the status shows
// it. Inputs takes the pipeline's lock, which its emit does not hold; the
// index is the one in force, as the event is emitted by the pipeline's own
// goroutine, which alone renumbers the inputs.
func inputURL(g *generation, i int) events.URL {
	urls := g.pipe.Inputs()
	if i < 0 || i >= len(urls) {
		return events.RedactURL("")
	}
	return events.RedactURL(urls[i])
}

// inputActive publishes an activation: input.switched when it counted a
// switch (Previous and Reason are read only then), else input.active,
// unless it is the reopening of an input that ended with io.EOF, which said
// so already.
func (s *Supervisor) inputActive(g *generation, ev pipeline.Event) {
	bus := s.env.Events
	if bus == nil {
		return
	}
	switch {
	case ev.Switched:
		events.InputSwitched.Publish(bus, s.name, events.Switch{
			From: ev.Previous, To: ev.Input, URL: inputURL(g, ev.Input), Reason: string(ev.Reason),
		})
	case !ev.AfterEOF:
		events.InputActive.Publish(bus, s.name, events.Input{Input: ev.Input, URL: inputURL(g, ev.Input)})
	}
}

// inputFailed publishes input.failed; the caller has ruled out io.EOF and
// a generation being stopped.
func (s *Supervisor) inputFailed(g *generation, ev pipeline.Event) {
	bus := s.env.Events
	if bus == nil {
		return
	}
	events.InputFailed.Publish(bus, s.name, events.InputFailure{
		Input: ev.Input, URL: inputURL(g, ev.Input), Error: events.ErrorOf(ev.Err), Active: ev.Active,
	})
}

// pushOptions returns the options of g's pusher of url: env's, with an
// OnEvent that publishes push.connected and push.failed under the push's
// ID and its redacted URL while g is live.
func (s *Supervisor) pushOptions(g *generation, url string) rtmppush.Options {
	opt := s.env.pushOptions()
	bus := s.env.Events
	if bus == nil {
		return opt
	}
	id, target := pushID(s.name, url), events.RedactURL(url)
	opt.OnEvent = func(ev rtmppush.Event) {
		if g.ctx.Err() != nil {
			return
		}
		switch ev.Kind {
		case rtmppush.EventConnected:
			events.PushConnected.Publish(bus, s.name, events.Push{Push: id, Target: target})
		case rtmppush.EventFailed:
			events.PushFailed.Publish(bus, s.name, events.PushFailure{Push: id, Target: target, Error: events.ErrorText(ev.Error)})
		}
	}
	return opt
}

// off returns the subscriber-name prefixes of the session outputs disabled
// in o, for hub.Refuse.
//
// hub.Refuse drops an empty prefix, which would match every subscriber name,
// so the hub now guards what this function once had to guarantee. Every
// prefix it returns is still non-empty and ends in a space, so "rtmp " does
// not match "rtmppush …". TestOffPrefixesNonEmpty holds both.
func off(o spec.Outputs) []string {
	var out []string
	if !o.HTTPTS {
		out = append(out, "httpts ")
	}
	if !o.RTMP {
		out = append(out, "rtmp ")
	}
	if !o.RTSP {
		out = append(out, "rtsp ")
	}
	if !o.SRT {
		out = append(out, "srt ")
	}
	return out
}

// both returns the prefixes in a and in b.
func both(a, b []string) []string {
	var out []string
	for _, p := range a {
		if slices.Contains(b, p) {
			out = append(out, p)
		}
	}
	return out
}

// hasPush reports whether o pushes to url: a target that is switched off is
// none.
func hasPush(o spec.Outputs, url string) bool {
	return slices.ContainsFunc(o.Push, func(p spec.Push) bool { return p.URL == url && !p.Disabled })
}

// reattach takes g's outputs from old to new with the smallest set of calls
// (R-D6), and publishes the View. The order matters; see each step.
//
// A changed SRT passphrase (set, changed or removed while srt stays on) ends
// the SRT sessions of every hub of g, its rungs' included, that subscribed
// before step 5 refuses "srt ": they were admitted under the old one (R-T9).
// A session that subscribes between the publish and the relax is refused by
// the hub (a closed Sub). Only a session answered before the publish that
// subscribes after the relax is srtout's to end: it asks Manager.SRT again
// once subscribed, and finds the new passphrase.
//
// play_auth needs no step of its own: step 4 publishes it, so Manager.PlayInfo
// answers with the new value as soon as the edit is applied, and no hub
// refuses a session over it. Turning it on ends no session here: the
// sessions sweep (R-SE11) ends the tokenless ones, as revoked with the
// reason auth. The same holds for playback_policy, which the View takes
// from s.spec, already the new spec when reattach runs.
//
// A field added to spec.Outputs must be handled here (and in off, when it is
// a session output): TestReattachCoversEveryOutput fails until it is.
func (s *Supervisor) reattach(g *generation, old, new spec.Outputs) {
	// 1. The packagers serve HLS and DASH alike, and feed the recording:
	// they run while either is on or a feed is, and an edit that keeps
	// either touches none.
	want, have := new.HLS || new.DASH || g.feed != nil, len(g.packs) > 0
	switch {
	case want && !have:
		s.startPackagers(g)
	case !want && have:
		s.stopPackagers(g, dvr.StopDVROff) // no feed is on: nothing is closed
	}
	// 2. The pushes, keyed by URL. Switching a target off stops its push and
	// switching it on starts one, as removing and adding it do; a new name
	// or place in the list is step 4's alone.
	for _, p := range old.Push {
		if !hasPush(new, p.URL) {
			g.stopPush(p.URL)
		}
	}
	for _, p := range new.Push {
		if p.Disabled || hasPush(old, p.URL) {
			continue
		}
		if err := g.startPush(s.name, p.URL, g.single[s.name], s.pushOptions(g, p.URL)); err != nil {
			// Check and build accepted this URL, so this does not happen;
			// it is reported rather than assumed away.
			s.fail("build: ", fmt.Errorf("push %s: %w", pushID(s.name, p.URL), err))
			s.log.Error("stream: push not started", "push", pushID(s.name, p.URL), "err", err)
		}
	}
	// 3. Relax only: what was refused and still is. An output being
	// re-enabled must be subscribable before the view announces it, or a
	// player that connects at once would be handed a closed subscription.
	// At the first attach old is the zero Outputs, whose off is every
	// prefix, so this refuses exactly off(new) before anything is announced.
	now, relaxed := off(new), both(off(old), off(new))
	for _, h := range g.hubs {
		h.Refuse(relaxed...)
	}
	// 4. Publish: the sessions of a re-enabled output are now found, and new
	// sessions of a disabled one find nothing. A caller of Manager.SRT from
	// here on is asked for the new passphrase.
	s.publish(g, new)
	// 5. End the sessions of the outputs just disabled, and only those. On a
	// passphrase change, the SRT sessions too: "srt " is refused once on top
	// of off(new), then relaxed to off(new), so a new SRT session is
	// accepted again at once.
	switch {
	case old.SRT && new.SRT && old.SRTPassphrase != new.SRTPassphrase:
		rekey := append(slices.Clone(now), "srt ")
		for _, h := range g.hubs {
			h.Refuse(rekey...)
			h.Refuse(now...)
		}
	case len(now) != len(relaxed):
		for _, h := range g.hubs {
			h.Refuse(now...)
		}
	}
}

// publish swaps in the View of g with outputs o, and the push targets
// Status reads, in o's order.
func (s *Supervisor) publish(g *generation, o spec.Outputs) {
	v := &View{Gen: g.n, Outputs: o, Single: g.single, Packs: make(map[string]*live.Packager, len(g.packs)), Source: g.source, Policy: s.spec.Policy()}
	v.Outputs.Push = slices.Clone(o.Push)
	for name, r := range g.packs {
		v.Packs[name] = r.p
	}
	pushes := make([]pushEntry, 0, len(o.Push))
	for _, p := range o.Push {
		e := pushEntry{id: pushID(s.name, p.URL), name: p.Name, target: spec.RedactURL(p.URL)}
		if !p.Disabled {
			if e.run = g.pushes[p.URL]; e.run == nil {
				continue // it could not be started, which reattach reported
			}
		}
		pushes = append(pushes, e)
	}
	s.mu.Lock()
	s.pushes = pushes
	s.mu.Unlock()
	s.view.Store(v)
	if s.published != nil {
		s.published(v)
	}
}

// startPackagers starts every packager of g, each subscribed under
// "packager <served name>". One that starts on a hub that is already live,
// which is HLS and DASH turned on in the middle of a stream, joins it. Each
// starts with the live block and the audio language of the spec in force
// (R-L5): s.spec is read unlocked, as build does, since the Run goroutine is its only writer.
// The packager of the stream's name starts with g's sink, if any, so that
// its first segment is recorded (R-DV3); the others never have one.
func (s *Supervisor) startPackagers(g *generation) {
	for _, ps := range g.packSpecs {
		ctx, cancel := context.WithCancel(g.ctx)
		r := &packRun{
			p:      live.NewPackager(ps.hub, s.packOptions(g, ps)),
			sub:    ps.hub.Subscribe("packager "+ps.name, ps.queue),
			cancel: cancel,
			done:   make(chan struct{}),
		}
		g.packs[ps.name] = r
		go func() {
			defer close(r.done)
			r.p.Run(ctx, r.sub)
		}()
	}
}

// packOptions returns the options of g's packager of ps, as startPackagers
// starts it now.
func (s *Supervisor) packOptions(g *generation, ps packSpec) live.Options {
	target, window, wait := segmentsOf(s.spec)
	opt := live.Options{
		Target: target, Window: window, MaxDuration: wait, Join: ps.hub.Live(), AudioLanguage: s.spec.Language(),
		NoTS: ps.noTS, EncodedKeys: ps.encodedKeys,
	}
	if ps.abr {
		opt.ABR, opt.Logger = true, s.log
	}
	if ps.name == s.name {
		opt.Sink = g.sink
	}
	return opt
}

// stopPackagers stops every packager of g and waits for it. With a feed
// on, the packager of the stream's name then packages its open segment,
// which reaches the feed, before its sink is removed and the feed is closed
// with reason (R-DV20).
func (s *Supervisor) stopPackagers(g *generation, reason string) {
	for _, r := range g.packs {
		r.cancel()
		r.sub.Close()
	}
	for _, r := range g.packs {
		<-r.done
	}
	if g.feed != nil {
		if r := g.packs[s.name]; r != nil {
			r.p.Flush()
			r.p.SetSink(nil)
		}
		s.closeFeed(g, reason)
	}
	clear(g.packs)
}

// syncDVR makes g record, or stop recording, as sp asks. Run goroutine
// only. Recorder and Begin do no I/O (R-DV22): a recording whose files
// cannot be written runs, and says so in the library's Info.
func (s *Supervisor) syncDVR(g *generation, sp spec.Stream) {
	switch {
	case sp.Recorded() && g.feed == nil:
		s.beginDVR(g, sp)
	case !sp.Recorded():
		s.clearErr(prefixDVR)
		if g.feed == nil {
			return
		}
		if !sp.Outputs.HLS && !sp.Outputs.DASH {
			// Nothing else needs the packagers.
			s.stopPackagers(g, dvr.StopDVROff)
			s.publish(g, sp.Out())
			return
		}
		// HLS or DASH keeps the packagers: the open segment stays theirs. A
		// segment being packaged as the sink goes may still reach the
		// closed feed, which drops it.
		if r := g.packs[s.name]; r != nil {
			r.p.SetSink(nil)
		}
		s.closeFeed(g, dvr.StopDVROff)
	}
}

// errNoLibrary is the last error of a stream that asks for a recording on
// a server without dvr.dir.
var errNoLibrary = errors.New("the server runs without dvr.dir")

// beginDVR begins g's recording of sp (beginFeed) on a running generation:
// the packager of the stream's name gets the feed by SetSink, or, when no
// packager runs, the packagers start with it in its options and the View is
// published again.
func (s *Supervisor) beginDVR(g *generation, sp spec.Stream) {
	if !s.beginFeed(g, sp) {
		return
	}
	if r := g.packs[s.name]; r != nil {
		r.p.SetSink(g.sink)
		return
	}
	s.startPackagers(g)
	s.publish(g, sp.Out())
}

// beginFeed begins a session of sp's recording for g: on the packager of
// the stream's name, whose target, ABR and EncodedKeys it takes (from
// packSpecs when it does not run yet), with the ladder's labels and the
// renditions sp records. It hands the feed to no packager. A recording that
// cannot begin is the last error, prefixed prefixDVR, and beginFeed is
// false; it is tried again at the next generation.
func (s *Supervisor) beginFeed(g *generation, sp spec.Stream) bool {
	if s.env.DVR == nil {
		s.fail(prefixDVR, errNoLibrary)
		return false
	}
	rec, err := s.env.DVR.Recorder(s.name)
	if err != nil {
		// Its error says "dvr: " already: the last error says it once.
		s.fail(prefixDVR, errors.New(strings.TrimPrefix(err.Error(), prefixDVR)))
		s.log.Warn("stream: not recorded", "err", err)
		return false
	}
	ps := g.packSpecs[0] // the stream's name's
	target, _, _ := segmentsOf(sp)
	sess := dvr.Session{Target: target, ABR: ps.abr, EncodedKeys: ps.encodedKeys}
	if r := g.packs[s.name]; r != nil {
		sess = dvr.Session{Target: r.p.Target(), ABR: r.p.ABR(), EncodedKeys: r.p.EncodedKeys()}
	}
	// The presentation's video track i is rendition i (transcode.PresentationTrack).
	sess.Labels, sess.Renditions = g.labels, sp.RecordedRenditions()
	g.feed = rec.Begin(sess, limitsOf(sp))
	g.sink = g.feed
	if s.sinkOf != nil {
		g.sink = s.sinkOf(g.feed, sess)
	}
	s.recordingStarted()
	s.clearErr(prefixDVR)
	return true
}

// closeFeed closes g's feed with reason.
func (s *Supervisor) closeFeed(g *generation, reason string) {
	stored := g.feed.Close(reason) // server_stopped once the library is stopping
	g.feed, g.sink = nil, nil
	s.recordingStopped(stored)
}

// recordingStarted publishes recording.started: a session has begun
// (R-DV24).
func (s *Supervisor) recordingStarted() {
	events.RecordingStarted.Publish(s.env.Events, s.name, events.None{})
}

// recordingStopped publishes recording.stopped: a session was closed, for
// reason, the one Feed.Close returned (server_stopped once the library is
// stopping, R-DV24).
func (s *Supervisor) recordingStopped(reason string) {
	events.RecordingStopped.Publish(s.env.Events, s.name, events.RecordingEnd{Reason: reason})
}

// limitsOf returns sp's limits: its retention_hours, and max_size_mb in
// bytes.
func limitsOf(sp spec.Stream) dvr.Limits {
	if sp.DVR == nil {
		return dvr.Limits{}
	}
	return dvr.Limits{RetentionHours: sp.DVR.RetentionHours, MaxBytes: int64(sp.DVR.MaxSizeMB) << 20}
}

// stopOf is the reason a generation's recording stops when it is torn
// down for reason: the library says server_stopped instead once it is
// stopping.
func stopOf(reason stop) string {
	switch reason {
	case stopCtx:
		return dvr.StopStreamStopped
	case stopEdit, stopRestart, stopFailed:
	}
	return dvr.StopStreamRestarted
}

// startPush starts the pusher of url on h, built with opt unless the
// generation built it; stream is the stream's name, for its id.
func (g *generation) startPush(stream, url string, h *hub.Hub, opt rtmppush.Options) error {
	p := g.ready[url]
	delete(g.ready, url)
	if p == nil {
		var err error
		if p, err = rtmppush.New(h, url, opt); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(g.ctx)
	r := &pushRun{id: pushID(stream, url), p: p, cancel: cancel, done: make(chan struct{})}
	g.pushes[url] = r
	go func() {
		defer close(r.done)
		_ = r.p.Run(ctx) // it ends with ctx or with the hub; its failures are in its Stats
	}()
	return nil
}

// stopPush stops the pusher of url and waits for it.
func (g *generation) stopPush(url string) {
	r := g.pushes[url]
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
	delete(g.pushes, url)
}

// teardown stops g and waits for it, in osdev's shutdown order with the
// pipeline's wait made explicit. The empty View is published first, so
// nothing new is handed the generation's hubs. The pipeline is waited for
// first: its return is what closes the input readers, so the listen sockets
// and RTMP publish routes of this generation are free before the next one,
// or the next supervisor of this name, builds. The transcoder and the
// thumbnailer follow (they close the rendition and presentation hubs), then
// the packagers, which flush the recording's last segment and close its
// feed, and the pushers.
func (s *Supervisor) teardown(g *generation, reason stop) {
	s.view.Store(&View{})
	s.release(g, reason)
	g.cancel()
	g.source.Close()
	<-g.pipeDone
	g.waitRunners()
	s.stopPackagers(g, stopOf(reason))
	for url := range g.pushes {
		g.stopPush(url)
	}
}
