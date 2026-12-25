package ingest

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// codedKinds lists the kinds of the coded frames of msgs, in order: sequence
// headers and metadata carry no frame.
func codedKinds(msgs []rtmp.Media) []media.Kind {
	var out []media.Kind
	for _, m := range msgs {
		switch {
		case m.Type == rtmp.MsgVideo && len(m.Payload) > 1 && m.Payload[1] == 1:
			out = append(out, media.KindVideo)
		case m.Type == rtmp.MsgAudio && len(m.Payload) > 1 && m.Payload[1] == 1:
			out = append(out, media.KindAudio)
		}
	}
	return out
}

func kindsOfFrames(frames []Frame) []media.Kind {
	out := make([]media.Kind, 0, len(frames))
	for _, f := range frames {
		out = append(out, f.Kind())
	}
	return out
}

// A session's first frames leave the ingest in the order the publisher sent
// them. While the first video frames are held, the audio that arrives is held
// with them and released in arrival order, not passed ahead of the video: a
// hub fed a second of audio and then a second of video in a row starts a
// player that joins inside that second without audio. Audio is not touched
// by the DTS shift learned at the release.
func TestFLVFramesHoldKeepsArrivalOrder(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	clk := &flvClock{}
	f := newFLVFrames(&media.ConfigCache{}, clk.now)
	// 14 video frames I P B B …, a key every 13: the second keyframe, the
	// last frame, ends the hold. The B frames make the shift 33 ms.
	msgs, _ := ipbbSession(t, vcfg, 0, 14, 13)
	last := len(msgs) - 1

	var (
		pushed  []media.Kind // the coded frames pushed since the first video frame
		sent    []time.Time  // their arrivals
		early   []Frame      // audio returned before the first video frame
		got     []Frame
		inHold  bool
		audioTS []uint32 // the RTMP time of each audio frame pushed in the hold
	)
	for i, m := range msgs {
		clk.at = flvBase.Add(time.Duration(i) * arrivalStep)
		out, err := f.push(m)
		require.NoError(t, err, "message %d", i)
		kinds := codedKinds([]rtmp.Media{m})
		if len(kinds) == 1 && kinds[0] == media.KindVideo {
			inHold = true
		}
		if !inHold {
			early = append(early, out...)
			continue
		}
		if len(kinds) == 1 {
			pushed = append(pushed, kinds[0])
			sent = append(sent, clk.at)
			if kinds[0] == media.KindAudio {
				audioTS = append(audioTS, m.Timestamp)
			}
		}
		if i < last {
			require.Empty(t, out, "message %d is held with the video", i)
			continue
		}
		got = out
	}
	require.Len(t, early, 1, "audio before the first video frame is not held")
	assert.Equal(t, media.KindAudio, early[0].Kind())
	require.Contains(t, pushed[1:], media.KindAudio, "the session has audio inside the hold")

	require.Equal(t, pushed, kindsOfFrames(got), "the hold releases video and audio in arrival order")
	const shift = 33 * 90
	v, a := 0, 0
	for i, fr := range got {
		assert.Equal(t, sent[i], fr.Arrival, "frame %d keeps the arrival of its push", i)
		if fr.Kind() == media.KindAudio {
			assert.InDelta(t, int64(audioTS[a])*90, fr.PTS, 91, "audio %d is not shifted", a)
			assert.Equal(t, fr.PTS, fr.DTS)
			a++
			continue
		}
		assert.Equal(t, int64(v*33)*90-shift, fr.DTS, "video %d has the learned shift", v)
		assert.GreaterOrEqual(t, fr.PTS, fr.DTS)
		v++
	}
	assert.Equal(t, 14, v)
	assert.Equal(t, uint64(1), f.stats()["dts_shifts"])
	assert.Equal(t, uint64(len(got)+1), f.stats()["frames"])

	// After the hold, each frame is returned by its own push, and video
	// goes on from the last video frame released, not from an audio frame.
	out, err := f.push(audioMedia(448, false, []byte{0x21, 0x7F})) // the next on the 48 kHz grid
	require.NoError(t, err)
	require.Len(t, out, 1)
	out, err = f.push(avcFrame(14*33, false, 66, nalP))
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, int64(14*33)*90-shift, out[0].DTS)
	assert.Zero(t, f.stats()["dts_shift_late"])
}

// The h264_aac.flv fixture, as ffmpeg muxed it: from the first video frame
// on, the frames come out in the order of the tags.
func TestFLVFramesSessionStartOrder(t *testing.T) {
	tags := fixtureTags(t, "h264_aac.flv")
	msgs := make([]rtmp.Media, 0, len(tags))
	for _, tg := range tags {
		msgs = append(msgs, rtmp.Media{Type: tg.Type, Timestamp: tg.Timestamp, Payload: tg.Data})
	}
	want := codedKinds(msgs)
	clk := &flvClock{}
	got := kindsOfFrames(pushAll(t, newFLVFrames(&media.ConfigCache{}, clk.now), clk, msgs))
	require.Len(t, got, len(want))
	first := func(kinds []media.Kind) int {
		for i, k := range kinds {
			if k == media.KindVideo {
				return i
			}
		}
		return len(kinds)
	}
	require.Less(t, first(want), len(want))
	require.Contains(t, want[first(want):first(want)+30], media.KindAudio, "the fixture's first second has audio")
	assert.Equal(t, want[first(want):], got[first(got):])
}

// The audio held with the video never waits without limit. The hold's limits
// are read when an audio frame arrives too: one second of source time past
// the first audio frame held, the frame count and the byte count, with the
// audio counted. A publisher whose video stalls after one frame gets its
// audio out within the second, whatever the offset between its audio and
// video stamps.
func TestFLVFramesHoldAudioBound(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	big := append([]byte{0x41, 0xC0}, make([]byte, maxHeldBytes/4)...)
	bigAudio := append([]byte{0x21}, make([]byte, maxHeldBytes/4)...)
	cases := []struct {
		name    string
		videoMS uint32 // the stamp of every video frame
		video   int    // video frames before the audio, the first a keyframe
		nal     []byte // the video frames after the first
		audioMS uint32 // the stamp of the first audio frame
		audio   int    // the audio frame (from 1) whose push releases the hold
		data    []byte
	}{
		// AAC frames at 48 kHz: the 48th is 1002 ms after the first.
		{"one second", 0, 1, nil, 21, 48, []byte{0x21, 0x01}},
		{"one second, audio stamped 3 s ahead", 0, 1, nil, 3000, 48, []byte{0x21, 0x01}},
		{"one second, audio stamped 3 s behind", 5000, 1, nil, 2000, 48, []byte{0x21, 0x01}},
		// Video whose stamps do not advance fills all but one place.
		{"frames", 0, maxHeldFrames - 1, nalP, 0, 1, []byte{0x21, 0x01}},
		{"bytes", 0, 3, big, 0, 2, bigAudio},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clk := &flvClock{}
			f := newFLVFrames(&media.ConfigCache{}, clk.now)
			for _, m := range []rtmp.Media{avcHeader(t, 0, vcfg), audioMedia(0, true, asc48k)} {
				_, err := f.push(m)
				require.NoError(t, err)
			}
			for i := range c.video {
				m := avcFrame(c.videoMS, false, 0, c.nal)
				if i == 0 {
					m = avcFrame(c.videoMS, true, 0, nalIDR)
				}
				out, err := f.push(m)
				require.NoError(t, err)
				require.Zero(t, len(out), "video %d is held", i)
			}
			for k := range c.audio {
				out, err := f.push(audioMedia(c.audioMS+aacMS(k), false, c.data))
				require.NoError(t, err)
				if k < c.audio-1 {
					require.Zero(t, len(out), "audio %d is held", k)
					continue
				}
				require.Len(t, out, c.video+c.audio, "audio %d releases the hold", k)
				for i, fr := range out {
					want := media.KindAudio
					if i < c.video {
						want = media.KindVideo
					}
					require.Equal(t, want, fr.Kind(), "frame %d", i)
				}
				assert.True(t, out[0].Key)
				assert.Equal(t, out[c.video-1].DTS, f.lastDTS, "the last video DTS out is a video frame's")
			}
			out, err := f.push(audioMedia(c.audioMS+aacMS(c.audio), false, []byte{0x21, 0x02}))
			require.NoError(t, err)
			assert.Len(t, out, 1, "audio passes once the hold is over")
			assert.Zero(t, f.stats()["audio_dropped_ahead"])
		})
	}
}

// A session that ends inside the hold returns what it holds, audio included,
// in arrival order.
func TestFLVFramesFlushHeldAudio(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	clk := &flvClock{}
	f := newFLVFrames(&media.ConfigCache{}, clk.now)
	msgs := []rtmp.Media{
		avcHeader(t, 0, vcfg),
		audioMedia(0, true, asc48k),
		avcFrame(0, true, 0, nalIDR),
		audioMedia(21, false, []byte{0x21, 0x01}),
		avcFrame(33, false, 66, nalP),
		audioMedia(42, false, []byte{0x21, 0x02}),
		avcFrame(66, false, -33, nalB),
	}
	for i, m := range msgs {
		clk.at = flvBase.Add(time.Duration(i) * arrivalStep)
		out, err := f.push(m)
		require.NoError(t, err)
		require.Empty(t, out, "message %d", i)
	}
	got := f.flush()
	require.Equal(t, codedKinds(msgs), kindsOfFrames(got))
	for i, fr := range got {
		assert.Equal(t, flvBase.Add(time.Duration(i+2)*arrivalStep), fr.Arrival)
	}
	assert.Equal(t, []int64{-33 * 90, 0, 33 * 90}, []int64{got[0].DTS, got[2].DTS, got[4].DTS},
		"the shift is learned from the flushed video")
	assert.True(t, bytes.Equal(got[1].Data[0], []byte{0x21, 0x01}))
	assert.InDelta(t, 21*90, got[1].PTS, 91, "audio is not shifted")
	assert.Empty(t, f.flush())
	assert.Equal(t, uint64(5), f.stats()["frames"])

	// An audio-only session holds nothing.
	a := newFLVFrames(&media.ConfigCache{}, clk.now)
	_, err := a.push(audioMedia(0, true, asc48k))
	require.NoError(t, err)
	out, err := a.push(audioMedia(0, false, []byte{0x21, 0x01}))
	require.NoError(t, err)
	assert.Len(t, out, 1)
	assert.Empty(t, a.flush())
}

// aacMS is the RTMP time of AAC frame k at 48 kHz.
func aacMS(k int) uint32 { return uint32(int64(k) * 1024 * 1000 / 48000) }

// The audio's wait ends without ending the learning of the shift. A
// publisher with negative composition offsets (I P B B, −33 ms) whose video
// stops for more than a second right after its first frame, while its audio
// goes on: the audio held behind the keyframe is released after its second,
// with the keyframe, and flows from then on; the video that follows is still
// inside the session's first second of video, so it is held as it always
// was, and released with the shift its B frames need. Ending the hold at the
// audio's second made the shift a late one, which has no DTS left for the
// first B frame: it was dropped.
func TestFLVFramesAudioBoundKeepsLearning(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	clk := &flvClock{at: flvBase}
	f := newFLVFrames(&media.ConfigCache{}, clk.now)
	push := func(m rtmp.Media) []Frame {
		t.Helper()
		out, err := f.push(m)
		require.NoError(t, err)
		return out
	}
	push(avcHeader(t, 0, vcfg))
	push(audioMedia(0, true, asc48k))
	require.Empty(t, push(avcFrame(0, true, 0, nalIDR)))

	// The video stops; 48 audio frames span 1002 ms.
	const audioSecond = 48
	var video []Frame
	for k := range audioSecond {
		out := push(audioMedia(aacMS(k+1), false, []byte{0x21, byte(k)}))
		if k < audioSecond-1 {
			require.Empty(t, out, "audio %d is held behind the keyframe", k)
			continue
		}
		require.Equal(t, 1+audioSecond, len(out), "the audio's second releases the keyframe and the audio")
		require.Equal(t, media.KindVideo, out[0].Kind())
		video = append(video, out[0])
	}
	_, held := f.lastHeld()
	assert.False(t, held)
	assert.False(t, f.released, "the shift is still being learned")

	// The video comes back, stamped where it stopped: P B B P B B … at 33 ms
	// steps. Frame 31, the first a second after the keyframe, ends the hold.
	const frames, last = 61, 31
	for i := 1; i < frames; i++ {
		require.Len(t, push(audioMedia(aacMS(audioSecond+i), false, []byte{0x21, byte(i)})), 1,
			"audio %d flows: its wait is over", i)
		m := avcFrame(uint32(i*33), false, -33, nalB)
		if (i-1)%3 == 0 {
			m = avcFrame(uint32(i*33), false, 66, nalP)
		}
		out := push(m)
		switch {
		case i < last:
			require.Empty(t, out, "video %d is held: the session's first second of video is not over", i)
		case i == last:
			require.Len(t, out, last, "video %d ends the hold", i)
		default:
			require.Len(t, out, 1, "video %d", i)
		}
		video = append(video, out...)
	}
	assert.True(t, f.released)
	require.Len(t, video, frames, "no video frame is dropped")
	const shift = 33 * 90
	for i, fr := range video {
		require.Equal(t, media.KindVideo, fr.Kind(), "frame %d", i)
		assert.GreaterOrEqual(t, fr.PTS, fr.DTS, "video %d", i)
		switch i {
		case 0:
			assert.Zero(t, fr.DTS, "the keyframe went out before the shift was known")
		case 1:
			assert.Equal(t, int64(1), fr.DTS, "video 1 is raised past the keyframe")
		default:
			assert.Equal(t, int64(i*33)*90-shift, fr.DTS, "video %d has the learned shift", i)
		}
	}
	st := f.stats()
	assert.Zero(t, st["dts_shift_late"])
	assert.Equal(t, uint64(1), st["dts_shifts"])
	assert.Equal(t, uint64(frames+audioSecond+frames-1), st["frames"])
}

// Audio that is already flowing is not stopped. A publisher whose video
// starts late has had its audio returned, frame by frame, for a second or
// more when its first video frame is held: that audio is on its way to the
// hub (a Clock releases audio alone after its align window when the layout
// has no video, or once it gave up waiting for a keyframe), and holding it
// behind the video would withhold a second of it and then send it in one
// burst. Audio that has been out for less than a second is held: the Clock
// still holds it.
func TestFLVFramesAudioAlreadyOut(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	for _, c := range []struct {
		name  string
		lead  int // audio frames returned before the first video frame
		holds bool
	}{
		{"three seconds out", 141, false},
		{"one second out", 48, false},
		{"under a second out", 47, true},
		{"none out", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			clk := &flvClock{at: flvBase}
			f := newFLVFrames(&media.ConfigCache{}, clk.now)
			push := func(m rtmp.Media) []Frame {
				t.Helper()
				out, err := f.push(m)
				require.NoError(t, err)
				return out
			}
			push(avcHeader(t, 0, vcfg))
			push(audioMedia(0, true, asc48k))
			for k := range c.lead {
				require.Len(t, push(audioMedia(aacMS(k), false, []byte{0x21, byte(k)})), 1, "audio %d before the video", k)
			}
			startMS := aacMS(c.lead)
			require.Empty(t, push(avcFrame(startMS, true, 0, nalIDR)), "the first video frame is held")
			// 25 fps video with the audio of each frame's 40 ms ahead of it,
			// to the frame a second after the first.
			var got []Frame
			k, behind := c.lead, 0
			for i := 1; i <= 25; i++ {
				at := startMS + uint32(i*40)
				for ; aacMS(k) < at; k++ {
					out := push(audioMedia(aacMS(k), false, []byte{0x21, byte(k)}))
					behind++
					if c.holds {
						require.Zero(t, len(out), "audio %d is held behind the video", k)
					} else {
						require.Equal(t, 1, len(out), "audio %d is not withheld", k)
					}
				}
				got = push(avcFrame(at, false, 0, nalP))
				if i < 25 {
					require.Zero(t, len(got), "video %d is held", i)
				}
			}
			require.Greater(t, behind, 40, "the second of video has its audio")
			want := 26
			if c.holds {
				want += behind
			}
			require.Len(t, got, want, "the hold ends a second after the first video frame")
			assert.True(t, got[0].Key)
			assert.True(t, f.released)
			assert.Equal(t, uint64(c.lead+26+behind), f.stats()["frames"])
		})
	}
}

// lastHeld tells when the session took the newest frame it still holds, by
// wall, which a publish:// session sets apart from its arrival clock: a
// reader reports it so that the pipeline's limits count a session that is
// delivering into its hold.
func TestFLVFramesLastHeld(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	clk, wall := &flvClock{at: flvBase}, &flvClock{at: flvBase.Add(time.Hour)}
	f := newFLVFrames(&media.ConfigCache{}, clk.now)
	f.wall = wall.now
	step := func(m rtmp.Media) []Frame {
		t.Helper()
		wall.at = wall.at.Add(arrivalStep)
		out, err := f.push(m)
		require.NoError(t, err)
		return out
	}
	none := func(why string) {
		t.Helper()
		_, ok := f.lastHeld()
		require.False(t, ok, why)
	}
	heldNow := func(why string) {
		t.Helper()
		at, ok := f.lastHeld()
		require.True(t, ok, why)
		require.Equal(t, wall.at, at, why)
	}
	none("a new session")
	step(avcHeader(t, 0, vcfg))
	step(audioMedia(0, true, asc48k))
	none("sequence headers are not frames")
	require.Len(t, step(audioMedia(0, false, []byte{0x21, 0x01})), 1)
	none("audio before the video is returned, not held")
	require.Empty(t, step(avcFrame(0, true, 0, nalIDR)))
	heldNow("the first video frame")
	require.Empty(t, step(audioMedia(21, false, []byte{0x21, 0x02})))
	heldNow("the audio behind it")
	first := wall.at
	_, err := f.push(audioMedia(0, false, nil)) // an empty AAC frame: a bad tag
	require.Error(t, err)
	at, _ := f.lastHeld()
	require.Equal(t, first, at, "a tag that gives no frame is not one held")
	require.Empty(t, step(avcFrame(40, false, 0, nalP)))
	heldNow("the next video frame")
	require.Len(t, step(avcFrame(1000, true, 0, nalIDR)), 4)
	none("the hold is over")
	require.Len(t, step(avcFrame(1040, false, 0, nalP)), 1)
	none("nothing is held after it")

	// A session that ends inside its hold holds nothing once flushed.
	g := newFLVFrames(&media.ConfigCache{}, clk.now)
	for _, m := range []rtmp.Media{avcHeader(t, 0, vcfg), avcFrame(0, true, 0, nalIDR)} {
		_, err := g.push(m)
		require.NoError(t, err)
	}
	at, ok := g.lastHeld()
	require.True(t, ok)
	assert.Equal(t, flvBase, at, "wall is the session's now unless it is set apart")
	require.Len(t, g.flush(), 1)
	_, ok = g.lastHeld()
	assert.False(t, ok)
}

// The hold is bounded by wall time too. A publisher whose video timestamps
// do not advance and that sends no second keyframe never reaches the hold's
// bounds in source time, and its frame bound is 512 frames: minutes at a
// low rate. The hold ends 2 s of wall time after its first frame, at the
// first push from then on, and every frame comes out (an input is not kept
// alive by a hold that never releases, nor its frames delayed past 2 s).
func TestFLVFramesHoldWallBound(t *testing.T) {
	vcfg := videoConfig(t, "h264_aac.ts")
	for _, c := range []struct {
		name    string
		every   time.Duration
		release int // the frame whose push ends the hold
	}{
		{"frozen stamps 40ms apart", 40 * time.Millisecond, 50},
		{"one frame every 3s", 3 * time.Second, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			clk := &flvClock{at: flvBase}
			f := newFLVFrames(&media.ConfigCache{}, clk.now)
			_, err := f.push(avcHeader(t, 0, vcfg))
			require.NoError(t, err)
			const frames = 146
			got := make([]Frame, 0, frames)
			for i := range frames {
				clk.at = flvBase.Add(time.Duration(i) * c.every)
				m := avcFrame(0, false, 0, nalP)
				if i == 0 {
					m = avcFrame(0, true, 0, nalIDR)
				}
				out, err := f.push(m)
				require.NoError(t, err)
				switch {
				case i < c.release:
					require.Empty(t, out, "frame %d at %v is held", i, clk.at.Sub(flvBase))
				case i == c.release:
					require.Len(t, out, i+1, "frame %d at %v ends the hold", i, clk.at.Sub(flvBase))
				default:
					require.Len(t, out, 1, "frame %d comes out at once", i)
				}
				got = append(got, out...)
			}
			assert.True(t, f.released, "the hold is over for good")
			_, held := f.lastHeld()
			assert.False(t, held)
			assert.Len(t, got, frames, "no frame is lost")
			assert.Empty(t, f.flush())
		})
	}
}
