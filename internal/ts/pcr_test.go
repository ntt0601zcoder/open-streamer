package ts

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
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
// PES's DTS between its PCR and its PCR plus the 0.7 s lead and the 40 ms
// fill; one PMT version with PCR PID pcrPID; no continuity error; frames
// PES per track as given. Frames not in DTS order (inOrder false) can put a
// PCR PID frame more than 100 ms ahead of every other track's frames
// before it; then only a PCR-only packet must keep the 100 ms.
func checkPCRFlow(t *testing.T, data []byte, pcrPID uint16, frames []media.Frame, inOrder bool) pcrFlow {
	t.Helper()
	var st pcrFlow
	last, have := int64(0), false
	for i, p := range readPackets(t, data) {
		if p.PCR >= 0 {
			require.Equal(t, pcrPID, p.PID, "packet %d: PCR on the PCR PID only", i)
			if have && !p.Discontinuity {
				d := p.PCR - last
				assert.GreaterOrEqual(t, d, int64(0), "packet %d: the PCR never decreases", i)
				if inOrder || !p.HasPayload {
					assert.LessOrEqual(t, d, int64(pcrMaxGap), "packet %d: PCR at most 100 ms after the last", i)
				}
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
		assert.LessOrEqual(t, dts-last, int64(timeOffset-pcrOffset+pcrFill), "packet %d: DTS at most the lead plus the fill after the PCR", i)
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
				st := checkPCRFlow(t, muxAll(t, c.tracks, frames), firstPID, frames, inOrder)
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

// TestMuxPCRMonotonic: a PCR PID frame whose own PCR would fall below the
// last PCR, which a PCR-only packet for audio set, carries the last PCR
// again; one more than the lead below it is a new time base and carries its
// own.
func TestMuxPCRMonotonic(t *testing.T) {
	c := loadClip(t, "h264_aac.ts", 900000)
	v, a := byTrack(c.frames, 0), byTrack(c.frames, 1)
	var buf bytes.Buffer
	m, err := NewMuxer(&buf, c.tracks)
	require.NoError(t, err)
	muxFrames(t, m, v[:1])
	ahead := a[0]
	ahead.DTS, ahead.PTS = v[0].DTS+9000, v[0].DTS+9000
	behind := v[1]
	require.Less(t, behind.DTS, ahead.DTS)
	far := v[2]
	far.DTS -= timeOffset
	far.PTS -= timeOffset
	muxFrames(t, m, []media.Frame{ahead, behind, far})

	var pcrs []int64
	for _, p := range readPackets(t, buf.Bytes()) {
		if p.PCR >= 0 {
			pcrs = append(pcrs, p.PCR)
		}
	}
	assert.Equal(t, []int64{
		v[0].DTS + pcrOffset,
		ahead.DTS + pcrOffset,
		ahead.DTS + pcrOffset,
		far.DTS + pcrOffset,
	}, pcrs)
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
	st := checkPCRFlow(t, muxAll(t, c.tracks, frames), firstPID, frames, true)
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
	st := checkPCRFlow(t, data, firstPID, frames, true)
	assert.Empty(t, st.pcrOnly)
	checkPCR(t, muxClip{frames: frames, tracks: c.tracks}, data)
}
