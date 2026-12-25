package redact_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// TestText: a text for people loses only the URL no reader can take apart,
// and what may be the rest of a secret in it; the other text is shown.
func TestText(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"no URL", "Phòng 1: 50%", "Phòng 1: 50%"},
		{"a % that is no escape", "Giảm 50%: https://shop.example/sale-50%off", "Giảm 50%: xxxxx"},
		{"text after it", "Xem https://shop.example/sale-50%off hôm nay", "Xem xxxxx hôm nay"},
		{"it leads the text", "https://shop.example/50%?q=1 hôm nay", "xxxxx hôm nay"},
		{"a bad port", "Cam 1 - http://10.0.0.5:80:80/", "Cam 1 - xxxxx"},
		{"an IPv6 zone", "Studio A (backup of rtmp://[fe80::1%eth0]/live)", "Studio A (backup of xxxxx"},
		{"one line of several", "Nguồn: phòng 1\nPromo page: https://shop.example/sale-50%off\nGọi sales@shop.example\n", "Nguồn: phòng 1\nPromo page: xxxxx\nGọi sales@shop.example\n"},
		{"beside a URL that reads", "a http://h:80:80/ b rtsp://u:zq-1@cam/s c", "a xxxxx b rtsp://u:xxxxx@cam/s c"},
		{"two of them", "http://h:1:1/ và http://h/%", "xxxxx và xxxxx"},
		{"a whole VOD URL", "movies://Phim: Hay/tập 1.mp4", "movies://Phim: Hay/tập 1.mp4"},
		{"CRLF", "http://h/%\r\nend", "xxxxx\r\nend"},
		// What may belong to a secret goes with the URL.
		{"a secret in it", "Cam rtsp://u:zq%zz@cam/s phòng 2", "Cam xxxxx phòng 2"},
		{"a secret that holds a space", "Cam rtsp://admin:zq 1@cam/s phòng 2\nhết", "Cam xxxxx phòng 2\nhết"},
		{"a secret that holds a slash and a space", "Cam rtsp://admin:zq/zq 1@cam/s phòng 2", "Cam xxxxx phòng 2"},
		{"a secret that holds a URL", "Cam rtsp://admin:zq/ http://zq/ 1@cam/s phòng 2", "Cam xxxxx phòng 2"},
		{"a secret that holds a URL that reads", "Cam rtsp://admin:zq/ http://zq@cam/s phòng 2", "Cam xxxxx http://xxxxx@cam/s phòng 2"},
		{"a secret on two lines", "Cam rtsp://admin:zq\n1@cam/s phòng 2", "Cam xxxxx phòng 2"},
		{"a secret with a space, on two lines", "Cam rtsp://admin:zq zq1\nzq2@cam/s phòng 2\nhết", "Cam xxxxx phòng 2\nhết"},
		{"a secret with a slash, on two lines", "Cam rtsp://admin:zq/a\nzq2@cam/s phòng 2\nhết", "Cam xxxxx phòng 2\nhết"},
		{"one with both, and CRLF", "Cam rtsp://admin:zq/a zq1\r\nzq2@cam/s phòng 2", "Cam xxxxx phòng 2"},
		{"a mail address on the next line, after a bad port", "Cam http://h:80:80/ x\nGọi sales@shop.example\nhết", "Cam xxxxx\nhết"},
		{"a query value that may run on", "Cam http://h:80:80/?token=zq zq2\nhết", "Cam xxxxx\nhết"},
		{"an escaped one", "Cam http://h:80:80/?token%3Dzq zq2\nhết", "Cam xxxxx\nhết"},
		{"a stream ID", "srt://h:x?streamid=read:cam:u:zq zq2\nhết", "xxxxx\nhết"},
		{"a stream key", "rtmp://h:x/live/zq zq2\nhết", "xxxxx\nhết"},
		{"a value after the userinfo", "rtsp://admin:zq 1@cam/s?token=zq zq2\nhết", "xxxxx\nhết"},
		{"a mail address on the line", "Promo https://shop.example/50%off, hỏi sales@shop.example nhé", "Promo xxxxx nhé"},
		{"a token too long to read", "Cam http://h/" + strings.Repeat("a", redact.MaxToken) + " zq\nhết", "Cam xxxxx\nhết"},
		// As Value has it: a token that reads as a host alone.
		{"a cut userinfo", "Cam rtsp://zq zq2@cam/s\nhết", redact.Mask},
	} {
		got := redact.Text(c.in)
		assert.Equal(t, c.want, got, c.name)
		assert.NotContains(t, got, "zq", c.name)
		assert.Equal(t, got, redact.Text(got), "%s: shown again", c.name)
	}
}

// TestTextIsValue: a text whose URLs can all be read is shown as every
// other scalar is.
func TestTextIsValue(t *testing.T) {
	for _, v := range []string{
		"", "xxxxx", "rtsp://ops:pw@cam/1", "Cam rtsp://ops:pw@cam/1, hết", "http://h/?token=a b", "http://h/x\nmail ops@h",
		"see ://h/x?mode=caller now", "movies://a/b.ts", "http://h/?u=rtsp%3A%2F%2Fu%3Apw%40cam%2Fs then",
	} {
		assert.Equal(t, redact.Value(v, false), redact.Text(v), "%q", v)
	}
}

// TestTextReadsALineOnce: each of many broken URLs on a line may go on in the
// next one, which is looked at once for all of them. The check is on growth,
// as TestURLIsLinear's.
func TestTextReadsALineOnce(t *testing.T) {
	const n, times, bound = 4 << 10, 8, 32.0
	for name, next := range map[string]string{"a long line": "a", "line breaks": "\n"} {
		took := func(n int) time.Duration {
			s := strings.Repeat("a://b:c ", n/8) + "\n" + strings.Repeat(next, 16*n) + "a"
			best := time.Duration(1 << 62)
			for range 3 {
				start := time.Now()
				redact.Text(s)
				best = min(best, time.Since(start))
			}
			return max(best, time.Millisecond)
		}
		ratio := 0.0
		for range 4 {
			if ratio = float64(took(times*n)) / float64(took(n)); ratio < bound {
				break
			}
		}
		assert.Less(t, ratio, bound, "%s: the work grows faster than the text", name)
	}
}

// FuzzText plants a secret in a URL inside a text: wherever the URL is
// broken, neither the secret nor a half of it is shown, showing the shown
// text again changes nothing, and the lines around it stay.
func FuzzText(f *testing.F) {
	for _, s := range []string{"%zz", ":80:80", "", "%", "/", "[", "/x%", " ", "\\"} {
		f.Add("rtsp", s, uint8(0), uint8(0))
		f.Add("http", s, uint8(1), uint8(1))
		f.Add("srt", s, uint8(2), uint8(2))
		f.Add("rtmp", s, uint8(3), uint8(3))
		f.Add("rtsp", s, uint8(0), uint8(5))
		f.Add("rtsp", s, uint8(0), uint8(6))
		f.Add("rtsp", s, uint8(1), uint8(7))
	}
	f.Fuzz(func(t *testing.T, scheme, broken string, where, gap uint8) {
		const a, b = "Zq7hunter", "Zq8hunter"
		if scheme == "" || strings.Trim(scheme, "abcdefghijklmnopqrstuvwxyz") != "" || len(broken) > 64 ||
			strings.ContainsAny(broken, "\r\n") || strings.Contains(broken, "://") {
			return
		}
		gaps := []string{"", " ", "/", "%", ":", "\n", " x\n", "/x\r\n"}
		if where%4 > 1 || strings.Contains(broken, "@") {
			gaps = gaps[:5] // Text's limit: a secret on two lines, and no userinfo that is still open
		}
		secret := a + gaps[int(gap)%len(gaps)] + b
		var u string
		switch where % 4 {
		case 0:
			u = scheme + "://admin:" + secret + broken + "@cam/s"
		case 1:
			u = scheme + "://admin:" + broken + secret + "@cam/s"
		case 2:
			if strings.ContainsAny(broken, " \t\v\f") {
				return // the pair would stand outside the URL
			}
			u = scheme + "://h:x/" + strings.ReplaceAll(broken, "=", "") + "?token=" + secret
		case 3:
			u = "rtmp://h:x/live/" + secret
		}
		in := "first line\nCam " + u + "\nlast line"
		got := redact.Text(in)
		require.Equal(t, got, redact.Text(got), "%q shown again", in)
		if redact.Value(in, false) != redact.Mask {
			return // the URL reads: Value's own tests hold what it hides
		}
		for _, half := range []string{a, b} {
			require.NotContains(t, got, half, "%q", in)
		}
		if got != redact.Mask {
			require.True(t, strings.HasPrefix(got, "first line\nCam ") && strings.HasSuffix(got, "\nlast line"), "%q: %q", in, got)
		}
	})
}
