package events

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

func TestSafeTypes(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"rtsp://u:SECRETPW@cam/main", "rtsp://u:xxxxx@cam/main"},
		{"https://cdn/live.m3u8?token=SECRETTOK", "https://cdn/live.m3u8?token=xxxxx"},
		// An RTMP stream key keeps its first 2 characters (redact.RTMPKey);
		// one of up to 2 is masked whole.
		{"rtmp://h/live/KEY", "rtmp://h/live/KExxxxx"},
		{"rtmp://h/live/SECRETKEY", "rtmp://h/live/SExxxxx"},
		{"rtmp://h/live/ab", "rtmp://h/live/xxxxx"},
		// A literal VOD path is shown as written, as the stream status
		// shows it (R-V15).
		{"movies://Phim Hay/a.mp4", "movies://Phim Hay/a.mp4"},
		{"movies://Phim Hay/tập 1.mp4", "movies://Phim Hay/tập 1.mp4"},
	}
	for _, c := range cases {
		u := RedactURL(c.raw)
		assert.Equal(t, c.want, u.String(), c.raw)
		b, err := json.Marshal(u)
		require.NoError(t, err)
		want, err := json.Marshal(c.want)
		require.NoError(t, err)
		assert.Equal(t, string(want), string(b))
	}

	for _, raw := range []string{
		"rtsp://u:SECRETPW@cam/main", "https://cdn/x?token=SECRETPW", "rtmp://h/live/XXSECRETPW",
	} {
		u := RedactURL(raw)
		s := fmt.Sprintf("%v %+v %#v %s %q", u, u, u, u, u)
		assert.NotContains(t, s, "SECRETPW", raw)
		in := Input{Input: 1, URL: u}
		s = fmt.Sprintf("%v %+v %#v", in, in, in)
		assert.NotContains(t, s, "SECRETPW", raw)
	}

	e := ErrorText("dial rtsp://u:SECRETPW@h:554: refused")
	assert.NotContains(t, e.String(), "SECRETPW")
	assert.NotContains(t, fmt.Sprintf("%v %+v %#v", e, e, e), "SECRETPW")
	b, err := json.Marshal(e)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "SECRETPW")

	long := strings.Repeat("a", 5000)
	cut := ErrorText(long).String()
	assert.LessOrEqual(t, len(cut), 1024+len("…"))
	assert.True(t, strings.HasSuffix(cut, "…"))
	assert.Equal(t, long[:1024]+"…", cut)

	// Cut inside a 3-byte rune: the text stays valid UTF-8.
	for off := range 3 {
		s := strings.Repeat("a", 1023-off) + strings.Repeat("ậ", 2000)
		got := ErrorText(s).String()
		assert.True(t, utf8.ValidString(got), off)
		assert.LessOrEqual(t, len(got), 1024+len("…"), off)
		assert.True(t, strings.HasSuffix(got, "…"), off)
	}

	exact := strings.Repeat("b", 1024)
	assert.Equal(t, exact, ErrorText(exact).String())

	b, err = json.Marshal(ErrorOf(nil))
	require.NoError(t, err)
	assert.Equal(t, `""`, string(b))
	assert.Equal(t, "boom", ErrorOf(fmt.Errorf("boom")).String())

	// An event body holds no secret.
	ev := Event{Version: Version, Type: InputFailed.Type(), Data: InputFailure{
		Input: 0, URL: RedactURL("rtsp://u:SECRETPW@cam/main"),
		Error: ErrorText("read rtsp://u:SECRETPW@cam/main: reset"),
	}}
	body, err := Encode(ev)
	require.NoError(t, err)
	assert.NotContains(t, string(body), "SECRETPW")
	assert.Contains(t, string(body), `"url":"rtsp://u:xxxxx@cam/main"`)
}

func TestRedactURLMatchesStatus(t *testing.T) {
	for _, raw := range []string{
		"rtsp://u:SECRETPW@cam/main",
		"https://cdn/live.m3u8?token=SECRETTOK",
		"rtmp://h/live/SECRETKEY",
		"rtsp://cam/a rtsp://u:SECRETPW@x/y", // a second URL: redact.Value
		"rtsp://u:pw@[bad/x",                 // unparseable: the bare mask
		"rtsp://u:p w@h/x",
		"rtsp://h/%zz?token=SECRETTOK",
		"http://h/a b",                 // nothing hidden: as written, not re-serialised
		"http://h/a b?token=SECRETTOK", // hidden: as redact wrote it
		"movies://Phim Hay/a.mp4",
		"movies://Phim Hay/tập 1.mp4",
		"srt://h:9000?streamid=publish:live/cam1",
		"udp://239.0.0.1:1234",
	} {
		s := spec.Stream{
			Inputs:  []spec.Input{{URL: raw}},
			Outputs: &spec.Outputs{Push: []spec.Push{{URL: raw}}},
		}.Redacted()
		got := RedactURL(raw).String()
		assert.Equal(t, s.Inputs[0].URL, got, raw)
		assert.Equal(t, s.Outputs.Push[0].URL, got, raw)
		assert.NotContains(t, got, "SECRET", raw)
	}
	assert.Equal(t, "http://h/a b", RedactURL("http://h/a b").String())
	assert.Equal(t, redact.Mask, RedactURL("rtsp://u:pw@[bad/x").String())
}
