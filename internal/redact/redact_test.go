package redact

import (
	"bytes"
	"crypto/sha256"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fake credentials are assembled from parts so secret scanners do not flag
// the redaction tests; the values are not real.
const (
	kPass      = "pass" + "phrase"
	vPW        = "p" + "w"
	vSecret    = "sec" + "ret"
	vS         = "s"
	vStreamKey = "sk" + "_9f3a7c" + "e21b"
)

func TestURL(t *testing.T) {
	r := URL("srt://u:p@h:1?" + kPass + "=" + vS + "&streamid=x")
	assert.NotContains(t, r, "p@")
	assert.NotContains(t, r, kPass+"="+vS)
	assert.NotContains(t, r, "=s&")
	assert.Contains(t, r, "streamid=x")
	assert.Contains(t, r, "h:1")
	assert.Equal(t, "srt://h:1?b=1&"+kPass+"=xxxxx&a=2", URL("srt://h:1?b=1&"+kPass+"="+vS+"&a=2"), "order is kept")
	assert.Equal(t, "srt://h:1?PassPhrase=xxxxx", URL("srt://h:1?PassPhrase="+vS), "keys are case-insensitive")
	assert.Equal(t, "udp://@:5000", URL("udp://@:5000"))
	assert.Equal(t, "/tmp/a.ts", URL("/tmp/a.ts"))
	assert.Equal(t, "http://h/x", URL("http://h/x"))
	assert.NotContains(t, URL("http://h/x?token=abc"), "abc")
	assert.NotContains(t, URL("http://u@h/x"), "u@")
	assert.NotContains(t, URL("http://[::1"), "::1")
}

func TestURLRTMPStreamKey(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"rtmp://h/live/" + vStreamKey, "rtmp://h/live/skxxxxx"},
		{"rtmp://h/live/inst/" + vStreamKey, "rtmp://h/live/inst/skxxxxx"},
		{"rtmp://h/live/" + vStreamKey + "/", "rtmp://h/live/skxxxxx"},
		{"rtmp://h/live/s", "rtmp://h/live/xxxxx"},
		{"rtmp://h/live/ab", "rtmp://h/live/xxxxx"},
		{"rtmp://h/live/abc", "rtmp://h/live/abxxxxx"},
		{"RTMP://h/live/" + vStreamKey, "rtmp://h/live/skxxxxx"},
		{"rtmp://:1935/live/" + vStreamKey + "?mode=listen", "rtmp://:1935/live/skxxxxx?mode=listen"},
		{"rtmp://u:" + vPW + "@h:1935/live/" + vStreamKey + "?token=" + vSecret + "&mode=pull", "rtmp://u:xxxxx@h:1935/live/skxxxxx?token=xxxxx&mode=pull"},
		{"rtmp://h/", "rtmp://h/"},
		{"rtmp://h", "rtmp://h"},
	} {
		assert.Equal(t, c.want, URL(c.in), c.in)
	}
	// Escaped characters in the key do not leak either.
	assert.NotContains(t, URL("rtmp://h/live/sk%20"+vStreamKey), vStreamKey)
	// Other schemes keep their paths.
	assert.Equal(t, "http://h/live/"+vStreamKey, URL("http://h/live/"+vStreamKey))
}

func TestRTMPKey(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"live/" + vStreamKey, "live/skxxxxx"},
		{"live/inst/" + vStreamKey, "live/inst/skxxxxx"},
		{"live/ab", "live/xxxxx"},
		{"live/abc", "live/abxxxxx"},
		{"live/żółw", "live/żóxxxxx"}, // characters, not bytes
		{vStreamKey, "skxxxxx"},
		{"", "xxxxx"},
	} {
		assert.Equal(t, c.want, RTMPKey(c.in), c.in)
	}
}

func TestMasked(t *testing.T) {
	// Each form URL masks: Masked(URL(x)) is true and Masked(x) is false.
	for _, x := range []string{
		"rtsp://u:" + vPW + "@h/a",
		"http://u@h/x",
		"srt://h:1?" + kPass + "=" + vS + "&streamid=x",
		"srt://h:1?PassPhrase=" + vS,
		"http://h/x?token=abc",
		"http://h/x?a=1&password=" + vPW,
		"http://h/x?secret=" + vSecret,
		"http://h/x?key=" + vS,
		"rtmp://h/live/" + vStreamKey,
		"rtmp://h/live/" + vStreamKey + "/",
		"rtmp://h/live/ab",
		"rtmp://h/live/abc",
		"RTMP://h/live/" + vStreamKey,
		"rtmp://:1935/live/" + vStreamKey + "?mode=listen",
	} {
		assert.True(t, Masked(URL(x)), "Masked(URL(%q)) = Masked(%q)", x, URL(x))
		assert.False(t, Masked(x), x)
	}
	// A URL without secrets is false both ways.
	for _, x := range []string{
		"udp://@:5000",
		"udp://:5000",
		"http://h/x",
		"http://h/x?streamid=x&mode=pull",
		"http://h/live/" + vStreamKey,
		"srt://h:1",
		"/tmp/a.ts",
		"file:///tmp/a.ts",
		"",
	} {
		assert.False(t, Masked(x), x)
		assert.False(t, Masked(URL(x)), "URL(%q) = %q", x, URL(x))
	}
	// The mask counts only where URL writes it.
	assert.False(t, Masked("http://h/xxxxx/a"), "a path segment of another scheme")
	assert.False(t, Masked("http://h/x?mode=axxxxx"), "a value of a key that is not secret")
	assert.False(t, Masked("http://h/x?mode=xxxxx1&a=1"), "a value of a key that is not secret")
	// A whole value that is the mask is what URL leaves of an encoded
	// nested URL (final review, finding 1), whatever the key.
	assert.True(t, Masked("http://h/xxxxx"), "the path's last segment")
	assert.True(t, Masked("http://h/x?mode=xxxxx"), "a whole query value")
	assert.True(t, Masked("http://h/x#xxxxx"), "the fragment")
	assert.False(t, Masked("http://xxxxx.example/x"), "a host")
	assert.True(t, Masked("rtsp://user:xxxxx@host/a"))
	assert.True(t, Masked("rtmp://h/app/abxxxxx"))
	assert.False(t, Masked("http://[::1"), "an invalid URL")
}

func TestTag(t *testing.T) {
	a := Tag([]byte("rtmp://h/live/secretkey"))
	if len(a) != sha256.Size {
		t.Fatalf("a tag of %d bytes", len(a))
	}
	if !bytes.Equal(a, Tag([]byte("rtmp://h/live/secretkey"))) {
		t.Error("not a pure function of its input within one process")
	}
	if bytes.Equal(a, Tag([]byte("rtmp://h/live/secretkez"))) {
		t.Error("two values, one tag")
	}
	// Keyed: not the plain hash, which a guess could be tested against.
	if plain := sha256.Sum256([]byte("rtmp://h/live/secretkey")); bytes.Equal(a, plain[:]) {
		t.Error("the tag is the unkeyed SHA-256")
	}
	if !bytes.Equal(Tag(nil), Tag([]byte{})) {
		t.Error("nil and empty differ")
	}
	// The key is made once: tags from many goroutines agree.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if !bytes.Equal(a, Tag([]byte("rtmp://h/live/secretkey"))) {
				t.Error("a different key")
			}
		})
	}
	wg.Wait()
}

func TestURLTLSSchemes(t *testing.T) {
	masked := []struct{ in, want string }{
		{"rtmps://h/live/secretkey", "rtmps://h/live/sexxxxx"},
		{"rtmps+insecure://u:pw@h:443/live/secretkey?token=t0k", "rtmps+insecure://u:xxxxx@h:443/live/sexxxxx?token=xxxxx"},
		{"RTMPS://h/live/secretkey", "rtmps://h/live/sexxxxx"},
		{"RTMPS+Insecure://h/live/secretkey", "rtmps+insecure://h/live/sexxxxx"},
		{"rtsps://u:pw@cam/s", "rtsps://u:xxxxx@cam/s"},
		{"rtsps+insecure://u:pw@cam/s", "rtsps+insecure://u:xxxxx@cam/s"},
		{"https+insecure://u:pw@h/x.m3u8?token=t0k", "https+insecure://u:xxxxx@h/x.m3u8?token=xxxxx"},
		{"HTTP+Insecure://u:pw@h/x.ts", "http+insecure://u:xxxxx@h/x.ts"},
		{"rtmp://h/live/secretkey", "rtmp://h/live/sexxxxx"},
		{"rtmp://u:pw@h:1935/live/secretkey?token=t0k", "rtmp://u:xxxxx@h:1935/live/sexxxxx?token=xxxxx"},
		{"RTMP://h/live/secretkey", "rtmp://h/live/sexxxxx"},
		{"rtmp+insecure://u:pw@h/live/secretkey?token=t", "rtmp+insecure://u:xxxxx@h/live/sexxxxx?token=xxxxx"},
		{"RTMP+INSECURE://h/live/secretkey", "rtmp+insecure://h/live/sexxxxx"},
	}
	for _, c := range masked {
		assert.Equal(t, c.want, URL(c.in), c.in)
		assert.True(t, Masked(c.want), c.want)
		assert.False(t, Masked(c.in), c.in)
	}
	// rtsps paths are not stream keys.
	for _, x := range []string{"rtsps://cam/live/secretkey", "rtsps+insecure://cam/live/secretkey"} {
		assert.Equal(t, x, URL(x))
		assert.False(t, Masked(x), x)
	}
	assert.False(t, Masked("rtsps://cam/live/abxxxxx"), "the mask in an rtsps path is not where URL writes it")
	assert.True(t, Masked("rtmps+insecure://h/live/abxxxxx"))
	assert.True(t, Masked("rtmp+insecure://h/live/abxxxxx"))
}

func TestRTMPFamily(t *testing.T) {
	for _, s := range []string{"rtmp", "rtmps", "rtmps+insecure", "rtmp+insecure", "RTMP+Insecure"} {
		assert.True(t, rtmpFamily(s), s)
	}
	for _, s := range []string{"", "rtsp", "rtsps+insecure", "http+insecure", "rtmpt", "rtmp+insecure+insecure", "+insecure"} {
		assert.False(t, rtmpFamily(s), s)
	}
}

func TestRTMPScheme(t *testing.T) {
	for _, s := range []string{"rtmp", "rtmps", "rtmps+insecure", "RTMP", "RTMPS", "Rtmps+Insecure"} {
		assert.True(t, RTMPScheme(s), s)
	}
	for _, s := range []string{"", "rtsp", "rtsps", "rtsps+insecure", "rtmpt", "rtmp+insecure", "http", "rtmps+"} {
		assert.False(t, RTMPScheme(s), s)
	}
}

func TestSecretName(t *testing.T) {
	for _, n := range []string{
		"password", "Password", "PASSWD", "pwd", "psw", "pw", "pass", "passphrase", "secret", "client_secret",
		"token", "access_token", "hdnts", "hdnea", "wmsauthsign", "sig", "signature", "X-Amz-Signature",
		"X-Amz-Credential", "X-Amz-Security-Token", "auth", "key", "apikey", "api_key", "authkey", "streamkey",
		"stream_key", "loginpas", "authbasic", "jwt", "id_jwt", "hmac", "hash", "md5",
	} {
		assert.True(t, SecretName(n), n)
	}
	name, err := url.PathUnescape("pass%77ord")
	require.NoError(t, err)
	assert.True(t, SecretName(name), "pass%77ord after the caller's unescape")
	for _, n := range []string{
		"user", "username", "usr", "channel", "stream", "subtype", "mode", "transport", "latency", "streamid",
		"iface", "loop", "pace", "pkt_size", "Policy", "Key-Pair-Id", "author", "keyframe", "design", "loginuse",
		"hashtag",
	} {
		assert.False(t, SecretName(n), n)
	}
}

// embeddedRows are R-T2's rows: an input and what URL returns for it.
var embeddedRows = []struct{ in, want string }{
	// Xiongmai, & form.
	{"rtsp://192.0.2.1:554/user=admin&password=s3cret&channel=1&stream=0.sdp?real_stream", "rtsp://192.0.2.1:554/user=admin&password=xxxxx&channel=1&stream=0.sdp?real_stream"},
	// Xiongmai, _ form.
	{"rtsp://192.0.2.1/user=admin_password=tlJwpbo6_channel=1_stream=0.sdp?real_stream", "rtsp://192.0.2.1/user=admin_password=xxxxx_channel=1_stream=0.sdp?real_stream"},
	// A password with _.
	{"rtsp://192.0.2.1/user=admin_password=a_b_channel=1", "rtsp://192.0.2.1/user=admin_password=xxxxx_channel=1"},
	// Empty.
	{"rtsp://192.0.2.1/user=admin&password=&channel=1", "rtsp://192.0.2.1/user=admin&password=xxxxx&channel=1"},
	{"rtsp://192.0.2.1/USER=admin&PASSWORD=x&channel=1", "rtsp://192.0.2.1/USER=admin&PASSWORD=xxxxx&channel=1"},
	// A name keeps its bytes, the value x%26y is hidden whole and channel=1 is kept.
	{"rtsp://192.0.2.1/user=admin&pass%77ord=x%26y&channel=1", "rtsp://192.0.2.1/user=admin&pass%77ord=xxxxx&channel=1"},
	// p%2Fq hidden whole: no "q" is left, channel=1 kept, one segment.
	{"rtsp://192.0.2.1/user=admin&password=p%2Fq&channel=1", "rtsp://192.0.2.1/user=admin&password=xxxxx&channel=1"},
	// x%26y=z hidden whole: the escaped & starts no pair "y".
	{"rtsp://192.0.2.1/user=admin&password=x%26y=z&channel=1", "rtsp://192.0.2.1/user=admin&password=xxxxx&channel=1"},
	// ; in a query: before a secret it separates pairs; a secret runs to the next & (review ruling I3).
	{"rtsp://cam/av_stream?user=admin;password=x;channel=1", "rtsp://cam/av_stream?user=admin;password=xxxxx"},
	{"http://cam/videostream.cgi?loginuse=admin&loginpas=12345", "http://cam/videostream.cgi?loginuse=admin&loginpas=xxxxx"},
	{"http://cam/snap?authbasic=YWRtaW46eA==", "http://cam/snap?authbasic=xxxxx"},
	{"https://cdn/x.m3u8?jwt=e30.e30.sig&md5=abc&hash=def", "https://cdn/x.m3u8?jwt=xxxxx&md5=xxxxx&hash=xxxxx"},
	// A query is not split at _ (base64url).
	{"https://cdn/x.m3u8?token=ab_cd=", "https://cdn/x.m3u8?token=xxxxx"},
	// cd starts no pair.
	{"https://cdn/x.m3u8?token=ab;cd", "https://cdn/x.m3u8?token=xxxxx"},
	// & is a hard split, as at HEAD.
	{"https://cdn/x.m3u8?key=x&flag", "https://cdn/x.m3u8?key=xxxxx&flag"},
	{"https://cdn/x.m3u8?user=u&real_stream&password=x", "https://cdn/x.m3u8?user=u&real_stream&password=xxxxx"},
	// Rule 3, then rule 5.
	{"rtmp://h/app/key=abcdef", "rtmp://h/app/kexxxxx"},
	// All after the third colon.
	{"srt://h:9000?streamid=publish:cam:user:pw:12:345", "srt://h:9000?streamid=publish:caxxxxx:user:xxxxx"},
	// Also when empty.
	{"srt://h:9000?streamid=publish:cam:user:", "srt://h:9000?streamid=publish:caxxxxx:user:xxxxx"},
	// Not the last segment.
	{"rtsp://192.0.2.1/live/user=admin&password=x/ch1", "rtsp://192.0.2.1/live/user=admin&password=xxxxx/ch1"},
	// The M2c note.
	{"rtsp://cam/av_stream?user=admin&password=x", "rtsp://cam/av_stream?user=admin&password=xxxxx"},
	{"rtsp://cam/h264/ch1/main/av_stream?username=admin&passwd=x", "rtsp://cam/h264/ch1/main/av_stream?username=admin&passwd=xxxxx"},
	// Foscam.
	{"http://cam/videostream.cgi?user=admin&pwd=x", "http://cam/videostream.cgi?user=admin&pwd=xxxxx"},
	{"rtsp://cam/videoMain?usr=admin&pwd=x", "rtsp://cam/videoMain?usr=admin&pwd=xxxxx"},
	{"http://cam/axis-cgi/mjpg/video.cgi?auth=YWRtaW46YWRtaW4=", "http://cam/axis-cgi/mjpg/video.cgi?auth=xxxxx"},
	{"https://cdn/live.m3u8?hdnts=exp=1~acl=/*~hmac=abc", "https://cdn/live.m3u8?hdnts=xxxxx"},
	{"https://cdn/live.m3u8?Policy=p&Signature=s&Key-Pair-Id=K1", "https://cdn/live.m3u8?Policy=p&Signature=xxxxx&Key-Pair-Id=K1"},
	{"https://s3/x.ts?X-Amz-Credential=c&X-Amz-Signature=s&X-Amz-Security-Token=t&X-Amz-Date=d", "https://s3/x.ts?X-Amz-Credential=xxxxx&X-Amz-Signature=xxxxx&X-Amz-Security-Token=xxxxx&X-Amz-Date=d"},
	{"http://h/live/token=abc123/index.m3u8", "http://h/live/token=xxxxx/index.m3u8"},
	// MediaMTX.
	{"srt://h:9000?streamid=publish:cam:user:pw12345", "srt://h:9000?streamid=publish:caxxxxx:user:xxxxx"},
	{"srt://h:9000?streamid=%23!::r=live/cam,token=abc", "srt://h:9000?streamid=%23!::r=live/cam,token=xxxxx"},
	{"srt://h:9000?streamid=live/cam&passphrase=0123456789", "srt://h:9000?streamid=live/cam&passphrase=xxxxx"},
	{"rtsp://h/x#password=abc", "rtsp://h/x#password=xxxxx"},
	// Kept from today.
	{"rtsp://u:pw@cam/s", "rtsp://u:xxxxx@cam/s"},
	{"rtmp://h/live/abcdef", "rtmp://h/live/abxxxxx"},
	{"rtmps://h/live/abcdef", "rtmps://h/live/abxxxxx"},
	{"rtmps+insecure://h/live/abcdef", "rtmps+insecure://h/live/abxxxxx"},
	// Over-masked, by R-T2.
	{"http://h/x?passthrough=1", "http://h/x?passthrough=xxxxx"},
	{"file:///media/pass=1/x.ts", "file:///media/pass=xxxxx/x.ts"},
}

// reviewRows are the rows of the Task 1 review's rulings (fix round 1).
var reviewRows = []struct{ in, want string }{
	// I1: rule 5 writes the decoded path, so rule 3 runs again on it.
	{"rtmp://h/app/password%3DS3CR3T/streamkey1", "rtmp://h/app/password=xxxxx/stxxxxx"},
	{"rtmp://h/app/user=a%26password=S3CR3T/key", "rtmp://h/app/user=a&password=xxxxx/kexxxxx"},
	{"rtmp://h/app/a%2Fpassword=S3CR3T/key", "rtmp://h/app/a/password=xxxxx/kexxxxx"},
	{"rtmp://h/token%3DS3CR3T/live/key", "rtmp://h/token=xxxxx/live/kexxxxx"},
	// I3: a secret value in a query runs to the next &.
	{"http://h/x?password=a;b=S3CR3T", "http://h/x?password=xxxxx"},
	{"http://h/x?user=admin;password=x", "http://h/x?user=admin;password=xxxxx"},
	{"srt://h:9000?streamid=publish:path:user:a;b=S3CR3T", "srt://h:9000?streamid=publish:paxxxxx:user:xxxxx"},
	// I4: a name is judged apart from the pair grammar.
	{"rtsp://h/user=admin_api%5Fkey=S3CR3T", "rtsp://h/user=admin_api%5Fkey=xxxxx"},
	{"rtsp://h/user=admin&password_b64=S3CR3T", "rtsp://h/user=admin&password_b64=xxxxx"},
	{"rtsp://h/user=admin&token_v2=S3CR3T", "rtsp://h/user=admin&token_v2=xxxxx"},
	{"rtsp://h/user=admin&pwd_enc=S3CR3T&channel=1", "rtsp://h/user=admin&pwd_enc=xxxxx&channel=1"},
	{"rtsp://h/user=admin_secret_id=S3CR3T", "rtsp://h/user=admin_secret_id=xxxxx"},
	{"rtsp://h/user=admin&pass.word=S3CR3T", "rtsp://h/user=admin&pass.word=xxxxx"},
	{"rtsp://h/user=admin&my.password=S3CR3T", "rtsp://h/user=admin&my.password=xxxxx"},
	{"rtsp://h/user=admin&password%20=S3CR3T", "rtsp://h/user=admin&password%20=xxxxx"},
	{"rtsp://h/user=admin&2password=S3CR3T", "rtsp://h/user=admin&2password=xxxxx"},
	{"rtsp://h/user=admin&password[0]=S3CR3T", "rtsp://h/user=admin&password[0]=xxxxx"},
	{"rtsp://h/x%3Fpassword=S3CR3T", "rtsp://h/x%3Fpassword=xxxxx"},
	{"rtsp://h/user=admin:password=S3CR3T", "rtsp://h/user=admin:password=xxxxx"},
	{"rtsp://h/admin.password=S3CR3T", "rtsp://h/admin.password=xxxxx"},
	{"rtsp://h/admin+password=S3CR3T", "rtsp://h/admin+password=xxxxx"},
	// A whole secret name after a byte that is no letter or digit.
	{"rtsp://h/user=admin_pw=S3CR3T_channel=1", "rtsp://h/user=admin_pw=xxxxx_channel=1"},
	{"srt://h:9000?streamid=live%2Fcam%3Fhdnts%3DS3CR3T", "srt://h:9000?streamid=live%2Fcam%3Fhdnts%3Dxxxxx"},
	{"http://h/x#cb?sig=S3CR3T", "http://h/x#cb?sig=xxxxx"},
	// I4's accepted cost.
	{"rtsp://h/user=passenger_channel=1", "rtsp://h/user=passenger_channel=xxxxx"},
	// I5: in a streamid and the fragment, / and ? are pair boundaries; a streamid is walked once decoded.
	{"srt://h:9000?streamid=live/cam/token=S3CR3T", "srt://h:9000?streamid=live/cam/token=xxxxx"},
	{"srt://h:9000?streamid=live/cam?token=S3CR3T", "srt://h:9000?streamid=live/cam?token=xxxxx"},
	{"srt://h:9000?streamid=%23!::r=cam%2Ctoken%3DS3CR3T", "srt://h:9000?streamid=%23!::r=cam%2Ctoken%3Dxxxxx"},
	{"srt://h:9000?streamid=srt%3A%2F%2Fh%3A9999%2Fapp%2Fstream%3Fpolicy%3Dp%26signature%3DS3CR3T", "srt://h:9000?streamid=srt%3A%2F%2Fh%3A9999%2Fapp%2Fstream%3Fpolicy%3Dp%26signature%3Dxxxxx"},
	{"http://h/x#a/password=S3CR3T", "http://h/x#a/password=xxxxx"},
	{"http://h/x#?token=S3CR3T", "http://h/x#?token=xxxxx"},
	{"http://h/x#x?password=S3CR3T", "http://h/x#x?password=xxxxx"},
	// I6: MediaMTX's #!:: form, its s key and any secret name.
	{"srt://h:9000?streamid=%23!::m=publish,r=cam,u=user,s=S3CR3T", "srt://h:9000?streamid=%23!::m=publish,r=caxxxxx,u=user,s=xxxxx"},
	{"srt://h:9000?streamid=%23!::s=S3CR3T,r=cam", "srt://h:9000?streamid=%23!::s=xxxxx,r=cam"},
	{"srt://h:9000?streamid=%23!::r=cam,password=S3CR3T", "srt://h:9000?streamid=%23!::r=cam,password=xxxxx"},
	// An escaped '=' after a secret name hides the value on every scheme.
	{"rtsp://h/password%3DS3CR3T", "rtsp://h/password%3Dxxxxx"},
	{"rtsp://h/password%3dS3CR3T", "rtsp://h/password%3dxxxxx"},
	{"rtsp://h/user%3Dadmin_password%3DS3CR3T", "rtsp://h/user%3Dadmin_password%3Dxxxxx"},
	{"http://h/live/token%3DS3CR3T/index.m3u8", "http://h/live/token%3Dxxxxx/index.m3u8"},
	{"srt://h:9000/x/passphrase%3DS3CR3T", "srt://h:9000/x/passphrase%3Dxxxxx"},
	{"http://h/x?password%3DS3CR3T", "http://h/x?password%3Dxxxxx"},
	{"http://h/x#token%3DS3CR3T", "http://h/x#token%3Dxxxxx"},
	// An escaped '=' ends a name too, so URL of the result changes nothing.
	{"srt://h#token%3D;_http=rtspx", "srt://h#token%3Dxxxxx_http=rtspx"},
}

// newSecretNames are the names the controller added after review round 1.
var newSecretNames = []string{
	"authorization", "Authorization", "cred", "credential", "credentials", "sessionid", "jsessionid", "sid",
	"accesskeyid", "AWSAccessKeyId", "signature",
}

func TestNewSecretNames(t *testing.T) {
	for _, n := range newSecretNames {
		assert.True(t, SecretName(n), n)
		for _, r := range []struct{ in, want string }{
			{"http://h/x?a=1&" + n + "=S3CR3T", "http://h/x?a=1&" + n + "=xxxxx"},
			{"rtsp://h/user=a_" + n + "=S3CR3T_channel=1", "rtsp://h/user=a_" + n + "=xxxxx_channel=1"},
			{"srt://h:9000?streamid=%23!::r=cam," + n + "=S3CR3T", "srt://h:9000?streamid=%23!::r=cam," + n + "=xxxxx"},
		} {
			assert.Equal(t, r.want, URL(r.in), r.in)
			assert.False(t, Masked(r.in), r.in)
			assert.True(t, Masked(r.want), r.want)
			assert.Equal(t, r.want, URL(r.want), r.want)
		}
	}
	// Whole names only: these stay.
	for _, n := range []string{"side", "inside", "credit", "streamid"} {
		assert.False(t, SecretName(n), n)
	}
}

// unchangedRows come back from URL byte for byte.
var unchangedRows = []string{
	"rtsp://cam/Streaming/Channels/101",
	"rtsp://cam/cam/realmonitor?channel=1&subtype=0",
	"http://h/a=b/c",
	"udp://239.0.0.1:1234?pkt_size=1316",
	"srt://h:9000?streamid=live/cam&latency=200&mode=listen",
	"rtsp://h/user=admin_channel=1",
}

func TestURLEmbeddedCredentials(t *testing.T) {
	for _, r := range slices.Concat(embeddedRows, reviewRows) {
		assert.Equal(t, r.want, URL(r.in), r.in)
	}
	for _, x := range unchangedRows {
		assert.Equal(t, x, URL(x))
	}
	// Nothing of a hidden value is left.
	assert.NotContains(t, URL("rtsp://192.0.2.1/user=admin&password=p%2Fq&channel=1"), "q&")
	assert.NotContains(t, URL("rtsp://192.0.2.1/user=admin_password=tlJwpbo6_channel=1"), "tlJwpbo6")
}

func TestMaskedEmbeddedCredentials(t *testing.T) {
	for _, r := range slices.Concat(embeddedRows, reviewRows) {
		assert.False(t, Masked(r.in), r.in)
		assert.True(t, Masked(r.want), r.want)
		assert.Equal(t, r.want, URL(r.want), "URL of %q", r.want)
	}
	for _, x := range unchangedRows {
		assert.False(t, Masked(x), x)
		assert.Equal(t, x, URL(x))
	}
}

func TestConstants(t *testing.T) {
	assert.Equal(t, "xxxxx", Mask)
	assert.Equal(t, "<invalid url>", Invalid)
	assert.Equal(t, Invalid, URL("http://[::1"))
	assert.Equal(t, Invalid, URL(Invalid))
	assert.False(t, Masked(Invalid))
}

// FuzzURL checks R-T2's postcondition: for a URL (a string that starts with
// its scheme and "://") that Masked does not report, Masked(URL(u)) is
// true exactly when URL hid something, and URL of its own result changes
// nothing. A string whose only "://" sits elsewhere, such as inside a
// hidden value, is not a URL: hiding can take its "://" away.
func FuzzURL(f *testing.F) {
	for _, r := range slices.Concat(embeddedRows, reviewRows) {
		f.Add(r.in)
	}
	for _, x := range unchangedRows {
		f.Add(x)
	}
	f.Add("srt://h:9000?streamid=publish%3Acam%3Auser%3Apw")
	f.Add("srt://h:9000?streamid=%23!::token=abc,r=x")
	f.Add("rtmp://h/token=abc/key")
	for _, r := range publishKeyRows {
		f.Add(r.in)
	}
	for _, r := range nestedRows {
		f.Add(r.in)
	}
	for _, x := range nestedPlain {
		f.Add(x)
	}
	for _, r := range literalRows {
		f.Add(r.in)
	}
	for _, r := range notLiteralRows {
		f.Add(r.in)
	}
	f.Add("movies://a/" + Mask)
	f.Add("A://\x83")
	for _, r := range noAuthorityRows {
		f.Add(r.in)
	}
	for _, r := range noAuthorityKept {
		f.Add(r.in)
	}
	for _, r := range fragStreamIDRows {
		f.Add(r.in)
	}
	for _, r := range slices.Concat(queryOnlyRows, nestedBareRows) {
		f.Add(r.in)
	}
	f.Fuzz(func(t *testing.T, u string) {
		if scheme, ok := noAuthority(u); ok {
			// Rule 6: the scheme and the mask, nothing else.
			if out := URL(u); out != scheme+":"+Mask || !Masked(out) || URL(out) != out {
				t.Errorf("URL(%q) = %q", u, out)
			}
			return
		}
		p, err := url.Parse(u)
		if err != nil || !schemeURL(u, p) || Masked(u) {
			return
		}
		out, hid := redactURL(u)
		if Masked(out) != hid {
			t.Errorf("URL(%q) = %q, hid %v, Masked %v", u, out, hid, Masked(out))
		}
		if again := URL(out); again != out {
			t.Errorf("URL(%q) = %q, URL of that = %q", u, out, again)
		}
	})
}

// publishKeyRows are rule 4's key of a publish: or read: stream ID, and of
// an access-control one with m=publish: the last segment of the resource
// (the whole resource when it has one), cut as RTMPKey cuts a stream key
// (R-TP12).
var publishKeyRows = []struct{ in, want string }{
	{"srt://h:1?streamid=publish:live/abcdef", "srt://h:1?streamid=publish:live/abxxxxx"},
	{"srt://h:1?streamid=read:live/abcdef", "srt://h:1?streamid=read:live/abxxxxx"},
	{"srt://h:1?streamid=PUBLISH:live/abcdef", "srt://h:1?streamid=PUBLISH:live/abxxxxx"},
	{"srt://h:1?streamid=Read:live/abcdef", "srt://h:1?streamid=Read:live/abxxxxx"},
	// The token is hidden as before.
	{"srt://h:1?streamid=publish:live/cam?token=T", "srt://h:1?streamid=publish:live/caxxxxx?token=xxxxx"},
	{"srt://h:1?streamid=publish:cams/cam1?token=abc&latency=200", "srt://h:1?streamid=publish:cams/caxxxxx?token=xxxxx&latency=200"},
	// A key of up to 2 characters is hidden whole, and so is the mask.
	{"srt://h:1?streamid=publish:live/ab", "srt://h:1?streamid=publish:live/xxxxx"},
	{"srt://h:1?streamid=read:live/a", "srt://h:1?streamid=read:live/xxxxx"},
	// Trailing slashes go with the key; the last segment is the key.
	{"srt://h:1?streamid=publish:live/abcdef//", "srt://h:1?streamid=publish:live/abxxxxx"},
	{"srt://h:1?streamid=publish:a/b/cdef", "srt://h:1?streamid=publish:a/b/cdxxxxx"},
	{"srt://h:1?streamid=publish:/abcdef", "srt://h:1?streamid=publish:/abxxxxx"},
	// MediaMTX's credentials after the path, and its path's key.
	{"srt://h:1?streamid=publish:live/abcdef:user:pw", "srt://h:1?streamid=publish:live/abxxxxx:user:xxxxx"},
	{"srt://h:1?streamid=read:live/abcdef:user", "srt://h:1?streamid=read:live/abxxxxx:user"},
	// Characters, not bytes, and the stream ID walked once decoded.
	{"srt://h:1?streamid=publish:live/%C3%A9%C3%A9key", "srt://h:1?streamid=publish:live/%C3%A9%C3%A9xxxxx"},
	{"srt://h:1?streamid=publish%3Alive%2Fabcdef", "srt://h:1?streamid=publish%3Alive%2Fabxxxxx"},
	{"srt://h:1?streamid=%23!::publish:live/abcdef", "srt://h:1?streamid=%23!::publish:live/abxxxxx"},
	// A value of rule 3 in the key joins its span.
	{"srt://h:1?streamid=publish:live/token=abc", "srt://h:1?streamid=publish:live/toxxxxx"},
	// After the pair name in any case.
	{"srt://h:1?latency=1&StreamID=publish:live/abcdef", "srt://h:1?latency=1&StreamID=publish:live/abxxxxx"},
	// A resource of one segment is its own key (fix round 1).
	{"srt://h:1?streamid=publish:abcdef", "srt://h:1?streamid=publish:abxxxxx"},
	{"srt://h:1?streamid=publish:cam", "srt://h:1?streamid=publish:caxxxxx"},
	{"srt://h:1?streamid=read:live/", "srt://h:1?streamid=read:lixxxxx"},
	{"srt://h:1?streamid=read:ab?token=T", "srt://h:1?streamid=read:xxxxx?token=xxxxx"},
	// The access-control form with m=publish: each r value's key, cut at
	// its '?' (fix round 1).
	{"srt://h:1?streamid=%23!::r=live/abcdef,m=publish", "srt://h:1?streamid=%23!::r=live/abxxxxx,m=publish"},
	{"srt://h:1?streamid=%23!::m=publish,r=cams/cam1?token=abc", "srt://h:1?streamid=%23!::m=publish,r=cams/caxxxxx?token=xxxxx"},
	{"srt://h:1?streamid=%23!::r=abcdef,M=Publish", "srt://h:1?streamid=%23!::r=abxxxxx,M=Publish"},
	{"srt://h:1?streamid=%23!::R=live/ab,m=publish,t=stream", "srt://h:1?streamid=%23!::R=live/xxxxx,m=publish,t=stream"},
	{"srt://h:1?streamid=%23!::r=a/bcd,r=e/fgh//,m=publish", "srt://h:1?streamid=%23!::r=a/bcxxxxx,r=e/fgxxxxx,m=publish"},
	{"srt://h:1?streamid=%23!::r=live/abcdef,m=publisher", "srt://h:1?streamid=%23!::r=live/abxxxxx,m=publisher"},
	{"srt://h:1?streamid=%23!::m=request,r=live/abcdef,m=publish", "srt://h:1?streamid=%23!::m=request,r=live/abxxxxx,m=publish"},
	{"srt://h:1?streamid=%23%21%3A%3Ar%3Dlive%2Fabcdef%2Cm%3Dpublish", "srt://h:1?streamid=%23%21%3A%3Ar%3Dlive%2Fabxxxxx%2Cm%3Dpublish"},
	{"srt://h:1?streamid=%23!::r=live/abcdef,m=publish,u=user,s=S3CR3T", "srt://h:1?streamid=%23!::r=live/abxxxxx,m=publish,u=user,s=xxxxx"},
}

// publishKeptRows are stream IDs whose resource rule 4 keeps: a play
// request's (no m, or an m that does not start with publish), and an
// empty publish: resource.
var publishKeptRows = []string{
	"srt://h:1?streamid=live/abcdef",
	"srt://h:1?streamid=%23!::r=live/abcdef",
	"srt://h:1?streamid=%23!::r=live/abcdef,m=request",
	"srt://h:1?streamid=%23!::r=live/abcdef,xm=publish",
	"srt://h:1?streamid=publish:",
	"srt://h:1?streamid=publish:///",
	"srt://h:1?streamid=publisher:live/abcdef",
	"srt://h:1/publish:live/abcdef",
	"srt://h:1?r=live/abcdef&m=publish",
}

func TestRedactPublishStreamID(t *testing.T) {
	for _, r := range publishKeyRows {
		got := URL(r.in)
		assert.Equal(t, r.want, got, r.in)
		assert.True(t, Masked(got), got)
		assert.False(t, Masked(r.in), r.in)
		assert.Equal(t, got, URL(got), "URL of %q", got)
	}
	for _, x := range publishKeptRows {
		assert.Equal(t, x, URL(x), x)
		assert.False(t, Masked(x), x)
	}
	// A key hidden as RTMPKey hides the same name of an RTMP URL.
	assert.Equal(t, "rtmp://h/live/abxxxxx", URL("rtmp://h/live/abcdef"))
}

func TestURLShortStreamKeyIdempotent(t *testing.T) {
	for _, x := range []string{"rtmp://h/live/ab", "rtmp:///0", "rtmps://h/live/s"} {
		once := URL(x)
		assert.True(t, Masked(once), once)
		assert.Equal(t, once, URL(once), x)
	}
}

func TestURLEmptyAuthorityKeepsScheme(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"srt://?token=t", "srt://?token=xxxxx"},
		{"a://#pass=", "a://#pass=xxxxx"},
	} {
		got := URL(c.in)
		assert.Equal(t, c.want, got, c.in)
		assert.True(t, Masked(got), got)
		assert.Equal(t, got, URL(got))
	}
	assert.Equal(t, "srt:?mode=listener", URL("srt://?mode=listener"), "nothing hidden: as at HEAD")
}

// nestedRows are URLs that hold another URL (final review, finding 1): in
// a query value, in the path, in the fragment or in an opaque part, raw or
// percent-encoded. A raw one is redacted where it stands; an encoded one
// that has something to hide takes its whole value.
var nestedRows = []struct{ in, want string }{
	{"http://gw/fetch?url=rtsp://admin:" + vSecret + "@cam/s", "http://gw/fetch?url=rtsp://admin:xxxxx@cam/s"},
	{"http://gw/fetch?url=rtsp%3A%2F%2Fadmin%3A" + vSecret + "%40cam%2Fs", "http://gw/fetch?url=xxxxx"},
	{"http://gw/fetch?url=rtsp%3a%2f%2fadmin%3a" + vSecret + "%40cam%2fs&x=1", "http://gw/fetch?url=xxxxx&x=1"},
	{"http://gw/fetch?a=1&url=rtsp://admin:" + vSecret + "@cam/s&b=2", "http://gw/fetch?a=1&url=rtsp://admin:xxxxx@cam/s&b=2"},
	{"http://gw/fetch?rtsp://admin:" + vSecret + "@cam/s", "http://gw/fetch?rtsp://admin:xxxxx@cam/s"},
	{"http://gw/fetch?url=rtmp://h/live/" + vStreamKey, "http://gw/fetch?url=rtmp://h/live/skxxxxx"},
	{"http://gw/fetch?url=https://c/x.m3u8?token=" + vSecret, "http://gw/fetch?url=https://c/x.m3u8?token=xxxxx"},
	// What the escaped '=' rule hides of an encoded URL stays as it was shown.
	{"http://gw/fetch?url=https%3A%2F%2Fc%2Fx.m3u8%3Ftoken%3D" + vSecret, "http://gw/fetch?url=https%3A%2F%2Fc%2Fx.m3u8%3Ftoken%3Dxxxxx"},
	{"http://gw/fetch?url=https%3A%2F%2Fu%3A" + vSecret + "%40c%2Fx.m3u8%3Ftoken%3D" + vSecret, "http://gw/fetch?url=xxxxx"},
	{"http://gw/proxy/rtsp://admin:" + vSecret + "@cam/s", "http://gw/proxy/rtsp://admin:xxxxx@cam/s"},
	{"http://gw/proxy/rtsp%3A%2F%2Fadmin%3A" + vSecret + "%40cam%2Fs", "http://gw/proxy/xxxxx"},
	{"http://gw/proxy/rtsp%3A//admin:" + vSecret + "@cam/s", "http://gw/proxy/xxxxx"},
	{"http://gw/proxy/cam1-rtsp%3A%2F%2Fadmin%3A" + vSecret + "%40cam%2Fs", "http://gw/proxy/xxxxx"},
	{"http://gw/x#rtsp://admin:" + vSecret + "@cam/s", "http://gw/x#rtsp://admin:xxxxx@cam/s"},
	{"http://gw/x#u=rtsp%3A%2F%2Fadmin%3A" + vSecret + "%40cam%2Fs", "http://gw/x#u=xxxxx"},
	{"rtsp://a/b%20rtsp://u:" + vSecret + "@h/s", "rtsp://a/b%20rtsp://u:xxxxx@h/s"},
	{"rtsp://a/b?x=1%20rtsp://u:" + vSecret + "@h/s", "rtsp://a/b?x=1%20rtsp://u:xxxxx@h/s"},
	{"http://gw/a/http://b/c/rtsp://u:" + vSecret + "@h/s", "http://gw/a/http://b/c/rtsp://u:xxxxx@h/s"},
	{"http://gw/key=rtsp://u:" + vSecret + "@h/s", "http://gw/key=xxxxx//u:xxxxx@h/s"},
	{"http://gw/fetch?token=rtsp://u:" + vSecret + "@h/s", "http://gw/fetch?token=xxxxx"},
	{"http://gw/fetch?url=rtsp://admin:" + vSecret + "@cam:port/s", "http://gw/fetch?url=xxxxx"},
	{"rtmp://h/app/rtsp://u:" + vSecret + "@c/stream", "rtmp://h/app/rtsp://u:xxxxx@c/stxxxxx"},
	{"x:rtsp://u:" + vSecret + "@h/s", "x:rtsp://u:xxxxx@h/s"},
}

// nestedPlain are URLs that hold another URL with nothing to hide: they
// keep their bytes.
var nestedPlain = []string{
	"http://gw/fetch?url=udp://239.0.0.1:1234",
	"http://gw/fetch?url=http%3A%2F%2Fexample.com%2Flive.m3u8",
	"http://gw/proxy/http://example.com/live.m3u8",
	"http://gw/x#see=https://example.com/docs",
	"http://gw/fetch?next=%2Fhome&url=HTTP://Example.com/a%20b",
}

// A name runs back to the previous '=', so base64 padding after a value
// that ends in a secret name is over-masked (frozen exception 5).
func TestURLOverMasksPadding(t *testing.T) {
	assert.Equal(t, "http://h/x?data=abcKEY=xxxxx", URL("http://h/x?data=abcKEY=="))
	assert.Equal(t, "http://h/x?data=abcKEY=xxxxx", URL("http://h/x?data=abcKEY="))
	assert.Equal(t, "http://h/x?v=YWJjZGVmZ2hrZXk=", URL("http://h/x?v=YWJjZGVmZ2hrZXk="), "padding after no secret name")
}

func TestURLNested(t *testing.T) {
	for _, r := range nestedRows {
		got := URL(r.in)
		assert.Equal(t, r.want, got, r.in)
		assert.NotContains(t, got, vSecret, r.in)
		assert.False(t, Masked(r.in), r.in)
		assert.True(t, Masked(r.want), r.want)
		assert.Equal(t, r.want, URL(r.want), "URL of %q", r.want)
	}
	for _, x := range nestedPlain {
		assert.Equal(t, x, URL(x))
		assert.False(t, Masked(x), x)
	}
	// URLs nested deeper than maxNest are not read: the value goes whole.
	deep := "http://a/"
	for range maxNest + 1 {
		deep += "http://b/"
	}
	got := URL(deep + "rtsp://u:" + vSecret + "@h/s")
	assert.NotContains(t, got, vSecret)
	assert.True(t, Masked(got), got)
	assert.Equal(t, got, URL(got))
}

// The work on a URL grows with its length: a long name of bytes that are
// no letters, and a long run of '=', were once read again for each byte
// (found by FuzzRedactedURL: 2.8 s for a 4 KiB URL). The check is on
// growth, not on a time: a URL 8 times as long takes about 8 times as
// long (64 times, were the work quadratic; the bound is 32), whatever the race detector,
// coverage or a busy machine make of the time itself. Each size is timed
// a few times and the best counts; a shape is tried again before it
// fails. URLs after '#' cost a few times more per byte than the other
// shapes (each of the 8 levels read parses what is left), and grow the
// same way.
func TestURLIsLinear(t *testing.T) {
	const n, times, bound = 4 << 10, 8, 32.0
	for name, shape := range map[string]func(n int) string{
		"a long name of other bytes": func(n int) string { return "a://h/?\x90!!" + strings.Repeat("\xc9", n) + "!!=a://% a://0" },
		"a run of pairs":             func(n int) string { return "a://h/?" + strings.Repeat("a=b=", n/4) },
		"nested URLs":                func(n int) string { return "a://h/" + strings.Repeat("a://b/", n/6) + "rtsp://u:" + vSecret + "@h/s" },
		"escaped nested URLs":        func(n int) string { return "a://h/" + strings.Repeat("x%3A//y/", n/8) },
		"URLs after '#'":             func(n int) string { return "a://h/#" + strings.Repeat("a://b#", n/6) },
		// Cheap per byte: 8 times the length of the others, so that the
		// small one is timed in milliseconds, not microseconds.
		"nested runs with no scheme": func(n int) string { return "a://h/x?u=" + strings.Repeat("\xc9://", 2*n) + "@" },
	} {
		best := func(u string) time.Duration {
			d := time.Duration(1 << 62)
			for range 5 {
				start := time.Now()
				out := URL(u)
				Masked(out)
				Masked(u)
				d = min(d, time.Since(start))
				assert.NotContains(t, out, vSecret, name)
			}
			return d
		}
		small, large := shape(n), shape(times*n)
		ratio := 0.0
		for range 4 {
			a, b := best(small), best(large)
			ratio = float64(b) / float64(a)
			t.Logf("%s: %d bytes in %s, %d bytes in %s: %.1f times", name, len(small), a, len(large), b, ratio)
			if ratio < bound {
				break
			}
		}
		assert.Less(t, ratio, bound, "%s: the work grows faster than the URL", name)
	}
}

// literalRows are whole fields that hold nothing to hide (R-V15):
// URLWhole and Value return them as they are written, although some do
// not parse; URL, which may be handed a cut piece, keeps HEAD's output.
var literalRows = []struct{ in, url string }{
	{"movies://clips/a.mp4", "movies://clips/a.mp4"},
	{"movies://Phim Hay/tập 1.mp4", Invalid},
	{"Movies://a b/c.ts", Invalid},
	{"x://a:b/c.ts", Invalid},
}

// notLiteralRows are URLs the old rules still read, with what HEAD's
// URL returns for each: a hidden value, an escape, a network scheme, an
// RTMP stream key, a second "://", and the strings that broke R-V15's
// first wording.
var notLiteralRows = []struct{ in, want string }{
	{"gopher://u:" + vPW + "@h/x", "gopher://u:xxxxx@h/x"},
	{"vod://a/key=1.mp4", "vod://a/key=xxxxx"},
	{"movies://a?token=t", "movies://a?token=xxxxx"},
	{"movies://a/b%20c.ts", "movies://a/b%20c.ts"},
	{"http://h/a b", "http://h/a%20b"},
	{"rtmp://h/live/key", "rtmp://h/live/kexxxxx"},
	{"movies://a/rtsp://u:p@cam/s", "movies://a/rtsp://u:xxxxx@cam/s"},
	{"a?token=abc&b://c", "a?token=xxxxx&b://c"},
	{"password=hunter2&x://y", Invalid},
	{"see rtmp://h/app/streamkey", Invalid},
	{"0#a=key=v://x", Mask},
	{"rtmps+insecure+insecure://h/app/streamkey", "rtmps+insecure+insecure://h/app/stxxxxx"},
}

func TestURLLiteral(t *testing.T) {
	for _, r := range literalRows {
		assert.True(t, literal(r.in), r.in)
		assert.Equal(t, r.in, URLWhole(r.in), r.in)
		assert.Equal(t, r.in, Value(r.in, true), r.in)
		assert.Equal(t, r.in, Value(r.in, false), r.in)
		assert.Equal(t, " "+r.in+" ", Value(" "+r.in+" ", true), "a whole field around white space: %q", r.in)
		assert.Equal(t, r.url, URL(r.in), "URL as at HEAD: %q", r.in)
	}
	for _, r := range notLiteralRows {
		assert.False(t, literal(r.in), r.in)
		assert.Equal(t, r.want, URL(r.in), r.in)
		assert.Equal(t, r.want, URLWhole(r.in), r.in)
	}
	for _, s := range []string{
		"", "movies", "movies:/a", "://a", "1a://b", "-a://b", "a_b://c", "a.b://c", "a b://c", "a+b://c",
		"HTTP://h/a b", "Rtmp://h/a", "file://a b", "copy://a b", "srt://a b", "movies://a/b#c", "movies://a/b=c",
		// Control characters, separators, bidi controls and invalid UTF-8
		// (fix round 1, M1).
		"movies://a\tb", "movies://a\nb", "movies://a\x00b", "movies://a\x7fb", "movies://a\u0085b",
		"movies://a\u2028b", "movies://a\u2029b", "movies://a\u202eb", "movies://a\u2066b", "movies://a\u200fb",
		"movies://a\u061cb", "movies://a\xffb", "movies://a\xe1\xbab",
	} {
		assert.False(t, literal(s), "%q", s)
	}
	assert.True(t, literal("a-1://"), "an empty rest holds nothing to hide")
	assert.True(t, literal("movies://a\u00a0b"), "a no-break space is no control")
}

// FuzzLiteralHidesNothing checks R-V15: for every string literal accepts
// that URL's rules read, they hide nothing in it: URL gives net/url's own
// writing of it (text with nothing hidden), so showing it as written shows
// no secret.
func FuzzLiteralHidesNothing(f *testing.F) {
	for _, r := range literalRows {
		f.Add(r.in)
	}
	for _, r := range notLiteralRows {
		f.Add(r.in)
	}
	f.Add("movies://a/" + Mask)
	f.Add("A://\x83")
	f.Add("XXXXX://")
	f.Fuzz(func(t *testing.T, s string) {
		if !literal(s) {
			return
		}
		out, _ := redactURL(s)
		if out == Invalid {
			return
		}
		u, err := url.Parse(s)
		if err != nil {
			t.Fatalf("literal %q: URL read it as %q, url.Parse fails: %v", s, out, err)
		}
		if want := text(s, u, false); out != want {
			t.Errorf("literal %q: URL gives %q, not net/url's %q", s, out, want)
		}
	})
}

func TestNetworkScheme(t *testing.T) {
	for _, s := range []string{
		"rtmp", "rtmps", "rtsp", "rtsps", "srt", "udp", "http", "https", "copy", "file",
		"rtmp+insecure", "rtmps+insecure", "rtsp+insecure", "rtsps+insecure", "http+insecure", "https+insecure",
	} {
		assert.True(t, NetworkScheme(s), s)
		assert.True(t, NetworkScheme(strings.ToUpper(s)), s)
	}
	assert.True(t, NetworkScheme("Https"))
	for _, s := range []string{"movies", "gopher", "rtmpx", "", "srt+insecure", "rtmp+insecure+insecure"} {
		assert.False(t, NetworkScheme(s), s)
	}
}

// noAuthorityRows are rule 6's strings: a network or RTMP scheme whose rest
// net/url reads with no authority, so that no other rule finds its
// userinfo (final wave I3).
var noAuthorityRows = []struct{ in, want string }{
	{"rtsp:/user:" + vPW + "@h/x?y=://", "rtsp:xxxxx"},
	{"rtsp:/user:" + vPW + "@h/x", "rtsp:xxxxx"},
	{"RTSP:user:" + vPW + "@h/x", "rtsp:xxxxx"},
	{"srt:h?" + kPass + "=" + vSecret, "srt:xxxxx"},
	{"rtmps+insecure:/h/app/" + vStreamKey, "rtmps+insecure:xxxxx"},
	{"http:/u:" + vPW + "@h/x?a=http://b", "http:xxxxx"},
	{"https+insecure:/u:" + vPW + "@h/x", "https+insecure:xxxxx"},
	{"file:/srv/" + vSecret + ".ts", "file:xxxxx"},
	// An empty authority with the userinfo in the path (residual round,
	// N1).
	{"rtsp:///user:" + vPW + "@h/x", "rtsp:xxxxx"},
	{"http:///u:" + vPW + "@h/x", "http:xxxxx"},
	{"rtmps:///u:" + vPW + "@h/live/" + vStreamKey, "rtmps:xxxxx"},
	{"rtsp://@/u:" + vPW + "@h/x", "rtsp:xxxxx"},
	{"RTSP://:554/u:" + vPW + "@h/x?a=b", "rtsp:xxxxx"},
}

// queryOnlyRows are a network scheme and ':' followed by '?' or '#': rules
// 2 to 4 read them although they hold no "://" (residual round, N1).
var queryOnlyRows = []struct{ in, want string }{
	{"srt:?mode=caller&" + kPass + "=" + vSecret, "srt:?mode=caller&" + kPass + "=xxxxx"},
	{"udp:?" + kPass + "=" + vSecret, "udp:?" + kPass + "=xxxxx"},
	{"rtsp:?x=1&password=" + vSecret, "rtsp:?x=1&password=xxxxx"},
	{"srt:?streamid=publish:cams/" + vStreamKey, "srt:?streamid=publish:cams/skxxxxx"},
	{"http:#token=" + vSecret, "http:#token=xxxxx"},
}

// nestedBareRows are network URLs without "//" nested in a URL's query,
// path or fragment, or after white space in one field: their rest is
// hidden as rule 6 hides it (residual round, N2).
var nestedBareRows = []struct{ in, want string }{
	{"http://h/x.m3u8?u=rtsp:/user:" + vPW + "@h/x", "http://h/x.m3u8?u=rtsp:xxxxx"},
	{"http://h/x?u=http:/u:" + vPW + "@h", "http://h/x?u=http:xxxxx"},
	{"http://h/x?a=1&u=srt:h?" + kPass + "=" + vSecret + "&b=2", "http://h/x?a=1&u=srt:xxxxx&b=2"},
	{"http://h/x?u=rtsp%3A%2Fuser%3A" + vPW + "%40h", "http://h/x?u=rtsp%3Axxxxx"},
	{"http://h/a/rtsp:/u:" + vPW + "@h/x#f", "http://h/a/rtsp:xxxxx#f"},
	{"http://h/x#u=rtsp:/u:" + vPW + "@h", "http://h/x#u=rtsp:xxxxx"},
	{"rtsp://a/b rtsp:/u:" + vPW + "@h", "rtsp://a/b%20rtsp:xxxxx"},
}

func TestURLQueryOnlyAndNestedBare(t *testing.T) {
	for _, rows := range [][]struct{ in, want string }{queryOnlyRows, nestedBareRows} {
		for _, r := range rows {
			got := URL(r.in)
			assert.Equal(t, r.want, got, r.in)
			assert.Equal(t, r.want, URLWhole(r.in), r.in)
			assert.NotContains(t, Value(r.in, true), vPW+"@", r.in)
			assert.NotContains(t, Value(r.in, true), vSecret, r.in)
			assert.NotContains(t, got, vPW+"@", r.in)
			assert.NotContains(t, got, vSecret, r.in)
			assert.False(t, Masked(r.in), r.in)
			assert.True(t, Masked(got), got)
			assert.Equal(t, got, URL(got), "URL of %q", got)
		}
	}
	// What holds no credential is kept.
	for _, x := range []string{
		"srt:?mode=listener", "udp://@:5000", "http://h/x?next=http:/home", "http://h/live/rtsp:cam",
		"http://h/x?u=movies:/a@b", "rtsp://h/x?u=rtsp:",
	} {
		assert.Equal(t, x, URL(x), x)
		assert.False(t, Masked(x), x)
	}
}

// A whole field with white space around a network URL without "//" is
// judged trimmed: the bare mask when that hides something (residual
// round, N1).
func TestURLWholeTrimsBare(t *testing.T) {
	for _, x := range []string{
		" rtsp:/user:" + vPW + "@h/x", "rtsp:/user:" + vPW + "@h/x ", "\trtsp:/u:" + vPW + "@h",
		" srt:?" + kPass + "=" + vSecret,
	} {
		assert.Equal(t, Mask, URLWhole(x), "%q", x)
		assert.Equal(t, Mask, Value(x, true), "%q", x)
	}
	assert.Equal(t, " srt:?mode=listener", URLWhole(" srt:?mode=listener"), "nothing to hide")
	assert.Equal(t, " movies:/a", URLWhole(" movies:/a"))
	// With "//" net/url cannot read it at all.
	assert.Equal(t, Invalid, URLWhole(" rtsp:///u:"+vPW+"@h"))
}

// BareURL is the words a log scrubber hands URL (residual round).
func TestBareURL(t *testing.T) {
	for _, w := range []string{"rtsp:/u:p@h", "srt:?passphrase=s", "RTMP:h/app?token=t", "http:#token=t"} {
		assert.True(t, BareURL(w), w)
	}
	// A "//" word is a token of the "://" pass, which URL reads whole.
	for _, w := range []string{"rtsp://u:p@h", "http:///u:p@h", "rtsp:", "udp:5000", "http:", "movies:/a@b", "rtsp:session", "x"} {
		assert.False(t, BareURL(w), w)
	}
}

// noAuthorityKept are strings rule 6 leaves to the other rules: no network
// scheme, nothing after the ':', or a rest that starts with "//", '?' or
// '#' (what URL writes for an empty authority, so that URL of its own
// result changes nothing).
var noAuthorityKept = []struct{ in, want string }{
	{"movies:/a/b", "movies:/a/b"},
	{"gopher:/u:p@h", "gopher:/u:p@h"},
	{"rtsp:", "rtsp:"},
	{"srt:?mode=listener", "srt:?mode=listener"},
	{"srt:#frag", "srt:#frag"},
	{"srt://?mode=listener", "srt:?mode=listener"},
	{"1rtsp:/u:p@h", "1rtsp:/u:p@h"},
	{" rtsp:/u:p@h", " rtsp:/u:p@h"},
}

func TestURLNoAuthority(t *testing.T) {
	for _, r := range noAuthorityRows {
		got := URL(r.in)
		assert.Equal(t, r.want, got, r.in)
		assert.Equal(t, r.want, URLWhole(r.in), r.in)
		assert.Equal(t, r.want, Value(r.in, true), r.in)
		spaced := Value(" "+r.in+" ", true)
		assert.NotContains(t, spaced, vPW+"@", "white space around it: %q", r.in)
		assert.NotContains(t, spaced, vSecret, "white space around it: %q", r.in)
		if !strings.Contains(r.in, "//") {
			assert.Equal(t, Mask, spaced, "white space around it: %q", r.in)
		}
		assert.NotContains(t, got, vPW+"@", r.in)
		assert.NotContains(t, got, vSecret, r.in)
		assert.NotContains(t, got, vStreamKey[2:], r.in)
		assert.False(t, Masked(r.in), r.in)
		assert.True(t, Masked(got), got)
		assert.Equal(t, got, URL(got), "URL of %q", got)
	}
	for _, r := range noAuthorityKept {
		assert.Equal(t, r.want, URL(r.in), r.in)
		assert.False(t, Masked(r.in), r.in)
	}
	assert.True(t, Masked("rtsp:"+Mask))
	assert.False(t, Masked("rtsp:a"+Mask), "only the whole rest is the mask")
	// URL of what URL wrote from a URL with an empty authority is that
	// text: rule 6 never reads it.
	for _, x := range []string{"srt://?mode=listener", "rtsp://#x", "http://?a=b://c"} {
		once := URL(x)
		assert.Equal(t, once, URL(once), x)
	}
}

// fragStreamIDRows are access-control stream IDs whose '#' was written as
// it is, so that net/url reads them as the fragment: rule 4 hides their key
// there too (final wave M1).
var fragStreamIDRows = []struct{ in, want string }{
	{"srt://h:1?streamid=#!::r=cams/" + vStreamKey + ",m=publish", "srt://h:1?streamid=#!::r=cams/skxxxxx,m=publish"},
	{"srt://h:1#!::m=publish,r=cams/" + vStreamKey + "?token=" + vSecret, "srt://h:1#!::m=publish,r=cams/skxxxxx?token=xxxxx"},
	{"srt://h:1?streamid=#!::r=live/x,u=u,s=" + vSecret, "srt://h:1?streamid=#!::r=live/x,u=u,s=xxxxx"},
	{"srt://h:1?streamid=#%21::r=cams/" + vStreamKey + ",m=publish", "srt://h:1?streamid=#%21::r=cams/skxxxxx,m=publish"},
}

func TestURLFragmentStreamID(t *testing.T) {
	for _, r := range fragStreamIDRows {
		got := URL(r.in)
		assert.Equal(t, r.want, got, r.in)
		assert.Equal(t, r.want, URLWhole(r.in), r.in)
		assert.NotContains(t, got, vStreamKey[2:], r.in)
		assert.NotContains(t, got, vSecret, r.in)
		assert.False(t, Masked(r.in), r.in)
		assert.True(t, Masked(got), got)
		assert.Equal(t, got, URL(got), "URL of %q", got)
	}
	// A play request's fragment keeps its resource.
	assert.Equal(t, "srt://h:1#!::r=live/abcdef", URL("srt://h:1#!::r=live/abcdef"))
}
