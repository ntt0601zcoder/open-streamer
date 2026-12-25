package wire

import (
	"bytes"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

func FuzzRead(f *testing.F) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	cfg, err := media.NewAACConfig([]byte{0x11, 0x90})
	if err != nil {
		f.Fatal(err)
	}
	for _, m := range []Message{
		Hello{Version: Version, PID: 7},
		Configure{Rungs: []Rung{{Height: 720, BitrateKbps: 2500, BFrames: 2, Preset: "fast"}}, Audio: &AudioEncode{128, 48000, 2, -25}},
		Frame{Rung: -1, F: media.Frame{Config: cfg, PTS: 5, DTS: 5, Key: true, Data: [][]byte{{1, 2, 3}}}},
		Discontinuity{},
		Stats{In: 3, Out: []uint64{1}, EncodeNanos: []int64{9}},
		Error{Rung: 1, Message: "x", Fatal: true},
		Stop{},
		SetWatermark{W: &picture.Watermark{Text: "%H:%M", Position: picture.BottomLeft, OpacityPct: 50, TimeZone: "UTC"}},
		Shot{S: picture.Shot{PTS: -1, Epoch: 7, Width: 240, Height: 180, JPEG: []byte{0xff, 0xd8, 0xff}}},
		Configure{Rungs: []Rung{{Height: 720, Encoder: "nvenc", NoFallback: true}}, Watermark: &picture.Watermark{Text: "x", Font: []byte("OTTO")}},
		Error{Rung: 0, Message: "refused", Fatal: true, Code: ErrorEncoderRefused},
		Configure{
			Rungs: []Rung{{
				Width: 1280, Height: 720, Resize: picture.ResizePad, FPSNum: 30000, FPSDen: 1001,
				Codec: media.CodecH265, Profile: "main10", Level: "4.1",
			}},
			Deinterlace: picture.DeinterlaceAuto, KeyframeTicks: 180000,
		},
		Frame{Rung: -1, ForceKey: true, F: media.Frame{PTS: 9, DTS: 9, Data: [][]byte{{1}}}},
		Stats{In: 1, BFramesCapped: 2},
		SetAudioGain{Tenths: 300},
		SetWatermark{W: &picture.Watermark{Text: "x", MarginXPct: new(0.0), MarginYPct: new(12.5)}},
		Error{Rung: 0, Message: "codec", Fatal: true, Code: ErrorConfig},
	} {
		if err := w.Write(m); err != nil {
			f.Fatal(err)
		}
	}
	f.Add(buf.Bytes())
	f.Add([]byte{0, 0, 0, 2, 0x22, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})

	f.Fuzz(func(t *testing.T, data []byte) {
		r := NewReader(bytes.NewReader(data))
		for range 64 {
			if _, err := r.Read(); err != nil {
				return
			}
		}
	})
}
