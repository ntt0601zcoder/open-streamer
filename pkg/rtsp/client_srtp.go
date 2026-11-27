package rtsp

import (
	"errors"
	"fmt"
	"strings"

	"github.com/pion/sdp/v3"

	"github.com/ntt0601zcoder/open-streamer/pkg/srtp"
)

// ErrSRTPKey is returned by ReadPacket in place of ErrIdle when packets of an
// SRTP media arrived and none ever passed authentication.
var ErrSRTPKey = errors.New("rtsp: read: srtp: no packet passed authentication")

// drawSSRC draws the SSRC of the client's receiver reports; a test replaces
// it.
var drawSSRC = randomSSRC

// mediaSecurity is the SRTP signalling of one SDP media. keys is nil for a
// media without a usable a=crypto line, and is held by pointer so that no
// fmt verb reaches the key bytes. savp says the m= line named RTP/SAVP (or
// RTP/SAVPF), which is the profile SETUP offers.
type mediaSecurity struct {
	keys *srtp.Keys
	savp bool
}

// clientSRTP says what clientMediaSecurity found.
type clientSRTP uint8

const (
	// clientSRTPUsable: the media is plain RTP, or SRTP with a usable key.
	clientSRTPUsable clientSRTP = iota
	// clientSRTPNoKey: the m= line says RTP/SAVP and there is no a=crypto.
	clientSRTPNoKey
	// clientSRTPNoSuite: there are a=crypto lines and none is usable.
	clientSRTPNoSuite
)

// clientMediaSecurity reads the SRTP signalling of one media. The first
// a=crypto line that parses with the supported suite is the key, whatever
// the m= profile: ffmpeg writes its keys under RTP/AVP. A media whose
// a=crypto lines are all unusable (another suite, an MKI, a second key, a
// KDR, or malformed) is not played, under either profile: its source has
// said the media is encrypted. A session-level a=crypto is not looked at.
func clientMediaSecurity(md *sdp.MediaDescription) (mediaSecurity, clientSRTP) {
	var sec mediaSecurity
	for _, p := range md.MediaName.Protos {
		if strings.EqualFold(p, "SAVP") || strings.EqualFold(p, "SAVPF") {
			sec.savp = true
		}
	}
	lines := 0
	for _, a := range md.Attributes {
		if !strings.EqualFold(a.Key, "crypto") {
			continue
		}
		lines++
		// The error quotes nothing and is not passed on: the reason of a
		// skipped media is one of two fixed texts.
		if _, k, err := srtp.ParseCrypto(a.Value); err == nil {
			sec.keys = &k
			return sec, clientSRTPUsable
		}
	}
	switch {
	case lines > 0:
		return sec, clientSRTPNoSuite
	case sec.savp:
		return sec, clientSRTPNoKey
	}
	return sec, clientSRTPUsable
}

// profile is the RTP profile SETUP offers for the media: the one its m=
// line named.
func (s mediaSecurity) profile() string {
	if s.savp {
		return "RTP/SAVP"
	}
	return "RTP/AVP"
}

// context returns a new SRTP context under the media's key, nil for a plain
// media.
func (s mediaSecurity) context() *srtp.Context {
	if s.keys == nil {
		return nil
	}
	return srtp.NewContext(*s.keys)
}

// clientUDPProfile reports whether a SETUP reply's protocol is UDP under
// the profile offered or under its RTP/AVP twin.
func clientUDPProfile(reply, offered string) bool {
	for _, p := range []string{offered, "RTP/AVP"} {
		if strings.EqualFold(reply, p) || strings.EqualFold(reply, p+"/UDP") {
			return true
		}
	}
	return false
}

// clientNeedsSRTP is the check of an rtsps:// session over UDP: every media
// that will be set up must carry a key, or its RTP would leave TLS in clear.
func (c *Client) clientNeedsSRTP() error {
	if !c.secure || !c.udp {
		return nil
	}
	for i, m := range c.desc.Media {
		if m.Reason == "" && c.sec[i].keys == nil {
			return errors.New("rtsp: dial: rtsps over udp needs SRTP in the SDP")
		}
	}
	return nil
}

// clientUnprotect returns the RTP or RTCP packet of a packet received for t,
// appended to dst: the packet itself for a plain track, and for an SRTP
// track what it unprotects to. ok is false for a packet of an SRTP track
// that does not unprotect: it is counted and must be dropped, and nothing of
// the session has moved.
func (c *Client) clientUnprotect(t *clientTrack, dst, pkt []byte, rtcp bool) (out []byte, ok bool) {
	if t.srtp == nil {
		return append(dst, pkt...), true
	}
	var err error
	if rtcp {
		out, err = t.srtp.UnprotectRTCP(dst, pkt)
	} else {
		out, err = t.srtp.UnprotectRTP(dst, pkt)
	}
	switch {
	case err == nil:
		c.srtpPassed.Store(true)
		return out, true
	case errors.Is(err, srtp.ErrReplay):
		c.nSRTPReplay.Add(1)
	default:
		c.nSRTPAuth.Add(1)
	}
	return nil, false
}

// clientProtectReport returns the receiver report rr as it is sent for t:
// SRTCP for an SRTP track.
func clientProtectReport(t *clientTrack, rr []byte) ([]byte, error) {
	if t.srtp == nil {
		return rr, nil
	}
	out, err := t.srtp.ProtectRTCP(nil, rr)
	if err != nil {
		return nil, fmt.Errorf("rtsp: write rtcp: %w", err)
	}
	return out, nil
}

// clientAvoidSSRC records an SSRC the server sends an SRTP track as (the
// ssrc= of a SETUP reply, or the SSRC of an authenticated RTP packet) and
// redraws the SSRC of the client's reports while it equals one of them:
// both ends protect under one key, and the SSRC is what keeps their
// keystreams apart. The caller holds rrMu.
func (c *Client) clientAvoidSSRC(ssrc uint32) {
	if c.srtpPeers == nil {
		c.srtpPeers = map[uint32]struct{}{}
	}
	c.srtpPeers[ssrc] = struct{}{}
	for {
		if _, taken := c.srtpPeers[c.ssrc]; !taken {
			return
		}
		c.ssrc = drawSSRC()
	}
}

// clientReplySSRC takes the ssrc= of a SETUP reply for an SRTP track.
func (c *Client) clientReplySSRC(t *clientTrack, reply Transport) {
	if t.srtp == nil || !reply.HasSSRC {
		return
	}
	c.rrMu.Lock()
	c.clientAvoidSSRC(reply.SSRC)
	c.rrMu.Unlock()
}

// reportSSRC returns the SSRC the next receiver report is sent as.
func (c *Client) reportSSRC() uint32 {
	c.rrMu.Lock()
	defer c.rrMu.Unlock()
	return c.ssrc
}

// clientIdleErr is the error of the idle timeout: ErrSRTPKey when packets of
// an SRTP media were dropped and none ever passed authentication, since the
// key is then what failed, else ErrIdle.
func (c *Client) clientIdleErr() error {
	if !c.srtpPassed.Load() && c.nSRTPAuth.Load()+c.nSRTPReplay.Load() > 0 {
		return ErrSRTPKey
	}
	return ErrIdle
}
