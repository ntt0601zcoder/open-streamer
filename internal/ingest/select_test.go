package ingest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// PIDs of mpts_2prog.ts (testdata/fixtures/README.md): program 101's PMT and
// video. Its elementary streams are on 256 to 259.
const (
	mptsPMT101   = 4096
	mptsVideo101 = 256
	mptsFirstES  = 256
	mptsLastES   = 259
)

// selMedia is the payloads of frames, per kind, in the order read. A payload
// is a frame's units.
type selMedia struct{ video, audio [][][]byte }

func (m *selMedia) add(f media.Frame) {
	if f.Config.Codec.Kind() == media.KindVideo {
		m.video = append(m.video, f.Data)
		return
	}
	m.audio = append(m.audio, f.Data)
}

func (m selMedia) total() int { return len(m.video) + len(m.audio) }

// times returns m read n times in a row.
func (m selMedia) times(n int) selMedia {
	var out selMedia
	for range n {
		out.video = append(out.video, m.video...)
		out.audio = append(out.audio, m.audio...)
	}
	return out
}

// selDemux returns the frames of a single-program TS, demuxed to its end.
func selDemux(t *testing.T, data []byte) selMedia {
	t.Helper()
	d, err := ts.NewDemuxerWithOptions(bytes.NewReader(data), ts.DemuxOptions{Remap: true})
	require.NoError(t, err)
	var m selMedia
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		m.add(f)
	}
	require.NotEmpty(t, m.video)
	require.NotEmpty(t, m.audio)
	return m
}

// selWant returns the frames of the fixture that made program n of
// mpts_2prog.ts, demuxed alone.
func selWant(t *testing.T, program int) selMedia {
	t.Helper()
	name := map[int]string{101: "h264_aac.ts", 202: "h264_640_tone.ts"}[program]
	require.NotEmpty(t, name, "program %d", program)
	return selDemux(t, fixtureFile(t, name))
}

// requireSelMedia requires got to be want: the count per kind and each
// frame's payload, in order. Timestamps are not compared: a selection of one
// stream starts its timeline at that stream's first PTS.
func requireSelMedia(t *testing.T, want, got selMedia) {
	t.Helper()
	for _, k := range []struct {
		name string
		w, g [][][]byte
	}{{"video", want.video, got.video}, {"audio", want.audio, got.audio}} {
		require.Equal(t, len(k.w), len(k.g), "%s frames", k.name)
		for i := range k.w {
			require.True(t, slices.EqualFunc(k.w[i], k.g[i], bytes.Equal), "%s frame %d: payload", k.name, i)
		}
	}
}

// selRead is what selDrain read.
type selRead struct {
	media  selMedia
	breaks int
	err    error // what ended the reading; nil at the limit
	n      atomic.Int64
	done   chan struct{}
}

// selDrain reads r in the background until an error, or until limit frames
// when limit is positive.
func selDrain(r ingest.Reader, limit int) *selRead {
	s := &selRead{done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for limit <= 0 || s.media.total() < limit {
			f, err := r.Read()
			switch {
			case errors.Is(err, ingest.ErrDiscontinuity):
				s.breaks++
			case err != nil:
				s.err = err
				return
			default:
				s.media.add(f.Frame)
				s.n.Add(1)
			}
		}
	}()
	return s
}

// wait waits for the reading to end; the fields are then safe to read.
func (s *selRead) wait(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(30 * time.Second):
		t.Fatalf("the reader neither ended nor reached its limit: %d frames read", s.n.Load())
	}
}

// selReadOne returns the error of one more Read, which must not block.
func selReadOne(t *testing.T, r ingest.Reader) error {
	t.Helper()
	ch := make(chan error, 1)
	go func() {
		_, err := r.Read()
		ch <- err
	}()
	select {
	case err := <-ch:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("Read blocks")
		return nil
	}
}

// selTail is what a live sender appends to the fixture so that a reader that
// never sees the end of its input still returns every frame: a PAT that lists
// only a program 303, and its PMT. Without a program selected the demuxer
// switches to 303, whose PMT differs, and a PMT change flushes what is
// pending; with one selected the PAT no longer lists it, and the demuxer
// flushes and then fails with a *mpegts.ProgramError. The tables are written
// three times: one PAT may repeat the continuity counter of the fixture's
// last and be taken for a duplicate.
func selTail(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := mpegts.NewWriter(&buf)
	require.NoError(t, w.SetProgram(mpegts.PMT{
		Program: 303, PID: 0x30, PCRPID: 0x200, Streams: []mpegts.Stream{{PID: 0x200, Type: 0x1B}},
	}))
	for range 3 {
		require.NoError(t, w.WriteTables())
	}
	return buf.Bytes()
}

// selTransport is one MPEG-TS input and a peer that feeds it.
type selTransport struct {
	name string
	// ends says that the reader meets the end of the input, which flushes
	// the demuxer: it returns every frame and then an error. The others are
	// live: they are sent the fixture and selTail, and read up to a count.
	ends   bool
	passes int // how many times the reader reads the input
	// open starts the peer on data and opens the input in.URL is set from;
	// the open has 5 s. The peer ends with the test.
	open func(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error)
}

// stream returns what the transport's peer sends for data.
func (tr selTransport) stream(t *testing.T, data []byte) []byte {
	t.Helper()
	if tr.ends || tr.passes > 1 {
		return data
	}
	return append(bytes.Clone(data), selTail(t)...)
}

// selTransports returns the seven MPEG-TS inputs.
func selTransports() []selTransport {
	return []selTransport{
		{name: "file", ends: true, passes: 1, open: selOpenFile("")},
		{name: "file loop", passes: 2, open: selOpenFile("?loop=1")},
		{name: "udp", passes: 1, open: selOpenUDP},
		{name: "srt caller", passes: 1, open: selOpenSRTCaller},
		{name: "srt listener", passes: 1, open: func(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
			return selOpenSRTListener(t, [][]byte{data}, in)
		}},
		{name: "http-ts", ends: true, passes: 1, open: selOpenHTTP},
		{name: "hls", ends: true, passes: 1, open: func(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
			return selOpenHLS(t, data, in)
		}},
	}
}

// selOpen opens in within 5 s.
func selOpen(t *testing.T, in ingest.Input) (ingest.Reader, error) {
	t.Helper()
	return selOpenWith(t, in, ingest.OpenInput)
}

// selOpenWith opens in with open within 5 s: ingest.OpenInput, or ingest.OpenDev for a local file.
func selOpenWith(t *testing.T, in ingest.Input,
	open func(context.Context, ingest.Input, ingest.Env) (ingest.Reader, error),
) (ingest.Reader, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := open(ctx, in, ingest.Env{})
	if err == nil {
		t.Cleanup(func() { _ = r.Close() })
	}
	return r, err
}

func selOpenFile(query string) func(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
	return func(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "in.ts")
		require.NoError(t, os.WriteFile(path, data, 0o600))
		in.URL = "file://" + filepath.ToSlash(path) + query
		return selOpenWith(t, in, ingest.OpenDev)
	}
}

// selFreeUDPPort returns a UDP port of 127.0.0.1 that was free a moment ago.
func selFreeUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := new(net.ListenConfig).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer pc.Close()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

// selDatagram is the bytes of one datagram, and of one SRT message: seven TS
// packets.
const selDatagram = 7 * mpegts.PacketSize

// selPreamble returns the packets of the fixture before the first of an
// elementary stream: its tables.
func selPreamble(t *testing.T, data []byte) []byte {
	t.Helper()
	for off := 0; off+mpegts.PacketSize <= len(data); off += mpegts.PacketSize {
		pid := int(data[off+1]&0x1F)<<8 | int(data[off+2])
		if pid >= mptsFirstES && pid <= mptsLastES {
			require.Positive(t, off)
			require.LessOrEqual(t, off, selDatagram, "the tables fit one datagram")
			return data[:off]
		}
	}
	t.Fatal("no elementary-stream packet")
	return nil
}

// selOpenUDP opens a UDP input and sends it data in 1316-byte datagrams.
// Nothing tells a sender that the socket is bound, and a datagram sent before
// that is lost, so the sender repeats the tables until the open, which waits
// for them, returns; a repeated table is a duplicate packet and changes
// nothing. Then it sends data from the start, never more than 32 datagrams
// ahead of what the reader has counted, so that the socket buffer cannot
// overflow whatever the machine's load.
func selOpenUDP(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
	t.Helper()
	port := selFreeUDPPort(t)
	conn, err := new(net.Dialer).DialContext(t.Context(), "udp", "127.0.0.1:"+strconv.Itoa(port))
	require.NoError(t, err)
	pre := selPreamble(t, data)
	opened := make(chan ingest.Reader, 1) // nil: the open failed
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		var r ingest.Reader
		for r == nil {
			_, _ = conn.Write(pre) // refused until the input is bound
			select {
			case r = <-opened:
				if r == nil {
					return
				}
			case <-tick.C:
			case <-stop:
				return
			}
		}
		base := r.Stats()["datagrams"]
		for sent, off := uint64(0), 0; off < len(data); off += selDatagram {
			if _, err := conn.Write(data[off:min(off+selDatagram, len(data))]); err != nil {
				return // the reader closed
			}
			sent++
			for r.Stats()["datagrams"]+32 < base+sent {
				select {
				case <-tick.C:
				case <-stop:
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
		_ = conn.Close()
	})
	in.URL = fmt.Sprintf("udp://127.0.0.1:%d", port)
	r, err := selOpen(t, in)
	opened <- r
	return r, err
}

// selWriteSRT writes data as 1316-byte messages, one a millisecond: gosrt
// drops what a sender queues faster than it sends. It reports whether it
// wrote all of it.
func selWriteSRT(conn srt.Conn, data []byte, stop <-chan struct{}) bool {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for off := 0; off < len(data); off += selDatagram {
		select {
		case <-tick.C:
		case <-stop:
			return false
		}
		if _, err := conn.Write(data[off:min(off+selDatagram, len(data))]); err != nil {
			return false
		}
	}
	return true
}

// selOpenSRTCaller opens an SRT caller input against a gosrt listener, which
// writes data to it and keeps the connection until the test ends.
func selOpenSRTCaller(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
	t.Helper()
	port := selFreeUDPPort(t)
	ln, err := srt.Listen("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
	require.NoError(t, err)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		req, err := ln.Accept2()
		if err != nil {
			return
		}
		conn, err := req.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		selWriteSRT(conn, data, stop)
		<-stop
	}()
	t.Cleanup(func() {
		close(stop)
		ln.Close()
		<-done
	})
	in.URL = fmt.Sprintf("srt://127.0.0.1:%d?mode=caller", port)
	return selOpen(t, in)
}

// selOpenSRTListener opens an SRT listener input and publishes each of
// streams to it over a connection of its own, one after the other. A
// publisher closes when it has written its stream; the last one keeps its
// connection until the test ends. A dial fails while the input is not
// listening yet, and while it still holds the publisher before: it is
// repeated.
func selOpenSRTListener(t *testing.T, streams [][]byte, in ingest.Input) (ingest.Reader, error) {
	t.Helper()
	port := selFreeUDPPort(t)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i, data := range streams {
			var conn srt.Conn
			for conn == nil {
				c, err := srt.Dial("srt", "127.0.0.1:"+strconv.Itoa(port), srt.DefaultConfig())
				if err == nil {
					conn = c
					break
				}
				select {
				case <-time.After(20 * time.Millisecond):
				case <-stop:
					return
				}
			}
			ok := selWriteSRT(conn, data, stop)
			if ok && i == len(streams)-1 {
				<-stop
			}
			_ = conn.Close()
			if !ok {
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	in.URL = fmt.Sprintf("srt://127.0.0.1:%d?mode=listener", port)
	return selOpen(t, in)
}

// selOpenHTTP opens an HTTP-TS input whose body is data, and then ends.
func selOpenHTTP(t *testing.T, data []byte, in ingest.Input) (ingest.Reader, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	in.URL = srv.URL + "/stream.ts"
	return selOpen(t, in)
}

// selCutAtPAT cuts data into n segments of about equal size that each start
// with a PAT, as an HLS packager's do.
func selCutAtPAT(t *testing.T, data []byte, n int) [][]byte {
	t.Helper()
	var pats []int // offsets of the packets that start a PAT
	for off := 0; off+mpegts.PacketSize <= len(data); off += mpegts.PacketSize {
		if data[off+1]&0x5F == 0x40 && data[off+2] == 0 {
			pats = append(pats, off)
		}
	}
	out := make([][]byte, 0, n)
	start := 0
	for k := 1; k < n; k++ {
		cut := -1
		for _, off := range pats {
			if off >= len(data)*k/n {
				cut = off
				break
			}
		}
		require.Greater(t, cut, start, "a PAT near segment %d's start", k)
		out = append(out, data[start:cut])
		start = cut
	}
	return append(out, data[start:])
}

// selOpenHLS opens an HLS input over data cut into 3 TS segments, with a
// discontinuity before the segments in disc, and EXT-X-ENDLIST.
func selOpenHLS(t *testing.T, data []byte, in ingest.Input, disc ...int) (ingest.Reader, error) {
	t.Helper()
	segs := selCutAtPAT(t, data, 3)
	uris := make([]string, len(segs))
	for i := range segs {
		uris[i] = fmt.Sprintf("%d.ts", i)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/index.m3u8", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(vodPlaylist(2, uris, disc...)) })
	mux.HandleFunc("/{n}", func(w http.ResponseWriter, r *http.Request) {
		var k int
		if _, err := fmt.Sscanf(r.PathValue("n"), "%d.ts", &k); err != nil || k >= len(segs) {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(segs[k])
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	in.URL = srv.URL + "/index.m3u8"
	return selOpen(t, in)
}

// A program of a two-program TS, on every MPEG-TS input: the reader returns
// that program's frames, all of them, and none of the other's.
func TestProgramEveryTSInput(t *testing.T) {
	mpts := fixtureFile(t, "mpts_2prog.ts")
	wants := map[int]selMedia{101: selWant(t, 101), 202: selWant(t, 202)}
	for _, tr := range selTransports() {
		for _, tc := range []struct{ program, want int }{{202, 202}, {101, 101}, {0, 101}} {
			t.Run(fmt.Sprintf("%s/program %d", tr.name, tc.program), func(t *testing.T) {
				want := wants[tc.want].times(tr.passes)
				r, err := tr.open(t, tr.stream(t, mpts), ingest.Input{Program: tc.program})
				require.NoError(t, err)
				limit := 0
				if !tr.ends {
					limit = want.total()
				}
				res := selDrain(r, limit)
				res.wait(t)
				requireSelMedia(t, want, res.media)
				assert.Equal(t, tr.passes-1, res.breaks, "a break before each further pass")
				switch {
				case tr.ends:
					require.Error(t, res.err, "the input ended")
				case tr.passes == 1 && tc.program != 0:
					// The tail's PAT lacks the program: nothing follows its frames.
					var pe *mpegts.ProgramError
					require.ErrorAs(t, selReadOne(t, r), &pe)
					assert.Equal(t, uint16(tc.program), pe.Program)
					assert.Equal(t, []uint16{303}, pe.Listed)
				}
				require.NoError(t, r.Close())
			})
		}
	}
}

// selPIDsAbsent returns the reader's pids_absent stat, and whether it has
// one.
func selPIDsAbsent(r ingest.Reader) (uint64, bool) {
	v, ok := r.Stats()["pids_absent"]
	return v, ok
}

// selSecond is the reader's stats at its first break and after the first
// frame that follows it: of a second pass, publisher or run.
type selSecond struct {
	atBreak, after map[string]uint64
	err            error
}

// selSecondReader reads r past its first break.
func selSecondReader(t *testing.T, r ingest.Reader) selSecond {
	t.Helper()
	ch := make(chan selSecond, 1)
	go func() {
		var s selSecond
		for {
			_, err := r.Read()
			switch {
			case errors.Is(err, ingest.ErrDiscontinuity) && s.atBreak == nil:
				s.atBreak = r.Stats()
				continue
			case errors.Is(err, ingest.ErrDiscontinuity):
				continue
			case err != nil:
				s.err = err
			case s.atBreak == nil:
				continue
			default:
				s.after = r.Stats()
			}
			ch <- s
			return
		}
	}()
	select {
	case s := <-ch:
		require.NoError(t, s.err)
		return s
	case <-time.After(30 * time.Second):
		t.Fatal("no frame after a break")
		return selSecond{}
	}
}

// pids on every MPEG-TS input: only the listed streams exist, and
// pids_absent counts the listed PIDs the PMT lacks. It is a gauge of the
// current demuxer, which a reader that has had two does not sum.
func TestPIDsEveryTSInput(t *testing.T) {
	mpts := fixtureFile(t, "mpts_2prog.ts")
	video := selMedia{video: selWant(t, 101).video}
	listed := []int{0, mptsPMT101, mptsVideo101} // a v1 list: the PAT's and the PMT's PIDs too
	for _, tr := range selTransports() {
		t.Run(tr.name+"/video alone", func(t *testing.T) {
			want := video.times(tr.passes)
			r, err := tr.open(t, tr.stream(t, mpts), ingest.Input{PIDs: []int{mptsVideo101}})
			require.NoError(t, err)
			assert.Equal(t, []media.Kind{media.KindVideo}, r.Kinds())
			n, ok := selPIDsAbsent(r)
			assert.True(t, ok, "pids_absent is there with pids set")
			assert.Zero(t, n)
			limit := 0
			if !tr.ends {
				limit = want.total()
			}
			res := selDrain(r, limit)
			res.wait(t)
			requireSelMedia(t, want, res.media) // no audio frame
			assert.Equal(t, []media.Kind{media.KindVideo}, r.Kinds())
			require.NoError(t, r.Close())
		})
		t.Run(tr.name+"/psi pids listed", func(t *testing.T) {
			r, err := tr.open(t, tr.stream(t, mpts), ingest.Input{PIDs: listed})
			require.NoError(t, err)
			assert.Equal(t, []media.Kind{media.KindVideo}, r.Kinds())
			n, ok := selPIDsAbsent(r)
			assert.True(t, ok)
			assert.EqualValues(t, 2, n)
			require.NoError(t, r.Close())
		})
		t.Run(tr.name+"/no pids", func(t *testing.T) {
			r, err := tr.open(t, tr.stream(t, mpts), ingest.Input{})
			require.NoError(t, err)
			_, ok := selPIDsAbsent(r)
			assert.False(t, ok, "no pids_absent without pids")
			require.NoError(t, r.Close())
		})
	}

	// A gauge: 2 for the second demuxer too, where a sum would be 4.
	t.Run("file loop/second pass", func(t *testing.T) {
		r, err := selOpenFile("?loop=1")(t, mpts, ingest.Input{PIDs: listed})
		require.NoError(t, err)
		s := selSecondReader(t, r)
		_, between := s.atBreak["pids_absent"]
		assert.False(t, between, "no gauge between two passes")
		assert.EqualValues(t, 1, s.atBreak["passes"])
		assert.EqualValues(t, 2, s.after["pids_absent"])
		assert.EqualValues(t, 2, s.after["passes"])
		require.NoError(t, r.Close())
	})
	t.Run("srt listener/second connection", func(t *testing.T) {
		part := mpts[:len(mpts)/4/selDatagram*selDatagram]
		r, err := selOpenSRTListener(t, [][]byte{part, mpts}, ingest.Input{PIDs: listed})
		require.NoError(t, err)
		n, _ := selPIDsAbsent(r)
		assert.EqualValues(t, 2, n)
		s := selSecondReader(t, r)
		assert.EqualValues(t, 2, s.after["pids_absent"])
		require.NoError(t, r.Close())
	})
	t.Run("hls/second run", func(t *testing.T) {
		r, err := selOpenHLS(t, mpts, ingest.Input{PIDs: listed}, 1)
		require.NoError(t, err)
		s := selSecondReader(t, r)
		_, between := s.atBreak["pids_absent"]
		assert.False(t, between, "no gauge between two runs")
		assert.EqualValues(t, 2, s.after["pids_absent"])
		assert.EqualValues(t, 1, s.after["discontinuities"])
		require.NoError(t, r.Close())
	})
}

// A program the PAT does not list fails the open at the first PAT (R-D5),
// not at the open's deadline, and the error names what the PAT lists.
func TestProgramAbsentFailsInput(t *testing.T) {
	mpts := fixtureFile(t, "mpts_2prog.ts")
	for _, tr := range selTransports() {
		switch tr.name {
		case "file", "udp", "srt listener":
		default:
			continue
		}
		t.Run(tr.name, func(t *testing.T) {
			start := time.Now()
			r, err := tr.open(t, tr.stream(t, mpts), ingest.Input{Program: 7})
			require.Error(t, err)
			assert.Nil(t, r)
			assert.Less(t, time.Since(start), 5*time.Second, "before the open's deadline")
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			var pe *mpegts.ProgramError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, &mpegts.ProgramError{Program: 7, Listed: []uint16{101, 202}}, pe)
			assert.ErrorContains(t, err, "program 7 is not in the PAT (it lists 101, 202)")
		})
	}
}

// An SRT listener's later publisher whose PAT lacks the program fails the
// read (R-D5), rather than being retired while the listener waits for the
// next one: the first publisher's frames are returned, then the error.
func TestProgramAbsentLaterSRTPublisher(t *testing.T) {
	mpts := fixtureFile(t, "mpts_2prog.ts")
	alone, _ := selProgramSwitch(t) // program 5 only
	r, err := selOpenSRTListener(t, [][]byte{mpts, alone}, ingest.Input{Program: 202})
	require.NoError(t, err)
	res := selDrain(r, 0)
	res.wait(t)
	assert.NotEmpty(t, res.media.video, "the first publisher's frames")
	var pe *mpegts.ProgramError
	require.ErrorAs(t, res.err, &pe)
	assert.Equal(t, &mpegts.ProgramError{Program: 202, Listed: []uint16{5}}, pe)
	assert.ErrorContains(t, res.err, "program 202 is not in the PAT (it lists 5)")
	require.NoError(t, r.Close())
}

// selProgramSwitch writes h264_aac.ts with mpegts.Writer: its first half as
// program 5 and the rest as program 6, the tables repeated as in a live feed.
// alone is the first half only.
func selProgramSwitch(t *testing.T) (alone, switched []byte) {
	t.Helper()
	d := mpegts.NewDemux(bytes.NewReader(fixtureFile(t, "h264_aac.ts")))
	var pmt *mpegts.PMT
	var pes []*mpegts.PES
	for {
		ev, err := d.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		switch {
		case ev.PMT != nil && pmt == nil:
			pmt = ev.PMT
		case ev.PES != nil:
			pes = append(pes, ev.PES)
		}
	}
	require.NotNil(t, pmt)
	video := map[uint16]bool{}
	for _, s := range pmt.Streams {
		video[s.PID] = s.Type == 0x1B
	}
	write := func(w *mpegts.Writer, program uint16, part []*mpegts.PES) {
		require.NoError(t, w.SetProgram(mpegts.PMT{Program: program, PCRPID: pmt.PCRPID, Streams: pmt.Streams}))
		for i, p := range part {
			if i%40 == 0 {
				require.NoError(t, w.WriteTables())
			}
			require.NoError(t, w.WritePES(p.PID, p.Data, mpegts.PESOptions{
				PTS: p.PTS, DTS: p.DTS, HasDTS: p.DTS != p.PTS, RandomAccess: p.RandomAccess, PCR: -1, Video: video[p.PID],
			}))
		}
	}
	half := len(pes) / 2
	var a, b bytes.Buffer
	write(mpegts.NewWriter(&a), 5, pes[:half])
	w := mpegts.NewWriter(&b)
	write(w, 5, pes[:half])
	write(w, 6, pes[half:])
	return a.Bytes(), b.Bytes()
}

// A PAT that drops the program while the input plays fails the read (R-D5):
// the frames before it are returned, and none of what follows.
func TestProgramGoneFailsRead(t *testing.T) {
	alone, switched := selProgramSwitch(t)
	want := selDemux(t, alone)
	r, err := selOpenHTTP(t, switched, ingest.Input{Program: 5})
	require.NoError(t, err)
	res := selDrain(r, 0)
	res.wait(t)
	requireSelMedia(t, want, res.media)
	var pe *mpegts.ProgramError
	require.ErrorAs(t, res.err, &pe)
	assert.Equal(t, &mpegts.ProgramError{Program: 5, Listed: []uint16{6}}, pe)
	assert.ErrorContains(t, res.err, "program 5 is not in the PAT (it lists 6)")
	assert.NotErrorIs(t, res.err, io.ErrUnexpectedEOF, "the end of the body is not what failed")
	require.NoError(t, r.Close())

	// HLS: the segments are cut at PATs, so the PAT that drops the program
	// starts a segment's run or comes inside one; either way the read fails
	// with the ProgramError, not with the run's end.
	r, err = selOpenHLS(t, switched, ingest.Input{Program: 5})
	require.NoError(t, err)
	res = selDrain(r, 0)
	res.wait(t)
	requireSelMedia(t, want, res.media)
	pe = nil
	require.ErrorAs(t, res.err, &pe, "hls")
	assert.Equal(t, &mpegts.ProgramError{Program: 5, Listed: []uint16{6}}, pe)
	assert.NotErrorIs(t, res.err, io.EOF, "hls: the playlist's end is not what failed")
	require.NoError(t, r.Close())

	// Without a program the reader follows the PAT, as before.
	r, err = selOpenHTTP(t, switched, ingest.Input{})
	require.NoError(t, err)
	res = selDrain(r, 0)
	res.wait(t)
	requireSelMedia(t, selWant(t, 101), res.media)
	require.ErrorIs(t, res.err, io.ErrUnexpectedEOF)
	require.NoError(t, r.Close())
}

// selFMP4Server serves an HLS playlist at /index.m3u8: the TS segment first,
// when there is one, and then the fragments of h264_aac_frag.mp4 under the
// map init.mp4. It counts the fetches of the init segment and of the
// fragments.
type selFMP4Server struct {
	url          string
	inits, frags atomic.Int64
	want         map[int]int // frames per track of the fragments
}

func selServeFMP4(t *testing.T, tsSeg []byte) *selFMP4Server {
	t.Helper()
	init, frags := splitFMP4(t, fixtureFile(t, "h264_aac_frag.mp4"))
	s := &selFMP4Server{want: map[int]int{}}
	d, err := fmp4.NewDemuxer(init)
	require.NoError(t, err)
	for _, f := range frags {
		out, err := d.Segment(f)
		require.NoError(t, err)
		for _, fr := range out {
			s.want[fr.Track]++
		}
	}
	pl := hls.MediaPlaylist{Version: 7, TargetDuration: 6, Ended: true}
	if tsSeg != nil {
		pl.Segments = append(pl.Segments, hls.Segment{URI: "a.ts", Duration: 6 * time.Second})
	}
	for k := range frags {
		pl.Segments = append(pl.Segments, hls.Segment{URI: fmt.Sprintf("f%d.m4s", k), Duration: time.Second, Map: "init.mp4"})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/index.m3u8", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(pl.Encode()) })
	mux.HandleFunc("/a.ts", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tsSeg) })
	mux.HandleFunc("/init.mp4", func(w http.ResponseWriter, _ *http.Request) {
		s.inits.Add(1)
		_, _ = w.Write(init)
	})
	mux.HandleFunc("/{n}", func(w http.ResponseWriter, r *http.Request) {
		var k int
		if _, err := fmt.Sscanf(r.PathValue("n"), "f%d.m4s", &k); err != nil || k >= len(frags) {
			http.NotFound(w, r)
			return
		}
		s.frags.Add(1)
		_, _ = w.Write(frags[k])
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s.url = srv.URL + "/index.m3u8"
	return s
}

// program and pids select within an MPEG-TS: an HLS input whose segments are
// fMP4 fails with them, at the open or at the run that meets the first map,
// before the init segment is fetched (R-D3). Without them it plays.
func TestProgramHLSFMP4(t *testing.T) {
	const text = "program and pids need MPEG-TS segments"
	mpts := fixtureFile(t, "mpts_2prog.ts")

	for name, in := range map[string]ingest.Input{
		"program":          {Program: 2},
		"pids":             {PIDs: []int{mptsVideo101}},
		"program and pids": {Program: 2, PIDs: []int{mptsVideo101}},
	} {
		t.Run("map at the start/"+name, func(t *testing.T) {
			s := selServeFMP4(t, nil)
			in.URL = s.url
			r, err := selOpen(t, in)
			require.Error(t, err)
			assert.Nil(t, r)
			assert.ErrorContains(t, err, text)
			assert.ErrorContains(t, err, "ingest: hls: open ")
			assert.Zero(t, s.inits.Load(), "the init segment is not fetched")
			assert.Zero(t, s.frags.Load())
		})
	}
	t.Run("map at the start/no selection", func(t *testing.T) {
		s := selServeFMP4(t, nil)
		r, err := selOpen(t, ingest.Input{URL: s.url})
		require.NoError(t, err)
		res := pullAll(r)
		require.ErrorIs(t, res.err, io.EOF)
		assert.Equal(t, s.want, trackCounts(res.frames))
		assert.EqualValues(t, 1, s.inits.Load())
		require.NoError(t, r.Close())
	})

	t.Run("map in the second run/program", func(t *testing.T) {
		s := selServeFMP4(t, mpts)
		r, err := selOpen(t, ingest.Input{URL: s.url, Program: 202})
		require.NoError(t, err)
		res := pullAll(r)
		var got selMedia
		for _, f := range res.frames {
			got.add(f.Frame)
		}
		requireSelMedia(t, selWant(t, 202), got) // the first run's frames, and no more
		assert.Equal(t, []int{len(res.frames)}, res.breaks, "the map is a break")
		require.Error(t, res.err)
		assert.ErrorContains(t, res.err, text)
		assert.NotErrorIs(t, res.err, io.EOF)
		assert.Zero(t, s.inits.Load(), "the init segment is not fetched")
		assert.Zero(t, s.frags.Load())
		require.NoError(t, r.Close())
	})
	t.Run("map in the second run/no selection", func(t *testing.T) {
		s := selServeFMP4(t, mpts)
		r, err := selOpen(t, ingest.Input{URL: s.url})
		require.NoError(t, err)
		res := pullAll(r)
		require.ErrorIs(t, res.err, io.EOF)
		require.Len(t, res.breaks, 1)
		var got selMedia
		for _, f := range res.frames[:res.breaks[0]] {
			got.add(f.Frame)
		}
		requireSelMedia(t, selWant(t, 101), got)
		assert.Equal(t, s.want, trackCounts(res.frames[res.breaks[0]:]))
		assert.EqualValues(t, 1, s.inits.Load())
		require.NoError(t, r.Close())
	})
}

// program and pids apply to the variant's playlist: a separate audio
// rendition is not filtered (R-D3).
func TestProgramHLSRendition(t *testing.T) {
	// The variant is TS, written by ts.Muxer as program 1 with its video on
	// PID 256; the audio rendition is fMP4, which a selection would refuse.
	c := mixedFixture(t, 1_000_000, false)
	srv := serveMixed(t, c)
	defer srv.Close()
	read := func(in ingest.Input) map[int]int {
		in.URL = srv.URL + "/master.m3u8"
		r, err := selOpen(t, in)
		require.NoError(t, err)
		require.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
		n, ok := selPIDsAbsent(r)
		assert.Equal(t, len(in.PIDs) > 0, ok, "pids_absent, of the variant's run alone")
		assert.Zero(t, n)
		res := pullAll(r)
		require.ErrorIs(t, res.err, io.EOF)
		require.NoError(t, r.Close())
		return trackCounts(res.frames)
	}
	plain := read(ingest.Input{})
	require.Positive(t, plain[0])
	require.Positive(t, plain[1])
	assert.Equal(t, plain, read(ingest.Input{Program: 1}), "the rendition's audio is read whole")
	assert.Equal(t, plain, read(ingest.Input{Program: 1, PIDs: []int{256}}))

	// The selection does reach the variant: a program it lacks fails the open.
	_, err := selOpen(t, ingest.Input{URL: srv.URL + "/master.m3u8", Program: 9})
	var pe *mpegts.ProgramError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, &mpegts.ProgramError{Program: 9, Listed: []uint16{1}}, pe)

	// And an fMP4 variant is refused, whatever its rendition is.
	rev := serveMixed(t, mixedFixture(t, 1_000_000, true))
	defer rev.Close()
	_, err = selOpen(t, ingest.Input{URL: rev.URL + "/master.m3u8", Program: 1})
	require.Error(t, err)
	assert.ErrorContains(t, err, "program and pids need MPEG-TS segments")
	assert.NotContains(t, err.Error(), "audio rendition", "the variant's failure, not the rendition's")
}

// The pipeline's own open carries the options to the reader: with neither
// Open nor OpenInput set, a source's program is the one the hub gets. The
// default open reads a file only through a VOD mount (R-V6), so the source is
// a VOD input with Env.VOD set; it loops, so the test reads its first pass
// and stops the pipeline.
func TestProgramThroughPipeline(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures"))
	require.NoError(t, err)
	m, errs := vod.New([]vod.Mount{{Name: "fixtures", Path: dir}})
	require.Empty(t, errs)
	want, other := selWant(t, 202), selWant(t, 101)
	// The hub holds the program's frames from its first video frame on: the
	// audio that precedes it (one frame of the tone) is not written.
	// The fixture is committed and read from a file, so the lead is exact.
	const lead = 1
	want.audio = want.audio[lead:]

	h := hub.New(hub.Options{})
	sub := h.Subscribe("test", 4096)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stop, stopPipeline := context.WithCancel(ctx)
	defer stopPipeline()
	var wg sync.WaitGroup
	wg.Add(1)
	var runErr error
	go func() {
		defer wg.Done()
		defer h.Close()
		runErr = pipeline.New(h, pipeline.Options{
			Sources: []ingest.Input{{URL: "fixtures://mpts_2prog.ts", Program: 202}},
			Env:     ingest.Env{VOD: func() vod.Mounts { return m }},
		}).Run(stop)
	}()
	var got selMedia
	width := map[int]bool{}
	for d := range sub.C() {
		require.Zero(t, d.Lost)
		if len(got.video) >= len(want.video) && len(got.audio) >= len(want.audio) {
			stopPipeline() // the first pass is in; the next ones repeat it
			continue
		}
		got.add(d.Frame)
		if d.Frame.Config.Codec.Kind() == media.KindVideo {
			width[d.Frame.Config.Width] = true
		}
	}
	wg.Wait()
	require.ErrorIs(t, runErr, context.Canceled, "stopped after the first pass, not at the deadline")

	// One track may have run into the second pass before the other ended the
	// first: the first pass is the first frames of each track.
	got.video = got.video[:min(len(got.video), len(want.video))]
	got.audio = got.audio[:min(len(got.audio), len(want.audio))]
	requireSelMedia(t, want, got)
	assert.Equal(t, map[int]bool{640: true}, width, "program 202's video is 640 wide")
	assert.False(t, slices.EqualFunc(other.video[0], got.video[0], bytes.Equal), "not program 101's video")
	assert.False(t, slices.EqualFunc(other.audio[0], got.audio[0], bytes.Equal), "not program 101's audio")
}
