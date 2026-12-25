package hub

import (
	"sync"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// BenchmarkHubWrite writes alternating video and audio frames to a hub with
// three subscribers whose queues (1024) are drained by goroutines: the cost
// of one Write on the media path.
func BenchmarkHubWrite(b *testing.B) {
	vcfg := &media.TrackConfig{Codec: media.CodecH264, Width: 1280, Height: 720}
	acfg := &media.TrackConfig{Codec: media.CodecAAC, SampleRate: 48000, Channels: 2}
	payload := [][]byte{make([]byte, 1200)}
	h := New(Options{})
	var wg sync.WaitGroup
	for range 3 {
		s := h.Subscribe("bench", 1024)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range s.C() {
			}
		}()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		dts := int64(i/2) * 3600
		f := media.Frame{Track: 0, Config: vcfg, DTS: dts, PTS: dts, Key: i%50 == 0, Data: payload}
		if i%2 == 1 {
			f = media.Frame{Track: 1, Config: acfg, DTS: dts, PTS: dts, Key: true, Data: payload}
		}
		h.Write(f)
	}
	b.StopTimer()
	h.Close()
	wg.Wait()
}
