package ingest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// freeUDPPort returns a UDP port that was free a moment ago.
func freeUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := new(net.ListenConfig).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer pc.Close()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

func udpPortBound(port int) bool {
	pc, err := new(net.ListenConfig).ListenPacket(context.Background(), "udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return true
	}
	_ = pc.Close()
	return false
}

// srtPublish dials the listener and writes the fixture paced over about d,
// then closes. It runs in its own goroutine, so it returns its errors
// instead of failing the test.
func srtPublish(port int, streamID string, d time.Duration) error {
	data, err := os.ReadFile(fixturePath("h264_aac.ts"))
	if err != nil {
		return err
	}
	cfg := srt.DefaultConfig()
	cfg.StreamId = streamID
	conn, err := srt.Dial("srt", "127.0.0.1:"+strconv.Itoa(port), cfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	const chunk = 7 * 188
	n := (len(data) + chunk - 1) / chunk
	tick := time.NewTicker(d / time.Duration(n))
	defer tick.Stop()
	for off := 0; off < len(data); off += chunk {
		<-tick.C
		end := min(off+chunk, len(data))
		if _, err := conn.Write(data[off:end]); err != nil {
			return err
		}
	}
	time.Sleep(300 * time.Millisecond) // let the tail drain before closing
	return nil
}

type srtResult struct {
	counts map[int]int
	frames []Frame
	breaks int
	err    error
}

// drain reads r until it fails, in the background.
func drain(r Reader) (*srtResult, *sync.WaitGroup, *sync.Mutex) {
	res := &srtResult{counts: map[int]int{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			f, err := r.Read()
			mu.Lock()
			switch {
			case err == ErrDiscontinuity:
				res.breaks++
			case err != nil:
				res.err = err
				mu.Unlock()
				return
			default:
				res.counts[f.Track]++
				res.frames = append(res.frames, f)
			}
			mu.Unlock()
		}
	}()
	return res, &wg, &mu
}

func fixtureCounts(t *testing.T, name string) map[int]int {
	t.Helper()
	m := map[int]int{}
	for _, f := range demuxFrames(t, name) {
		m[f.Track]++
	}
	return m
}

func listenerURL(port int, extra string) string {
	return fmt.Sprintf("srt://127.0.0.1:%d?mode=listener%s", port, extra)
}

func TestSRTCallerListenerInProcess(t *testing.T) {
	port := freeUDPPort(t)
	pubErr := make(chan error, 1)
	var r Reader
	opened := make(chan error, 1)
	go func() {
		var err error
		r, err = Open(context.Background(), listenerURL(port, ""), Env{})
		opened <- err
	}()
	time.Sleep(200 * time.Millisecond)
	go func() { pubErr <- srtPublish(port, "", 2*time.Second) }()
	require.NoError(t, <-opened)
	assert.Equal(t, Spec{Live: true, Passive: true}, r.Spec())
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
	res, wg, mu := drain(r)
	require.NoError(t, <-pubErr)
	want := fixtureCounts(t, "h264_aac.ts")
	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(res.counts) == len(want) && res.counts[0] == want[0] && res.counts[1] == want[1]
	}, 3*time.Second, 20*time.Millisecond)
	require.NoError(t, r.Close())
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, want, res.counts)
	assert.Zero(t, res.breaks)
	for _, f := range res.frames {
		assert.False(t, f.Arrival.IsZero())
	}
}

func TestSRTListenerRejectsSecond(t *testing.T) {
	port := freeUDPPort(t)
	opened := openAsync(t, context.Background(), listenerURL(port, ""), Env{})
	time.Sleep(200 * time.Millisecond)
	first := make(chan error, 1)
	go func() { first <- srtPublish(port, "", 2*time.Second) }()
	o := <-opened
	require.NoError(t, o.err)
	r := o.r
	defer r.Close()
	_, wg, _ := drain(r)
	time.Sleep(500 * time.Millisecond)

	_, err := srt.Dial("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
	require.Error(t, err, "a second publisher is rejected while the first is connected")
	require.NoError(t, <-first)
	require.NoError(t, r.Close())
	wg.Wait()
}

func TestSRTListenerStreamID(t *testing.T) {
	port := freeUDPPort(t)
	opened := openAsync(t, context.Background(), listenerURL(port, "&streamid=live"), Env{})
	time.Sleep(200 * time.Millisecond)
	cfg := srt.DefaultConfig()
	cfg.StreamId = "other"
	_, err := srt.Dial("srt", "127.0.0.1:"+strconv.Itoa(port), cfg)
	require.Error(t, err)
	pub := make(chan error, 1)
	go func() { pub <- srtPublish(port, "live", time.Second) }()
	o := <-opened
	require.NoError(t, o.err)
	require.NoError(t, o.r.Close())
	<-pub // fails once the listener is gone; only its end matters
}

// An SRT listen input whose address another SRT socket holds fails to open,
// as a UDP one does, instead of sharing the port: the kernel would give the
// publisher to one of the two.
func TestSRTListenerAddressInUse(t *testing.T) {
	ln, err := srt.Listen("srt", "127.0.0.1:0", srt.DefaultConfig())
	require.NoError(t, err)
	defer ln.Close()
	port := ln.Addr().(*net.UDPAddr).Port
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = OpenDev(ctx, Input{URL: listenerURL(port, "")}, Env{})
	require.ErrorIs(t, err, syscall.EADDRINUSE)
}

func TestSRTListenerReconnect(t *testing.T) {
	port := freeUDPPort(t)
	opened := openAsync(t, context.Background(), listenerURL(port, ""), Env{})
	time.Sleep(200 * time.Millisecond)
	pub := make(chan error, 1)
	go func() {
		if err := srtPublish(port, "", time.Second); err != nil {
			pub <- fmt.Errorf("first publisher: %w", err)
			return
		}
		time.Sleep(time.Second)
		if !udpPortBound(port) {
			pub <- errors.New("the listener port was released between publishers")
			return
		}
		if err := srtPublish(port, "", time.Second); err != nil {
			pub <- fmt.Errorf("second publisher: %w", err)
			return
		}
		pub <- nil
	}()
	o := <-opened
	require.NoError(t, o.err)
	r := o.r
	res, wg, mu := drain(r)
	want := fixtureCounts(t, "h264_aac.ts")
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return res.counts[0] >= 2*want[0] && res.counts[1] >= 2*want[1]
	}, 10*time.Second, 50*time.Millisecond)
	require.NoError(t, <-pub)
	require.NoError(t, r.Close())
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, res.breaks, "one ErrDiscontinuity for the second publisher")
	assert.Equal(t, 2*want[0], res.counts[0])
	assert.Equal(t, 2*want[1], res.counts[1])
	// Equal configs keep their pointer across publishers.
	var firstCfg, lastCfg *media.TrackConfig
	for _, f := range res.frames {
		if f.Track == 0 {
			if firstCfg == nil {
				firstCfg = f.Config
			}
			lastCfg = f.Config
		}
	}
	assert.Same(t, firstCfg, lastCfg)
}

func TestSRTListenerCloseUnblocks(t *testing.T) {
	port := stableUDPPort(t)
	opened := openAsync(t, context.Background(), listenerURL(port, ""), Env{})
	time.Sleep(200 * time.Millisecond)
	pub := make(chan error, 1)
	go func() { pub <- srtPublish(port, "", 500*time.Millisecond) }()
	o := <-opened
	require.NoError(t, o.err)
	r := o.r
	_, wg, _ := drain(r)
	require.NoError(t, <-pub)
	time.Sleep(time.Second) // the publisher is gone; Read waits
	require.NoError(t, r.Close())
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Read did not stop after Close")
	}
	assert.False(t, udpPortBound(port), "Close frees the port")
}

func TestSRTOpenContextAbortsListener(t *testing.T) {
	port := stableUDPPort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Open(ctx, listenerURL(port, "&"+kPass+"="+vSecret+vSecret), Env{})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), vSecret+vSecret)
	assert.False(t, udpPortBound(port))
}

func TestSRTPassphrase(t *testing.T) {
	port := freeUDPPort(t)
	ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), func() srt.Config {
		c := srt.DefaultConfig()
		c.Passphrase = vRight
		return c
	}())
	require.NoError(t, err)
	defer ln.Close()
	go func() {
		for {
			req, err := ln.Accept2()
			if err != nil {
				return
			}
			if req.IsEncrypted() {
				if err := req.SetPassphrase(vRight); err != nil {
					req.Reject(srt.REJ_BADSECRET)
					continue
				}
			}
			conn, err := req.Accept()
			if err != nil {
				continue
			}
			go func() {
				defer conn.Close()
				data, _ := os.ReadFile(fixturePath("h264_aac.ts"))
				for off := 0; off < len(data); off += 1316 {
					if _, err := conn.Write(data[off:min(off+1316, len(data))]); err != nil {
						return
					}
					time.Sleep(time.Millisecond)
				}
			}()
		}
	}()
	url := func(pass string) string {
		return fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&%s=%s", port, kPass, pass)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := Open(ctx, url(vWrong), Env{})
	require.Error(t, err)
	assert.Nil(t, r)
	assert.NotContains(t, err.Error(), vWrong)

	r, err = Open(ctx, url(vRight), Env{})
	require.NoError(t, err)
	defer r.Close()
	f, err := r.Read()
	require.NoError(t, err)
	assert.NotNil(t, f.Config)
}

func TestSRTCallerDisconnectErrors(t *testing.T) {
	port := freeUDPPort(t)
	ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
	require.NoError(t, err)
	defer ln.Close()
	go func() {
		req, err := ln.Accept2()
		if err != nil {
			return
		}
		conn, err := req.Accept()
		if err != nil {
			return
		}
		data, _ := os.ReadFile(fixturePath("h264_aac.ts"))
		for off := 0; off < len(data)/2; off += 1316 {
			_, _ = conn.Write(data[off:min(off+1316, len(data))])
			time.Sleep(time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		_ = conn.Close()
	}()
	r, err := Open(context.Background(), fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&latency=50", port), Env{})
	require.NoError(t, err)
	defer r.Close()
	assert.Equal(t, Spec{Live: true}, r.Spec())
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := r.Read(); err != nil && err != ErrDiscontinuity {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		assert.Error(t, err)
		assert.NotErrorIs(t, err, ErrDiscontinuity)
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not fail after the peer disconnected")
	}
}

// The caller path delivers every frame of the fixture, then fails when the
// listener hangs up.
func TestSRTCallerFrameCount(t *testing.T) {
	want := map[int]int{}
	for _, f := range demuxFrames(t, "h264_aac.ts") {
		want[f.Track]++
	}
	port := freeUDPPort(t)
	ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
	require.NoError(t, err)
	defer ln.Close()
	data, err := os.ReadFile(fixturePath("h264_aac.ts"))
	require.NoError(t, err)
	hangUp := make(chan struct{})
	var hangUpOnce sync.Once
	closeHangUp := func() { hangUpOnce.Do(func() { close(hangUp) }) }
	defer closeHangUp()
	served := make(chan error, 1)
	go func() {
		served <- func() error {
			req, err := ln.Accept2()
			if err != nil {
				return err
			}
			conn, err := req.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			for off := 0; off < len(data); off += 1316 {
				if _, err := conn.Write(data[off:min(off+1316, len(data))]); err != nil {
					return err
				}
				time.Sleep(time.Millisecond)
			}
			<-hangUp
			return nil
		}()
	}()
	r, err := Open(context.Background(), fmt.Sprintf("srt://127.0.0.1:%d?mode=caller", port), Env{})
	require.NoError(t, err)
	defer r.Close()
	res, wg, mu := drain(r)
	// The fixture ends with an audio packet, and a sized audio PES is
	// emitted as soon as it is complete: once every audio frame is in, the
	// reader has every byte. Only the video frames the demuxer holds back
	// wait for the end of the input.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return res.counts[1] == want[1]
	}, 5*time.Second, 5*time.Millisecond, "every audio frame read before the hang-up")
	closeHangUp()
	require.NoError(t, <-served)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not fail after the listener hung up")
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, want, res.counts)
	assert.Zero(t, res.breaks)
	require.Error(t, res.err)
	assert.NotErrorIs(t, res.err, ErrDiscontinuity)
}

func TestOpenSRT(t *testing.T) {
	// Caller row.
	port := freeUDPPort(t)
	ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
	require.NoError(t, err)
	defer ln.Close()
	go func() {
		req, err := ln.Accept2()
		if err != nil {
			return
		}
		conn, err := req.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		data, _ := os.ReadFile(fixturePath("h264_aac.ts"))
		for off := 0; off < len(data); off += 1316 {
			if _, err := conn.Write(data[off:min(off+1316, len(data))]); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(time.Second)
	}()
	r, err := Open(context.Background(), fmt.Sprintf("srt://127.0.0.1:%d", port), Env{})
	require.NoError(t, err)
	assert.Equal(t, Spec{Live: true}, r.Spec())
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
	assert.Contains(t, r.Stats(), "cc_errors")
	require.NoError(t, r.Close())

	// Listener row: Spec is Passive, and an open that nobody publishes to
	// fails when its ctx ends.
	lp := freeUDPPort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err = Open(ctx, listenerURL(lp, ""), Env{})
	require.Error(t, err)

	// Bad latency.
	_, err = Open(context.Background(), fmt.Sprintf("srt://127.0.0.1:%d?latency=x", port), Env{})
	require.Error(t, err)
}

// clockCheck pushes frames through a Clock and checks the frame rules.
func clockCheck(t *testing.T, r Reader, frames []Frame) {
	t.Helper()
	c := clock.New(clock.Options{Kinds: r.Kinds()})
	out := make([]media.Frame, 0, len(frames))
	for _, f := range frames {
		out = append(out, c.PushAt(f.Frame, f.Arrival)...)
	}
	out = append(out, c.Flush()...)
	require.NotEmpty(t, out)
	assert.Nil(t, conform.CheckFrames(out, conform.FrameOptions{}))
}

func TestSRTWithFFmpeg(t *testing.T) {
	ffmpeg := testpeer.Require(t, "ffmpeg", "srt")

	t.Run("ffmpeg caller into our listener", func(t *testing.T) {
		port := freeUDPPort(t)
		ch := openAsync(t, context.Background(), listenerURL(port, "&streamid=cam&latency=200"), Env{})
		time.Sleep(300 * time.Millisecond)
		cmd := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-re",
			"-i", fixturePath("h264_aac.ts"), "-c", "copy", "-f", "mpegts",
			fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&streamid=cam&latency=200000", port))
		require.NoError(t, cmd.Start())
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		o := <-ch
		require.NoError(t, o.err)
		res, wg, mu := drain(o.r)
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(res.frames) > 100
		}, 15*time.Second, 50*time.Millisecond)
		require.NoError(t, o.r.Close())
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		clockCheck(t, o.r, res.frames)
	})

	t.Run("our caller from ffmpeg listener", func(t *testing.T) {
		port := stableUDPPort(t)
		cmd := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-re",
			"-stream_loop", "-1", "-i", fixturePath("h264_aac.ts"), "-c", "copy", "-f", "mpegts",
			fmt.Sprintf("srt://127.0.0.1:%d?mode=listener&latency=200000", port))
		require.NoError(t, cmd.Start())
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		var r Reader
		require.Eventually(t, func() bool {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var err error
			r, err = Open(ctx, fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&latency=200", port), Env{})
			return err == nil
		}, 15*time.Second, 200*time.Millisecond)
		res, wg, mu := drain(r)
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(res.frames) > 100
		}, 15*time.Second, 50*time.Millisecond)
		require.NoError(t, r.Close())
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		clockCheck(t, r, res.frames)
	})
}

// A Close that runs while another is in progress returns only once the
// listener's socket is closed.
func TestSRTListenerSecondCloseWaits(t *testing.T) {
	for range 10 {
		port := stableUDPPort(t)
		ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
		require.NoError(t, err)
		l := &srtListener{
			ln: ln, now: time.Now, conns: make(chan srt.Conn, 1),
			done: make(chan struct{}), doneStat: map[string]uint64{},
		}
		l.acceptWG.Add(1)
		go l.acceptLoop()
		first := make(chan struct{})
		go func() { _ = l.Close(); close(first) }()
		<-l.done // the first Close has begun
		require.NoError(t, l.Close())
		assert.False(t, udpPortBound(port), "the port is free when the second Close returns")
		<-first
	}
}

// lossOf asks r for its loss counts; r must be a LossCounter.
func lossOf(t *testing.T, r Reader) (lost, received uint64, ok bool) {
	t.Helper()
	lc, isLC := r.(LossCounter)
	require.True(t, isLC, "the reader measures loss")
	return lc.Loss()
}

func TestSRTCallerLoss(t *testing.T) {
	port := freeUDPPort(t)
	ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
	require.NoError(t, err)
	defer ln.Close()
	data, err := os.ReadFile(fixturePath("h264_aac.ts"))
	require.NoError(t, err)
	hangUp := make(chan struct{})
	served := make(chan error, 1)
	go func() {
		served <- func() error {
			req, err := ln.Accept2()
			if err != nil {
				return err
			}
			conn, err := req.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			for off := 0; off < len(data); off += 1316 {
				if _, err := conn.Write(data[off:min(off+1316, len(data))]); err != nil {
					return err
				}
				time.Sleep(time.Millisecond)
			}
			<-hangUp
			return nil
		}()
	}()
	r, err := Open(context.Background(), fmt.Sprintf("srt://127.0.0.1:%d?mode=caller", port), Env{})
	require.NoError(t, err)
	res, wg, mu := drain(r)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(res.frames) > 20
	}, 5*time.Second, 5*time.Millisecond, "data flows")
	lost, received, ok := lossOf(t, r)
	assert.True(t, ok)
	assert.Positive(t, received)
	assert.Zero(t, lost, "a clean loopback link")

	require.NoError(t, r.Close())
	wg.Wait()
	_, _, _ = lossOf(t, r) // after Close: no panic
	close(hangUp)
	<-served // its writes may fail once the reader closed
}

// connLoss polls r's loss counts every millisecond until a connection that
// measured has gone (ok, then not ok), and returns its largest counts.
func connLoss(t *testing.T, r Reader) (lost, received uint64) {
	t.Helper()
	seen := false
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		l, rc, ok := lossOf(t, r)
		switch {
		case ok:
			seen = true
			lost, received = max(lost, l), max(received, rc)
		case seen:
			return lost, received
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the connection did not come and go")
	return 0, 0
}

func TestSRTListenerLoss(t *testing.T) {
	// A listener with no publisher has no connection that measures.
	_, _, ok := (&srtListener{}).Loss()
	assert.False(t, ok, "no publisher")

	port := freeUDPPort(t)
	opened := openAsync(t, context.Background(), listenerURL(port, ""), Env{})
	time.Sleep(200 * time.Millisecond)
	first := make(chan error, 1)
	go func() { first <- srtPublish(port, "", time.Second) }()
	o := <-opened
	require.NoError(t, o.err)
	r := o.r
	res, wg, mu := drain(r)
	defer func() {
		require.NoError(t, r.Close())
		wg.Wait()
	}()
	want := map[int]int{}
	for _, f := range demuxFrames(t, "h264_aac.ts") {
		want[f.Track]++
	}

	lost1, received1 := connLoss(t, r)
	require.NoError(t, <-first)
	assert.Zero(t, lost1, "a clean loopback link")
	require.Positive(t, received1)
	// Between publishers, nothing measures.
	_, _, ok = lossOf(t, r)
	assert.False(t, ok, "no publisher: no loss counts")
	mu.Lock()
	assert.Equal(t, want[0], res.counts[0], "the first publisher's frames")
	mu.Unlock()

	second := make(chan error, 1)
	go func() { second <- srtPublish(port, "", time.Second) }()
	lost2, received2 := connLoss(t, r)
	require.NoError(t, <-second)
	assert.Zero(t, lost2)
	// Its counts start from its own connection, not from the first's: the
	// first delivered all its packets, so a sum would exceed one
	// publisher's. Each Write of srtPublish is one packet.
	data, err := os.ReadFile(fixturePath("h264_aac.ts"))
	require.NoError(t, err)
	perPublisher := uint64((len(data) + 7*188 - 1) / (7 * 188))
	assert.LessOrEqual(t, received1, perPublisher)
	assert.Positive(t, received2)
	assert.LessOrEqual(t, received2, perPublisher, "not the sum of both publishers")
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return res.counts[0] == 2*want[0]
	}, 5*time.Second, 5*time.Millisecond, "the second publisher's frames")
}
