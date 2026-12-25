//go:build libav

package native

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// floats returns the samples of a planar float frame, channel after
// channel.
func floats(t *testing.T, f *astiav.Frame) []float32 {
	t.Helper()
	n, err := f.SamplesBufferSize(1)
	require.NoError(t, err)
	b := make([]byte, n)
	_, err = f.SamplesCopyToBuffer(b, 1)
	require.NoError(t, err)
	out := make([]float32, n/4)
	require.NoError(t, binary.Read(bytes.NewReader(b), binary.NativeEndian, out))
	return out
}

// TestAudioGainFrame: a gain multiplies every sample of every channel,
// moves over one frame from the gain before to the new one, and holds a
// sample at full scale instead of wrapping it. Without a gain a frame is
// not touched, samples past full scale included.
func TestAudioGainFrame(t *testing.T) {
	const n = 480
	a := newAudioTrack(1, Audio{SampleRate: 48000, Channels: 2})
	gained := func(level float32, tenths int) (left, right []float32) {
		f, err := a.newFrame(n)
		require.NoError(t, err)
		defer f.Free()
		in := make([]float32, 2*n)
		for i := range in {
			in[i] = level
			if i >= n {
				in[i] = -level / 2
			}
		}
		var b bytes.Buffer
		require.NoError(t, binary.Write(&b, binary.NativeEndian, in))
		require.NoError(t, f.Data().SetBytes(b.Bytes(), 1))
		a.out.GainTenths = tenths
		a.applyGain(f)
		got := floats(t, f)
		return got[:n], got[n:]
	}

	l, r := gained(1.5, 0)
	assert.InDelta(t, 1.5, l[0], 0, "no gain leaves the sample alone")
	assert.InDelta(t, -0.75, r[n-1], 0)

	// 0 to +6 dB over the frame, then +6 dB.
	six := math.Pow(10, 6.0/20)
	l, r = gained(0.1, 60)
	assert.InDelta(t, 0.1, l[0], 0.001)
	assert.InDelta(t, 0.1*(1+six)/2, l[n/2-1], 0.0001)
	assert.InDelta(t, 0.1*six, l[n-1], 0.0001)
	assert.InDelta(t, -0.05*six, r[n-1], 0.0001)
	for i := 1; i < n; i++ {
		require.Greater(t, l[i], l[i-1], "sample %d", i)
	}
	l, _ = gained(0.1, 60)
	assert.InDelta(t, 0.1*six, l[0], 0.0001)
	assert.InDelta(t, 0.1*six, l[n-1], 0.0001)

	// Past full scale, up and down.
	gained(0, 300)
	l, r = gained(0.5, 300)
	for i := range l {
		require.InDelta(t, 1, l[i], 0, "sample %d", i)
		require.InDelta(t, -1, r[i], 0, "sample %d", i)
	}
	gained(0, -300)
	l, _ = gained(0.5, -300)
	assert.InDelta(t, 0.5*0.0316228, l[0], 0.00001)
	// Back to none, and nothing is touched again.
	gained(0, 0)
	l, _ = gained(1.5, 0)
	assert.InDelta(t, 1.5, l[n-1], 0)
}

// levels decodes AAC frames and returns the RMS of the first channel of
// each decoded frame.
func levels(t *testing.T, frames []media.Frame) []float64 {
	t.Helper()
	require.NotEmpty(t, frames)
	codec := astiav.FindDecoderByName("aac")
	cc := astiav.AllocCodecContext(codec)
	defer cc.Free()
	require.NoError(t, cc.SetExtraData(frames[0].Config.ASC))
	require.NoError(t, cc.Open(codec, nil))
	pkt, fr := newInPacket(), astiav.AllocFrame()
	defer pkt.free()
	defer fr.Free()
	var out []float64
	for _, f := range frames {
		require.NoError(t, pkt.fill(bytes.Join(f.Data, nil), f.PTS, f.DTS))
		require.NoError(t, pkt.send(cc))
		for {
			err := cc.ReceiveFrame(fr)
			if errors.Is(err, astiav.ErrEagain) {
				break
			}
			require.NoError(t, err)
			var sum float64
			s := floats(t, fr)[:fr.NbSamples()]
			for _, v := range s {
				sum += float64(v) * float64(v)
			}
			out = append(out, math.Sqrt(sum/float64(len(s))))
			fr.Unref()
		}
	}
	return out
}

// TestPipelineAudioGain: the encoded tone is as many dB louder or quieter as
// the gain says, a live change arrives without a break in the timeline, and
// one past full scale saturates.
func TestPipelineAudioGain(t *testing.T) {
	src := ofKind(source(t, "h264_aac.ts"), media.KindAudio)
	mean := func(l []float64) float64 {
		var s float64
		for _, v := range l {
			s += v
		}
		return s / float64(len(l))
	}
	encode := func(tenths int) []media.Frame {
		return rungFrames(run(t, newPipeline(t, nil, &Audio{BitrateKbps: 192, GainTenths: tenths}), src), -1)
	}
	plain := encode(0)
	ref := levels(t, plain)
	mid := func(l []float64) float64 { return mean(l[20 : len(l)-20]) }
	for _, tenths := range []int{-300, -65, 60, 120} {
		l := levels(t, encode(tenths))
		db := 20 * math.Log10(mid(l)/mid(ref))
		t.Logf("%d tenths: %.2f dB", tenths, db)
		assert.InDelta(t, float64(tenths)/10, db, 0.2)
	}
	// The tone peaks at 1/8 of full scale, so 30 dB would take it to 3.95.
	loud := mid(levels(t, encode(300)))
	t.Logf("30 dB: RMS %.3f, from %.3f", loud, mid(ref))
	assert.Greater(t, loud, 0.8)
	assert.Less(t, loud, 1.1)

	p := newPipeline(t, nil, &Audio{BitrateKbps: 192})
	half := len(src) / 2
	outs := push(t, p, src[:half])
	require.NoError(t, p.SetAudioGain(-120))
	outs = append(outs, run(t, p, src[half:])...)
	live := rungFrames(outs, -1)
	requireStep(t, live)
	require.Len(t, live, len(plain))
	assert.Same(t, live[0].Config, live[len(live)-1].Config)
	l := levels(t, live)
	assert.InDelta(t, 0, 20*math.Log10(mean(l[20:half-10])/mid(ref)), 0.2)
	assert.InDelta(t, -12, 20*math.Log10(mean(l[half+10:len(l)-20])/mid(ref)), 0.2)
}

func TestSetAudioGainRefused(t *testing.T) {
	p := newPipeline(t, nil, &Audio{GainTenths: 10})
	for _, tenths := range []int{-301, 301} {
		require.ErrorContains(t, p.SetAudioGain(tenths), "outside [-300, 300]")
	}
	assert.Equal(t, 10, p.audio.GainTenths)
	_, err := New(nil, &Audio{GainTenths: 301})
	require.EqualError(t, err, "transcode: new pipeline: audio: gain of 301 tenths of a dB is outside [-300, 300]")
	video := newPipeline(t, []Rung{{Height: 120, BitrateKbps: 150}}, nil)
	require.EqualError(t, video.SetAudioGain(0), "transcode: set audio gain: no audio is encoded")
	p.Close()
	require.EqualError(t, p.SetAudioGain(0), "transcode: set audio gain: pipeline closed")
}
