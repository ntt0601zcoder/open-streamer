package ts

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// Ruling R-F2: the TS carries a PCR at least every 100 ms of stream time
// whenever any track flows, including while the PCR PID's own track is
// silent; the PMT never changes for it.

// pcrMaxGap is ISO/IEC 13818-1's longest PCR interval, 100 ms.
const pcrMaxGap = 9000

// withoutVideo returns c's frames minus the video frames whose DTS is in
// [from, to).
func withoutVideo(c muxClip, from, to int64) []media.Frame {
	var out []media.Frame
	for _, f := range c.frames {
		if f.Track == 0 && f.DTS >= from && f.DTS < to {
			continue
		}
		out = append(out, f)
	}
	return out
}

// inDTSOrder returns frames sorted by DTS, ties in track order, as a
// transcoder's merger writes them.
func inDTSOrder(frames []media.Frame) []media.Frame {
	out := slices.Clone(frames)
	slices.SortStableFunc(out, func(a, b media.Frame) int {
		return cmp.Or(cmp.Compare(a.DTS, b.DTS), cmp.Compare(a.Track, b.Track))
	})
	return out
}

// pcrFlow is what checkPCRFlow found.
type pcrFlow struct {
	pcrs     int     // PCRs written
	pcrOnly  []int64 // the PCRs of packets without payload
	videoPCR int     // video PES carrying a PCR
}

// tsPES returns the DTS (else the PTS) of the PES starting in payload.
func tsPES(t *testing.T, payload []byte) int64 {
	t.Helper()
	require.GreaterOrEqual(t, len(payload), 14)
	require.Equal(t, []byte{0, 0, 1}, payload[:3])
	off := 9
	if payload[7]>>6 == 3 {
		off = 14
	}
	b := payload[off : off+5]
	return int64(b[0]>>1&0x07)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
}

// checkPCRFlow checks a muxer output: PCRs only on the PCR PID, never
// decreasing and at most 100 ms apart (a discontinuity_indicator on the PCR
// PID starts a new time base); a PCR before or with every PES, and every
// PES's DTS between its PCR and its PCR plus 1 s (the 0.7 s lead and at most
// pcrMaxLag of catch-up); one PMT version with the video PID as PCR PID; no
// continuity error; frames PES per track as given.
func checkPCRFlow(t *testing.T, data []byte, frames []media.Frame) pcrFlow {
	const pcrPID uint16 = firstPID
	t.Helper()
	var st pcrFlow
	last, have := int64(0), false
	for i, p := range readPackets(t, data) {
		if p.PCR >= 0 {
			require.Equal(t, pcrPID, p.PID, "packet %d: PCR on the PCR PID only", i)
			if have && !p.Discontinuity {
				d := p.PCR - last
				assert.GreaterOrEqual(t, d, int64(0), "packet %d: the PCR never decreases", i)
				assert.LessOrEqual(t, d, int64(pcrMaxGap), "packet %d: PCR at most 100 ms after the last", i)
			}
			last, have = p.PCR, true
			st.pcrs++
			if !p.HasPayload {
				st.pcrOnly = append(st.pcrOnly, p.PCR)
			}
		}
		if !p.PUSI || p.PID < firstPID || p.PID >= firstPID+16 {
			continue
		}
		if p.PID == firstPID && p.PCR >= 0 {
			st.videoPCR++
		}
		require.True(t, have, "packet %d: a PCR before the first PES", i)
		dts := tsPES(t, p.Payload)
		assert.GreaterOrEqual(t, dts-last, int64(0), "packet %d: PCR at or before the DTS", i)
		assert.LessOrEqual(t, dts-last, int64(90000), "packet %d: DTS at most 1 s after the PCR", i)
	}

	d := mpegts.NewDemux(bytes.NewReader(data))
	pes := map[uint16]int{}
	var versions []uint8
	for {
		ev, err := d.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if ev.PMT != nil {
			assert.Equal(t, pcrPID, ev.PMT.PCRPID)
			versions = append(versions, ev.PMT.Version)
		}
		if ev.PES != nil {
			pes[ev.PES.PID]++
		}
	}
	require.NotEmpty(t, versions)
	for _, v := range versions {
		assert.Equal(t, versions[0], v, "one PMT version")
	}
	s := d.Stats()
	assert.Zero(t, s.CCErrors+s.PESErrors+s.LostPES, "%+v", s)
	want := map[uint16]int{}
	for _, f := range frames {
		want[uint16(firstPID+f.Track)]++
	}
	assert.Equal(t, want, pes)
	return st
}

// muxAll muxes frames on tracks after a WriteTables, as an output starts.
func muxAll(t *testing.T, tracks []*media.TrackConfig, frames []media.Frame) []byte {
	t.Helper()
	var buf bytes.Buffer
	m, err := NewMuxer(&buf, tracks)
	require.NoError(t, err)
	require.NoError(t, m.WriteTables())
	muxFrames(t, m, frames)
	return buf.Bytes()
}

// TestMuxPCRWhileVideoSilent: with the video PID as PCR PID, PCR-only
// packets on that PID keep the PCR flowing through every stretch without
// video: in the middle (video, audio only, video), at the end, from the
// start, and for the whole stream; with the frames in DTS order, and in the
// fixture's own order, where the video runs up to about 320 ms ahead of the
// audio.
func TestMuxPCRWhileVideoSilent(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	end := c.frames[len(c.frames)-1].DTS + 1
	for _, tc := range []struct {
		name     string
		from, to int64 // the stretch without video
	}{
		{"video, audio only, video", 180000, 360000},
		{"audio only at the end", 270000, end},
		{"audio only from the start", 0, 270000},
		{"audio only throughout", 0, end},
	} {
		for _, inOrder := range []bool{true, false} {
			name := tc.name + ", fixture order"
			if inOrder {
				name = tc.name + ", DTS order"
			}
			t.Run(name, func(t *testing.T) {
				frames := withoutVideo(c, tc.from, tc.to)
				if inOrder {
					frames = inDTSOrder(frames)
				}
				st := checkPCRFlow(t, muxAll(t, c.tracks, frames), frames)
				in := 0
				for _, pcr := range st.pcrOnly {
					if pcr >= tc.from+pcrOffset && pcr < tc.to+pcrOffset {
						in++
					}
				}
				stretch := float64(tc.to-tc.from) / 90000
				assert.GreaterOrEqual(t, float64(in), stretch*10, "PCR-only packets: at least 10 a second of the stretch")
				assert.LessOrEqual(t, float64(in), stretch*25+2, "PCR-only packets: at most one per 40 ms of the stretch")
				assert.Equal(t, len(byTrack(frames, 0)), st.videoPCR, "every video PES carries a PCR")
			})
		}
	}
}

// TestMuxPCRAudioOnlyValues: in an audio-only stretch each PCR-only packet
// precedes the audio frame it was made for and carries that frame's DTS plus
// pcrOffset, so the audio keeps the 0.7 s lead; they come every 40 ms or
// more, not on every frame.
func TestMuxPCRAudioOnlyValues(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 1000)
	audio := byTrack(c.frames, 1)
	data := muxAll(t, c.tracks, audio)
	var pcrs []int64
	pkts := readPackets(t, data)
	for i, p := range pkts {
		if p.PCR < 0 {
			continue
		}
		require.False(t, p.HasPayload, "packet %d", i)
		require.Less(t, i+1, len(pkts))
		next := pkts[i+1]
		require.True(t, next.PUSI && next.PID == firstPID+1, "packet %d: an audio PES follows the PCR", i)
		assert.Equal(t, tsPES(t, next.Payload)-(timeOffset-pcrOffset), p.PCR, "packet %d", i)
		pcrs = append(pcrs, p.PCR)
	}
	require.NotEmpty(t, pcrs)
	assert.Equal(t, (audio[0].DTS+pcrOffset)&ts33Mask, pcrs[0], "the first audio frame gets a PCR")
	for i := 1; i < len(pcrs); i++ {
		assert.GreaterOrEqual(t, pcrs[i]-pcrs[i-1], int64(pcrFill), "pcr %d", i)
		assert.LessOrEqual(t, pcrs[i]-pcrs[i-1], int64(pcrMaxGap), "pcr %d", i)
	}
}

// TestMuxPCRDiscontinuityWhileSilent: after MarkDiscontinuity in an
// audio-only stretch, the PCR-only packet that starts the new time base
// carries discontinuity_indicator and the audio frame's PCR, even when that
// is below the last PCR; the audio PES is flagged as well, the video PES
// after them is not flagged again.
func TestMuxPCRDiscontinuityWhileSilent(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	v, a := byTrack(c.frames, 0), byTrack(c.frames, 1)
	var buf bytes.Buffer
	m, err := NewMuxer(&buf, c.tracks)
	require.NoError(t, err)
	muxFrames(t, m, v[:10])
	m.MarkDiscontinuity()
	back := a[0]
	back.PTS -= 450000
	back.DTS -= 450000
	muxFrames(t, m, []media.Frame{back})
	key := v[25]
	require.True(t, key.Key)
	key.PTS -= 450000 - 3600
	key.DTS -= 450000 - 3600
	muxFrames(t, m, []media.Frame{key})

	var got []mpegts.Packet
	for _, p := range readPackets(t, buf.Bytes()) {
		if p.PCR >= 0 || p.Discontinuity {
			got = append(got, p)
		}
	}
	require.Len(t, got, 13)
	pcrOnly, audio, video := got[10], got[11], got[12]
	assert.False(t, pcrOnly.HasPayload)
	assert.Equal(t, uint16(firstPID), pcrOnly.PID)
	assert.True(t, pcrOnly.Discontinuity)
	assert.Equal(t, (back.DTS+pcrOffset)&ts33Mask, pcrOnly.PCR)
	assert.True(t, audio.PUSI && audio.Discontinuity)
	assert.Equal(t, uint16(firstPID+1), audio.PID)
	assert.True(t, video.PUSI)
	assert.False(t, video.Discontinuity, "the time base changed once")
	assert.Equal(t, (key.DTS+pcrOffset)&ts33Mask, video.PCR)
}

// pcrPackets returns the packets of data that carry a PCR.
func pcrPackets(t *testing.T, data []byte) []mpegts.Packet {
	t.Helper()
	var out []mpegts.Packet
	for _, p := range readPackets(t, data) {
		if p.PCR >= 0 {
			out = append(out, p)
		}
	}
	return out
}

// TestMuxPCRMonotonic: a PCR PID frame whose own PCR would fall below the
// last PCR, which a PCR-only packet for audio set, by at most the 0.7 s lead
// carries the last PCR again; one further below starts a new time base,
// carrying its own PCR and discontinuity_indicator.
func TestMuxPCRMonotonic(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	v, a := byTrack(c.frames, 0), byTrack(c.frames, 1)
	var buf bytes.Buffer
	m, err := NewMuxer(&buf, c.tracks)
	require.NoError(t, err)
	muxFrames(t, m, v[:1])
	// The first audio frame after a video frame is the reference of the
	// PCR that follows the audio: the video frame's PCR at that DTS.
	ahead1, ahead2 := a[0], a[1]
	ahead1.DTS, ahead1.PTS = v[0].DTS+9000, v[0].DTS+9000
	ahead2.DTS, ahead2.PTS = ahead1.DTS+5400, ahead1.DTS+5400
	behind := v[1]
	require.Less(t, behind.DTS+pcrOffset, v[0].DTS+pcrOffset+5400)
	far := v[2]
	far.DTS -= timeOffset
	far.PTS -= timeOffset
	muxFrames(t, m, []media.Frame{ahead1, ahead2, behind, far})

	type pcrPacket struct {
		pcr     int64
		payload bool
		disc    bool
	}
	pkts := pcrPackets(t, buf.Bytes())
	got := make([]pcrPacket, 0, len(pkts))
	for _, p := range pkts {
		got = append(got, pcrPacket{p.PCR, p.HasPayload, p.Discontinuity})
	}
	p0 := v[0].DTS + pcrOffset
	assert.Equal(t, []pcrPacket{
		{p0, true, false},
		{p0 + 5400, false, false},
		{p0 + 5400, true, false},
		{far.DTS + pcrOffset, true, true},
	}, got)
}

// audioAhead returns c's frames in the order a source writes them whose
// audio runs lead ticks ahead of its video: by DTS, an audio frame's
// reduced by lead. fromVideo drops the audio written before the first video
// frame, as an output that starts at a keyframe does.
func audioAhead(c muxClip, lead int64, fromVideo bool) []media.Frame {
	at := func(f media.Frame) int64 {
		if f.Track == 0 {
			return f.DTS
		}
		return f.DTS - lead
	}
	out := slices.Clone(c.frames)
	slices.SortStableFunc(out, func(a, b media.Frame) int {
		return cmp.Or(cmp.Compare(at(a), at(b)), cmp.Compare(a.Track, b.Track))
	})
	if fromVideo {
		i := slices.IndexFunc(out, func(f media.Frame) bool { return f.Track == 0 })
		out = out[i:]
	}
	return out
}

// TestMuxPCRAudioBehind: in the fixture's own order, each chunk of about
// 300 ms of audio is written after a video chunk, mostly behind it and
// ending up to about 100 ms past it. A PCR-only packet comes only where the
// audio passes the last PCR, and carries at most the next audio frame's own
// DTS plus pcrOffset: the video's PCR is not pulled ahead by the audio's
// elapsed time within a chunk (which would fill on nearly every chunk and
// hold back most video PCRs), and most video PCRs are the video's own.
func TestMuxPCRAudioBehind(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	v := byTrack(c.frames, 0)
	end := v[len(v)-1].DTS
	var frames []media.Frame
	for _, f := range c.frames {
		if f.DTS <= end {
			frames = append(frames, f)
		}
	}
	data := muxAll(t, c.tracks, frames)
	pkts := readPackets(t, data)
	fills, repeats, last := 0, 0, int64(-1)
	for i, p := range pkts {
		if p.PCR < 0 {
			continue
		}
		if p.HasPayload {
			if p.PCR == last {
				repeats++
			}
			last = p.PCR
			continue
		}
		last = p.PCR
		fills++
		require.Less(t, i+1, len(pkts))
		next := pkts[i+1]
		require.True(t, next.PUSI && next.PID == firstPID+1, "packet %d: an audio PES follows", i)
		assert.LessOrEqual(t, p.PCR, tsPES(t, next.Payload)-(timeOffset-pcrOffset), "packet %d", i)
	}
	assert.Positive(t, fills)
	assert.Less(t, fills, len(v)/4, "PCR-only packets")
	assert.Less(t, repeats, len(v)/4, "video PCRs held back")
	checkPCRFlow(t, data, frames)
}

// TestMuxPCRAudioAhead: a source whose audio is written 0.3, 1 or 2 s ahead
// of its video (a low-fps A/V interleave) gets PCRs that never decrease
// within a time base and come at most 100 ms apart, at or before every DTS,
// the video's at most 1 s after its PCR and the audio's at most its lead
// past that. The PCR-only packets made for the audio follow its elapsed
// time since the last video frame, not its own DTS, so the video's PCR
// never falls back behind them. Output that starts at a video frame has a
// single time base; with the audio written first, the first video frame
// starts a new one when the audio ran more than the 0.7 s lead ahead.
func TestMuxPCRAudioAhead(t *testing.T) {
	c := loadClip(t, "h264_aac_15fps.ts", 0)
	for _, lead := range []int64{27000, 90000, 180000} {
		for _, fromVideo := range []bool{true, false} {
			name := fmt.Sprintf("%d ms, audio first", lead/90)
			wantDisc := 0
			if fromVideo {
				name = fmt.Sprintf("%d ms, from the video", lead/90)
			} else if lead > timeOffset-pcrOffset {
				wantDisc = 1
			}
			t.Run(name, func(t *testing.T) {
				frames := audioAhead(c, lead, fromVideo)
				data := muxAll(t, c.tracks, frames)
				last, have, disc, repeats := int64(0), false, 0, 0
				for i, p := range readPackets(t, data) {
					if p.PCR >= 0 {
						require.Equal(t, uint16(firstPID), p.PID)
						if p.Discontinuity {
							disc++
							assert.True(t, p.HasPayload && p.PUSI, "packet %d: the video PES starts the time base", i)
						} else if have {
							assert.GreaterOrEqual(t, p.PCR, last, "packet %d: the PCR never decreases", i)
							assert.LessOrEqual(t, p.PCR-last, int64(pcrMaxGap), "packet %d: at most 100 ms after the last", i)
							if p.PCR == last {
								repeats++
							}
						}
						last, have = p.PCR, true
					}
					if !p.PUSI || !isTrackPID(p.PID) {
						continue
					}
					require.True(t, have, "packet %d", i)
					past := tsPES(t, p.Payload) - last
					assert.GreaterOrEqual(t, past, int64(0), "packet %d: PCR at or before the DTS", i)
					if p.PID == firstPID {
						assert.LessOrEqual(t, past, int64(90000), "packet %d: video at most 1 s after the PCR", i)
					} else {
						assert.LessOrEqual(t, past, lead+timeOffset-pcrOffset+2*pcrFill, "packet %d: audio at most its lead past the video's", i)
					}
				}
				assert.Equal(t, wantDisc, disc, "time bases started")
				if fromVideo {
					assert.Zero(t, repeats, "no video PCR held back")
				}
			})
		}
	}
}

// TestMuxPCRCatchUp: when the video comes back after an audio-only stretch
// further ahead of the audio than it left (here 200 ms), its PCR steps
// 100 ms past the last PCR-only packet instead of jumping, and catches up
// with its own DTS plus pcrOffset in steps of at most 100 ms; a jump of
// more than 100 ms plus pcrMaxLag, as after a gap in which nothing flowed,
// is taken whole.
func TestMuxPCRCatchUp(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	const from, to = 180000, 360000
	for _, tc := range []struct {
		name  string
		shift int64 // how much earlier the video is written after the stretch
		gap   bool  // nothing at all flows for 1 s before the video comes back
	}{
		{"video 200 ms further ahead", 18000, false},
		{"video 300 ms further ahead", 27000, false},
		{"after a gap", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := func(f media.Frame) int64 {
				if f.Track == 0 && f.DTS >= to {
					return f.DTS - tc.shift
				}
				return f.DTS
			}
			var frames []media.Frame
			for _, f := range c.frames {
				if f.Track == 0 && f.DTS >= from && f.DTS < to {
					continue
				}
				if tc.gap && f.DTS >= to-90000 && f.DTS < to {
					continue
				}
				frames = append(frames, f)
			}
			slices.SortStableFunc(frames, func(a, b media.Frame) int {
				return cmp.Or(cmp.Compare(at(a), at(b)), cmp.Compare(a.Track, b.Track))
			})
			data := muxAll(t, c.tracks, frames)
			pkts := pcrPackets(t, data)
			resume := slices.IndexFunc(pkts, func(p mpegts.Packet) bool { return p.HasPayload && p.PCR >= to+pcrOffset-tc.shift-pcrMaxGap })
			require.Positive(t, resume)
			var own []int64 // the video PES's PCR minus its DTS plus pcrOffset, from the resume
			vdts := byTrack(frames, 0)
			n := 0
			for i, p := range pkts {
				if !p.HasPayload {
					continue
				}
				if i >= resume {
					own = append(own, p.PCR-(vdts[n].DTS+pcrOffset))
				}
				n++
			}
			require.NotEmpty(t, own)
			step := pkts[resume].PCR - pkts[resume-1].PCR
			if tc.gap {
				assert.Zero(t, own[0], "a jump past the bound takes the frame's own PCR")
				assert.Greater(t, step, int64(pcrMaxGap+pcrMaxLag))
				return
			}
			assert.Equal(t, int64(pcrMaxGap), step, "the first video PCR steps 100 ms")
			assert.Negative(t, own[0], "held back")
			assert.Zero(t, own[len(own)-1], "caught up")
			for i := 1; i < len(own); i++ {
				assert.GreaterOrEqual(t, own[i], own[i-1], "the lag never grows, pes %d", i)
			}
			if !t.Failed() {
				checkPCRFlow(t, data, frames)
			}
		})
	}
}

// TestMuxPCRVideoOnlyLowRate: video alone at 5 frames a second has no
// other track to fill the PCR from; each frame carries its own DTS plus
// pcrOffset, its step past the last PCR its own frame interval, never held
// back to 100 ms.
func TestMuxPCRVideoOnlyLowRate(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	var frames []media.Frame
	for i, f := range byTrack(c.frames, 0) {
		if i%5 == 0 {
			frames = append(frames, f)
		}
	}
	pkts := pcrPackets(t, muxAll(t, c.tracks, frames))
	require.Len(t, pkts, len(frames))
	for i, p := range pkts {
		assert.Equal(t, frames[i].DTS+pcrOffset, p.PCR, "pes %d", i)
		assert.False(t, p.Discontinuity, "pes %d", i)
	}
}

// TestMuxPCRPIDChange: when SetTracks drops the video, the audio becomes the
// PCR PID in the same time base; audio written 300 ms ahead of the video
// steps 100 ms past the video's last PCR, not 300, and catches up with its
// own DTS plus pcrOffset.
func TestMuxPCRPIDChange(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	frames := audioAhead(c, 27000, true)
	cut := slices.IndexFunc(frames, func(f media.Frame) bool { return f.Track == 0 && f.DTS >= 180000 })
	require.Positive(t, cut)
	var buf bytes.Buffer
	m, err := NewMuxer(&buf, c.tracks)
	require.NoError(t, err)
	require.NoError(t, m.WriteTables())
	muxFrames(t, m, frames[:cut])
	require.NoError(t, m.SetTracks([]*media.TrackConfig{nil, c.tracks[1]}))
	audio := byTrack(frames[cut:], 1)
	muxFrames(t, m, audio)

	pkts := pcrPackets(t, buf.Bytes())
	first := slices.IndexFunc(pkts, func(p mpegts.Packet) bool { return p.PID == firstPID+1 })
	require.Positive(t, first)
	for i := 1; i < len(pkts); i++ {
		d := pkts[i].PCR - pkts[i-1].PCR
		assert.GreaterOrEqual(t, d, int64(0), "pcr %d", i)
		assert.LessOrEqual(t, d, int64(pcrMaxGap), "pcr %d", i)
	}
	assert.Equal(t, int64(pcrMaxGap), pkts[first].PCR-pkts[first-1].PCR, "the first audio PCR steps 100 ms")
	assert.Equal(t, audio[len(audio)-1].DTS+pcrOffset, pkts[len(pkts)-1].PCR, "caught up")
}

// TestMuxPCRTrackReadded: a track that SetTracks removes and adds again
// takes a new reference for its PCR-only packets, so audio that comes back
// 5 s further on (another source on the same index) does not move the PCR
// by those 5 s; nor does audio that comes back 5 s earlier start a new time
// base: its DTS is compared with nothing from before the removal.
func TestMuxPCRTrackReadded(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	v, a := byTrack(c.frames, 0), byTrack(c.frames, 1)
	for _, shift := range []int64{450000, -450000} {
		t.Run(fmt.Sprintf("%+d s", shift/90000), func(t *testing.T) {
			var buf bytes.Buffer
			m, err := NewMuxer(&buf, c.tracks)
			require.NoError(t, err)
			muxFrames(t, m, []media.Frame{v[0], a[0], a[1]})
			require.NoError(t, m.SetTracks([]*media.TrackConfig{c.tracks[0], nil}))
			require.NoError(t, m.SetTracks(c.tracks))
			later := slices.Clone(a[2:20])
			for i := range later {
				later[i].DTS += shift
				later[i].PTS += shift
			}
			muxFrames(t, m, later)
			pkts := pcrPackets(t, buf.Bytes())
			require.NotEmpty(t, pkts)
			for i, p := range pkts {
				assert.False(t, p.Discontinuity, "pcr %d", i)
				if i > 0 {
					d := p.PCR - pkts[i-1].PCR
					assert.GreaterOrEqual(t, d, int64(0), "pcr %d", i)
					assert.LessOrEqual(t, d, int64(pcrMaxGap), "pcr %d", i)
				}
			}
			if shift > 0 {
				assert.Greater(t, len(pkts), 2)
			}
		})
	}
}

// TestMuxPCRAudioJumpsBack: in an audio-only stretch, an audio frame whose
// DTS jumps back more than the 0.7 s lead without MarkDiscontinuity (a
// segmenter's new epoch) starts a new time base: its PCR-only packet carries
// discontinuity_indicator and the frame's DTS plus pcrOffset, not the value
// its reference would give, and the PCR goes on from there every 100 ms or
// less. That holds for audio alone and for audio that ran 1 s ahead of the
// last video frame, whose PCR-only packets were held 1 s below its own DTS
// plus pcrOffset.
func TestMuxPCRAudioJumpsBack(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	a := byTrack(c.frames, 1)
	for _, afterVideo := range []bool{false, true} {
		name := "audio alone"
		if afterVideo {
			name = "audio 1 s ahead of the last video frame"
		}
		t.Run(name, func(t *testing.T) {
			frames := slices.Clone(a)
			half := len(frames) / 2
			for i := half; i < len(frames); i++ {
				frames[i].DTS -= 450000
				frames[i].PTS -= 450000
			}
			if afterVideo {
				v := byTrack(c.frames, 0)[0]
				v.DTS, v.PTS = a[0].DTS-90000, a[0].PTS-90000
				frames = append([]media.Frame{v}, frames...)
				half++
			}
			pkts := pcrPackets(t, muxAll(t, c.tracks, frames))
			var disc []int64
			for i, p := range pkts {
				assert.Equal(t, afterVideo && i == 0, p.HasPayload, "packet %d", i)
				if p.Discontinuity {
					disc = append(disc, p.PCR)
					continue
				}
				if i > 0 {
					assert.GreaterOrEqual(t, p.PCR, pkts[i-1].PCR, "pcr %d", i)
					assert.LessOrEqual(t, p.PCR-pkts[i-1].PCR, int64(pcrMaxGap), "pcr %d", i)
				}
			}
			assert.Equal(t, []int64{frames[half].DTS + pcrOffset}, disc)
		})
	}
}

// TestMuxPCRAudioSmallJumpBack: in an audio-only stretch, an audio frame
// whose DTS goes back by at most the 0.7 s lead (here 0.3 s) starts no new
// time base: no PCR-only packet comes until the audio passes the last PCR
// again, about 0.3 s of audio later, and the PCR never decreases.
func TestMuxPCRAudioSmallJumpBack(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	frames := slices.Clone(byTrack(c.frames, 1))
	half := len(frames) / 2
	for i := half; i < len(frames); i++ {
		frames[i].DTS -= 27000
		frames[i].PTS -= 27000
	}
	interval := frames[1].DTS - frames[0].DTS
	last, have, run, most := int64(0), false, 0, 0
	for i, p := range readPackets(t, muxAll(t, c.tracks, frames)) {
		if p.PCR >= 0 {
			assert.False(t, p.Discontinuity, "packet %d", i)
			if have {
				assert.GreaterOrEqual(t, p.PCR, last, "packet %d", i)
				assert.LessOrEqual(t, p.PCR-last, int64(pcrMaxGap), "packet %d", i)
			}
			last, have, run = p.PCR, true, 0
		}
		if p.PUSI && p.PID == firstPID+1 {
			run++
			most = max(most, run)
		}
	}
	held := int(27000 / interval)
	assert.GreaterOrEqual(t, most, held, "audio PES between two PCRs")
	assert.LessOrEqual(t, most, held+3, "audio PES between two PCRs")
}

// TestMuxPCRLowFrameRate: video at 5 frames a second with audio, in DTS
// order, still gets a PCR at least every 100 ms, from PCR-only packets
// between video frames.
func TestMuxPCRLowFrameRate(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	var frames []media.Frame
	n := 0
	for _, f := range c.frames {
		if f.Track == 0 {
			if n++; (n-1)%5 != 0 {
				continue
			}
		}
		frames = append(frames, f)
	}
	frames = inDTSOrder(frames)
	st := checkPCRFlow(t, muxAll(t, c.tracks, frames), frames)
	assert.NotEmpty(t, st.pcrOnly)
}

// TestMuxPCRNoFillWhileVideoFlows: A/V at 25 frames a second in DTS order
// gets no PCR-only packet: the video PID's own PCRs are 40 ms apart, so the
// output is what it was before R-F2.
func TestMuxPCRNoFillWhileVideoFlows(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	v := byTrack(c.frames, 0)
	end := v[len(v)-1].DTS // the clip's audio runs on after its video
	var frames []media.Frame
	for _, f := range inDTSOrder(c.frames) {
		if f.DTS <= end {
			frames = append(frames, f)
		}
	}
	data := muxAll(t, c.tracks, frames)
	st := checkPCRFlow(t, data, frames)
	assert.Empty(t, st.pcrOnly)
	checkPCR(t, muxClip{frames: frames, tracks: c.tracks}, data)
}

// TestMuxPCRAudioFarBehind: a source whose audio is written 0.5, 0.8 or
// 1.5 s behind its video (audio that arrives late) gets the video's own PCRs
// in a single time base, as before R-F2: an audio frame whose DTS plus
// pcrOffset is below the last PCR, by however much, is not a new time base
// (its DTS did not jump back) and needs no PCR-only packet.
func TestMuxPCRAudioFarBehind(t *testing.T) {
	for _, fixture := range []string{"h264_aac.ts", "h264_aac_15fps.ts"} {
		c := loadClip(t, fixture, 0)
		for _, lag := range []int64{45000, 72000, 135000} {
			t.Run(fmt.Sprintf("%s, %d ms", fixture, lag/90), func(t *testing.T) {
				frames := audioAhead(c, -lag, true)
				// The audio written after the last video frame is an
				// audio-only stretch of its own; keep the A/V part.
				last := len(frames) - 1
				for frames[last].Track != 0 {
					last--
				}
				frames = frames[:last+1]
				data := muxAll(t, c.tracks, frames)
				pkts := pcrPackets(t, data)
				v := byTrack(frames, 0)
				require.Len(t, pkts, len(v), "a PCR on every video PES and nowhere else")
				for i, p := range pkts {
					assert.False(t, p.Discontinuity, "pcr %d: no new time base", i)
					assert.True(t, p.HasPayload, "pcr %d: no PCR-only packet", i)
					assert.Equal(t, v[i].DTS+pcrOffset, p.PCR, "pcr %d: the video's own", i)
					if i > 0 {
						d := p.PCR - pkts[i-1].PCR
						assert.Positive(t, d, "pcr %d", i)
						assert.LessOrEqual(t, d, int64(pcrMaxGap), "pcr %d", i)
					}
				}
			})
		}
	}
}

// TestMuxPCREpochJump: when every track's DTS jumps back 5 s at once
// without MarkDiscontinuity (a source's new epoch), the PCR starts one new
// time base, whichever track jumps first, with one audio track or two;
// after MarkDiscontinuity the first PCR starts it, and the other tracks'
// jumps start no further one.
func TestMuxPCREpochJump(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	for _, tc := range []struct {
		name  string
		first int // the track that jumps first
		mark  bool
		two   bool // a second audio track, track 2, a copy of track 1
	}{
		{"video first", 0, false, false},
		{"audio first", 1, false, false},
		{"video first, marked", 0, true, false},
		{"audio first, marked", 1, true, false},
		{"video first, two audio tracks", 0, false, true},
		{"audio first, two audio tracks", 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracks, all := c.tracks, c.frames
			if tc.two {
				tracks = append(slices.Clone(c.tracks), c.tracks[1])
				for _, f := range byTrack(c.frames, 1) {
					f.Track = 2
					all = append(all, f)
				}
			}
			frames := inDTSOrder(all)
			cut := slices.IndexFunc(frames, func(f media.Frame) bool { return f.Track == tc.first && f.DTS >= 270000+900000 })
			require.Positive(t, cut)
			later := slices.Clone(frames[cut:])
			for i := range later {
				later[i].DTS -= 450000
				later[i].PTS -= 450000
			}
			var buf bytes.Buffer
			m, err := NewMuxer(&buf, tracks)
			require.NoError(t, err)
			require.NoError(t, m.WriteTables())
			muxFrames(t, m, frames[:cut])
			if tc.mark {
				m.MarkDiscontinuity()
			}
			muxFrames(t, m, later)
			pkts := pcrPackets(t, buf.Bytes())
			var disc []int64
			for i, p := range pkts {
				if p.Discontinuity {
					disc = append(disc, p.PCR)
					continue
				}
				if i > 0 {
					assert.GreaterOrEqual(t, p.PCR, pkts[i-1].PCR, "pcr %d", i)
					assert.LessOrEqual(t, p.PCR-pkts[i-1].PCR, int64(pcrMaxGap), "pcr %d", i)
				}
			}
			assert.Equal(t, []int64{later[0].DTS + pcrOffset}, disc, "one new time base, from the first frame that jumped")
		})
	}
}

// inputSwitch returns c's frames as a source writes them with its audio lag
// behind its video (see audioAhead), cut by an input switch: the frames up
// to the video frame of DTS v, the audio up to v included, which comes
// after that video frame when lag is positive; then nothing for hole ticks;
// then the frames from DTS v plus hole on.
func inputSwitch(c muxClip, lag, v, hole int64) []media.Frame {
	var before, after []media.Frame
	for _, f := range audioAhead(c, -lag, true) {
		switch {
		case f.DTS <= v:
			before = append(before, f)
		case f.DTS >= v+hole:
			after = append(after, f)
		}
	}
	return append(before, after...)
}

// TestMuxPCRAcrossInputSwitch replays an input switch on a live stream (the
// CI failure of TestLiveEditInputs): the old input's video stops, its audio,
// written 200 ms behind the video, runs on for 200 ms below the video's last
// PCR, so no PCR-only packet comes, and the new input's video comes after a
// hole of 160 ms (or 1 s). The audio flowed, so the video's PCR steps 100 ms
// past the last one and catches up with its own DTS plus pcrOffset, as
// after an audio-only stretch. With the audio in DTS order nothing flows in
// the hole and the step of 160 ms is taken whole; a hole longer than
// 100 ms plus pcrMaxLag is taken whole too.
func TestMuxPCRAcrossInputSwitch(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	v := byTrack(c.frames, 0)
	last := v[50].DTS
	for _, tc := range []struct {
		name      string
		lag, hole int64
		whole     bool // the step to the new video is its own PCR
	}{
		{"audio 200 ms behind, 160 ms hole", 18000, 14400, false},
		{"audio 300 ms behind, 400 ms hole", 27000, 36000, false},
		{"audio in DTS order, 160 ms hole", 0, 14400, true},
		// 60 ms of audio after the last video frame: nothing ran on more
		// than 100 ms, so the hole is one step.
		{"audio 60 ms behind, 160 ms hole", 5400, 14400, true},
		{"audio 200 ms behind, 1 s hole", 18000, 90000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := inputSwitch(c, tc.lag, last, tc.hole)
			data := muxAll(t, c.tracks, frames)
			pkts := pcrPackets(t, data)
			resume := slices.IndexFunc(pkts, func(p mpegts.Packet) bool { return p.PCR > last+pcrOffset })
			require.Positive(t, resume)
			assert.Equal(t, last+pcrOffset, pkts[resume-1].PCR, "the old video's last PCR is the last before the hole")
			step := pkts[resume].PCR - pkts[resume-1].PCR
			if tc.whole {
				assert.Equal(t, tc.hole, step, "the step is the video's own")
				return
			}
			assert.Equal(t, int64(pcrMaxGap), step, "the new video's PCR steps 100 ms")
			vf := byTrack(frames, 0)
			n := slices.IndexFunc(vf, func(f media.Frame) bool { return f.DTS >= last+tc.hole })
			k := resume
			for ; k < len(pkts) && pkts[k].PCR < vf[n].DTS+pcrOffset; k++ {
				assert.True(t, pkts[k].HasPayload, "pcr %d: a video PES", k)
			}
			require.Less(t, k, len(pkts), "caught up")
			checkPCRFlow(t, data, frames)
		})
	}
}

// TestMuxPCRLowFrameRateAudioBehind: video at 5 frames a second with its
// audio written 300 ms behind it gets no PCR-only packet (the audio stays
// below the last PCR). Once the audio runs on more than 100 ms between two
// video frames, the later frame's PCR steps 100 ms, and every frame after
// it keeps that lag of 100 ms instead of adding to it: each PCR is its
// frame's DTS plus pcrOffset, then that less 100 ms.
func TestMuxPCRLowFrameRateAudioBehind(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	var frames []media.Frame
	n := 0
	for _, f := range audioAhead(c, -27000, true) {
		if f.Track == 0 {
			if n++; (n-1)%5 != 0 {
				continue
			}
		}
		frames = append(frames, f)
	}
	last := len(frames) - 1
	for frames[last].Track != 0 {
		last--
	}
	frames = frames[:last+1]
	pkts := pcrPackets(t, muxAll(t, c.tracks, frames))
	v := byTrack(frames, 0)
	require.Len(t, pkts, len(v), "a PCR on every video PES and nowhere else")
	held := -1
	for i, p := range pkts {
		if p.PCR != v[i].DTS+pcrOffset {
			held = i
			break
		}
	}
	require.Positive(t, held, "a PCR held back")
	assert.Less(t, held, 5, "within the first second")
	for i := held; i < len(pkts); i++ {
		assert.Equal(t, v[i].DTS+pcrOffset-pcrMaxGap, pkts[i].PCR, "pcr %d: 100 ms behind its own", i)
	}
}

// TestMuxPCRSlowReturnAfterAudioOnly: video comes back after an audio-only
// second with its audio written 300 ms behind it, and its second frame
// comes 120 ms after its first. The first is held back 100 ms past the last
// PCR-only packet; the audio, below the PCR, brings no PCR-only packet
// before the second, which is still held to 100 ms past the first rather
// than taking its own 120 ms step whole (its first frame came after an
// audio-only stretch, not 120 ms after the frame before it): every PCR
// comes at most 100 ms after the last.
func TestMuxPCRSlowReturnAfterAudioOnly(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 0)
	const from, to = 180000, 270000
	var frames []media.Frame
	for _, f := range audioAhead(c, -27000, true) {
		if f.Track == 0 && f.DTS >= from && f.DTS < to {
			continue // the audio-only second
		}
		if f.Track == 0 && f.DTS > to && f.DTS < to+10800 {
			continue // 120 ms to the second frame after it
		}
		frames = append(frames, f)
	}
	last := len(frames) - 1
	for frames[last].Track != 0 {
		last--
	}
	frames = frames[:last+1]
	data := muxAll(t, c.tracks, frames)
	st := checkPCRFlow(t, data, frames)
	assert.NotEmpty(t, st.pcrOnly, "PCR-only packets through the audio-only second")
}
