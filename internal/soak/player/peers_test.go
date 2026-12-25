package player

import (
	"bufio"
	"context"
	"encoding/binary"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// rtpPacket is one packet that rtspPeer sends, on media 0.
type rtpPacket struct {
	seq  uint16
	ts   uint32
	ssrc uint32
}

// rtspPeer is rtspPeerOf with a track of H.264.
func rtspPeer(t *testing.T, packets ...rtpPacket) string {
	t.Helper()
	return rtspPeerOf(t, rtsp.TrackDesc{
		Codec: rtsp.CodecH264, Payload: 96, ClockRate: 90000,
		ParamSets: [][]byte{{0x67, 0x42, 0xc0, 0x1e, 0xd9, 0x00}, {0x68, 0xce, 0x3c, 0x80}},
	}, packets...)
}

// rtspPeerOf is a scripted RTSP server over TCP: it plays the packets of one
// track to its first client and nothing to later ones, and then keeps the
// connection open. The packets of rtsptest start at random numbers; these
// are the test's.
func rtspPeerOf(t *testing.T, track rtsp.TrackDesc, packets ...rtpPacket) string {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	sdp, err := rtsp.BuildSDP("127.0.0.1", []rtsp.TrackDesc{track})
	require.NoError(t, err)
	var wg sync.WaitGroup
	var mu sync.Mutex
	conns := map[net.Conn]bool{}
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns[c] = true
			play := packets
			packets = nil
			mu.Unlock()
			wg.Go(func() { serveRTSP(c, sdp, play) })
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		for c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return "rtsp://" + l.Addr().String() + "/live/s"
}

func serveRTSP(c net.Conn, sdp []byte, packets []rtpPacket) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	for {
		if b, err := br.Peek(1); err != nil {
			return
		} else if b[0] == '$' { // a receiver report
			head := make([]byte, 4)
			if _, err := br.Read(head); err != nil {
				return
			}
			if _, err := br.Discard(int(binary.BigEndian.Uint16(head[2:]))); err != nil {
				return
			}
			continue
		}
		req, err := rtsp.ReadRequest(br, rtsp.Limits{})
		if err != nil {
			return
		}
		resp := &rtsp.Response{StatusCode: 200, Reason: "OK", Header: rtsp.Header{}}
		resp.Header.Set("CSeq", req.Header.Get("CSeq"))
		switch req.Method {
		case "DESCRIBE":
			resp.Header.Set("Content-Type", "application/sdp")
			resp.Header.Set("Content-Base", req.URL+"/")
			resp.Body = sdp
		case "SETUP":
			resp.Header.Set("Transport", "RTP/AVP/TCP;unicast;interleaved=0-1")
			resp.Header.Set("Session", "1")
		}
		if err := resp.Write(c); err != nil {
			return
		}
		if req.Method != "PLAY" {
			continue
		}
		for _, p := range packets {
			b, err := (&rtp.Packet{
				Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: p.seq, Timestamp: p.ts, SSRC: p.ssrc},
				Payload: []byte{0x41, 0, 0, 0},
			}).Marshal()
			if err != nil {
				return
			}
			if _, err := c.Write(append([]byte{'$', 0, 0, byte(len(b))}, b...)); err != nil {
				return
			}
		}
	}
}

// srtPeer is srtPeerOf with a body in payloads of seven packets.
func srtPeer(t *testing.T, streamid, passphrase string, body []byte) (address string, asked func() []string) {
	t.Helper()
	return srtPeerOf(t, streamid, passphrase, slices.Collect(slices.Chunk(body, 1316))...)
}

// srtPeerOf is an SRT listener that sends each payload, in a data packet of
// its own, to the callers of streamid, and then nothing; with a passphrase, it
// takes only the callers that have it. asked gets each stream ID.
func srtPeerOf(t *testing.T, streamid, passphrase string, payloads ...[]byte) (address string, asked func() []string) {
	t.Helper()
	l, err := srt.Listen("srt", "127.0.0.1:0", srt.DefaultConfig())
	require.NoError(t, err)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ids []string
	quit := make(chan struct{})
	wg.Go(func() {
		for {
			req, err := l.Accept2()
			if err != nil {
				return
			}
			mu.Lock()
			ids = append(ids, req.StreamId())
			mu.Unlock()
			if req.StreamId() != streamid || req.IsEncrypted() != (passphrase != "") ||
				passphrase != "" && req.SetPassphrase(passphrase) != nil {
				req.Reject(srt.REJ_PEER)
				continue
			}
			c, err := req.Accept()
			if err != nil {
				continue
			}
			wg.Go(func() {
				defer func() { _ = c.Close() }()
				for _, b := range payloads {
					if _, err := c.Write(b); err != nil {
						return
					}
					time.Sleep(time.Millisecond)
				}
				<-quit
			})
		}
	})
	t.Cleanup(func() {
		close(quit)
		l.Close()
		wg.Wait()
	})
	return "srt://" + l.Addr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ids...)
	}
}

// srtTwice relays one SRT caller to an address and sends it every data packet
// twice, as a sender does whose first copy was taken for lost.
func srtTwice(t *testing.T, address string) string {
	t.Helper()
	front, err := new(net.ListenConfig).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	back, err := new(net.Dialer).DialContext(context.Background(), "udp", strings.TrimPrefix(address, "srt://"))
	require.NoError(t, err)
	var wg sync.WaitGroup
	t.Cleanup(func() {
		_ = front.Close()
		_ = back.Close()
		wg.Wait()
	})
	var caller atomic.Value
	wg.Go(func() {
		b := make([]byte, 2048)
		for {
			n, from, err := front.ReadFrom(b)
			if err != nil {
				return
			}
			caller.Store(from)
			_, _ = back.Write(b[:n])
		}
	})
	wg.Go(func() {
		b := make([]byte, 2048)
		for {
			n, err := back.Read(b)
			if err != nil {
				return
			}
			to, _ := caller.Load().(net.Addr)
			_, _ = front.WriteTo(b[:n], to)
			if b[0]&0x80 == 0 { // a data packet, not a control packet
				_, _ = front.WriteTo(b[:n], to)
			}
		}
	})
	return "srt://" + front.LocalAddr().String()
}

// avc is one coded picture as an FLV tag.
func avc(at uint32) rtmp.FLVTag {
	return rtmp.FLVTag{Type: rtmp.FLVVideo, Timestamp: at, Data: []byte{0x27, 1, 0, 0, 0, 0, 0, 0, 1, 0x41}}
}

// aac is one frame of sound as an FLV tag.
func aac(at uint32) rtmp.FLVTag {
	return rtmp.FLVTag{Type: rtmp.FLVAudio, Timestamp: at, Data: []byte{0xaf, 1, 0x21, 0}}
}
