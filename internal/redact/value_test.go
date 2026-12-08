package redact

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The rules for a value that may hold several URLs came here from
// internal/config, whose tests still drive them through config.Mask; these
// are the rules by themselves.

func TestNextTokenAndTokens(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"no url here", nil},
		{"://x", nil},
		{"1://x", nil},
		// No scheme before "://", or none that starts with a letter, and
		// what follows may hold a credential: the token starts at "://",
		// which no URL reads, so it is hidden (İ://u:pw@h, 1://u:pw@h). A
		// placeholder holds none and stays text.
		{"\u0130://u:pw@h x", []string{"://u:pw@h"}},
		{"1://u:pw@h", []string{"://u:pw@h"}},
		{"\u0130://0:my pw@cam/s", []string{"://0:my"}},
		{"-://h/x?token=t", []string{"://h/x?token=t"}},
		{"://h/pass%3Dw", []string{"://h/pass%3Dw"}},
		{"see ://u:pw@h, a://b", []string{"://u:pw@h,", "a://b"}},
		{"write <vod_name>://<path in the VOD>; the VOD mounts are: a", nil},
		{"\u0130://u:pw a://b@h", []string{"a://b@h"}},
		{"\u0130://u:pw\nb@h", nil},
		{"a://", nil},
		{"udp://h:1", []string{"udp://h:1"}},
		{"see rtsp://u:pw@h/s now", []string{"rtsp://u:pw@h/s"}},
		{"url:rtsp://h/s", []string{"rtsp://h/s"}},
		{"9rtsp://h/s", []string{"rtsp://h/s"}},
		{"a+b.c-d://h x", []string{"a+b.c-d://h"}},
		{"a://b c://d\te://f\ng://h\ri://j\fk://l", []string{"a://b", "c://d", "e://f", "g://h", "i://j", "k://l"}},
		{"a://b/\u00a0c://d", []string{"a://b/\u00a0c://d"}},
		{":// a://b", []string{"a://b"}},
	} {
		var got []string
		for _, s := range Tokens(c.in) {
			got = append(got, c.in[s.At:s.End])
		}
		assert.Equal(t, c.want, got, "%q", c.in)
	}

	// Wide: white space that is not ASCII ends a token too.
	for _, sp := range []string{"\u00a0", "\u0085", "\u2028", "\u2029", "\u3000", "\u2003"} {
		in := "a://b/" + sp + "c://d"
		first, ok := NextToken(in, 0, true)
		assert.True(t, ok)
		assert.Equal(t, "a://b/", in[first.At:first.End], "%q", sp)
		second, ok := NextToken(in, first.End, true)
		assert.True(t, ok)
		assert.Equal(t, "c://d", in[second.At:second.End], "%q", sp)
		narrow, ok := NextToken(in, 0, false)
		assert.True(t, ok)
		assert.Equal(t, in, in[narrow.At:narrow.End], "%q", sp)
	}
	// A zero-width space and other bytes that are not ASCII are part of
	// the token.
	in := "a://b/\u200bc://d\u00e9"
	tok, ok := NextToken(in, 0, true)
	assert.True(t, ok)
	assert.Equal(t, in, in[tok.At:tok.End])
	_, ok = NextToken("a://b", 5, false)
	assert.False(t, ok)
	_, ok = NextToken("a://b", 1, false)
	assert.False(t, ok, "from inside the scheme's \"://\"")
	tok, ok = NextToken("a://u@b", 1, false)
	assert.True(t, ok, "from the \"://\", the userinfo is a token's")
	assert.Equal(t, TextSpan{1, 7}, tok)
}

func TestPieces(t *testing.T) {
	ps, cut, ok := Pieces("a://b/c")
	assert.Nil(t, ps)
	assert.False(t, cut)
	assert.True(t, ok)

	ps, cut, ok = Pieces("a://b/\u00e9") // not ASCII, and no white space
	assert.Nil(t, ps)
	assert.False(t, cut)
	assert.True(t, ok)

	tok := "a://b/\u00a0rtsp://u:pw@h/s\u2028x"
	ps, cut, ok = Pieces(tok)
	assert.True(t, cut)
	assert.True(t, ok)
	got := make([]string, 0, len(ps))
	for _, p := range ps {
		got = append(got, tok[p.At:p.End])
	}
	assert.Equal(t, []string{"a://b/", "rtsp://u:pw@h/s"}, got)

	// One URL and white space after it: cut, one piece.
	ps, cut, ok = Pieces("a://b/\u00a0")
	assert.True(t, cut)
	assert.True(t, ok)
	assert.Len(t, ps, 1)

	ps, cut, ok = Pieces(strings.Repeat("a://b/\u00a0", MaxPieces))
	assert.True(t, cut)
	assert.True(t, ok)
	assert.Len(t, ps, MaxPieces)
	ps, cut, ok = Pieces(strings.Repeat("a://b/\u00a0", MaxPieces+1))
	assert.Nil(t, ps)
	assert.True(t, cut)
	assert.False(t, ok, "more pieces than are judged")
}

func TestBothWays(t *testing.T) {
	upper := func(s string) (string, bool) { return strings.ToUpper(s), true }
	out, ok := BothWays("a://b", upper)
	assert.True(t, ok)
	assert.Equal(t, "A://B", out)

	// The pieces first, then the whole.
	var seen []string
	note := func(s string) (string, bool) {
		seen = append(seen, s)
		return strings.ReplaceAll(s, "pw", Mask), true
	}
	out, ok = BothWays("a://b/\u00a0c://u:pw@d", note)
	assert.True(t, ok)
	assert.Equal(t, "a://b/\u00a0c://u:xxxxx@d", out)
	assert.Equal(t, []string{"a://b/", "c://u:pw@d", "a://b/\u00a0c://u:xxxxx@d"}, seen)

	fail := func(s string) (string, bool) { return "", !strings.Contains(s, "bad") }
	_, ok = BothWays("a://b/\u00a0bad://x", fail)
	assert.False(t, ok, "a piece fails")
	_, ok = BothWays("bad://x", fail)
	assert.False(t, ok, "the whole fails")
	_, ok = BothWays(strings.Repeat("a://b/\u00a0", MaxPieces+1), upper)
	assert.False(t, ok, "more pieces than are judged")
}

func TestHidesNew(t *testing.T) {
	for _, c := range []struct {
		in        string
		r         string
		hid, read bool
	}{
		{"http://h/a b", "http://h/a%20b", false, true},
		{"rtsp://u:xxxxx@h/a b", "rtsp://u:xxxxx@h/a%20b", false, true},
		{"https://c/x?token=xxxxx", "https://c/x?token=xxxxx", false, true},
		{"https://c/x?token=xxxxx BB", "https://c/x?token=xxxxx", true, true},
		{"rtmp://h/live/abxxxxx", "rtmp://h/live/abxxxxx", false, true},
		{"rtmp://h/live/abxxxxx tail", "rtmp://h/live/abxxxxx", true, true},
		{"rtsp://u:" + vPW + "@h/s", "rtsp://u:xxxxx@h/s", true, true},
		{"udp://h:1 udp://h:2", "udp://h:1 udp://h:2", false, false},
		{"http://h/%zz", "http://h/%zz", false, false},
	} {
		r, hid, read := HidesNew(c.in)
		assert.Equal(t, c.r, r, c.in)
		assert.Equal(t, c.hid, hid, c.in)
		assert.Equal(t, c.read, read, c.in)
	}
}

func TestValue(t *testing.T) {
	const pw = vSecret + "-9zq"
	long := "a://h/" + strings.Repeat("x", MaxToken)
	for _, c := range []struct {
		name, in, text, url string // text: under any key; url: under a url key
	}{
		{"no URL", "just words", "just words", "just words"},
		{"nothing to hide", "udp://239.0.0.1:1234", "udp://239.0.0.1:1234", "udp://239.0.0.1:1234"},
		{"nothing to hide, not normalised", "HTTP://h/a b", "HTTP://h/a b", "HTTP://h/a b"},
		{"a password", "rtsp://u:" + pw + "@h/s", "rtsp://u:xxxxx@h/s", "rtsp://u:xxxxx@h/s"},
		{"white space around", " rtsp://u:" + pw + "@h/s \n", " rtsp://u:xxxxx@h/s \n", " rtsp://u:xxxxx@h/s \n"},
		{"prose", "see rtsp://u:" + pw + "@h/s now", "see rtsp://u:xxxxx@h/s now", "xxxxx"},
		{"two URLs", "rtsp://a/b rtsp://u:" + pw + "@h/s", "rtsp://a/b rtsp://u:xxxxx@h/s", "rtsp://a/b rtsp://u:xxxxx@h/s"},
		{"a secret that holds a space", "https://c/x?token=AA " + pw, "https://c/x?token=xxxxx", "https://c/x?token=xxxxx"},
		{"the same after prose", "see https://c/x?token=AA " + pw + " now", "see https://c/x?token=xxxxx " + pw + " now", "xxxxx"},
		{
			"a space in one secret and a second URL", "rtsp://h/password=AA " + pw + "/x rtsp://u:" + pw + "@h/b",
			"rtsp://h/password=xxxxx/x%20rtsp://u:xxxxx@h/b", "rtsp://h/password=xxxxx/x%20rtsp://u:xxxxx@h/b",
		},
		{"glued by a no-break space", "a://b/\u00a0rtsp://u:" + pw + "@h/s", "a://b/%C2%A0rtsp://u:xxxxx@h/s", "a://b/%C2%A0rtsp://u:xxxxx@h/s"},
		// The piece before the white space does not parse by itself.
		{"a password that holds a no-break space", "rtsp://u:AA\u00a0" + pw + "@h/s", "xxxxx", "xxxxx"},
		{"a query secret that holds a no-break space", "https://c/x?token=AA\u00a0" + pw, "https://c/x?token=xxxxx", "https://c/x?token=xxxxx"},
		{"a token that does not parse", "rtsp://admin:p%ss@cam/s", "xxxxx", "xxxxx"},
		{"one in prose", "see rtsp://u:" + pw + "@h:port/s now", "xxxxx", "xxxxx"},
		{"no URL as a whole", "udp://h:1 udp://h:2", "udp://h:1 udp://h:2", "xxxxx"},
		// As text the words after a tab stay (R-T8's residual for a key
		// other than url); a url key's value is no URL with a tab in it.
		{"a tab is no part of a URL", "https://c/x?token=AA\t" + pw, "https://c/x?token=xxxxx\t" + pw, "xxxxx"},
		{"a token longer than is read", "see " + long, "xxxxx", "xxxxx"},
		{"more pieces than are judged", strings.Repeat("a://b/\u00a0", MaxPieces) + "rtsp://u:" + pw + "@h/s", "xxxxx", "xxxxx"},
		{"the mask's letters of its own", "UDP://xxxxx:5000", "udp://xxxxx:5000", "udp://xxxxx:5000"},
		// Hiding the lone user leaves a whole that does not parse.
		{"a whole that no longer parses", "A://0@# A://00", "a://xxxxx@ A://00", "xxxxx"},
		// The nested URL does not parse and takes its value; the white
		// space after it is escaped: as text no rule would know the result
		// for a mask again. Under a url key the value is judged whole
		// first (WholeHidesMore), as it is with a space in that place, and
		// is redact.URL's form of it.
		{"a result that is no known mask", "A://#A://\x7f\u00a00", "xxxxx", "a://#xxxxx"},
	} {
		t.Run(c.name, func(t *testing.T) {
			text, url := Value(c.in, false), Value(c.in, true)
			assert.Equal(t, c.text, text, "as text")
			assert.Equal(t, c.url, url, "under a url key")
			for _, out := range []string{text, url} {
				// Value of its own result is its result, and a result
				// with something hidden is a mask a write would know.
				assert.Equal(t, out, Value(out, false), "again, as text: %q", out)
				if out != c.in && masks(out) > masks(c.in) {
					assert.True(t, out == Mask || Masked(out) || HoldsMask(out), "%q is no known mask", out)
				}
			}
			if c.name != "the same after prose" && c.name != "a tab is no part of a URL" {
				assert.NotContains(t, text, pw)
			}
			assert.NotContains(t, url, pw)
		})
	}
}

func TestHoldsMask(t *testing.T) {
	for in, want := range map[string]bool{
		"":                                 false,
		"xxxxx":                            false,
		"words xxxxx words":                false,
		"rtsp://u:pw@h/s":                  false,
		"see rtsp://h/s now, xxxxx":        false,
		"rtsp://u:xxxxx@h/s":               true,
		"see rtsp://u:xxxxx@h/s now":       true,
		" rtsp://u:xxxxx@h/s":              true,
		"rtsp://a/b rtsp://u:xxxxx@h/s":    true,
		"udp://h:1 rtmp://h/live/abxxxxx":  true,
		"a://b/\u00a0rtsp://u:xxxxx@h/s":   true, // a piece
		"a://0%C2%A0a://xxxxx@0":           true, // a piece, its white space escaped
		"a://h/xxxxx/\u00a0b://c":          false,
		"http://h/x?mode=xxxxx tail":       true, // a whole value (frozen exception 15)
		"http://xxxxx.example/ rtsp://h/s": false,
	} {
		assert.Equal(t, want, HoldsMask(in), "%q", in)
	}
	many := strings.Repeat("a://b/\u00a0", MaxPieces+1)
	assert.False(t, HoldsMask(many+"c://d"))
	assert.True(t, HoldsMask(many+"c://xxxxx"), "more pieces than are judged, and the mask's text")
}

// A URL inside another whose secret holds a space (M5c2a's parked N1): the
// token round hid the secret up to the space and showed its tail. Under a
// url key the value is what URL shows of the whole; anywhere else it is
// that form where it only hides more than the tokens do, and the bare mask
// where it would show what the first token hid.
func TestValueNestedSecretWithSpace(t *testing.T) {
	for _, c := range []struct{ stored, asURL, asText string }{
		{"http://gw/f?u=rtsp://admin:p wSECRET@cam/s", "http://gw/f?u=xxxxx", "http://gw/f?u=xxxxx"},
		{"http://gw/relay/rtsp://admin:p wSECRET@cam/s", "http://gw/relay/rtsp://admin:xxxxx@cam/s", "xxxxx"},
		{"http://gw/f#rtsp://admin:p wSECRET@cam/s", "http://gw/f#rtsp://admin:xxxxx@cam/s", "xxxxx"},
		{"http://gw/f?u=rtsp%3A%2F%2Fadmin%3Ap wSECRET%40cam%2Fs", "http://gw/f?u=xxxxx", "http://gw/f?u=xxxxx"},
		// The same with white space that is not ASCII in the secret: a
		// no-break space and an em space, which end no token of a log line
		// and are part of the secret all the same.
		{"http://gw/f?u=rtsp://admin:p\u00a0wSECRET@cam/s", "http://gw/f?u=xxxxx", "http://gw/f?u=xxxxx"},
		{"http://gw/relay/rtsp://admin:p\u00a0wSECRET@cam/s", "http://gw/relay/rtsp://admin:xxxxx@cam/s", "xxxxx"},
		{"http://gw/f#rtsp://admin:p\u00a0wSECRET@cam/s", "http://gw/f#rtsp://admin:xxxxx@cam/s", "xxxxx"},
		{"http://gw/f?u=rtsp%3A%2F%2Fadmin%3Ap\u00a0wSECRET%40cam%2Fs", "http://gw/f?u=xxxxx", "http://gw/f?u=xxxxx"},
		{"http://gw/f?u=rtsp://admin:p\u2003wSECRET@cam/s", "http://gw/f?u=xxxxx", "http://gw/f?u=xxxxx"},
		{"http://gw/relay/rtsp://admin:p\u2003wSECRET@cam/s", "http://gw/relay/rtsp://admin:xxxxx@cam/s", "xxxxx"},
		{"http://gw/f#rtsp://admin:p\u2003wSECRET@cam/s", "http://gw/f#rtsp://admin:xxxxx@cam/s", "xxxxx"},
		{"http://gw/f?u=rtsp%3A%2F%2Fadmin%3Ap\u2003wSECRET%40cam%2Fs", "http://gw/f?u=xxxxx", "http://gw/f?u=xxxxx"},
	} {
		assert.Equal(t, c.asURL, URL(c.stored), "%q: the row is what the stream API shows", c.stored)
		for isURL, want := range map[bool]string{true: c.asURL, false: c.asText} {
			got := Value(c.stored, isURL)
			assert.Equal(t, want, got, "%q, isURL %v", c.stored, isURL)
			assert.Equal(t, got, Value(got, isURL), "%q, isURL %v: shown again", c.stored, isURL)
			assert.NotContains(t, got, "wSECRET", "%q, isURL %v", c.stored, isURL)
			// White space around the value changes nothing of what is hidden.
			assert.NotContains(t, Value(" "+c.stored+"\n", isURL), "wSECRET", "%q, isURL %v", c.stored, isURL)
		}
	}

	// ASCII white space at the value's end is part of the URL the stream
	// API reads: the whole is judged with it first, then without.
	assert.Equal(t, "a:///xxxxx", URL("A:///A://:A\u00a0: "))
	assert.Equal(t, "a:///xxxxx", Value("A:///A://:A\u00a0: ", true))
	assert.Equal(t, "a:///xxxxx", Value(" A:///A://:A\u00a0: ", true), "white space before it is set aside")

	// Two inputs a review's fuzzing found against earlier forms of the
	// rule: nothing of the secret is shown, in either mode.
	for _, isURL := range []bool{true, false} {
		assert.Equal(t, Mask, Value("A:///pAss=\nrtsp://u:SECRET@h:port/s 000", isURL), "an unreadable token, isURL %v", isURL)
		got := Value("rtmp://h/live/SECRET 0/0", isURL)
		assert.NotContains(t, got, "CRET", "isURL %v", isURL)
		assert.Equal(t, got, Value(got, isURL), "isURL %v: shown again", isURL)
	}
}

// WholeHidesMore's conditions and its two helpers, by their comments.
func TestWholeHidesMore(t *testing.T) {
	for _, c := range []struct {
		name, w string
		isURL   bool
		form    string
		ok      bool
	}{
		{"rule 1: the whole only hides more", "http://gw/f?u=rtsp://admin:p wSECRET@cam/s", false, "http://gw/f?u=xxxxx", true},
		{"rule 1, under a url key", "http://gw/f?u=rtsp://admin:p wSECRET@cam/s", true, "http://gw/f?u=xxxxx", true},
		{"rule 2: one thing hidden, over the space", "http://gw/relay/rtsp://admin:p wSECRET@cam/s", true, "http://gw/relay/rtsp://admin:xxxxx@cam/s", true},
		{"rule 3: not under a url key", "http://gw/relay/rtsp://admin:p wSECRET@cam/s", false, Mask, true},
		{"rule 3: two tokens under a url key", "http://gw/relay/rtsp://admin:p wSECRET@cam/s rtsp://a/b", true, Mask, true},
		{"one token only", "http://gw/f?u=rtsp://admin:pwSECRET@cam/s", false, "", false},
		{"rule 1: a no-break space in the secret", "http://gw/f?u=rtsp://admin:p\u00a0wSECRET@cam/s", false, "http://gw/f?u=xxxxx", true},
		{"rule 2: an em space in the secret", "http://gw/relay/rtsp://admin:p\u2003wSECRET@cam/s", true, "http://gw/relay/rtsp://admin:xxxxx@cam/s", true},
		{"rule 3: a no-break space in the secret", "http://gw/relay/rtsp://admin:p\u00a0wSECRET@cam/s", false, Mask, true},
		{"glued by a no-break space, the forms agree", "a://b/\u00a0rtsp://u:SECRET@h/s", true, "", false},
		{"nothing to hide in the whole", "rtsp://a/b and words", false, "", false},
		{"the forms agree", "rtsp://a/b rtsp://u:SECRET@h/s", false, "", false},
		{"it does not start with a token", "see http://gw/f?u=rtsp://admin:p wSECRET@cam/s", false, "", false},
		{"more tokens than MaxRests", "http://gw/f?u=rtsp://admin:p wSECRET@cam/s a://b c://d e://f g://h", false, "", false},
		{"a token that cannot be read", "http://gw/f?u=rtsp://admin:p wSECRET@cam/s rtsp://u:x@h:port/s", false, "", false},
		{"longer than MaxToken", "http://gw/f?u=rtsp://admin:p wSECRET@cam/s" + strings.Repeat("y", MaxToken), false, "", false},
		{"the whole does not parse", "rtsp://admin:1234 5678@cam/s", false, "", false},
	} {
		form, ok := WholeHidesMore(c.w, c.isURL)
		assert.Equal(t, c.ok, ok, c.name)
		assert.Equal(t, c.form, form, c.name)
	}

	// onlyHidesMore: wr is tr with more of it under the mask. Equal forms
	// are "no": the caller rules them out before, and they hide no more.
	assert.True(t, onlyHidesMore("a://h/x?k=xxxxx", "a://h/x?k=xxxxx%20tail"))
	assert.False(t, onlyHidesMore("a://h/SECRET%200/xxxxx", "a://h/SExxxxx%200/0"), "the whole shows what the token hid")
	assert.True(t, onlyHidesMore("a://h/xxxxx/y/xxxxx", "a://h/xxxxx/y/k=xxxxx%20z"), "two masks, the piece between found in order")
	assert.False(t, onlyHidesMore("a://h/xxxxx/y/xxxxx", "a://h/xxxxx/z/xxxxx"), "a piece between that is not there")
	assert.False(t, onlyHidesMore("a://h/x", "a://h/x"), "no mask")
	assert.False(t, onlyHidesMore("b://h/xxxxx", "a://h/xxxxx%20t"), "another start")
	assert.False(t, onlyHidesMore("a://h/xxxxx/s", "a://h/xxxxx/t"), "another end")
	assert.False(t, onlyHidesMore("a://h/xxxxx/s", "a://h/s"), "the end overlaps the start")
	// URL writes a nested URL's scheme in lower case and net/url only the
	// outer one: ASCII case is no difference (FuzzViewsAgree's seed
	// 0b0a3bca012267cc), while a letter that only Unicode folds is.
	assert.True(t, onlyHidesMore("a:///a://%C2%A0:xxxxx@", "a:///A://%C2%A0:A%20@"))
	assert.False(t, onlyHidesMore("a:///k://xxxxx", "a:///\u212a://xxxxx%20t"), "the Kelvin sign is no k")

	// straddles: a start of the first token, one mask, an end of the rest.
	first, rest := "http://gw/relay/rtsp://admin:p", " wSECRET@cam/s"
	assert.True(t, straddles("http://gw/relay/rtsp://admin:xxxxx@cam/s", first, rest))
	assert.True(t, straddles("HTTP://gw/relay/rtsp://admin:xxxxx@cam/s", first, rest), "a scheme in another case")
	assert.True(t, straddles("http://gw/relay/xxxxx", first, rest), "the mask runs to the end")
	assert.False(t, straddles("http://gw/relay/xxxxx", first, " \t"), "to the end of no rest")
	assert.False(t, straddles("http://gw/xxxxx/rtsp://admin:xxxxx@cam/s", first, rest), "two masks")
	assert.False(t, straddles("http://gw/relay/rtsp://admin:pxxxxx@cam/s", first, rest), "a head as long as the first token")
	assert.False(t, straddles("http://gw/other/rtsp://admin:xxxxx@cam/s", first, rest), "a head that is not the token's")
	assert.False(t, straddles("http://gw/relay/rtsp://admin:xxxxxwSECRET@cam/s", first, rest), "a tail that is the whole escaped rest")
	assert.False(t, straddles("http://gw/relay/rtsp://admin:xxxxx@other/s", first, rest), "a tail that is not the rest's")
	assert.False(t, straddles("http://gw/relay/rtsp://admin:xxxxx", first, " %zz"), "a rest that does not parse")
}

// A url key's value that is a network URL without "//" and holds another
// URL (FuzzMask found it through config.Mask): URL's form of the whole
// glued the nested RTMP key's mask to the "&passphrase=" after it, and the
// token round read that glued token as a longer key and changed it again,
// so Value of the result was not the result. A form the token round would
// change does not settle: the value is the bare mask.
func TestValueBareURLSettles(t *testing.T) {
	const secret = "Zq7hunterZq7"
	for _, v := range []string{
		"srt:?mode=calle rtmp://h/live/" + secret + " r&passphrase=S3CRwcHBwcHB3Tzz",
		"srt:?mode=calle rtmp://h/live/" + secret + "&passphrase=S3CRwcHBwcHB3Tzz",
		"rtsp:/u:pw@h/x?u=rtmp://h/live/" + secret + " r&k=v",
	} {
		got := Value(v, true)
		assert.Equal(t, got, Value(got, true), "%q: shown again", v)
		assert.NotContains(t, got, "hunter", "%q", v)
		assert.NotContains(t, got, "S3CR", "%q", v)
		if got != v && masks(got) > masks(v) {
			assert.True(t, got == Mask || Masked(got) || HoldsMask(got), "%q is shown as %q, no known mask", v, got)
		}
	}
	// One whose form the token round leaves as it is keeps that form.
	assert.Equal(t, "srt:?mode=caller&passphrase=xxxxx", Value("srt:?mode=caller&passphrase=S3CR", true))
}

// A run of "://" with no scheme before any, or with an '=' or an '@' to
// find, is read once (NextToken keeps the run's end): it was read again
// from each "://" to the run's end, 2 s for 90 KB. The check is on growth,
// as TestURLIsLinear's: 8 times the text, at most 32 times the time.
func TestTokensAreLinear(t *testing.T) {
	// Cheap per byte: a time under a millisecond counts as one, so a busy
	// machine's noise on a small text cannot fail it; quadratic work on
	// the large one would still take seconds.
	const n, times, bound = 128 << 10, 8, 32.0
	// A generous ceiling on the largest text catches a large constant
	// factor, which the ratio does not.
	ceiling := time.Second
	if raceEnabled {
		ceiling *= 10
	}
	for name, shape := range map[string]func(n int) string{
		"no scheme":         func(n int) string { return strings.Repeat("://", n/3) },
		"no scheme, words":  func(n int) string { return strings.Repeat("://x ", n/5) },
		"an '=' at the end": func(n int) string { return strings.Repeat("://", n/3) + "=" },
		"an '@' ahead":      func(n int) string { return strings.Repeat("://a ", n/5) + "@" },
		"other bytes":       func(n int) string { return strings.Repeat("\xc9://", n/4) },
	} {
		best := func(s string) time.Duration {
			d := time.Duration(1 << 62)
			for range 5 {
				start := time.Now()
				Tokens(s)
				d = min(d, time.Since(start))
			}
			return d
		}
		small, large := shape(n), shape(times*n)
		ratio, b := 0.0, time.Duration(0)
		for range 4 {
			var a time.Duration
			a, b = best(small), best(large)
			ratio = float64(b) / float64(max(a, time.Millisecond))
			t.Logf("%s: %d bytes in %s, %d bytes in %s: %.1f times", name, len(small), a, len(large), b, ratio)
			if ratio < bound && b < ceiling {
				break
			}
		}
		assert.Less(t, ratio, bound, "%s: the work grows faster than the text", name)
		assert.Less(t, b, ceiling, "%s: the largest text", name)
	}
}

// A url key's value that is a network URL without "//" and holds an RTMP
// URL (FuzzMask's seed b3ab6fb48c4c7a03: rtsp:#rtmp://h/live/<key> and a
// folded line after it): URL reads the nested URL to the value's end and
// hides only its last segment as the key, so what the server may read as
// the key showed. The RTMP key depends on where the nested URL ends, which
// the whole cannot tell: the value is the bare mask, raw or escaped.
func TestValueBareURLNestedRTMP(t *testing.T) {
	const secret = "Zq7hunterZq7"
	for _, v := range []string{
		"rtsp:#rtmp://h/live/" + secret + " 000000000/0",
		"rtsp:#rtmp://h/live/" + secret,
		"rtsp:/u:pw@h/x?u=rtmps://h/live/" + secret + " a/b",
		"srt:?mode=caller&u=RTMP+insecure://h/live/" + secret + " a/b",
		"rtsp:#rtmp%3A%2F%2Fh/live/" + secret + " a/b",
		"rtsp:#rtmp%3A//h/live/" + secret + " 000000000/0",
		// An outer URL with "//" and white space after the nested one
		// (the review's ruling): the bare mask too.
		"rtsp://h/x?u=rtmp://h/live/" + secret + " 0/0",
		"http://g/r/rtmp://h/live/" + secret + " 0/0",
		"http://g/r/rtmp://h/live/" + secret + "\u00a00/0",
		"http://g/r?u=rtmps%3A%2F%2Fh%2Flive%2F" + secret + " 0/0",
	} {
		for _, got := range []string{Value(v, true), URLWhole(v)} {
			assert.Equal(t, Mask, got, "%q", v)
			assert.Equal(t, got, Value(got, true), "%q: shown again", v)
		}
	}
	// A nested RTMP URL with no white space after it: its key is its last
	// segment, hidden there; an outer RTMP URL is read whole, as the server
	// reads it.
	assert.Equal(t, "http://g/r?u=rtmp://h/live/Zqxxxxx", URLWhole("http://g/r?u=rtmp://h/live/"+secret))
	assert.Equal(t, URLWhole("http://g/r?u=rtmp://h/live/"+secret), Value("http://g/r?u=rtmp://h/live/"+secret, true))
	// One that holds no RTMP URL keeps URL's form.
	assert.Equal(t, "srt:?mode=caller&passphrase=xxxxx", Value("srt:?mode=caller&passphrase=S3CR", true))
	assert.Equal(t, "rtsp:#rtsp://u:xxxxx@h/s", Value("rtsp:#rtsp://u:pw@h/s", true))
}

// A URL nested in a url key's value whose secret runs past white space
// that is not ASCII, in a scheme of capital letters (FuzzViewsAgree's seed
// 0b0a3bca012267cc): the value is URL's form of the whole, as the stream
// API shows it, and no tail of the secret is shown after a mask.
func TestValueNestedSchemeCase(t *testing.T) {
	v := "A:///A://\u00a0:A @"
	assert.Equal(t, URLWhole(v), Value(v, true))
	assert.Equal(t, "a:///a://%C2%A0:xxxxx@", Value(v, true))
}
