package ingest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp/rtsptest"
)

// The real record session satisfies Task 3's whole RecordSource interface.
var _ publish.RecordSource = (*rtsp.ServerSession)(nil)

// TestDiscarderIsReal: *rtsp.ServerSession is a publish.RecordSource (the
// var above), and publish.Announced reaches its SDP through NewRTP.
func TestDiscarderIsReal(t *testing.T) {
	var src publish.RecordSource = (*rtsp.ServerSession)(nil)
	_, ok := src.(interface{ Announced() rtsp.Description })
	assert.True(t, ok, "the record session announces its SDP")
}

const pubName = "cam"

// pubEnv is the Env of a publish:// input of pubName on reg.
func pubEnv(reg *publish.Registry, now func() time.Time) Env {
	return Env{Publish: reg, Stream: pubName, Now: now}
}

// openPublishAsync opens publish:// in the background with timeout as the
// input's timeout; the reader is closed when the test ends.
func openPublishAsync(t *testing.T, env Env, timeout time.Duration) <-chan openResult {
	t.Helper()
	ch := make(chan openResult, 1)
	go func() {
		r, err := OpenInput(context.Background(), Input{URL: publishURL, Timeout: timeout}, env)
		if r != nil {
			t.Cleanup(func() { _ = r.Close() })
		}
		ch <- openResult{r, err}
	}()
	return ch
}

// offer offers p to pubName until the slot takes it (a current publisher
// that still sends refuses it with ErrBusy).
func offer(t *testing.T, reg *publish.Registry, p publish.Publisher) {
	t.Helper()
	require.Eventually(t, func() bool {
		return reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}) == nil
	}, 10*time.Second, 5*time.Millisecond, "the slot never took the publisher")
}

// --- RTMP publishers ---

// rtmpPublisher connects an RTMP publish client to an accepted server conn
// over loopback TCP and returns the client and the server conn's publisher.
func rtmpPublisher(t *testing.T) (*rtmp.PublishConn, publish.Publisher) {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type res struct {
		sc  *rtmp.ServerConn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- res{nil, err}
			return
		}
		sc, err := rtmp.Accept(ctx, c, rtmp.Config{}, nil)
		ch <- res{sc, err}
	}()
	pc, err := rtmp.Publish(ctx, "rtmp://"+ln.Addr().String()+"/live/"+pubName, rtmp.Config{WriteTimeout: 30 * time.Second})
	require.NoError(t, err)
	r := <-ch
	require.NoError(t, r.err)
	p := publish.NewRTMP(r.sc)
	t.Cleanup(func() { _ = pc.Close(); _ = p.Close() })
	return pc, p
}

// writeTags writes tags in the background (a full pump stops reading, which
// blocks the writes); with end, the publish then ends. The test's end waits
// for it.
func writeTags(t *testing.T, pc *rtmp.PublishConn, tags []rtmp.FLVTag, end bool) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, tg := range tags {
			if pc.WriteMedia(rtmp.Media{Type: tg.Type, Timestamp: tg.Timestamp, Payload: tg.Data}) != nil {
				return
			}
		}
		if end {
			_ = pc.Close()
		}
	}()
	t.Cleanup(func() { _ = pc.Close(); <-done })
}

// configTags splits an FLV fixture into its codec configuration, the last
// onMetaData and sequence headers (as an RTMP replay sends them: data,
// video, audio), and the rest.
func configTags(t *testing.T, tags []rtmp.FLVTag) (cfg, rest []rtmp.FLVTag) {
	t.Helper()
	var last [3]*rtmp.FLVTag
	for i := range tags {
		tg := &tags[i]
		switch {
		case tg.Type == rtmp.MsgDataAMF0:
			last[0] = tg
		case tg.Type == rtmp.MsgVideo && len(tg.Data) > 1 && tg.Data[1] == 0:
			last[1] = tg
		case tg.Type == rtmp.MsgAudio && len(tg.Data) > 1 && tg.Data[1] == 0:
			last[2] = tg
		default:
			rest = append(rest, *tg)
		}
	}
	for _, tg := range last {
		require.NotNil(t, tg)
		cfg = append(cfg, *tg)
	}
	return cfg, rest
}

// keyAfter is the index of the first video keyframe of tags at or after i.
func keyAfter(t *testing.T, tags []rtmp.FLVTag, i int) int {
	t.Helper()
	for ; i < len(tags); i++ {
		if tags[i].Type == rtmp.MsgVideo && tags[i].Data[0]>>4 == 1 {
			return i
		}
	}
	t.Fatal("no keyframe")
	return 0
}

// --- TS publishers ---

// fakeTS is an SRT publisher whose units are a TS byte stream read from an
// io.Pipe, 7 packets at a time; its pump is a feeder goroutine. Its
// Counters report gaps as seq_gaps; now stamps each unit's Arrival and
// LastUnit.
type fakeTS struct {
	fed    atomic.Int64 // bytes handed out as units
	pr     *io.PipeReader
	units  chan publish.Unit
	closed chan struct{}
	ended  chan struct{}
	once   sync.Once
	last   atomic.Int64
	gaps   uint64
	now    func() time.Time
}

// newFakeTS feeds data through a pipe; with hold, the writer stops after
// the first hold bytes and the publisher stays connected and silent.
func newFakeTS(t *testing.T, data []byte, hold int, now func() time.Time) *fakeTS {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	pr, pw := io.Pipe()
	f := &fakeTS{pr: pr, units: make(chan publish.Unit), closed: make(chan struct{}), ended: make(chan struct{}), now: now}
	f.last.Store(now().UnixNano())
	go func() {
		if hold > 0 {
			_, _ = pw.Write(data[:hold])
			<-f.closed
			_ = pw.Close()
			return
		}
		_, _ = pw.Write(data)
		_ = pw.Close()
	}()
	go func() {
		defer close(f.ended)
		defer close(f.units)
		for {
			b := make([]byte, 7*188)
			n, err := io.ReadFull(pr, b)
			if n > 0 {
				at := f.now()
				select {
				case f.units <- publish.Unit{TS: b[:n], Arrival: at}:
					f.last.Store(at.UnixNano())
					f.fed.Add(int64(n))
				case <-f.closed:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func (f *fakeTS) Protocol() string { return "srt" }

func (f *fakeTS) Next(ctx context.Context) (publish.Unit, error) {
	select {
	case <-f.closed:
		return publish.Unit{}, publish.ErrClosed
	default:
	}
	select {
	case u, ok := <-f.units:
		if !ok {
			return publish.Unit{}, io.EOF
		}
		return u, nil
	case <-ctx.Done():
		return publish.Unit{}, ctx.Err()
	case <-f.closed:
		return publish.Unit{}, publish.ErrClosed
	}
}

func (f *fakeTS) Close() error {
	f.once.Do(func() {
		close(f.closed)
		_ = f.pr.CloseWithError(io.ErrClosedPipe)
	})
	return nil
}

func (f *fakeTS) Done() <-chan struct{}       { return f.ended }
func (f *fakeTS) LastUnit() time.Time         { return time.Unix(0, f.last.Load()) }
func (f *fakeTS) Counters() map[string]uint64 { return map[string]uint64{"seq_gaps": f.gaps} }
func (f *fakeTS) isClosed() bool              { return isDone(f.closed) }

func isDone(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func fixtureBytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixturePath(name))
	require.NoError(t, err)
	return b
}

// tsReaderFrames reads a TS fixture with the TS reader of every TS input.
func tsReaderFrames(t *testing.T, name string) []media.Frame {
	t.Helper()
	f, err := os.Open(fixturePath(name))
	require.NoError(t, err)
	r, err := NewTSReader(f, nil)
	require.NoError(t, err)
	defer r.Close()
	var out []media.Frame
	for {
		fr, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		out = append(out, fr.Frame)
	}
}

// --- parse ---

func TestParsePublish(t *testing.T) {
	spec, err := Parse("publish://")
	require.NoError(t, err)
	assert.Equal(t, Spec{Live: true, Passive: true}, spec)
	assert.Contains(t, Schemes(), "publish")
	spec, err = ParseInput(Input{URL: "publish://", Timeout: 30 * time.Second})
	require.NoError(t, err, "timeout_sec is accepted (and ignored, as for an RTMP listen input)")
	assert.Equal(t, Spec{Live: true, Passive: true}, spec)

	for _, u := range []string{
		"publish://x", "publish:///a", "publish://?a=1", "PUBLISH://", "Publish://", "publish://u@",
		"publish://cams/cam1?token=s3cr3t", "PUBLISH://cams/cam1?token=s3cr3t",
		"publish:/x?token=s3cr3t", "publish:cams?token=s3cr3t", "publish+insecure://cams/cam1?token=s3cr3t",
		"publish:/cams/cam1?token=s3cr3t&x=://", "publish+insecure:/x?token=s3cr3t",
		"Publish+Insecure:/cams?token=s3cr3t", "PUBLISH+INSECURE://cams?token=s3cr3t",
	} {
		_, err := Parse(u)
		require.Error(t, err, u)
		assert.Equal(t, "ingest: parse: a publish input is exactly publish://, in lower case, "+
			"with no host, path, query or userinfo", err.Error(), u)
		assert.NotContains(t, err.Error(), "s3cr3t")
		assert.NotContains(t, err.Error(), "cams")
	}
	const opts = "ingest: parse publish://: publish:// takes no program, pids or headers"
	for _, in := range []Input{
		{URL: publishURL, Program: 1},
		{URL: publishURL, PIDs: []int{256}},
		{URL: publishURL, Headers: NewHeaders(map[string]string{"X-A": "b"})},
	} {
		_, err := ParseInput(in)
		require.Error(t, err)
		assert.Equal(t, opts, err.Error())
	}
}

// A "scheme:" form without "://" is refused as a file (R-V6), showing its
// scheme alone: Redact reads only "://" forms, and would show its secrets.
func TestParseRefusalNoSecret(t *testing.T) {
	for _, row := range []struct{ url, shown string }{
		{"rtmp:/h/a?token=s3cr3t", "rtmp:…"},
		{"srt:h?passphrase=s3cr3t", "srt:…"},
		{"srt:h?streamid=publish:live/s3cr3t", "srt:…"},
		{"RTMPS+insecure:/h/app/s3cr3t", "RTMPS+insecure:…"},
		{"file:/a.ts?token=s3cr3t", "file:…"},
	} {
		_, err := Parse(row.url)
		require.ErrorIs(t, err, ErrFileInput, row.url)
		assert.Equal(t, "ingest: parse "+row.shown+": a file is read through a VOD mount: "+
			"write <vod_name>://<path in the VOD>", err.Error(), row.url)
		assert.NotContains(t, err.Error(), "s3cr3t", row.url)
		_, err = ParseInput(Input{URL: row.url, Program: 1})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "s3cr3t", row.url)
	}
	// A bare path, which has no scheme, is shown as written (R-V6).
	_, err := Parse("/srv/a.ts")
	assert.EqualError(t, err, "ingest: parse /srv/a.ts: a file is read through a VOD mount: "+
		"write <vod_name>://<path in the VOD>")
}

func TestListens(t *testing.T) {
	for _, u := range []string{
		"rtmp://0.0.0.0:1935/live/x?mode=listen", "rtmp://:1935/live/x?mode=listener",
		"rtmps://0.0.0.0:443/live/x?mode=listen", "srt://:9000?mode=listener", "udp://:5000",
		"udp://239.0.0.1:5000",
		// An input that listens does so whatever other key its query has, so a template with prefixes is told so of one
		// Parse refuses too.
		"udp://239.0.0.1:5000?fifo_size=1", "UDP://eth0@239.0.0.1:5000?iface=eth1",
		"srt://:9000?mode=listener&pbkeylen=16", "rtmp://0.0.0.0:1935/live/x?mode=listen&token=x",
	} {
		assert.True(t, Listens(u), u)
	}
	for _, u := range []string{
		"rtmp://h/live/x", "rtmps://h/live/x", "srt://h:9000", "srt://h:9000?mode=caller", "http://h/x.ts",
		"https://h/x.m3u8", "rtsp://h/x", "copy://other", "publish://", "PUBLISH://", "", "garbage",
		"movies://a.ts", "file:///a.ts",
	} {
		assert.False(t, Listens(u), u)
	}
}

func TestReservedPublish(t *testing.T) {
	require.True(t, slices.IsSorted(vod.Reserved))
	require.Error(t, vod.ValidName("publish"))
	_, errs := vod.New([]vod.Mount{{Name: "publish", Path: t.TempDir()}})
	require.NotEmpty(t, errs, "a mount named publish is refused")
	_, reserved := slices.BinarySearch(vod.Reserved, "publish")
	assert.True(t, reserved)
	p, err := parse(publishURL)
	require.NoError(t, err)
	assert.Empty(t, p.vod)
}

// --- open ---

// The reader sets no time limit of its own (timeout_sec is accepted and
// ignored): Open waits until its ctx ends, and Read until Close.
func TestPublishStartBudget(t *testing.T) {
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)

	_, err := Open(context.Background(), publishURL, Env{Stream: pubName})
	require.EqualError(t, err, "ingest: publish: no registry")
	_, err = Open(context.Background(), publishURL, Env{Publish: reg})
	require.EqualError(t, err, "ingest: publish: no stream name")

	// No publisher: Open outlives timeout_sec and returns at its ctx's end.
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	start := time.Now()
	_, err = OpenInput(ctx, Input{URL: publishURL, Timeout: 50 * time.Millisecond}, pubEnv(reg, nil))
	cancel()
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.EqualError(t, err, "ingest: publish: open: context deadline exceeded")
	assert.GreaterOrEqual(t, time.Since(start), 350*time.Millisecond, "timeout_sec is not a limit")

	// A publisher whose tracks never become known: the same, and it is
	// re-parked, not closed.
	pc, p := rtmpPublisher(t)
	require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
	ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
	_, err = OpenInput(ctx, Input{URL: publishURL, Timeout: 50 * time.Millisecond}, pubEnv(reg, nil))
	cancel()
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), pubName, "no stream name in an error")
	assert.False(t, isDone(p.Done()), "a failed open re-parks its publisher; it does not close it")

	// One reader per name.
	tags := fixtureTags(t, "h264_aac.flv")
	writeTags(t, pc, tags[:40], false)
	r := awaitOpen(t, openPublishAsync(t, pubEnv(reg, nil), 50*time.Millisecond))
	_, err = Open(context.Background(), publishURL, pubEnv(reg, nil))
	require.ErrorIs(t, err, publish.ErrAttached)
	assert.EqualError(t, err, "ingest: publish: attach: publish: the stream already has a reader")

	// Within Read: the publisher ends and none follows; Read waits past
	// timeout_sec until Close.
	_ = pc.Close()
	log := readAll(r)
	require.Eventually(t, func() bool { return isDone(p.Done()) }, 5*time.Second, 5*time.Millisecond)
	select {
	case <-log.done:
		t.Fatalf("Read gave up on its own: %v", log.err)
	case <-time.After(300 * time.Millisecond):
	}
	log.stop(t, r)
	assert.ErrorIs(t, log.err, errPublishClosed)
	_, err = r.Read()
	require.ErrorIs(t, err, errPublishClosed)
}

// Env.PublishRequired is the slot's rule (R-TP9): with it, a tokenless
// publisher is closed and never adopted, and an authorized one opens the
// reader; without it, the tokenless one is adopted.
func TestPublishRequired(t *testing.T) {
	t.Run("required", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		env := pubEnv(reg, nil)
		env.PublishRequired = true
		ch := openPublishAsync(t, env, 0)
		p0 := newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, nil)
		require.Eventually(t, func() bool { return reg.Offer(pubName, p0, publish.OfferInfo{}) == nil },
			5*time.Second, 5*time.Millisecond)
		require.Eventually(t, p0.isClosed, 5*time.Second, 5*time.Millisecond, "the tokenless publisher is closed")
		select {
		case o := <-ch:
			t.Fatalf("opened on a tokenless publisher: %v", o.err)
		case <-time.After(200 * time.Millisecond):
		}
		p1 := newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, nil)
		offer(t, reg, p1)
		r := awaitOpen(t, ch)
		assert.EqualValues(t, 1, r.Stats()["publishers"], "only the authorized one was taken")
		assert.False(t, p1.isClosed())
	})
	t.Run("not required", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		ch := openPublishAsync(t, pubEnv(reg, nil), 0)
		p0 := newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, nil)
		require.NoError(t, reg.Offer(pubName, p0, publish.OfferInfo{}))
		r := awaitOpen(t, ch)
		assert.EqualValues(t, 1, r.Stats()["publishers"])
		assert.False(t, p0.isClosed(), "adopted, not closed")
	})
}

func TestPublishRTMP(t *testing.T) {
	for _, name := range []string{"h264_aac.flv", "h265_aac.flv"} {
		t.Run(name, func(t *testing.T) {
			reg := publish.NewRegistry(nil)
			t.Cleanup(reg.Close)
			at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC) // Env.Now: never an arrival
			ch := openPublishAsync(t, pubEnv(reg, func() time.Time { return at }), 0)
			begin := time.Now()
			tags := fixtureTags(t, name)
			want := sourceFrames(t, tags)
			pc, p := rtmpPublisher(t)
			require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
			writeTags(t, pc, tags, true)

			r := awaitOpen(t, ch)
			assert.Equal(t, Spec{Live: true, Passive: true}, r.Spec())
			assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
			log := readAll(r)
			log.waitCount(t, len(want))
			log.stop(t, r)
			assert.Equal(t, want, mediaFrames(log.frames))
			assert.Empty(t, log.breaks)
			// Each frame carries the pump's stamp of the unit that completed it.
			for _, f := range log.frames {
				require.NotEqual(t, at, f.Arrival)
				require.False(t, f.Arrival.Before(begin), "an arrival before the publish")
				require.False(t, f.Arrival.After(time.Now()))
			}
			st := r.Stats()
			assert.EqualValues(t, len(want), st["frames"])
			assert.EqualValues(t, 1, st["publishers"])
			assert.Zero(t, st["bad_tags"])
		})
	}
}

func TestPublishTS(t *testing.T) {
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC) // Env.Now: never an arrival
	ch := openPublishAsync(t, pubEnv(reg, func() time.Time { return at }), 0)
	want := tsReaderFrames(t, "h264_aac.ts")
	// The units' arrivals: 1 ms apart from base, as the pump stamped them.
	base := at.Add(time.Hour)
	var n atomic.Int64
	stamp := func() time.Time { return base.Add(time.Duration(n.Add(1)) * time.Millisecond) }
	p := newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, stamp)
	require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))

	r := awaitOpen(t, ch)
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
	log := readAll(r)
	log.waitCount(t, len(want))
	log.stop(t, r)
	assert.Equal(t, want, mediaFrames(log.frames))
	assert.Empty(t, log.breaks)
	last := base
	for _, f := range log.frames {
		require.True(t, f.Arrival.After(base), "a unit's arrival, not Env.Now")
		require.False(t, f.Arrival.Before(last), "arrivals do not go back")
		require.Zero(t, f.Arrival.Sub(base)%time.Millisecond)
		last = f.Arrival
	}
	assert.True(t, last.After(base.Add(100*time.Millisecond)), "later frames carry later units' arrivals")
	assert.True(t, p.isClosed(), "a publisher that ended is closed")
}

func TestPublishStatsGaps(t *testing.T) {
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)
	ch := openPublishAsync(t, pubEnv(reg, nil), 0)
	p := newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, nil)
	p.gaps = 3
	require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
	r := awaitOpen(t, ch)
	st := r.Stats()
	assert.EqualValues(t, 3, st["seq_gaps"], "the current publisher's")
	assert.EqualValues(t, 1, st["publishers"])
	assert.Contains(t, st, "cc_errors", "the demuxer's counters")
	assert.NotContains(t, st, statPIDsAbsent)

	log := readAll(r)
	log.waitCount(t, len(tsReaderFrames(t, "h264_aac.ts")))
	require.Eventually(t, p.isClosed, 5*time.Second, 5*time.Millisecond, "the ended publisher is retired")
	st = r.Stats()
	assert.EqualValues(t, 3, st["seq_gaps"], "a retired publisher's")
	log.stop(t, r)
}

// Publisher 1 (RTMP) ends; publisher 2 (SRT, video only) follows: one
// ErrDiscontinuity between their frames, and Kinds as the second's.
func TestPublishSequence(t *testing.T) {
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)
	ch := openPublishAsync(t, pubEnv(reg, nil), 0)
	tags := fixtureTags(t, "h264_aac.flv")
	want1 := sourceFrames(t, tags)
	want2 := tsReaderFrames(t, "h264_640.ts")
	pc, p1 := rtmpPublisher(t)
	require.NoError(t, reg.Offer(pubName, p1, publish.OfferInfo{Authorized: true}))
	writeTags(t, pc, tags, true)
	r := awaitOpen(t, ch)
	log := readAll(r)
	log.waitCount(t, len(want1))

	p2 := newFakeTS(t, fixtureBytes(t, "h264_640.ts"), 0, nil)
	offer(t, reg, p2)
	log.waitCount(t, len(want1)+len(want2))
	log.stop(t, r)
	assert.Equal(t, []int{len(want1)}, log.breaks)
	got := mediaFrames(log.frames)
	assert.Equal(t, want1, got[:len(want1)])
	assert.Equal(t, want2, got[len(want1):])
	assert.Equal(t, []media.Kind{media.KindVideo}, r.Kinds())
	assert.EqualValues(t, 2, r.Stats()["publishers"])
}

// fakeClock is a settable clock for the registry and the fakes.
type fakeClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// A sending publisher is not replaced (ErrBusy); one silent for more than
// TakeoverIdle is, and the reader goes on with the newcomer after one
// ErrDiscontinuity.
func TestPublishTakeover(t *testing.T) {
	clk := &fakeClock{at: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)}
	reg := publish.NewRegistry(clk.Now)
	t.Cleanup(reg.Close)
	ch := openPublishAsync(t, pubEnv(reg, nil), 0)
	data := fixtureBytes(t, "h264_aac.ts")
	hold := len(data) / 2 / (7 * 188) * (7 * 188) // half the fixture in whole units, then silent
	p1 := newFakeTS(t, data, hold, clk.Now)
	require.NoError(t, reg.Offer(pubName, p1, publish.OfferInfo{Authorized: true}))
	r := awaitOpen(t, ch)
	log := readAll(r)
	log.waitCount(t, 20)
	// p1 has handed out (and stamped) all it holds: no later stamp makes it
	// look live once the clock moves.
	require.Eventually(t, func() bool { return p1.fed.Load() == int64(hold) }, 10*time.Second, 2*time.Millisecond)

	p2 := newFakeTS(t, fixtureBytes(t, "h264_640.ts"), 0, clk.Now)
	clk.Add(publish.TakeoverIdle / 2)
	require.ErrorIs(t, reg.Offer(pubName, p2, publish.OfferInfo{Authorized: true}), publish.ErrBusy)
	assert.False(t, p1.isClosed())
	clk.Add(publish.TakeoverIdle)
	require.NoError(t, reg.Offer(pubName, p2, publish.OfferInfo{Authorized: true}))
	assert.True(t, p1.isClosed(), "the silent publisher is closed")

	want2 := tsReaderFrames(t, "h264_640.ts")
	require.Eventually(t, func() bool {
		log.mu.Lock()
		defer log.mu.Unlock()
		return len(log.breaks) == 1 && len(log.frames)-log.breaks[0] >= len(want2)
	}, 10*time.Second, 5*time.Millisecond)
	log.stop(t, r)
	got := mediaFrames(log.frames[log.breaks[0]:])
	assert.Equal(t, want2, got)
	assert.Equal(t, []media.Kind{media.KindVideo}, r.Kinds())
}

// Publishers the reader cannot use are closed, and the reader waits for the
// next: an RTSP one without an SDP, and an unknown protocol.
func TestPublishUnusable(t *testing.T) {
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)
	ch := openPublishAsync(t, pubEnv(reg, nil), 0)
	for _, proto := range []string{"rtsp", "other"} {
		p := &protoTS{fakeTS: newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, nil), proto: proto}
		offer(t, reg, p)
		require.Eventually(t, p.isClosed, 5*time.Second, 5*time.Millisecond, proto)
	}
	p := newFakeTS(t, fixtureBytes(t, "h264_aac.ts"), 0, nil)
	offer(t, reg, p)
	r := awaitOpen(t, ch)
	assert.EqualValues(t, 3, r.Stats()["publishers"])
}

// protoTS is a fakeTS that names another protocol.
type protoTS struct {
	*fakeTS
	proto string
}

func (p *protoTS) Protocol() string { return p.proto }

// --- hand-over ---

// Reader A closes while its Read waits for media; reader B attaches. RTMP:
// B gets the same publisher's next frames with their codec configuration
// replayed. SRT: B gets one ErrDiscontinuity, then frames of the live
// stream.
func TestPublishReaderHandOver(t *testing.T) {
	t.Run("rtmp", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		tags := fixtureTags(t, "h264_aac.flv")
		cfg, rest := configTags(t, tags)
		k := keyAfter(t, rest, len(rest)/2)
		part1 := append(slices.Clone(cfg), rest[:k]...)
		part2 := rest[k:]

		pc, p := rtmpPublisher(t)
		require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
		chA := openPublishAsync(t, pubEnv(reg, nil), 0)
		writeTags(t, pc, part1, false)
		a := awaitOpen(t, chA)
		logA := readAll(a)
		logA.waitCount(t, len(sourceFrames(t, part1))-heldAtEnd(t, part1))
		logA.stop(t, a) // its Read waits for media

		// The replay comes with the first unit B reads: the configuration in
		// force before it.
		chB := openPublishAsync(t, pubEnv(reg, nil), 0)
		want := sourceFrames(t, append(slices.Clone(cfg), part2...))
		writeTags(t, pc, part2, true)
		b := awaitOpen(t, chB)
		assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, b.Kinds(), "known from the replay")
		logB := readAll(b)
		logB.waitCount(t, len(want))
		logB.stop(t, b)
		got := mediaFrames(logB.frames)
		assert.Equal(t, want, got)
		assert.Empty(t, logB.breaks, "RTMP loses nothing")
		assert.EqualValues(t, 1, b.Stats()["publishers"])
	})

	t.Run("srt", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		caller, server := srtPair(t)
		p := publish.NewTS(server, nil)
		t.Cleanup(func() { _ = p.Close() })
		require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
		paceTS(t, caller, fixtureBytes(t, "h264_aac.ts"), 8*time.Millisecond)

		a := awaitOpen(t, openPublishAsync(t, pubEnv(reg, nil), 0))
		logA := readAll(a)
		logA.waitCount(t, 20)
		logA.stop(t, a)

		b := awaitOpen(t, openPublishAsync(t, pubEnv(reg, nil), 0))
		_, err := b.Read()
		require.ErrorIs(t, err, ErrDiscontinuity, "one discontinuity first")
		logB := readAll(b)
		logB.waitCount(t, 40)
		logB.stop(t, b)
		assert.Empty(t, logB.breaks)
		last := map[int]int64{}
		for _, f := range logB.frames {
			if d, ok := last[f.Track]; ok {
				assert.GreaterOrEqual(t, f.DTS, d, "track %d", f.Track)
			}
			last[f.Track] = f.DTS
		}
	})
}

// srtPair connects a gosrt caller to an accepted listener conn on
// 127.0.0.1.
func srtPair(t *testing.T) (caller, server srt.Conn) {
	t.Helper()
	cfg := srt.DefaultConfig()
	ln, err := srt.Listen("srt", "127.0.0.1:0", cfg)
	require.NoError(t, err)
	t.Cleanup(ln.Close)
	ch := make(chan srt.Conn, 1)
	go func() {
		defer close(ch)
		req, err := ln.Accept2()
		if err != nil {
			return
		}
		if c, err := req.Accept(); err == nil {
			ch <- c
		}
	}()
	caller, err = srt.Dial("srt", ln.Addr().String(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = caller.Close() })
	select {
	case server = <-ch:
		require.NotNil(t, server)
	case <-time.After(5 * time.Second):
		t.Fatal("no connection accepted")
	}
	t.Cleanup(func() { _ = server.Close() })
	return caller, server
}

// paceTS writes data to c, 7 packets every d, until it is written or the
// test ends.
func paceTS(t *testing.T, c srt.Conn, data []byte, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		tk := time.NewTicker(d)
		defer tk.Stop()
		for off := 0; off < len(data); off += 7 * 188 {
			select {
			case <-done:
				return
			case <-tk.C:
			}
			if _, err := c.Write(data[off:min(off+7*188, len(data))]); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { close(done); <-ended })
}

// --- RTP ---

// scriptRecord is a record session that yields a script of packets, then
// io.EOF.
type scriptRecord struct {
	desc   rtsp.Description
	q      chan rtsp.Packet
	end    chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newScriptRecord(desc rtsp.Description, pkts []rtsp.Packet) *scriptRecord {
	s := &scriptRecord{desc: desc, q: make(chan rtsp.Packet, len(pkts)), end: make(chan struct{}), closed: make(chan struct{})}
	for _, p := range pkts {
		s.q <- p
	}
	close(s.end)
	return s
}

func (s *scriptRecord) ReadPacket(ctx context.Context) (rtsp.Packet, error) {
	select {
	case p := <-s.q:
		return p, nil
	default:
	}
	select {
	case <-s.end:
		return rtsp.Packet{}, io.EOF
	case <-ctx.Done():
		return rtsp.Packet{}, ctx.Err()
	case <-s.closed:
		return rtsp.Packet{}, errors.New("closed")
	}
}

func (s *scriptRecord) DiscardQueued() int { return 0 }

func (s *scriptRecord) Close() { s.once.Do(func() { close(s.closed) }) }

func (s *scriptRecord) Announced() rtsp.Description { return s.desc }

// fixtureRTP is the RTP of the fixture's first n video AUs and the audio
// of the same span, in time order, with a sender report per track first,
// the SDP that describes it, and arrivals 1 ms apart from base.
func fixtureRTP(t *testing.T, n int, base time.Time) (rtsp.Description, []rtsp.Packet) {
	t.Helper()
	src := rtspFixture(t)
	desc := rtsp.Description{Media: []rtsp.Media{
		{Index: 0, Codec: rtsp.CodecH264, Payload: 96, ClockRate: 90000, ParamSets: src[0].ParamSets},
		{Index: 1, Codec: rtsp.CodecAAC, Payload: 97, ClockRate: src[1].ClockRate, AAC: src[1].AAC},
	}}
	const vssrc, assrc = 0x1111, 0x2222
	arrival := base
	var out []rtsp.Packet
	add := func(track int, p *rtp.Packet, rtcp []byte) {
		arrival = arrival.Add(time.Millisecond)
		out = append(out, rtsp.Packet{Track: track, RTP: p, RTCP: rtcp, Arrival: arrival})
	}
	add(0, nil, rtsp.BuildSenderReport(vssrc, base, 0, 0, 0))
	add(1, nil, rtsp.BuildSenderReport(assrc, base, 0, 0, 0))
	pk := rtsp.NewH264Packetizer(1200)
	var vseq, aseq uint16
	ai := 0
	for vi := 0; vi < n; vi++ {
		au := src[0].AUs[vi]
		vt := int64(au.TS) * int64(src[1].ClockRate) / 90000
		for ai < len(src[1].AUs) && int64(src[1].AUs[ai].TS) <= vt {
			for _, p := range rtsp.PacketizeAAC(src[1].AUs[ai].Frames, src[1].AUs[ai].TS, 1024, 1200, *src[1].AAC) {
				p.SequenceNumber, p.SSRC, p.PayloadType = aseq, assrc, 97
				aseq++
				add(1, p, nil)
			}
			ai++
		}
		pls := pk.Packetize(au.NALUs)
		for j, pl := range pls {
			add(0, &rtp.Packet{Header: rtp.Header{
				Version: 2, PayloadType: 96, SequenceNumber: vseq, Timestamp: au.TS, SSRC: vssrc, Marker: j == len(pls)-1,
			}, Payload: pl}, nil)
			vseq++
		}
	}
	return desc, out
}

// rtpSourceFrames feeds pkts through an rtpSource as an RTSP pull does.
func rtpSourceFrames(t *testing.T, desc rtsp.Description, pkts []rtsp.Packet) (frames []Frame, breaks []int) {
	t.Helper()
	i := 0
	next := func(context.Context) (rtsp.Packet, error) {
		if i == len(pkts) {
			return rtsp.Packet{}, io.EOF
		}
		i++
		return pkts[i-1], nil
	}
	s := newRTPSource(desc, next, nil)
	require.NoError(t, s.setup(nil, &media.ConfigCache{}))
	require.NoError(t, s.awaitSync(context.Background(), time.Now().Add(time.Minute)))
	for {
		if e, ok := s.pop(); ok {
			if e.disc {
				breaks = append(breaks, len(frames))
			} else {
				frames = append(frames, e.frame)
			}
			continue
		}
		if s.err != nil {
			return frames, breaks
		}
		s.step(context.Background())
	}
}

func TestPublishRTP(t *testing.T) {
	t.Run("script", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		desc, pkts := fixtureRTP(t, 60, time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC))
		want, wantBreaks := rtpSourceFrames(t, desc, pkts)
		require.NotEmpty(t, want)
		checkRTSPFrames(t, want)

		ch := openPublishAsync(t, pubEnv(reg, nil), 0)
		p := publish.NewRTP(newScriptRecord(desc, pkts))
		t.Cleanup(func() { _ = p.Close() })
		require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
		r := awaitOpen(t, ch)
		assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
		log := readAll(r)
		log.waitCount(t, len(want))
		require.Eventually(t, func() bool { return isDone(p.Done()) }, 5*time.Second, 5*time.Millisecond)
		log.stop(t, r)
		assert.Equal(t, want, log.frames, "frames as an RTSP pull's for the same RTP")
		assert.Equal(t, wantBreaks, log.breaks)
		st := r.Stats()
		assert.Zero(t, st["lost_packets"])
		assert.EqualValues(t, len(want), st["frames"])
		assert.Contains(t, st, "discarded", "the publisher's counter")
	})

	t.Run("hand-over", testPublishRTPHandOver)
}

// --- a real record session (pkg/rtsp's server) ---

// recordHandler offers every record session to the registry as a
// publisher of pubName and holds it until the publisher or the session
// ends.
type recordHandler struct{ reg *publish.Registry }

func (recordHandler) Describe(string) ([]rtsp.TrackDesc, bool)  { return nil, false }
func (recordHandler) Play(context.Context, *rtsp.ServerSession) {}

func (h recordHandler) Record(ctx context.Context, s *rtsp.ServerSession) {
	p := publish.NewRTP(s) //nolint:contextcheck // the pump lives until Close or the session's end, not ctx
	if h.reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}) != nil {
		_ = p.Close()
		return
	}
	select {
	case <-p.Done():
	case <-ctx.Done():
	}
}

// aacSDP is one AAC track at 48 kHz.
const aacSDP = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=x\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
	"m=audio 0 RTP/AVP 97\r\na=rtpmap:97 MPEG4-GENERIC/48000/2\r\n" +
	"a=fmtp:97 profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3; config=1190\r\n" +
	"a=control:streamid=0\r\n"

// recordClient is a raw RTSP client that records aacSDP over TCP.
type recordClient struct {
	t    *testing.T
	c    net.Conn
	br   *bufio.Reader
	base string
	cseq int
	sess string
	mu   sync.Mutex // serialises writes
	seq  uint16
}

func (c *recordClient) do(method, url, body string, kv ...string) *rtsp.Response {
	c.t.Helper()
	c.cseq++
	h := rtsp.Header{}
	h.Set("CSeq", strconv.Itoa(c.cseq))
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	if c.sess != "" {
		h.Set("Session", c.sess)
	}
	c.mu.Lock()
	err := (&rtsp.Request{Method: method, URL: url, Header: h, Body: []byte(body)}).Write(c.c)
	c.mu.Unlock()
	require.NoError(c.t, err)
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := rtsp.ReadResponse(c.br, rtsp.Limits{})
	require.NoError(c.t, err)
	return resp
}

// au sends one AAC AU whose 8-byte frame carries n.
func (c *recordClient) au(n uint32) error {
	frame := make([]byte, 8)
	frame[0] = 0x21
	binary.BigEndian.PutUint32(frame[4:], n)
	f := rtsp.AACFormat{Config: []byte{0x11, 0x90}, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3}
	var buf bytes.Buffer
	for _, p := range rtsp.PacketizeAAC([][]byte{frame}, n*1024, 1024, 1200, f) {
		p.SequenceNumber, p.SSRC, p.PayloadType = c.seq, 0x3333, 97
		c.seq++
		b, err := p.Marshal()
		if err != nil {
			return err
		}
		hdr := []byte{'$', 0, 0, 0}
		binary.BigEndian.PutUint16(hdr[2:], uint16(len(b)))
		buf.Write(hdr)
		buf.Write(b)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.c.Write(buf.Bytes())
	return err
}

func startRecord(t *testing.T, reg *publish.Registry) *recordClient {
	t.Helper()
	srv := rtsp.NewServer(recordHandler{reg: reg}, rtsp.ServerConfig{})
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	conn, err := new(net.Dialer).DialContext(context.Background(), "tcp", ln.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	c := &recordClient{t: t, c: conn, br: bufio.NewReader(conn), base: "rtsp://" + ln.Addr().String() + "/live/" + pubName}
	require.Equal(t, 200, c.do("ANNOUNCE", c.base, aacSDP, "Content-Type", "application/sdp").StatusCode)
	resp := c.do("SETUP", c.base+"/streamid=0", "", "Transport", "RTP/AVP/TCP;unicast;interleaved=0-1;mode=record")
	require.Equal(t, 200, resp.StatusCode)
	s, err := rtsp.ParseSession(resp.Header.Get("Session"))
	require.NoError(t, err)
	c.sess = s.ID
	require.Equal(t, 200, c.do("RECORD", c.base, "", "Range", "npt=0.000-").StatusCode)
	return c
}

// counter is the number an AU of recordClient.au carries.
func counter(t *testing.T, f Frame) uint32 {
	t.Helper()
	require.Len(t, f.Data, 1)
	require.Len(t, f.Data[0], 8)
	return binary.BigEndian.Uint32(f.Data[0][4:])
}

// A hand-over over a real record session drains its queue: after the
// ErrDiscontinuity, nothing sent before the hand-over comes out.
func testPublishRTPHandOver(t *testing.T) {
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)
	c := startRecord(t, reg)

	a := awaitOpen(t, openPublishAsync(t, pubEnv(reg, nil), 0))
	assert.Equal(t, []media.Kind{media.KindAudio}, a.Kinds())
	logA := readAll(a)
	for n := range uint32(10) {
		require.NoError(t, c.au(n))
	}
	logA.waitCount(t, 5)
	logA.stop(t, a) // its Read waits for media

	// Sent while the publisher is parked; the GET_PARAMETER's answer proves
	// the server queued them.
	for n := uint32(100); n < 200; n++ {
		require.NoError(t, c.au(n))
	}
	require.Equal(t, 200, c.do("GET_PARAMETER", c.base, "").StatusCode)

	b := awaitOpen(t, openPublishAsync(t, pubEnv(reg, nil), 0))
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		tk := time.NewTicker(5 * time.Millisecond)
		defer tk.Stop()
		for n := uint32(1000); ; n++ {
			select {
			case <-done:
				return
			case <-tk.C:
			}
			if c.au(n) != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { close(done); <-ended })

	_, err := b.Read()
	require.ErrorIs(t, err, ErrDiscontinuity)
	logB := readAll(b)
	logB.waitCount(t, 20)
	logB.stop(t, b)
	assert.Empty(t, logB.breaks)
	for _, f := range logB.frames {
		assert.GreaterOrEqual(t, counter(t, f), uint32(1000), "a packet sent before the hand-over")
	}
	assert.EqualValues(t, 1, b.Stats()["publishers"])
}

// TestRTSPPullUnchanged: an RTSP pull reads through its rtpSource, and the
// same packets fed to an rtpSource of their own make the same frames; its
// Stats keep every key they had.
func TestRTSPPullUnchanged(t *testing.T) {
	for _, row := range []struct {
		name string
		path string
	}{{"tcp", "/stream"}, {"udp", "/stream?transport=udp"}} {
		t.Run(row.name, func(t *testing.T) {
			setRTSPSyncWait(t, 0) // Open reads nothing: every packet is recorded below
			s := newRTSPServer(t, rtsptest.ServerOptions{SendRTPInfo: true, SRAfter: 100 * time.Millisecond, Seed: 3})
			r := rtspOpenT(t, s.URL(row.path))
			pull := r.(*rtspPull)
			require.Empty(t, pull.src.pending)
			var pkts []rtsp.Packet
			orig := pull.src.next
			pull.src.next = func(ctx context.Context) (rtsp.Packet, error) {
				p, err := orig(ctx)
				if err == nil {
					pkts = append(pkts, p)
				}
				return p, err
			}
			got := readRTSP(t, r, 40)
			require.NoError(t, got.err)
			checkRTSPFrames(t, got.frames)

			// The packets, replayed through a fresh source with the same RTP-Info.
			i := 0
			ref := newRTPSource(pull.cl.Description(), func(context.Context) (rtsp.Packet, error) {
				if i == len(pkts) {
					return rtsp.Packet{}, io.EOF
				}
				i++
				return pkts[i-1], nil
			}, nil)
			require.NoError(t, ref.setup(pull.cl.RTPInfo(), &media.ConfigCache{}))
			var frames []Frame
			var breaks []int
			for len(frames) < len(got.frames) && ref.err == nil {
				if e, ok := ref.pop(); ok {
					if e.disc {
						breaks = append(breaks, len(frames))
					} else {
						frames = append(frames, e.frame)
					}
					continue
				}
				ref.step(context.Background())
			}
			assert.Equal(t, got.frames, frames)
			if got.breaks == nil {
				assert.Empty(t, breaks)
			} else {
				assert.Equal(t, got.breaks, breaks)
			}

			st := r.Stats()
			for _, k := range []string{
				"lost_packets", "duplicate_packets", "resets", "reordered_packets", "dropped_packets",
				"skipped_packets", "restart_dropped_aus", "foreign_sr", "fallback_tcp", "reauth", "resyncs",
				"unknown_channels", "server_requests", "oversize_aus", "skipped_tracks",
			} {
				assert.Contains(t, st, k)
			}
			for k := range pull.src.frames.stats() {
				assert.Contains(t, st, k)
			}
			assert.NotContains(t, st, "srtp_auth_failures", "no SRTP media")
		})
	}
}

// A URL whose rest after the scheme net/url reads with no authority is
// shown as its scheme and the mask, wherever it is shown: the parse error,
// Redact and an Input's formatting (final wave I3).
func TestNoAuthorityNoSecret(t *testing.T) {
	for _, u := range []string{
		"rtsp:/user:s3cr3t@h/x?y=://",
		"RTSP:/user:s3cr3t@h/x?y=://",
		"rtmp:/h/app/s3cr3t?y=://",
		"srt:h?passphrase=s3cr3t&y=://",
		"http:/u:s3cr3t@h/x.m3u8?a=http://b",
		// Residual round, N1: an empty authority, a query alone, white
		// space before the URL, and a nested one-slash URL in a value.
		"rtsp:///user:s3cr3t@h/x",
		"http:///u:s3cr3t@h/x.m3u8",
		"rtsp://@/u:s3cr3t@h/x",
		"srt:?mode=caller&passphrase=s3cr3t",
		" rtsp:/user:s3cr3t@h/x",
		" rtsp:/user:s3cr3t@h/x?y=://",
		"rtsp://@/u:s3cr3t@h/x?mode=bogus",
		"srt://:1?mode=bogus&u=rtsp:/u:s3cr3t@h",
	} {
		_, err := Parse(u)
		require.Error(t, err, u)
		assert.NotContains(t, err.Error(), "s3cr3t", u)
		assert.NotContains(t, Redact(u), "s3cr3t", u)
		in := Input{URL: u}
		for _, s := range []string{in.String(), fmt.Sprintf("%v", in), fmt.Sprintf("%+v", in), fmt.Sprintf("%#v", in)} {
			assert.NotContains(t, s, "s3cr3t", u)
		}
	}
}

// An SRT URL with a '#' is refused: a stream ID's "#!::" written as it is
// starts the fragment, and the URL would not do what it says. The error
// shows the key hidden (final wave M1).
func TestSRTFragmentRefused(t *testing.T) {
	for _, u := range []string{
		"srt://h:1?streamid=#!::r=cams/s3cr3tkey,m=publish",
		"srt://h:1?mode=caller#!::m=publish,r=cams/s3cr3tkey",
		"srt://:9000?mode=listener#x",
	} {
		_, err := Parse(u)
		require.Error(t, err, u)
		assert.Contains(t, err.Error(), "write it as %23", u)
		assert.NotContains(t, err.Error(), "cr3tkey", u)
		assert.NotContains(t, Redact(u), "cr3tkey", u)
	}
	_, err := Parse("srt://h:1?streamid=%23!::r=cams/key,m=publish")
	require.NoError(t, err, "the escaped form is the stream ID")
}

// ListenApp is an RTMP listen input's publish path without its stream key,
// as the shared listener routes it; every other input has none (final wave
// I1).
func TestListenApp(t *testing.T) {
	for _, row := range []struct{ url, app string }{
		{"rtmp://0.0.0.0:1935/cams/key?mode=listen", "cams"},
		{"rtmp://:1935//cams/hd/key/?mode=listener", "cams/hd"},
		{"rtmps://0.0.0.0:443/cams/key?mode=listen", "cams"},
		{"RTMP://0.0.0.0:1935/Cams/key?mode=listen", "Cams"},
		{"rtmp://0.0.0.0:1935/cams/key?mode=listen&token=x", "cams"}, // refused by Parse
	} {
		app, ok := ListenApp(row.url)
		assert.True(t, ok, row.url)
		assert.Equal(t, row.app, app, row.url)
	}
	for _, u := range []string{
		"rtmp://h/cams/key", "rtmps://h/cams/key", "srt://:9000?mode=listener", "udp://:5000", "publish://",
		"rtmp+insecure://0.0.0.0:1935/cams/key?mode=listen", "movies://cams/key", "", "rtmp:/cams/key?mode=listen",
	} {
		_, ok := ListenApp(u)
		assert.False(t, ok, u)
	}
}

// TestPublishSRTLoss: a publish:// input measures loss while its publisher
// came over SRT, and not while it came over RTMP or there is none.
func TestPublishSRTLoss(t *testing.T) {
	t.Run("srt", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		caller, server := srtPair(t)
		p := publish.NewTS(server, nil)
		t.Cleanup(func() { _ = p.Close() })
		require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
		paceTS(t, caller, fixtureBytes(t, "h264_aac.ts"), 4*time.Millisecond)
		r := awaitOpen(t, openPublishAsync(t, pubEnv(reg, nil), 0))
		log := readAll(r)
		log.waitCount(t, 10)
		lost, received, ok := lossOf(t, r)
		assert.True(t, ok)
		assert.Positive(t, received)
		assert.Zero(t, lost)
		log.stop(t, r)
		_, _, _ = lossOf(t, r) // after Close: no panic
	})
	t.Run("rtmp", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		pc, p := rtmpPublisher(t)
		require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
		ch := openPublishAsync(t, pubEnv(reg, nil), 0)
		writeTags(t, pc, fixtureTags(t, "h264_aac.flv"), false)
		r := awaitOpen(t, ch)
		_, _, ok := lossOf(t, r)
		assert.False(t, ok, "RTMP does not measure loss")
		require.NoError(t, r.Close())
	})
	t.Run("none", func(t *testing.T) {
		_, _, ok := (&publishReader{}).Loss()
		assert.False(t, ok, "no publisher")
	})
}
