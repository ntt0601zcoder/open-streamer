package player

import (
	"bytes"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

func TestTSPlayerCountsWrapNotJump(t *testing.T) {
	// 10 s of 25 fps video whose PTS starts 5 s before 2^33.
	first, last := playTS(t, newTSOut(t).frames(1<<33-5*second, 250, false).buf.Bytes())
	assert.EqualValues(t, 1, last.Wraps)
	assert.Zero(t, last.Jumps)
	assert.Zero(t, last.Lost)
	assert.InDelta(t, 5.0, first.WrapIn, 0.5)
	assert.InDelta(t, float64(1<<33)/second-5, last.WrapIn, 0.5)
	assert.EqualValues(t, 500, last.Units, "every picture and every packet of sound")
	assert.True(t, last.Connected)
	assert.Equal(t, "out-test", last.Row)
	assert.Positive(t, last.SessionAge)
	assert.Empty(t, last.Err)
	assert.Zero(t, last.Mono, "the caller's")
}

func TestTSPlayerCountsJump(t *testing.T) {
	const at = 1000 * second
	step := func(disc bool) []byte {
		return newTSOut(t).frames(at, 50, false).frames(at+22*second, 50, disc).buf.Bytes()
	}
	_, last := playTS(t, step(false))
	assert.EqualValues(t, 1, last.Jumps, "20 s, unsignalled")
	assert.Zero(t, last.Wraps)
	_, last = playTS(t, step(true))
	assert.Zero(t, last.Jumps, "discontinuity_indicator set")

	// A signalled break 3 s after a wrap.
	_, last = playTS(t, newTSOut(t).frames(1<<33-2*second, 125, false).frames(500*second, 50, true).buf.Bytes())
	assert.EqualValues(t, 1, last.Jumps)
	assert.EqualValues(t, 1, last.Wraps)
}

// A PCR break is a new time base of the whole program: the sound, whose own
// packets carry no flag, may start anew after it.
func TestTSPlayerPCRBreak(t *testing.T) {
	o := newTSOut(t).frames(1000*second, 50, false)
	at := int64(5000 * second)
	require.NoError(t, o.w.WritePCR(videoPID, at, true))
	o.frames(at, 50, false)
	_, last := playTS(t, o.buf.Bytes())
	assert.Zero(t, last.Jumps)
}

func TestPlayersCountLostTS(t *testing.T) {
	body := newTSOut(t).frames(second, 100, false).buf.Bytes()
	_, last := playTS(t, drop(t, drop(t, body, videoPID, 40), videoPID, 90))
	assert.EqualValues(t, 2, last.Lost)

	// A new writer starts its counters at 0: signalled, it is no loss.
	again := newTSOut(t)
	again.buf.Reset()
	again.frames(5*second, 50, true)
	cut := newTSOut(t).frames(second, 51, false).buf.Bytes()
	cut = cut[2*mpegts.PacketSize:]
	_, last = playTS(t, bytes.Join([][]byte{cut, again.buf.Bytes()}, nil))
	assert.Zero(t, last.Lost)

	// A repeated packet is a duplicate, and stuffing has no counter.
	dup := append([]byte(nil), body[:4*mpegts.PacketSize]...)
	dup = append(dup, body[3*mpegts.PacketSize:4*mpegts.PacketSize]...)
	null := make([]byte, mpegts.PacketSize)
	copy(null, []byte{0x47, 0x1f, 0xff, 0x10})
	dup = append(dup, null...)
	dup = append(dup, null...)
	null[3] = 0x17
	dup = append(dup, null...)
	dup = append(dup, body[4*mpegts.PacketSize:]...)
	_, last = playTS(t, dup)
	assert.Zero(t, last.Lost)
}

// A reconnect starts the counters and the time anew: the packet that comes
// first says nothing of the one before the cut. The cut itself is an error,
// and the reconnect counts.
func TestTSPlayerReconnects(t *testing.T) {
	var n atomic.Int64
	bodies := [][]byte{
		newTSOut(t).frames(100*second, 33, false).buf.Bytes(),
		newTSOut(t).frames(9000*second, 50, false).buf.Bytes(),
	}
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		i := n.Add(1) - 1
		if i > 1 {
			i = 1
		}
		_, _ = w.Write(bodies[i])
		w.(http.Flusher).Flush()
		if i == 1 {
			<-r.Context().Done()
		}
	}) + "/s.ts"
	r := start(t, Target{URL: url})
	down := r.until("the cut", func(p soak.Progress) bool { return p.Errors == 1 })
	assert.False(t, down.Connected)
	assert.Equal(t, "eof", down.Err)
	assert.Zero(t, down.SessionAge)
	assert.InDelta(t, -1, down.WrapIn, 0)
	assert.Zero(t, down.Reconnects)
	up := r.until("the second connection", units(166))
	assert.True(t, up.Connected)
	assert.EqualValues(t, 1, up.Reconnects)
	assert.Zero(t, up.Lost)
	assert.Zero(t, up.Jumps)
	assert.Empty(t, up.Err, "the error is over")
}

// TestReplayIsNoProgress: a server gives a player that connects what it still
// holds of the stream. After a session that fell silent that is old media:
// while the source stays away each connection is sent it once more, and none
// of it is progress. Media that goes on coming is.
func TestReplayIsNoProgress(t *testing.T) {
	const pictures = 25
	held := newTSOut(t).frames(second, pictures, false).buf.Bytes()
	coming := newTSOut(t).frames(2*second, 250, true).buf.Bytes()
	live := make(chan struct{})
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(held)
		w.(http.Flusher).Flush()
		select {
		case <-live:
		case <-r.Context().Done():
			return
		}
		part := len(coming) / 250
		for at := 0; at < len(coming); at += part {
			_, _ = w.Write(coming[at:min(at+part, len(coming))])
			w.(http.Flusher).Flush()
			sleep(r.Context(), 20*time.Millisecond)
		}
	}) + "/s.ts"
	r := start(t, Target{URL: url, ReadTimeout: 500 * time.Millisecond})
	first := r.until("the first connection", units(1))
	require.Zero(t, first.Errors)
	r.until("three connections that fell silent", func(p soak.Progress) bool { return p.Errors == 3 && p.Reconnects == 2 })
	played := uint64(0)
	for _, p := range r.all() {
		if p.Reconnects == 0 {
			played = p.Units
		}
		assert.Equal(t, played, p.Units, "the units of the first connection alone")
	}
	require.NotZero(t, played)
	close(live)
	up := r.until("it plays again", units(played+20))
	assert.True(t, up.Connected)
	assert.Greater(t, up.Bytes, 3*uint64(len(held)), "what does not count is read all the same")

	// A drop ends no silence, so the session after it counts at once.
	r = start(t, Target{URL: url})
	r.until("another player", units(1))
	r.p.Drop()
	at := r.all()
	n := at[len(at)-1].Units
	p := r.until("after the drop", units(n+pictures))
	assert.Less(t, p.SessionAge, replaySettled.Seconds())
}

func TestTSPlayerKeepsNoFrames(t *testing.T) {
	body := newTSOut(t).frames(1<<33-second, 50, false).buf.Bytes()
	s := &session{t: Target{}.withDefaults(), tc: NewTimeCheck(33), c: &counters{}, watch: time.NewTimer(time.Hour)}
	packets := mpegts.NewReader(liveReader{&loop{b: body}, s})
	check := newTSCheck(s)
	step := func() {
		p, err := packets.Next()
		if err != nil {
			t.Fatal(err)
		}
		if check.packet(p) {
			s.c.units.Add(1)
		}
	}
	for range 2 * len(body) / mpegts.PacketSize {
		step() // every PID seen, and the wrap
	}
	assert.Zero(t, testing.AllocsPerRun(1000, step))
	assert.Positive(t, s.c.wraps.Load())
}

// loop reads b over and over.
type loop struct {
	b  []byte
	at int
}

func (l *loop) Read(p []byte) (int, error) {
	n := copy(p, l.b[l.at:])
	l.at = (l.at + n) % len(l.b)
	return n, nil
}

func TestPESPTS(t *testing.T) {
	good := []byte{0, 0, 1, 0xe0, 0, 0, 0x80, 0x80, 5, 0x2f, 0xff, 0xff, 0xff, 0xff}
	pts, ok := pesPTS(good)
	require.True(t, ok)
	assert.EqualValues(t, 1<<33-1, pts)
	for name, edit := range map[string]func(b []byte) []byte{
		"cut":       func(b []byte) []byte { return b[:13] },
		"section":   func(b []byte) []byte { b[2] = 0xb0; return b },
		"padding":   func(b []byte) []byte { b[3] = 0xbe; return b },
		"no PTS":    func(b []byte) []byte { b[7] = 0; return b },
		"no header": func(b []byte) []byte { b[6] = 0; return b },
	} {
		_, ok := pesPTS(edit(bytes.Clone(good)))
		assert.False(t, ok, name)
	}
}
