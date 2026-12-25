package sessions

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

const rtok = "1767225600.v1.abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ_-"

func TestRewriteM3U8(t *testing.T) {
	q := "?token=" + rtok
	for _, c := range []struct{ name, in, want string }{
		{
			"media playlist",
			"#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.000,\n5.ts\n#EXTINF:2.000,title\n6.ts\n#EXT-X-ENDLIST\n",
			"#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.000,\n5.ts" + q + "\n#EXTINF:2.000,title\n6.ts" + q + "\n#EXT-X-ENDLIST\n",
		},
		{
			"master",
			"#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"a,1\",URI=\"a1.m3u8\",DEFAULT=YES\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=1000,CODECS=\"avc1.64001f,mp4a.40.2\",AUDIO=\"aud\"\nv0.m3u8\n",
			"#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"a,1\",URI=\"a1.m3u8" + q + "\",DEFAULT=YES\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=1000,CODECS=\"avc1.64001f,mp4a.40.2\",AUDIO=\"aud\"\nv0.m3u8" + q + "\n",
		},
		{
			"an empty URI attribute",
			"#EXT-X-MEDIA:TYPE=AUDIO,URI=\"\"\n",
			"#EXT-X-MEDIA:TYPE=AUDIO,URI=\"\"\n",
		},
		{
			"map",
			"#EXT-X-MAP:URI=\"init-0-1.mp4\"\n0-5.m4s\n",
			"#EXT-X-MAP:URI=\"init-0-1.mp4" + q + "\"\n0-5.m4s" + q + "\n",
		},
		{
			"parts and preload hint",
			"#EXT-X-PART:DURATION=0.5,URI=\"0-5.0.m4s\",INDEPENDENT=YES\n#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"0-5.1.m4s\"\n",
			"#EXT-X-PART:DURATION=0.5,URI=\"0-5.0.m4s" + q + "\",INDEPENDENT=YES\n#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"0-5.1.m4s" + q + "\"\n",
		},
		{
			"a query already, as the DVR master writes",
			"#EXT-X-STREAM-INF:BANDWIDTH=1\nindex.m3u8?from=1700000000&to=1700003600\n#EXT-X-MAP:URI=\"init.mp4?e=1\"\n",
			"#EXT-X-STREAM-INF:BANDWIDTH=1\nindex.m3u8?from=1700000000&to=1700003600&token=" + rtok + "\n#EXT-X-MAP:URI=\"init.mp4?e=1&token=" + rtok + "\"\n",
		},
		{
			"absolute and network-path URIs",
			"https://cdn.example/5.ts\n//cdn.example/6.ts\n#EXT-X-MAP:URI=\"http://x/i.mp4\"\nskd:x\n",
			"https://cdn.example/5.ts\n//cdn.example/6.ts\n#EXT-X-MAP:URI=\"http://x/i.mp4\"\nskd:x\n",
		},
		{
			"a fragment",
			"5.ts#t=1\n",
			"5.ts" + q + "#t=1\n",
		},
		{
			"CRLF kept",
			"#EXTM3U\r\n#EXT-X-MAP:URI=\"i.mp4\"\r\n#EXTINF:2,\r\n5.ts\r\n",
			"#EXTM3U\r\n#EXT-X-MAP:URI=\"i.mp4" + q + "\"\r\n#EXTINF:2,\r\n5.ts" + q + "\r\n",
		},
		{
			"blank lines kept, the last one too",
			"#EXTM3U\n\n5.ts\n \n\n",
			"#EXTM3U\n\n5.ts" + q + "\n \n\n",
		},
		{
			"no final line end",
			"#EXTM3U\n5.ts",
			"#EXTM3U\n5.ts" + q,
		},
		{
			"blanks around a URI stay",
			"  5.ts \t\n",
			"  5.ts" + q + " \t\n",
		},
		{
			"a comment with URI= in prose",
			"# see URI=\"x.ts\" and \"URI=\"y.ts\"\n#EXTINF:2,a \"URI=\"z\"\n#EXT-X-FOO:NOTE=\"a\",X URI=\"b\"\n",
			"# see URI=\"x.ts\" and \"URI=\"y.ts\"\n#EXTINF:2,a \"URI=\"z\"\n#EXT-X-FOO:NOTE=\"a\",X URI=\"b\"\n",
		},
		{
			"a tag without attributes, and an unterminated value",
			"#EXTM3U\n#EXT-X-FOO:NOTE=\"open\n#EXT-X-BAR:A=1,B\n#EXT-X-URI\n",
			"#EXTM3U\n#EXT-X-FOO:NOTE=\"open\n#EXT-X-BAR:A=1,B\n#EXT-X-URI\n",
		},
		{
			"URI as a value or in a value is no attribute",
			"#EXT-X-FOO:NOTE=\"SERVER-URI=x\",KIND=URI\n",
			"#EXT-X-FOO:NOTE=\"SERVER-URI=x\",KIND=URI\n",
		},
		{
			"blanks around the URI name",
			"#EXT-X-MAP: URI =\"i.mp4\"\n",
			"#EXT-X-MAP: URI =\"i.mp4" + q + "\"\n",
		},
		{
			"a key URI",
			"#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\",IV=0x1\n",
			"#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin" + q + "\",IV=0x1\n",
		},
	} {
		got, err := rewrite(nil, []byte(c.in), rtok, false)
		require.NoError(t, err, c.name)
		assert.Equal(t, c.want, string(got), c.name)
	}

	// What the token would not reach is refused, not served without it.
	for name, in := range map[string]string{
		"SERVER-URI":          "#EXT-X-CONTENT-STEERING:SERVER-URI=\"steer.json\"\n",
		"X-ASSET-URI":         "#EXT-X-DATERANGE:ID=\"ad\",CLASS=\"com.apple.hls.interstitial\",X-ASSET-URI=\"ad.m3u8\"\n",
		"after a URI":         "#EXT-X-FOO:URI=\"a.m3u8\",X-SOME-URI=\"x\"\n",
		"unquoted URI":        "#EXT-X-MAP:URI=i.mp4\n",
		"unterminated URI":    "#EXT-X-MAP:URI=\"i.mp4\n",
		"URI without a value": "#EXT-X-MAP:BYTERANGE=\"1@0\",URI=\n",
	} {
		_, err := rewrite(nil, []byte(in), rtok, false)
		require.ErrorIs(t, err, errRewriteAttr, name)
		assert.NotContains(t, err.Error(), rtok, name)
	}
}

func TestRewriteMPD(t *testing.T) {
	q := "?token=" + rtok
	for _, c := range []struct{ name, in, want string }{
		{
			"segment template",
			`<?xml version="1.0"?>` + "\n" + `<MPD><Period><AdaptationSet><SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s" initialization="init-$RepresentationID$.mp4" startNumber="5"/></AdaptationSet></Period></MPD>`,
			`<?xml version="1.0"?>` + "\n" + `<MPD><Period><AdaptationSet><SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s` + q + `" initialization="init-$RepresentationID$.mp4` + q + `" startNumber="5"/></AdaptationSet></Period></MPD>`,
		},
		{
			"a query already",
			`<SegmentTemplate media="s-$Number$.m4s?a=1&amp;b=2" initialization="i.mp4?a=1"/>`,
			`<SegmentTemplate media="s-$Number$.m4s?a=1&amp;b=2&amp;token=` + rtok + `" initialization="i.mp4?a=1&amp;token=` + rtok + `"/>`,
		},
		{
			"single quotes and blanks around =",
			"<SegmentTemplate\n\tmedia = 's.m4s'  initialization\t=\t\"i.mp4\" >",
			"<SegmentTemplate\n\tmedia = 's.m4s" + q + "'  initialization\t=\t\"i.mp4" + q + "\" >",
		},
		{
			"base URL, comments, CDATA and other attributes untouched",
			`<MPD mediaPresentationDuration="PT1S" xmlns:xlink="http://www.w3.org/1999/xlink"><!-- media="x" --><BaseURL>https://cdn/</BaseURL><BaseURL>sub/</BaseURL>` +
				`<![CDATA[ media="y" ]]><SegmentTemplate foo:media="z" indexRange="1-2" media="https://cdn/a.m4s" initialization="//cdn/i.mp4"/><UTCTiming value="https://t/?iso"/></MPD>`,
			`<MPD mediaPresentationDuration="PT1S" xmlns:xlink="http://www.w3.org/1999/xlink"><!-- media="x" --><BaseURL>https://cdn/</BaseURL><BaseURL>sub/</BaseURL>` +
				`<![CDATA[ media="y" ]]><SegmentTemplate foo:media="z" indexRange="1-2" media="https://cdn/a.m4s" initialization="//cdn/i.mp4"/><UTCTiming value="https://t/?iso"/></MPD>`,
		},
		{
			"bitstreamSwitching as a boolean",
			`<AdaptationSet bitstreamSwitching="true"><SegmentTemplate media="s.m4s" bitstreamSwitching='false'/></AdaptationSet>`,
			`<AdaptationSet bitstreamSwitching="true"><SegmentTemplate media="s.m4s` + q + `" bitstreamSwitching='false'/></AdaptationSet>`,
		},
		{
			"a > in a value",
			`<SegmentTemplate x="a>b" media="s.m4s"/>`,
			`<SegmentTemplate x="a>b" media="s.m4s` + q + `"/>`,
		},
	} {
		got, err := rewrite(nil, []byte(c.in), rtok, true)
		require.NoError(t, err, c.name)
		assert.Equal(t, c.want, string(got), c.name)
	}

	// The packager's own manifest: only media and initialization change.
	start := uint64(5)
	m := dash.MPD{Type: "dynamic", Periods: []dash.Period{{ID: "0", AdaptationSets: []dash.AdaptationSet{{
		ContentType: "video", MimeType: "video/mp4",
		SegmentTemplate: &dash.SegmentTemplate{Timescale: 90000, Initialization: "init-0-1.mp4", Media: "0-$Number$.m4s", StartNumber: &start},
		Representations: []dash.Representation{{ID: "0", Codecs: "avc1.64001f", Bandwidth: 1000}},
	}}}}}
	in := m.Encode()
	got, err := rewrite(nil, in, rtok, true)
	require.NoError(t, err)
	want := bytes.Replace(in, []byte(`"init-0-1.mp4"`), []byte(`"init-0-1.mp4`+q+`"`), 1)
	want = bytes.Replace(want, []byte(`"0-$Number$.m4s"`), []byte(`"0-$Number$.m4s`+q+`"`), 1)
	assert.Equal(t, string(want), string(got))
	assert.Equal(t, []string{"init-0-1.mp4" + q, "0-$Number$.m4s" + q}, mpdURIs(t, string(got)))

	for name, in := range map[string]string{
		"SegmentURL":         `<MPD><SegmentList><SegmentURL media="a.m4s"/></SegmentList></MPD>`,
		"prefixed":           `<MPD><d:SegmentURL media="a.m4s"/></MPD>`,
		"sourceURL":          `<MPD><Initialization sourceURL="i.mp4"/></MPD>`,
		"index":              `<MPD><SegmentTemplate media="a.m4s" index="i.sidx"/></MPD>`,
		"Location":           `<MPD><Location>https://x/m.mpd</Location></MPD>`,
		"xlink:href":         `<MPD><Period xlink:href="https://x/p.xml"/></MPD>`,
		"DOCTYPE":            `<!DOCTYPE MPD [<!ENTITY e "x">]><MPD/>`,
		"character ref":      `<SegmentTemplate media="a.m4s&#63;x=1"/>`,
		"unterminated":       `<MPD><SegmentTemplate media="a.m4s`,
		"unterminated tag":   `<MPD><SegmentTemplate media="a.m4s"`,
		"no value":           `<MPD a>`,
		"unquoted":           `<MPD a=b>`,
		"no name":            `< MPD>`,
		"no space":           `<MPD a="1"b="2">`,
		"comment open":       `<!-- x`,
		"end tag open":       `</MPD`,
		"empty name":         `<MPD ="1">`,
		"PatchLocation":      `<MPD><PatchLocation ttl="60">patch.mpp</PatchLocation></MPD>`,
		"bitstreamSwitching": `<MPD><SegmentTemplate media="a.m4s" bitstreamSwitching="bs-$RepresentationID$.mp4"/></MPD>`,
	} {
		_, err := rewrite(nil, []byte(in), rtok, true)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), rtok, name)
	}
}

func TestRewriteBounds(t *testing.T) {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:2\n")
	for i := range 20_000 {
		b.WriteString("#EXTINF:2.000,\n")
		b.WriteString(strconv.Itoa(1_000_000_000 + i))
		b.WriteString("-a-much-longer-segment-name.ts\n")
	}
	in := []byte(b.String())
	require.Greater(t, len(in), 1<<20-1)
	require.LessOrEqual(t, len(in), maxRewrite)
	got, err := rewrite(nil, in, rtok, false)
	require.NoError(t, err)
	assert.Equal(t, 20_000, bytes.Count(got, []byte("?token="+rtok+"\n")))
	assert.Equal(t, len(in)+20_000*len("?token="+rtok), len(got))

	_, err = rewrite(nil, make([]byte, maxRewrite+1), rtok, false)
	require.ErrorIs(t, err, errRewriteSize)
	_, err = rewrite(nil, make([]byte, maxRewrite+1), rtok, true)
	require.ErrorIs(t, err, errRewriteSize)
}

// unrewrite removes what rewrite adds.
func unrewrite(b []byte) []byte {
	for _, s := range []string{"&amp;token=", "&token=", "?token="} {
		b = bytes.ReplaceAll(b, []byte(s+rtok), nil)
	}
	return b
}

func FuzzRewrite(f *testing.F) {
	f.Add([]byte(hlsIndex), false)
	f.Add([]byte(cmafMaster), false)
	f.Add([]byte(cmafTrack), false)
	f.Add([]byte(cmafMPD), true)
	f.Add([]byte("#EXT-X-MAP:URI=\"a?b#c\"\r\nx#y\n\n"), false)
	f.Add([]byte(`<a media='x?y' initialization="i"><!-- c --><![CDATA[d]]><?p q?></a>`), true)
	f.Fuzz(func(t *testing.T, body []byte, mpd bool) {
		if bytes.Contains(body, []byte(rtok)) {
			return
		}
		got, err := rewrite(nil, body, rtok, mpd)
		if err != nil {
			return
		}
		if !bytes.Equal(unrewrite(got), body) {
			t.Fatalf("rewrite(%q) = %q", body, got)
		}
	})
}
