package rtsp

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pion/sdp/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

var (
	genSPS = []byte{0x67, 0x42, 0x00, 0x1f, 0x95, 0xa8, 0x14, 0x01, 0x6e, 0x40}
	genPPS = []byte{0x68, 0xce, 0x3c, 0x80}
)

func genTracks() []TrackDesc {
	return []TrackDesc{
		{Codec: CodecH264, Payload: 96, ClockRate: 90000, ParamSets: [][]byte{genSPS, genPPS}, ID: 4242},
		{Codec: CodecH265, Payload: 97, ClockRate: 90000, ParamSets: [][]byte{{0x40, 1, 2}, {0x42, 1, 3}, {0x44, 1, 4}}, ID: 4243},
		{
			Codec: CodecAAC, Payload: 98, ClockRate: 48000, Channels: 2, ID: 4244,
			AAC: &AACFormat{Config: []byte{0x11, 0x90}, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3},
		},
	}
}

// genIDs are genTracks' internal IDs, which must not reach the SDP.
var genIDs = []string{"4242", "4243", "4244"}

// sdpIDLeak returns the first line of body that holds one of ids, or "".
// Every line is searched but for the o= line's session id and version: they
// are random decimal numbers that can hold an ID by chance.
func sdpIDLeak(body []byte, ids []string) string {
	for line := range strings.SplitSeq(string(body), "\r\n") {
		search := line
		if f := strings.Fields(line); strings.HasPrefix(line, "o=") && len(f) == 6 {
			search = strings.Join([]string{f[0], f[3], f[4], f[5]}, " ")
		}
		for _, id := range ids {
			if strings.Contains(search, id) {
				return line
			}
		}
	}
	return ""
}

// TestSDPIDLeak checks sdpIDLeak: it finds an ID anywhere but in the o=
// line's session id and version, and BuildSDP's random session ids never
// trip it.
func TestSDPIDLeak(t *testing.T) {
	for body, want := range map[string]bool{
		"v=0\r\no=- 2484244548443202376 4243 IN IP4 127.0.0.1\r\ns=x\r\n": false,
		"o=- 1 0 IN IP4 h4242.example\r\n":                                true,
		"o=4242 1 0 IN IP4 127.0.0.1\r\n":                                 true,
		"m=video 0 RTP/AVP 4242\r\n":                                      true,
		"a=control:trackID=4244\r\n":                                      true,
		"a=control:rtsp://h/live/s/4243\r\n":                              true,
		"a=fmtp:96 x=4242\r\n":                                            true,
	} {
		if got := sdpIDLeak([]byte(body), genIDs) != ""; got != want {
			t.Errorf("%q: leak %v, want %v", body, got, want)
		}
	}
	for range 2000 {
		body, err := BuildSDP("127.0.0.1", genTracks())
		if err != nil {
			t.Fatal(err)
		}
		if line := sdpIDLeak(body, genIDs); line != "" {
			t.Fatalf("leak reported in %q:\n%s", line, body)
		}
	}
}

func TestBuildSDPRoundTrip(t *testing.T) {
	body, err := BuildSDP("127.0.0.1", genTracks())
	if err != nil {
		t.Fatal(err)
	}
	var sd sdp.SessionDescription
	if err := sd.Unmarshal(body); err != nil {
		t.Fatalf("pion rejects: %v\n%s", err, body)
	}
	if line := sdpIDLeak(body, genIDs); line != "" {
		t.Fatalf("ID leaked in %q:\n%s", line, body)
	}
	d, err := ParseSDP(body, "rtsp://h/live/s/")
	if err != nil {
		t.Fatal(err)
	}
	if d.Control != "rtsp://h/live/s/" || len(d.Media) != 3 {
		t.Fatalf("%+v\n%s", d, body)
	}
	want := genTracks()
	for i, m := range d.Media {
		w := want[i]
		if m.Reason != "" || m.Codec != w.Codec || m.Payload != w.Payload || m.ClockRate != w.ClockRate ||
			m.Control != "rtsp://h/live/s/trackID="+string(rune('0'+i)) {
			t.Fatalf("media %d %+v\n%s", i, m, body)
		}
		if w.Codec != CodecAAC {
			if len(m.ParamSets) != len(w.ParamSets) {
				t.Fatalf("media %d sets %v", i, m.ParamSets)
			}
			for j := range w.ParamSets {
				if !bytes.Equal(m.ParamSets[j], w.ParamSets[j]) {
					t.Fatalf("media %d set %d", i, j)
				}
			}
		}
	}
	a := d.Media[2].AAC
	if a == nil || !bytes.Equal(a.Config, []byte{0x11, 0x90}) || a.SizeLength != 13 || a.IndexLength != 3 || a.IndexDeltaLength != 3 {
		t.Fatalf("aac %+v", a)
	}
	s := string(body)
	for _, line := range []string{
		"a=control:*\r\n", "a=range:npt=now-\r\n", "c=IN IP4 0.0.0.0\r\n", "t=0 0\r\n",
		"a=rtpmap:98 mpeg4-generic/48000/2\r\n", "a=rtpmap:97 H265/90000\r\n",
	} {
		if !strings.Contains(s, line) {
			t.Errorf("missing %q in\n%s", line, s)
		}
	}
}

func TestBuildSDPProfileLevelID(t *testing.T) {
	body, err := BuildSDP("127.0.0.1", genTracks()[:1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "packetization-mode=1;profile-level-id=42001f;sprop-parameter-sets=") {
		t.Fatalf("%s", body)
	}
}

func TestBuildSDPErrors(t *testing.T) {
	for name, tr := range map[string][]TrackDesc{
		"none":      nil,
		"other":     {{Codec: CodecOther, Payload: 96, ClockRate: 90000}},
		"aac nil":   {{Codec: CodecAAC, Payload: 96, ClockRate: 48000, Channels: 2}},
		"h264 sets": {{Codec: CodecH264, Payload: 96, ClockRate: 90000}},
	} {
		if _, err := BuildSDP("127.0.0.1", tr); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestBuildSDPMultipleSets(t *testing.T) {
	pps2 := []byte{0x68, 0xee, 0x3c, 0x80}
	h265 := [][]byte{{0x40, 1, 2}, {0x42, 1, 3}, {0x44, 1, 4}, {0x44, 1, 5}}
	cases := map[string]TrackDesc{
		"h264": {Codec: CodecH264, Payload: 96, ClockRate: 90000, ParamSets: [][]byte{genPPS, genSPS, pps2}},
		"h265": {Codec: CodecH265, Payload: 96, ClockRate: 90000, ParamSets: [][]byte{h265[2], h265[0], h265[3], h265[1]}},
	}
	for name, tr := range cases {
		body, err := BuildSDP("127.0.0.1", []TrackDesc{tr})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d, err := ParseSDP(body, "rtsp://h/x/")
		if err != nil || len(d.Media) != 1 {
			t.Fatalf("%s: %v\n%s", name, err, body)
		}
		got := d.Media[0].ParamSets
		wantN := 3
		if name == "h265" {
			wantN = 4
		}
		if len(got) != wantN {
			t.Fatalf("%s: %d sets\n%s", name, len(got), body)
		}
		if name == "h264" && !bytes.Equal(got[2], pps2) {
			t.Fatalf("h264 sets %x", got)
		}
		if name == "h265" && !bytes.Equal(got[3], h265[3]) {
			t.Fatalf("h265 sets %x", got)
		}
	}
	// Missing kinds are rejected by NAL type, not position.
	for name, ps := range map[string][][]byte{"two pps": {genPPS, genPPS}, "two sps": {genSPS, genSPS}} {
		if _, err := BuildSDP("h", []TrackDesc{{Codec: CodecH264, Payload: 96, ClockRate: 90000, ParamSets: ps}}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := BuildSDP("h", []TrackDesc{{Codec: CodecH265, Payload: 96, ClockRate: 90000, ParamSets: h265[:2]}}); err == nil {
		t.Error("h265 without pps: no error")
	}
}

func TestBuildSDPOriginFamily(t *testing.T) {
	for origin, want := range map[string]string{
		"127.0.0.1": "IN IP4 127.0.0.1", "::1": "IN IP6 ::1", "example.com": "IN IP4 example.com",
	} {
		body, err := BuildSDP(origin, genTracks()[:1])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), want+"\r\n") {
			t.Errorf("%s: want %q in\n%s", origin, want, body)
		}
	}
}

// TestBuildSDPSecure checks the SRTP form of the SDP: RTP/SAVP and one
// a=crypto per media with that media's key, and nothing else changed.
func TestBuildSDPSecure(t *testing.T) {
	tracks := []TrackDesc{genTracks()[0], genTracks()[2]} // H.264 and AAC
	keys := []srtp.Keys{srtp.NewKeys(), srtp.NewKeys()}
	body, err := BuildSDPSecure("127.0.0.1", tracks, keys)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:"
	var got []srtp.Keys
	var plain []string
	media, crypto := 0, 0
	for line := range strings.SplitSeq(string(body), "\r\n") {
		switch {
		case strings.HasPrefix(line, "m="):
			if media > 0 && crypto != media {
				t.Fatalf("media %d has %d a=crypto lines so far, want one each", media-1, crypto)
			}
			media++
			if !strings.Contains(line, " RTP/SAVP ") {
				t.Fatalf("media line %q is not RTP/SAVP", line)
			}
			plain = append(plain, strings.Replace(line, " RTP/SAVP ", " RTP/AVP ", 1))
		case strings.HasPrefix(line, "a=crypto"):
			if media == 0 {
				t.Fatal("a session-level a=crypto")
			}
			inline, ok := strings.CutPrefix(line, prefix)
			if !ok || len(inline) != 40 {
				t.Fatalf("media %d: a=crypto is not %q and 40 characters", media-1, prefix)
			}
			tag, k, err := srtp.ParseCrypto(strings.TrimPrefix(line, "a=crypto:"))
			if err != nil || tag != 1 {
				t.Fatalf("media %d: ParseCrypto: tag %d, %v", media-1, tag, err)
			}
			got = append(got, k)
			crypto++
		case strings.HasPrefix(line, "o="):
		default:
			plain = append(plain, line)
		}
	}
	if media != 2 || crypto != 2 {
		t.Fatalf("%d media and %d a=crypto lines, want 2 and 2", media, crypto)
	}
	// Compared with ==: a failed comparison must not print a key.
	if got[0] != keys[0] || got[1] != keys[1] {
		t.Fatal("the SDP's keys are not the ones given, in order")
	}
	if got[0] == got[1] {
		t.Fatal("the two media carry one key")
	}

	// Without the crypto lines and with AVP for SAVP it is BuildSDP's text,
	// but for the o= line's session id.
	ref, err := BuildSDP("127.0.0.1", tracks)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for line := range strings.SplitSeq(string(ref), "\r\n") {
		if !strings.HasPrefix(line, "o=") {
			want = append(want, line)
		}
	}
	if strings.Join(plain, "\r\n") != strings.Join(want, "\r\n") {
		t.Fatalf("the secure SDP differs from the plain one in more than SAVP and a=crypto:\n%s\nwant\n%s",
			strings.Join(plain, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(string(ref), "crypto") || strings.Contains(string(ref), "SAVP") {
		t.Fatal("BuildSDP's output changed")
	}

	for _, n := range []int{0, 1, 3} {
		if _, err := BuildSDPSecure("127.0.0.1", tracks, make([]srtp.Keys, n)); err == nil {
			t.Fatalf("%d keys for 2 tracks must be an error", n)
		}
	}
	if _, err := BuildSDPSecure("127.0.0.1", nil, nil); err == nil {
		t.Fatal("no tracks must be an error")
	}
}
