package ingest

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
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
		clk.at = flvBase.Add(time.Duration(i) * time.Second)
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
	aacMS := func(k int) uint32 { return uint32(int64(k) * 1024 * 1000 / 48000) }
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
		clk.at = flvBase.Add(time.Duration(i) * time.Second)
		out, err := f.push(m)
		require.NoError(t, err)
		require.Empty(t, out, "message %d", i)
	}
	got := f.flush()
	require.Equal(t, codedKinds(msgs), kindsOfFrames(got))
	for i, fr := range got {
		assert.Equal(t, flvBase.Add(time.Duration(i+2)*time.Second), fr.Arrival)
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
