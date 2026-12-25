package stream

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// ErrNoGeneration is Refresh's answer between generations.
var ErrNoGeneration = errors.New("stream: no generation is running")

// The prefixes of the last errors a live edit records, and clears when the
// part they name is replaced.
const (
	prefixWatermark = "watermark: "
	prefixInputs    = "inputs: "
	prefixInput     = "input " // "input N: ", an input's failure
	prefixDVR       = "dvr: "  // a recording that could not start
)

// Refresh makes the running generation build its watermark again from the
// asset directory and hand it to the transcoder (R-E7). The channel gets one
// value and is closed: nil when the transcoder took the watermark,
// ErrNoGeneration when the stream is between generations (its next build
// reads the asset), or why the watermark could not be built (the old one
// stays). It is closed without a value when the supervisor has stopped.
// Refresh never blocks.
func (s *Supervisor) Refresh() <-chan error {
	e := edit{refresh: true, ref: make(chan error, 1)}
	s.post(e)
	return e.ref
}

// watermarkOf returns the transcoder's watermark for sp, read from
// env.AssetsDir; nil without one. ladderOf, and so Check and build, use it;
// so does the live edit. Its errors do not say "watermark": the callers
// prefix them.
func watermarkOf(sp spec.Stream, env Env) (*picture.Watermark, error) {
	if !sp.Watermarked() {
		return nil, nil //nolint:nilnil // no watermark, or one that is off, is an answer, not an error
	}
	w := sp.Transcode.Watermark
	pos, ok := positions[w.Position]
	if !ok {
		return nil, fmt.Errorf("unknown position %q", w.Position)
	}
	pw := &picture.Watermark{
		Text: w.Text, Position: pos, OpacityPct: w.OpacityPct, SizePct: w.SizePct, TimeZone: w.TimeZone,
		MarginXPct: w.MarginXPct, MarginYPct: w.MarginYPct,
	}
	if w.Image != "" {
		if env.AssetsDir == "" {
			return nil, errors.New("an image needs the assets directory, which is not configured")
		}
		img, err := picture.LoadAsset(env.AssetsDir, w.Image)
		if err != nil {
			return nil, err //nolint:wrapcheck // the callers prefix it
		}
		pw.Image = img
	}
	if w.Font != "" {
		if env.AssetsDir == "" {
			return nil, errors.New("a font needs the assets directory, which is not configured")
		}
		font, err := picture.LoadFont(env.AssetsDir, w.Font)
		if err != nil {
			return nil, err //nolint:wrapcheck // the callers prefix it
		}
		pw.Font = font
	}
	return pw, nil
}

// sameWatermark reports whether a and b have the same watermark setting; a
// watermark that is off (watermark {}) is the same as none.
func sameWatermark(a, b spec.Stream) bool {
	var wa, wb *spec.Watermark
	if a.Watermarked() {
		wa = a.Transcode.Watermark
	}
	if b.Watermarked() {
		wb = b.Transcode.Watermark
	}
	return reflect.DeepEqual(wa, wb)
}

// applyLive takes g from old to new, which differ in the inputs, the
// watermark, the audio gain, the audio language, the live segments, the DVR
// and maybe the outputs, without ending a session (R-E3, R-E4, R-L5, R-DV5).
// Run goroutine only. It never holds s.mu across a call into the pipeline or
// the transcoder: SetSources waits for the pipeline's loop, whose OnEvent
// takes s.mu, and Status must not wait behind either.
func (s *Supervisor) applyLive(g *generation, old, new spec.Stream) {
	// 1. The spec first, so that the status never shows a new active input
	// against the old inputs. Until step 3 returns it may show the old index
	// against the new list.
	s.setSpec(new)
	// 2. The watermark. On an error the old one stays. Then the audio gain.
	if !sameWatermark(old, new) {
		_ = s.applyWatermark(g, new)
	}
	if gain := new.AudioOf().GainTenths(); g.tr != nil && gain != old.AudioOf().GainTenths() {
		if err := g.tr.SetAudioGain(gain); err != nil {
			// Validate refuses what this does, so it does not happen; it is
			// logged rather than assumed away.
			s.log.Error("stream: audio gain not replaced", "err", err)
		}
	}
	// 3. The inputs, compared whole (R-D13): a URL, program, PIDs, headers
	// or timeout_sec that changed. The pipeline reopens an input whose
	// source changed and keeps one whose timeout_sec alone did.
	if was, srcs := sourcesOf(old), sourcesOf(new); !slices.EqualFunc(was, srcs, ingest.Input.Equal) {
		set := func(ctx context.Context) error { return g.pipe.SetSources(ctx, srcs) }
		if s.setInputs != nil {
			urls := inputsOf(new)
			set = func(ctx context.Context) error { return s.setInputs(ctx, urls) }
		}
		err := set(g.ctx)
		switch {
		case err == nil:
			// It may name an input that is gone. A timeout_sec edit keeps
			// every input and its reader, and so the error of one.
			if !slices.EqualFunc(was, srcs, ingest.Input.SameSource) {
				s.clearErr(prefixInput)
			}
		case errors.Is(err, pipeline.ErrNotRunning), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			// The generation is ending: the next one is built from the new
			// spec.
		default:
			// Check parsed these inputs, so this does not happen; it is
			// reported rather than assumed away.
			s.fail(prefixInputs, err)
			s.log.Error("stream: inputs not replaced", "err", err)
		}
	}
	// 4. The live segments, handed to the recording and to every running
	// packager; what the next steps start takes them from s.spec.
	if old.LiveOf() != new.LiveOf() {
		target, window, wait := segmentsOf(new)
		if g.feed != nil {
			g.feed.SetTarget(target)
		}
		for _, r := range g.packs {
			r.p.SetSegments(target, window, wait)
		}
	}
	// 5. The recording turned on, before the outputs: a packager that runs
	// now gets the feed by SetSink, though the same edit may turn HLS and
	// DASH off, and step 6 then keeps it. With none running, the packagers
	// start here, published under the old outputs: step 6 announces the
	// new ones once their sessions can subscribe.
	if !old.Recorded() && new.Recorded() {
		on := new
		on.Outputs = old.Outputs
		s.syncDVR(g, on)
	}
	// The renditions recorded, of a recording that goes on: its next segment
	// starts a new period with them. The ladder is the same before and after
	// a live edit, so equal labels are equal tracks.
	if was, now := old.RecordedRenditions(), new.RecordedRenditions(); old.Recorded() && new.Recorded() &&
		g.feed != nil && !slices.Equal(was, now) {
		g.feed.SetRenditions(now)
	}
	// 6. The outputs, as for an output edit. reattach publishes the View,
	// which carries the playback policy of s.spec, new since step 1; with
	// the outputs unchanged, a changed policy is published here, so it is
	// in force when the edit is answered.
	if spec.Diff(spec.Stream{Outputs: old.Outputs}, spec.Stream{Outputs: new.Outputs}) != spec.ChangeNone {
		s.reattach(g, old.Out(), new.Out())
	} else if old.Policy() != new.Policy() {
		s.publish(g, new.Out())
	}
	// 7. The audio language, handed to every running packager; one that
	// step 5 or 6 started already has it. SetAudioLanguage is an atomic
	// store, so s.mu is not needed.
	if old.Language() != new.Language() {
		for _, r := range g.packs {
			r.p.SetAudioLanguage(new.Language())
		}
	}
	// 8. The recording turned off, last: step 6 kept the packagers running
	// while the feed was on, so with HLS and DASH off they are flushed and
	// stopped here. A change of the hours or of the cap alone does nothing
	// here (R-DV5): the library applies it. A recording that could not
	// begin is not tried again by an edit: its causes (no dvr.dir, a closed
	// library) last until the server restarts.
	if old.Recorded() && !new.Recorded() {
		s.syncDVR(g, new)
	}
}

// applyWatermark builds sp's watermark and hands it to g's transcoder; a
// generation without one has nothing to do. An error is recorded as the last
// error, and the transcoder keeps the watermark it had; a success clears a
// last error that an earlier failure of this left.
func (s *Supervisor) applyWatermark(g *generation, sp spec.Stream) error {
	if g.tr == nil {
		return nil
	}
	w, err := watermarkOf(sp, s.env)
	if err == nil {
		set := (*transcode.Transcoder).SetWatermark
		if s.setWatermark != nil {
			set = s.setWatermark
		}
		// SetWatermark's error is "transcode: set watermark: <why>": the
		// last error says "watermark: <why>", the word once.
		if err = set(g.tr, w); err != nil {
			if why := errors.Unwrap(err); why != nil {
				err = why
			}
		}
	}
	if err != nil {
		s.fail(prefixWatermark, err)
		s.log.Warn("stream: watermark not replaced", "err", err)
		return err
	}
	s.clearErr(prefixWatermark)
	return nil
}

// refresh is Refresh in a generation: the watermark of the spec in force,
// built again. A spec without a watermark has nothing to build.
func (s *Supervisor) refresh(g *generation) error {
	if !s.spec.Watermarked() {
		return nil
	}
	return s.applyWatermark(g, s.spec)
}

// liveIdle is a live edit between generations: the next one is built from
// e's spec. The last error belongs to a generation built from a spec that is
// gone, so it is cleared, as rebuildFor does.
func (s *Supervisor) liveIdle(e edit) {
	s.mu.Lock()
	s.spec = e.sp
	s.lastErr, s.lastErrAt = "", time.Time{}
	s.mu.Unlock()
	e.answer(spec.ChangeLive)
}

// clearErr drops the last error when it starts with prefix.
func (s *Supervisor) clearErr(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(s.lastErr, prefix) {
		s.lastErr, s.lastErrAt = "", time.Time{}
	}
}
