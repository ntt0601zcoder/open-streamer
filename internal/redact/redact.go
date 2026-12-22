// Package redact hides credentials and stream keys in URLs and RTMP paths
// before they reach errors, logs, stats or responses: the userinfo, pairs
// with a secret name (SecretName) in the query, a path segment, the
// fragment or a streamid, and an RTMP stream key (R-T2). Rule 0 is for a
// string that is a whole field only (URLWhole, Value): one that holds
// nothing those rules could hide (literal: a bare name that is no network
// scheme before its "://", and none of '@', '?', '#', '%', '=', '\', a second
// "://" or a control character after it, such as a VOD input) is shown as
// it is written (R-V15). URL, which callers also hand a piece cut out of a
// longer text, keeps the other rules alone.
package redact

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// tagKey is the key of Tag: random, made once per process, never exported
// and never logged.
var tagKey = sync.OnceValue(func() []byte {
	k := make([]byte, sha256.Size)
	if _, err := rand.Read(k); err != nil {
		// crypto/rand never fails on a supported platform; without a key
		// a tag would be an unkeyed hash of a secret.
		panic("redact: crypto/rand failed: " + err.Error())
	}
	return k
})

// Tag returns the HMAC-SHA-256 of b under a key that is random per
// process: a tag for a value that may hold a secret (a stream document, a
// push URL) and that is shown to those who must not learn it. Within one
// process it is a pure function of b, so equal values have equal tags;
// without the key a guess of the secret cannot be tested against it. The
// key is new at every start, so tags do not survive a restart.
func Tag(b []byte) []byte {
	m := hmac.New(sha256.New, tagKey())
	m.Write(b)
	return m.Sum(nil)
}

// Mask replaces a hidden value in what URL returns, and is what a write
// sends to keep a stored secret (R-T3).
const Mask = "xxxxx"

// Invalid is what URL returns for a string that holds "://" and does not
// parse. It shows nothing of the string.
const Invalid = "<invalid url>"

// secretParts are the words whose presence anywhere in a name makes it a
// secret name.
var secretParts = []string{
	"pass", "pwd", "psw", "secret", "token", "signature", "credential", "hmac", "jwt",
	"authorization", "sessionid", "accesskeyid",
}

// secretNames are the whole names that are secret names.
var secretNames = []string{
	"key", "pw", "sig", "auth", "authbasic", "loginpas", "hash", "md5", "hdnts", "hdnea", "wmsauthsign",
	"cred", "sid",
}

// SecretName reports whether name names a credential (R-T2), in any case:
// it contains pass, pwd, psw, secret, token, signature, credential, hmac,
// jwt, authorization, sessionid or accesskeyid (AWSAccessKeyId); or is
// key, pw, sig, auth, authbasic, loginpas, hash, md5, hdnts, hdnea,
// wmsauthsign, cred or sid; or ends in key. Percent-decoding is the
// caller's.
func SecretName(name string) bool {
	n := strings.ToLower(name)
	for _, p := range secretParts {
		if strings.Contains(n, p) {
			return true
		}
	}
	return slices.Contains(secretNames, n) || strings.HasSuffix(n, "key")
}

// URL returns rawURL with the credentials of R-T2 hidden, on every
// scheme:
//
//  1. the userinfo's password, or a lone user;
//  2. in a query piece (the raw query cut at every '&'), the first '='
//     whose name is secret: everything after it to the end of the piece,
//     also when empty;
//  3. in a path segment or the fragment, after every '=' whose name is
//     secret: the value, which runs to the separator before the next pair
//     start or to the end. A pair starts at the start, or after one of
//     '&', ';', ',' or '_' (in the fragment also '/' and '?'), with a name
//     that decodes to [A-Za-z][A-Za-z0-9-]* followed by '=';
//  4. in the value of a streamid query pair, which runs to the end of its
//     piece, and in a fragment that starts with "!::" once decoded (a
//     streamid's '#' written as it is, read as "#" and the fragment), each
//     walked once percent-decoded: after an optional "#!::", the values of
//     rule 3, with '&', ',', '_', '/' and '?' as separators
//     and, after "#!::", s as a secret name too; and, for "read:" or
//     "publish:" (MediaMTX's read|publish:<path>:<user>:<pass>),
//     everything after the third colon, also when it is empty; and the
//     key of a publish resource: the resource is the text after "read:"
//     or "publish:" to the first ':' or '?', or, after "#!::" with a pair
//     m whose value starts with "publish" (any case, so that a log line's
//     m=publish: counts), the value of each r pair to its first '?'; its
//     key is its last '/'-segment, trailing '/' aside (a resource of one
//     segment is its own key: where a segment may be a key, it is hidden),
//     cut to its first 2 characters as RTMPKey cuts a stream key, with
//     what follows it in the resource (publish:live/abcdef is
//     publish:live/abxxxxx, publish:cam:user:pw is
//     publish:caxxxxx:user:xxxxx); a key that is the mask is hidden whole,
//     so it stays as it is;
//  5. for a scheme of the RTMP family (rtmpFamily: an RTMPScheme, or one of
//     them with "+insecure", such as rtmp+insecure:// which validation
//     refuses but an error may still quote) its stream name (the last path
//     segment, the stream key) cut to its first 2 characters (RTMPKey);
//     rule 3 runs before it and again on the path it writes, which no
//     longer holds the escapes it was given;
//  6. a string that starts with a network scheme (NetworkScheme) or one of
//     the RTMP family and ':', and goes on with neither "//", '?' nor '#'
//     (rtsp:/user:pw@h/x, srt:h?passphrase=s), has no authority net/url
//     reads, so no rule above would find its userinfo: everything after
//     the scheme is the mask (rtsp:xxxxx; noAuthority). No other rule runs
//     on it.
//
// A name is judged apart from the pair grammar: it is the text before the
// '=' back to the previous '=', '&', ';', ',' or '/', or to the start, and
// it is secret when, raw or percent-decoded, it is a SecretName or ends in
// one of SecretName's whole names after a byte that is no letter or digit.
// An escaped '=' (%3D) after a secret name hides its value too, on every
// scheme. Rules 2 and 3 walk the escaped text, so an escaped separator
// separates nothing; a name keeps its bytes. The grammar only decides
// where a value ends.
//
// A URL inside the URL is a URL too (nested): in a query piece, in the
// path or the opaque part and in the fragment, the text from a scheme and
// "://" to the end of that part. Written as it is, it is redacted by these
// rules where it stands (http://gw/fetch?url=rtsp://u:xxxxx@cam/s). When
// its scheme or "://" shows only once the part is percent-decoded
// (?url=rtsp%3A%2F%2Fu%3Apw%40cam%2Fs) and the decoded URL has something
// to hide, the whole value is the mask (?url=xxxxx): the text after the
// last '/' or '=' before it, to the end of the part. So is a nested URL
// that parses neither as it is written nor decoded, and one nested deeper
// than maxNest. The part's own rules run after it, on what it left.
//
// URL has no rule 0 (URLWhole): it is also handed a piece of a longer
// text, cut at white space (Scrub, Value's tokens, a config comment), and
// such a piece, gopher://admin:my out of gopher://admin:my pw@cam/s, may
// look literal while the text it was cut from has a secret to hide.
//
// A user name is never hidden. Everything else keeps its bytes, but the
// scheme comes back in lower case, as url.Parse leaves it. A string
// without "://" is returned as is, rule 6 aside; one that does not parse
// is Invalid; and
// one that does not start with a scheme and "://" and whose only "://" was
// in a value that is hidden whole is the bare Mask.
//
// A string that starts with "://", a token NextToken found with no scheme
// before it, is judged with a placeholder scheme (noScheme): what URL
// hides in it is hidden, and the rest keeps its bytes.
func URL(rawURL string) string {
	if noScheme(rawURL) {
		return dropScheme(URL(placeholder + rawURL))
	}
	out, _ := redactURL(rawURL)
	return out
}

// placeholder is the scheme a string with no scheme before its "://" is
// judged with: one of no rule's schemes, so only the rules every URL has
// (a userinfo, a secret name's value) apply.
const placeholder = "x"

// noScheme reports whether s starts with "://": a token NextToken found
// with no scheme before it, which no URL reads by itself.
func noScheme(s string) bool { return strings.HasPrefix(s, "://") }

// dropScheme is r, a form of placeholder + "://…", without the placeholder;
// Invalid and the bare mask as they are.
func dropScheme(r string) string {
	if strings.HasPrefix(r, placeholder+"://") {
		return r[len(placeholder):]
	}
	return r
}

// maxNest is how deep URLs inside URLs are read; one nested deeper is
// hidden whole.
const maxNest = 8

// redactURL is URL, and reports whether it wrote the mask anywhere.
func redactURL(rawURL string) (string, bool) {
	return redactDepth(rawURL, 0)
}

// URLWhole is URL for a string that is a whole field, shown in its place
// whole: a stream's input or push URL (spec.Stream.Redacted), an input in
// an ingest error, a config scalar (Value). Rule 0 comes first: a literal
// string, which none of URL's rules could hide anything in, is returned
// as it is written, even when it does not parse (movies://Phim Hay/tập
// 1.mp4, a VOD input, R-V15). Anything else is URL of it. Never hand it a
// piece cut out of a longer text: the piece may look literal where the
// text has a secret to hide (URL).
//
// A network URL without "//" (rule 6, or a scheme followed by '?' or '#')
// with white space around it is judged trimmed, as the server reads it,
// and is the bare Mask when that hides something; so is one that holds an
// RTMP URL, and any field with an RTMP URL nested in it and white space
// after that, as Value shows them.
func URLWhole(rawURL string) string {
	if literal(rawURL) {
		return rawURL
	}
	t := strings.TrimSpace(rawURL)
	if t != rawURL && bare(t) && URL(t) != t {
		return Mask
	}
	// As Value shows a url key: a network URL without "//" that holds an
	// RTMP URL, and an RTMP URL nested in any URL with white space after it,
	// are the bare mask (nestedRTMP, nestedRTMPKey).
	if nestedRTMPKey(t) || bare(t) && nestedRTMP(t) && masks(URL(t)) > masks(t) {
		return Mask
	}
	return wholeURL(rawURL)
}

// wholeURL is URL of a whole field: a field that starts with "://" has
// no scheme, and no placeholder is lent it (noScheme is for a token cut
// out of a text), so it does not parse.
func wholeURL(rawURL string) string {
	out, _ := redactURL(rawURL)
	return out
}

// bareName reports whether s matches [A-Za-z][A-Za-z0-9-]*.
func bareName(s string) bool {
	if s == "" || !isLetter(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isLetter(c) && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// NetworkScheme reports whether scheme (ASCII case ignored) is one of the
// input schemes that name a network peer or a host file: rtmp, rtmps,
// rtsp, rtsps, srt, udp, http, https, copy and file, and rtmp, rtmps, rtsp,
// rtsps, http and https with "+insecure". A URL with such a scheme is never shown as
// written: URL's rules always read it.
func NetworkScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "rtmp", "rtmps", "rtsp", "rtsps", "srt", "udp", "http", "https", "copy", "file",
		"rtmp+insecure", "rtmps+insecure", "rtsp+insecure", "rtsps+insecure", "http+insecure", "https+insecure":
		return true
	}
	return false
}

// literal reports whether rawURL, the whole string, holds nothing URL's
// rules could hide (R-V15): the text before its first "://" matches
// [A-Za-z][A-Za-z0-9-]*, is of no RTMP family (rtmpFamily) and is no
// NetworkScheme, and the rest is valid UTF-8 and holds no second "://",
// none of '@', '?', '#', '%', '=' and '\', and no control character, line
// or paragraph separator or bidi control (what a VOD path refuses too,
// R-V4). Every rule needs one of those bytes, a nested URL or an RTMP
// scheme, so none fires on such a string; url.Parse may still refuse it (a
// space or a colon in its first segment), which is why it is judged before
// parsing. A '\' hides nothing either, but a VOD path refuses it, so such
// a string is no input to show as written: refusing it here makes an
// ingest error write Invalid in its place, before the ':' that ends it.
func literal(rawURL string) bool {
	i := strings.Index(rawURL, "://")
	if i <= 0 || !bareName(rawURL[:i]) {
		return false
	}
	scheme, rest := rawURL[:i], rawURL[i+len("://"):]
	if rtmpFamily(scheme) || NetworkScheme(scheme) || !utf8.ValidString(rest) ||
		strings.Contains(rest, "://") || strings.ContainsAny(rest, "@?#%=\\") {
		return false
	}
	for _, r := range rest {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || bidiControl(r) {
			return false
		}
	}
	return true
}

// bidiControl reports whether r is a bidi control: ALM, LRM, RLM, the
// embeddings and overrides U+202A–U+202E and the isolates U+2066–U+2069.
func bidiControl(r rune) bool {
	return r == '\u061c' || r == '\u200e' || r == '\u200f' || '\u202a' <= r && r <= '\u202e' ||
		'\u2066' <= r && r <= '\u2069'
}

// noAuthority returns the scheme of rawURL, in lower case, when rule 6 of
// URL hides its rest: rawURL starts with a scheme ([A-Za-z][A-Za-z0-9+.-]*)
// that is a NetworkScheme or of the RTMP family, then ':' and a rest that
// is not empty and starts with neither "//", '?' nor '#'. Such a rest is a
// path or an opaque part that may hold a userinfo (rtsp:/user:pw@h/x),
// which net/url never reads as one. A URL that URL wrote from one that
// starts with a scheme and "://" never has such a rest: net/url drops the
// "//" only before an empty path, so what follows the ':' is then '?', '#'
// or nothing, and URL of its own result changes nothing.
func noAuthority(rawURL string) (string, bool) {
	scheme, rest, ok := netScheme(rawURL)
	if !ok || rest == "" || strings.HasPrefix(rest, "//") || rest[0] == '?' || rest[0] == '#' {
		return "", false
	}
	return scheme, true
}

// netScheme returns the scheme of rawURL, in lower case, and what follows
// its ':', when rawURL starts with a scheme ([A-Za-z][A-Za-z0-9+.-]* and
// ':') that is a NetworkScheme or of the RTMP family.
func netScheme(rawURL string) (scheme, rest string, ok bool) {
	c := strings.IndexByte(rawURL, ':')
	if c <= 0 || !isLetter(rawURL[0]) {
		return "", "", false
	}
	for i := 1; i < c; i++ {
		if !schemeByte(rawURL[i]) {
			return "", "", false
		}
	}
	scheme = strings.ToLower(rawURL[:c])
	if !NetworkScheme(scheme) && !rtmpFamily(scheme) {
		return "", "", false
	}
	return scheme, rawURL[c+1:], true
}

// queryOnly reports whether rawURL is a network scheme and ':' followed by
// '?' or '#' (srt:?mode=caller&passphrase=s): no path, no authority, and a
// query or a fragment that rules 2 to 4 read although it holds no "://".
// It is also what URL writes for such a URL with an empty authority
// (srt://?…), so reading it again changes nothing.
func queryOnly(rawURL string) bool {
	_, rest, ok := netScheme(rawURL)
	return ok && rest != "" && (rest[0] == '?' || rest[0] == '#')
}

// bare reports whether rawURL, a whole field trimmed, is a network URL
// without "//" after its scheme's ':' (rule 6, or queryOnly).
func bare(rawURL string) bool {
	_, rest, ok := netScheme(rawURL)
	return ok && rest != "" && !strings.HasPrefix(rest, "//")
}

// BareURL reports whether word, a run of text without white space, is a
// network URL without "//" after its scheme's ':' that may hold a
// credential: rule 6's form or a scheme followed by '?' or '#', holding
// '@', '?' or '#'. URL hides what it holds; a log scrubber, which reads only
// "://" tokens, asks it of every word (logging.Scrub).
func BareURL(word string) bool {
	_, rest, ok := netScheme(word)
	return ok && rest != "" && !strings.HasPrefix(rest, "//") && strings.ContainsAny(rest, "@?#")
}

// emptyAuthority reports whether u, which a network or RTMP-family URL
// parsed to, has no host and a path holding '@' (rtsp:///user:pw@h/x,
// rtsp://@/user:pw@h/x): the userinfo is in the path, where no other rule
// finds it. Rule 6 hides such a URL's rest.
func emptyAuthority(u *url.URL) bool {
	s := strings.ToLower(u.Scheme)
	return (NetworkScheme(s) || rtmpFamily(s)) && u.Opaque == "" && u.Hostname() == "" &&
		strings.Contains(u.Path, "@")
}

// redactDepth is redactURL for a URL nested depth URLs deep.
func redactDepth(rawURL string, depth int) (string, bool) {
	if scheme, ok := noAuthority(rawURL); ok {
		return scheme + ":" + Mask, true
	}
	if !strings.Contains(rawURL, "://") && !queryOnly(rawURL) {
		return rawURL, false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return Invalid, false
	}
	if emptyAuthority(u) {
		return strings.ToLower(u.Scheme) + ":" + Mask, true
	}
	hid := false
	if u.User != nil {
		pw, hasPW := u.User.Password()
		switch {
		case hasPW:
			u.User, hid = url.UserPassword(u.User.Username(), Mask), true
		case u.User.Username() != "" || pw != "":
			u.User, hid = url.User(Mask), true
		}
	}
	if q, h := hideQuery(u.RawQuery, depth); h {
		u.RawQuery, hid = q, true
	}
	h, ok := hidePath(u, depth)
	if !ok {
		return Invalid, false
	}
	hid = hid || h
	if f := u.EscapedFragment(); f != "" {
		if f, h := hideNested(f, fragSpans, depth); h {
			frag, err := url.PathUnescape(f)
			if err != nil {
				return Invalid, false
			}
			u.Fragment, u.RawFragment, hid = frag, f, true
		}
	}
	// Twice: rule 3 on what rule 5 wrote may hide a whole value that ends
	// the path (a nested URL that no longer parses), which rule 5 then
	// cuts as it would on the next call.
	for range 2 {
		if !rtmpFamily(u.Scheme) {
			break
		}
		changed := false
		if p := strings.TrimRight(u.Path, "/"); p != "" {
			u.Path, u.RawPath, changed = streamKey(p), "", true
		}
		if u.Opaque != "" {
			u.Opaque, changed = streamKey(u.Opaque), true
		}
		// RTMPKey wrote the decoded path: an escaped '=', '&' or '/' is
		// literal now, so rule 3 runs again on what it wrote.
		if changed {
			if _, ok := hidePath(u, depth); !ok {
				return Invalid, false
			}
		}
		hid = hid || changed
	}
	out := text(rawURL, u, hid)
	if hid && !strings.Contains(out, "://") && !queryOnly(out) {
		// A string that is no URL by its start (a path, "0#a://…") lost
		// its only "://" to a hidden value: neither URL nor Masked would
		// read the result again, so nothing of it is shown.
		return Mask, true
	}
	return out, hid
}

// text is u, which rawURL parsed to, as URL returns it; hid says whether
// the mask was written in it.
func text(rawURL string, u *url.URL, hid bool) string {
	out := u.String()
	if hid && schemeURL(rawURL, u) && !strings.HasPrefix(out, u.Scheme+"://") {
		// String drops an empty authority before an empty path
		// ("srt://?token=t" is "srt:?token=…"); put it back, so the
		// result is still a URL that Masked and URL read.
		out = u.Scheme + "://" + strings.TrimPrefix(out, u.Scheme+":")
	}
	return out
}

// hidePath applies rule 3 and the nested rule to the path of u (its
// escaped path, or its opaque part), depth URLs deep, writes it back and reports whether it hid something. ok
// is false only when the walked path does not unescape, which cannot
// happen: the walk cuts only at literal bytes that are no hex digits, so
// it never splits an escape; should it ever, the caller shows nothing.
func hidePath(u *url.URL, depth int) (hid, ok bool) {
	rtmp := rtmpFamily(u.Scheme)
	if u.Opaque != "" {
		o, h := hideNested(u.Opaque, func(p string) []span { return pathSpans(p, rtmp) }, depth)
		u.Opaque = o
		return h, true
	}
	p := u.EscapedPath()
	np, h := hideNested(p, func(p string) []span { return pathSpans(p, rtmp) }, depth)
	if !h {
		return false, true
	}
	path, err := url.PathUnescape(np)
	if err != nil {
		return false, false
	}
	u.Path, u.RawPath = path, np
	return true, true
}

// streamKey is RTMPKey, but a stream name that is the mask, which RTMPKey
// writes for a name of up to 2 characters, stays as it is, and so does one
// that is "=" and the mask, a whole value hidden after a pair without a
// name, so that URL of its own result changes nothing.
func streamKey(p string) string {
	if name := p[strings.LastIndexByte(p, '/')+1:]; name == Mask || name == "="+Mask {
		return p
	}
	return RTMPKey(p)
}

// schemeURL reports whether rawURL, parsed as u, starts with its scheme and
// "://": a URL with an authority, even an empty one.
func schemeURL(rawURL string, u *url.URL) bool {
	n := len(u.Scheme)
	return n > 0 && u.Opaque == "" && strings.HasPrefix(rawURL[n:], "://")
}

// span is a range [a, b) of a string whose text R-T2 hides.
type span struct{ a, b int }

// stops are the bytes a name runs back to from its '='.
const stops = "=&;,/"

// The bytes after which a pair may start, which end the value before it.
const (
	pathSeps   = "&;,_"
	fragSeps   = "&;,_/?"
	streamSeps = "&,_/?" // ';' ends no value: a streamid is in the query (rule 2)
)

// hide returns s with every span replaced by the mask, and whether there
// was one.
func hide(s string, ss []span) (string, bool) {
	if len(ss) == 0 {
		return s, false
	}
	var b strings.Builder
	last := 0
	for _, sp := range ss {
		b.WriteString(s[last:sp.a])
		b.WriteString(Mask)
		last = sp.b
	}
	b.WriteString(s[last:])
	return b.String(), true
}

// masked reports whether any span of s holds exactly the mask.
func masked(s string, ss []span) bool {
	for _, sp := range ss {
		if s[sp.a:sp.b] == Mask {
			return true
		}
	}
	return false
}

// nest is a URL found inside a part of another (findNested).
type nest struct {
	// start is where its scheme starts in the part and schemeEnd where
	// its "://" ends; value is where the value that holds it starts: after
	// the last '/' or '=' before it, or at 0.
	start, schemeEnd, value int
	// raw is set when the scheme and "://" are written as they are; when
	// not, inner is the URL once percent-decoded.
	raw   bool
	inner string
}

// findNested finds the first URL inside s, a part of a URL (a query piece,
// a path, a fragment): in s once percent-decoded, a run of scheme
// characters from its first letter, "://" and everything to the end. A
// "://" with no such run before it (://u:pw@h, or a letter that is not
// ASCII before it) starts the URL where what follows it may hold a
// credential, as it starts a token (NextToken): it holds an '@' or an '='
// (an escaped one decoded). No URL reads it, so the value that holds it
// is hidden.
func findNested(s string) (nest, bool) {
	if !strings.Contains(s, "://") {
		// Decoded, "://" needs an escaped ':' or '/'.
		if strings.IndexByte(s, '%') < 0 || !containsFold(s, "%3a") && !containsFold(s, "%2f") {
			return nest{}, false
		}
	}
	d, at := decodeAt(s)
	sign := strings.LastIndexAny(d, "@=")
	for from := 0; ; {
		i := strings.Index(d[from:], "://")
		if i < 0 {
			return nest{}, false
		}
		i += from
		a := i
		for a > from && schemeByte(d[a-1]) {
			a--
		}
		for a < i && !isLetter(d[a]) {
			a++
		}
		if a < i || sign >= i+3 {
			v := strings.LastIndexAny(d[:a], "/=") + 1
			return nest{
				start: at[a], schemeEnd: at[i+3], value: at[v],
				raw: at[i+3]-at[a] == i+3-a, inner: d[a:],
			}, true
		}
		from = i + 1
	}
}

// containsFold reports whether s holds sub, which is in lower case, in any
// ASCII case.
func containsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

// schemeByte reports whether c may be part of a scheme.
func schemeByte(c byte) bool {
	return isLetter(c) || '0' <= c && c <= '9' || c == '+' || c == '.' || c == '-'
}

// hideNested returns s, a part of a URL depth URLs deep whose spans f
// finds, with the URL nested in it redacted (URL's nested rule) and then
// the spans hidden, and whether it wrote the mask. The nested URL comes
// first: a span may end inside it, and what follows that span is then no
// longer read as a URL.
func hideNested(s string, f func(string) []span, depth int) (string, bool) {
	// Until nothing changes: a span hidden inside the nested URL may leave
	// one that no longer parses, and URL of the result must change nothing.
	hid := false
	for range 4 {
		out, h := hideOnce(s, f, depth)
		hid = hid || h
		if out == s {
			break
		}
		s = out
	}
	return s, hid
}

// hideOnce is one round of hideNested.
func hideOnce(s string, f func(string) []span, depth int) (string, bool) {
	n, ok := findNested(s)
	if !ok {
		out, hid := hide(s, f(s))
		return out, hid || wholeMasked(s)
	}
	// whole hides everything from the start of the value that holds the
	// nested URL, and from the start of a span that reaches it, to the end
	// of s.
	whole := func() (string, bool) {
		ss, cut, k := f(s), n.value, 0
		for k < len(ss) && ss[k].b < cut {
			k++
		}
		if k < len(ss) {
			cut = min(cut, ss[k].a)
		}
		head, _ := hide(s[:cut], ss[:k])
		return head + Mask, true
	}
	if depth >= maxNest {
		return whole()
	}
	if n.raw {
		if r, hidURL := redactDepth(s[n.start:], depth+1); r != Invalid {
			if hidURL {
				s = s[:n.start] + r
			}
			out, hid := hide(s, f(s))
			return out, hid || hidURL
		}
		// As it is written it does not parse: the part's own escapes
		// may be in its way (a '#' in a fragment is %23, and no host
		// holds that). It is judged decoded, as an encoded one.
	}
	// The spans are hidden first: what they hide of the decoded URL (a
	// streamid that is a URL with a signature) stays as it was shown, and
	// only something more takes the whole value.
	out, hid := hide(s, f(s))
	if m, ok := findNested(out); ok && hidesMore(m.inner, depth+1) {
		return whole()
	}
	return out, hid
}

// hidesMore reports whether redactDepth hides something in rawURL that is
// not hidden yet, or cannot parse it: its form is not rawURL as net/url
// alone writes it.
func hidesMore(rawURL string, depth int) bool {
	r, hid := redactDepth(rawURL, depth)
	if r == Invalid {
		return true
	}
	u, err := url.Parse(rawURL)
	return err != nil || r != text(rawURL, u, hid)
}

// wholeMasked reports whether s, a part of a URL, ends in a whole value
// that is the mask: the mask after a '/' or an '=', or alone.
func wholeMasked(s string) bool {
	pre, ok := strings.CutSuffix(s, Mask)
	if !ok {
		return false
	}
	pre = decode(pre)
	return pre == "" || pre[len(pre)-1] == '/' || pre[len(pre)-1] == '='
}

// maskedNested reports whether s, a part of a URL depth URLs deep whose
// spans are ss, carries the mask where hideNested writes it: in a span, as
// a whole value (the mask at the end of s, after a '/' or an '=' or at the
// start), or in the URL nested in it.
func maskedNested(s string, ss []span, depth int) bool {
	if masked(s, ss) {
		return true
	}
	if wholeMasked(s) {
		return true
	}
	n, ok := findNested(s)
	return ok && n.raw && depth < maxNest && maskedDepth(s[n.start:], depth+1)
}

// fragSpans returns the spans of rule 3 in the escaped fragment f, and,
// when f once decoded starts with "!::", rule 4's spans of "#" and f: an
// access-control stream ID whose '#' was written as it is
// (srt://h?streamid=#!::r=cams/key,m=publish), which net/url reads as the
// fragment.
func fragSpans(f string) []span {
	ss := join(spans(f, fragSeps, false, secretText), nestedBareSpans(f))
	if strings.HasPrefix(decode(f), "!::") {
		id := decodedSpans(f, func(d string) []span {
			out := streamIDDecoded("#" + d)
			for k, sp := range out {
				out[k] = span{sp.a - 1, sp.b - 1}
			}
			return out
		})
		ss = join(ss, id)
	}
	return ss
}

// pieceSpans cuts s at every sep and returns the spans f finds in the
// pieces, as offsets into s.
func pieceSpans(s string, sep byte, f func(string) []span) []span {
	var out []span
	start := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != sep {
			continue
		}
		for _, sp := range f(s[start:i]) {
			out = append(out, span{start + sp.a, start + sp.b})
		}
		start = i + 1
	}
	return out
}

// pathSpans returns the spans of rule 3 in each '/'-separated segment of
// the escaped path p. For the RTMP family (decoded), whose rule 5 writes
// the path decoded, each segment is also walked once decoded and the two
// walks' spans are joined, so that an escaped '=', '&' or '/' that rule 5
// makes literal cannot cut a value short.
func pathSpans(p string, decoded bool) []span {
	return join(pieceSpans(p, '/', func(seg string) []span {
		ss := spans(seg, pathSeps, false, secretText)
		if decoded {
			ss = join(ss, decodedSpans(seg, func(d string) []span { return spans(d, pathSeps, true, secretText) }))
		}
		return ss
	}), nestedBareSpans(p))
}

// nestedBareSpans returns the span of a network URL without "//" nested
// in s, a part of a URL (a query piece, the path, the fragment), walked
// once percent-decoded: a run of scheme characters from its first letter,
// as findNested reads a nested URL's scheme, that is a NetworkScheme or of
// the RTMP family, then ':' and a rest that starts with neither "//", '?'
// nor '#' and holds '@' or '?' (a userinfo or a query:
// http://h/x.m3u8?u=rtsp:/user:pw@h/x). The span is the rest, to the end
// of s, as rule 6 hides it at the top; a rest that is the mask is the span
// too, so that Masked finds it, and so is what URL writes for a nested
// URL it hid whole by rule 6, so that URL of its own result changes
// nothing.
func nestedBareSpans(s string) []span {
	if strings.IndexByte(s, ':') < 0 && !containsFold(s, "%3a") {
		return nil
	}
	return decodedSpans(s, func(d string) []span {
		for c := strings.IndexByte(d, ':'); c >= 0; {
			a := c
			for a > 0 && schemeByte(d[a-1]) {
				a--
			}
			for a < c && !isLetter(d[a]) {
				a++
			}
			if a < c {
				if _, rest, ok := netScheme(d[a:]); ok && (rest == Mask || rest != "" &&
					!strings.HasPrefix(rest, "//") && rest[0] != '?' && rest[0] != '#' && strings.ContainsAny(rest, "@?")) {
					return []span{{c + 1, len(d)}}
				}
			}
			n := strings.IndexByte(d[c+1:], ':')
			if n < 0 {
				break
			}
			c += 1 + n
		}
		return nil
	})
}

// decodedSpans decodes v once, gives it to f and returns f's spans as
// offsets into v.
func decodedSpans(v string, f func(d string) []span) []span {
	d, at := decodeAt(v)
	ss := f(d)
	for k, sp := range ss {
		ss[k] = span{at[sp.a], at[sp.b]}
	}
	return ss
}

// decodeAt decodes v once and returns, for each byte of the result and
// for its end, where it is written in v.
func decodeAt(v string) (string, []int) {
	d := make([]byte, 0, len(v))
	at := make([]int, 0, len(v)+1)
	for i := 0; i < len(v); {
		c, w := unit(v, i)
		d, at = append(d, c), append(at, i)
		i += w
	}
	return string(d), append(at, len(v))
}

// join returns the union of two sorted lists of spans, sorted, with spans
// that overlap or touch made one.
func join(x, y []span) []span {
	all := append(slices.Clone(x), y...)
	slices.SortFunc(all, func(a, b span) int { return a.a - b.a })
	var out []span
	for _, sp := range all {
		if n := len(out); n > 0 && sp.a <= out[n-1].b {
			out[n-1].b = max(out[n-1].b, sp.b)
			continue
		}
		out = append(out, sp)
	}
	return out
}

// hideQuery returns the raw query q, of a URL depth URLs deep, with rules
// 2 and 4 and the nested rule applied to each of its '&'-separated pieces,
// and whether it wrote the mask.
func hideQuery(q string, depth int) (string, bool) {
	if q == "" {
		return q, false
	}
	pieces := strings.Split(q, "&")
	hid := false
	for i, piece := range pieces {
		p, h := hideNested(piece, pieceQuerySpans, depth)
		pieces[i], hid = p, hid || h
	}
	if !hid {
		return q, false
	}
	return strings.Join(pieces, "&"), true
}

// maskedQuery reports whether a piece of the raw query q carries the mask
// where hideQuery writes it.
func maskedQuery(q string, depth int) bool {
	if !strings.Contains(q, Mask) {
		return false
	}
	for piece := range strings.SplitSeq(q, "&") {
		if maskedNested(piece, pieceQuerySpans(piece), depth) {
			return true
		}
	}
	return false
}

// pieceQuerySpans returns the spans of rules 2 and 4 in one '&'-separated
// piece of a raw query.
func pieceQuerySpans(piece string) []span {
	return join(pairQuerySpans(piece), nestedBareSpans(piece))
}

// pairQuerySpans is the spans of rules 2 and 4 in a query piece.
func pairQuerySpans(piece string) []span {
	for e := 0; e < len(piece); e++ {
		w := eqWidth(piece, e)
		if w == 0 {
			continue
		}
		n := nameBefore(piece, e)
		switch {
		case secretText(n):
			return []span{{e + w, len(piece)}}
		case strings.EqualFold(decode(n), "streamid"):
			var out []span
			for _, sp := range streamIDSpans(piece[e+w:]) {
				out = append(out, span{e + w + sp.a, e + w + sp.b})
			}
			return out
		}
	}
	return nil
}

// streamIDSpans returns the spans of rule 4 in the raw value v of a
// streamid pair. The value is walked once percent-decoded; the spans are
// offsets into v.
func streamIDSpans(v string) []span {
	return decodedSpans(v, streamIDDecoded)
}

// streamIDDecoded returns the spans of rule 4 in d, a streamid's value
// once decoded.
func streamIDDecoded(d string) []span {
	n, secret := 0, secretText
	if strings.HasPrefix(d, "#!::") {
		n = 4
		secret = func(s string) bool {
			return secretText(s) || endsIn(decode(s), []string{"s"}, func(n string) bool { return strings.EqualFold(n, "s") })
		}
	}
	body := d[n:]
	ss := spans(body, streamSeps, true, secret)
	if hasPrefixFold(body, "read:") || hasPrefixFold(body, "publish:") {
		if i := afterColons(body, 3); i >= 0 {
			// The tail and any value that reaches it become one span, so
			// that URL of the result changes nothing.
			k := 0
			for k < len(ss) && ss[k].b < i {
				k++
			}
			if k < len(ss) {
				i = min(i, ss[k].a)
			}
			ss = append(ss[:k], span{i, len(body)})
		}
	}
	if sp, ok := pathKeySpan(body); ok {
		ss = join(ss, []span{sp})
	}
	if n > 0 {
		ss = join(ss, acKeySpans(body))
	}
	for k, sp := range ss {
		ss[k] = span{n + sp.a, n + sp.b}
	}
	return ss
}

// pathKeySpan returns rule 4's span of the key of a "read:" or "publish:"
// stream ID body (decoded), whose resource runs to its first ':' or '?'
// after the prefix (keySpan). ok is false for no such prefix and an empty
// key.
func pathKeySpan(body string) (span, bool) {
	var start int
	switch {
	case hasPrefixFold(body, "read:"):
		start = len("read:")
	case hasPrefixFold(body, "publish:"):
		start = len("publish:")
	default:
		return span{}, false
	}
	end := len(body)
	if i := strings.IndexAny(body[start:], ":?"); i >= 0 {
		end = start + i
	}
	return keySpan(body, start, end)
}

// acKeySpans returns rule 4's spans of the keys of an access-control stream
// ID body (decoded, after "#!::") that may ask to publish: with a pair m
// whose value starts with "publish" (name and value in any case; a log
// line may end the ID with "publish:", and where it is unclear the key is
// hidden), the key of each r pair's value cut at its first '?' (keySpan).
// Pairs are separated by ','; a play request's body (no m, or m=request)
// has none.
func acKeySpans(body string) []span {
	var (
		publish bool
		rs      []span
	)
	off := 0
	for kv := range strings.SplitSeq(body, ",") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			switch {
			case strings.EqualFold(k, "m"):
				publish = publish || hasPrefixFold(v, "publish")
			case strings.EqualFold(k, "r"):
				a := off + len(k) + 1
				end := a + len(v)
				if i := strings.IndexByte(v, '?'); i >= 0 {
					end = a + i
				}
				rs = append(rs, span{a, end})
			}
		}
		off += len(kv) + 1
	}
	if !publish {
		return nil
	}
	var out []span
	for _, r := range rs {
		if sp, ok := keySpan(body, r.a, r.b); ok {
			out = append(out, sp)
		}
	}
	return out
}

// keySpan returns the span of the key of the resource s[start:end]: its
// last '/'-segment, trailing '/' aside, or the whole resource when it has
// one segment, cut as RTMPKey cuts a stream key, from the key's third
// character (or its start, for a key of up to 2) to end, so that trailing
// slashes go too. A key that is the mask (what is left of a key of up to
// 2) is the span whole, so that URL of its own result changes nothing and
// Masked finds it. ok is false for an empty key.
func keySpan(s string, start, end int) (span, bool) {
	trimmed := strings.TrimRight(s[start:end], "/")
	key := trimmed[strings.LastIndexByte(trimmed, '/')+1:]
	if key == "" {
		return span{}, false
	}
	a := start + len(trimmed) - len(key)
	if key != Mask && utf8.RuneCountInString(key) > 2 {
		for range 2 {
			_, w := utf8.DecodeRuneInString(s[a:])
			a += w
		}
	}
	return span{a, end}, true
}

// spans returns the values of s that rule 3 hides: for each '=' outside a
// value already found whose name (nameBefore) secret accepts, the text
// after it to the separator before the next pair start, or to the end of
// s. A pair starts at 0 or after a byte of seps, where the text up to the
// next '=' holds no byte of seps and, percent-decoded unless s is decoded
// already, matches [A-Za-z][A-Za-z0-9-]*.
func spans(s, seps string, decoded bool, secret func(string) bool) []span {
	var starts []int
	for i := 0; i < len(s); i++ {
		if i > 0 && strings.IndexByte(seps, s[i-1]) < 0 {
			continue
		}
		j := i
		for j < len(s) && s[j] != '=' && strings.IndexByte(seps, s[j]) < 0 {
			j++
		}
		if j == len(s) || s[j] != '=' {
			continue
		}
		name := s[i:j]
		if !decoded {
			name = decode(name)
		}
		if pairName(name) {
			starts = append(starts, i)
		}
	}
	var out []span
	for e := 0; e < len(s); e++ {
		w := eqWidth(s, e)
		if w == 0 || !secret(nameBefore(s, e)) {
			continue
		}
		end := len(s)
		for _, p := range starts {
			if p-1 > e {
				end = p - 1
				break
			}
		}
		out = append(out, span{e + w, end})
		e = end
	}
	return out
}

// eqWidth returns how many bytes of s an '=' at i takes: 1 for '=', 3 for
// an escaped one (%3D), whose value is hidden on every scheme too, and 0
// when s[i:] starts with neither.
func eqWidth(s string, i int) int {
	switch {
	case s[i] == '=':
		return 1
	case s[i] == '%' && i+2 < len(s) && s[i+1] == '3' && s[i+2]|0x20 == 'd':
		return 3
	}
	return 0
}

// nameBefore returns the name of the '=' at eq in s: the text before it
// back to the previous byte of stops or escaped '=' (%3D), or to the start.
func nameBefore(s string, eq int) string {
	i := strings.LastIndexAny(s[:eq], stops) + 1
	// An escape holds no byte of stops, so one that counts lies after i.
	if j := max(strings.LastIndex(s[i:eq], "%3D"), strings.LastIndex(s[i:eq], "%3d")); j >= 0 {
		i += j + 3
	}
	return s[i:eq]
}

// secretText reports whether n, raw or percent-decoded, is a SecretName,
// or ends in one of the whole secret names after a byte that is no letter
// or digit (admin_pw, cam?hdnts): a name that the pair grammar would
// start there.
func secretText(n string) bool {
	return endsIn(n, secretNames, SecretName) || endsIn(decode(n), secretNames, SecretName)
}

// endsIn reports whether whole(n) holds, or n has a suffix in names (in any
// case) that starts after a byte that is no letter or digit.
func endsIn(n string, names []string, whole func(string) bool) bool {
	if whole(n) {
		return true
	}
	// Only a suffix as short as a name can be one: a long name of bytes
	// that are no letters is not lowered once per byte.
	longest := 0
	for _, name := range names {
		longest = max(longest, len(name))
	}
	for i := max(0, len(n)-longest-1); i < len(n); i++ {
		if c := n[i]; !isLetter(c) && (c < '0' || c > '9') && slices.Contains(names, strings.ToLower(n[i+1:])) {
			return true
		}
	}
	return false
}

// pairName reports whether n matches [A-Za-z][A-Za-z0-9-]*.
func pairName(n string) bool {
	if n == "" || !isLetter(n[0]) {
		return false
	}
	for i := 1; i < len(n); i++ {
		if c := n[i]; !isLetter(c) && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func isLetter(c byte) bool { return 'a' <= c|0x20 && c|0x20 <= 'z' }

// decode returns s with every valid %XX escape decoded; anything else is
// kept as it is.
func decode(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		c, w := unit(s, i)
		b = append(b, c)
		i += w
	}
	return string(b)
}

// unit returns the byte that s[i:] starts with, a %XX escape decoded, and
// how many bytes of s it takes.
func unit(s string, i int) (byte, int) {
	if s[i] == '%' && i+2 < len(s) {
		if h, l := unhex(s[i+1]), unhex(s[i+2]); h >= 0 && l >= 0 {
			return byte(h<<4 | l), 3
		}
	}
	return s[i], 1
}

func unhex(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c|0x20 && c|0x20 <= 'f':
		return int(c|0x20-'a') + 10
	}
	return -1
}

// hasPrefixFold reports whether s starts with p, ignoring case.
func hasPrefixFold(s, p string) bool {
	return len(s) >= len(p) && strings.EqualFold(s[:len(p)], p)
}

// afterColons returns the index in s just after its n-th colon, or -1 when
// s has fewer.
func afterColons(s string, n int) int {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			if n--; n == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// RTMPScheme reports whether scheme (any case) is rtmp, rtmps or
// rtmps+insecure: the schemes whose last path segment is a stream key.
func RTMPScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "rtmp", "rtmps", "rtmps+insecure":
		return true
	}
	return false
}

// rtmpFamily reports whether scheme (any case) is an RTMPScheme, with or
// without "+insecure": every scheme whose stream key URL and Masked hide,
// including rtmp+insecure, which RTMPScheme does not accept.
func rtmpFamily(scheme string) bool {
	return RTMPScheme(strings.TrimSuffix(strings.ToLower(scheme), "+insecure"))
}

// RTMPKey masks the stream name of an RTMP path, its last segment, keeping
// its first 2 characters; a name of up to 2 characters is masked whole.
func RTMPKey(path string) string {
	i := strings.LastIndexByte(path, '/')
	name := []rune(path[i+1:])
	if len(name) > 2 {
		name = name[:2]
	} else {
		name = nil
	}
	return path[:i+1] + string(name) + Mask
}

// Masked reports whether rawURL carries the mask in any place URL writes
// it: as rule 6's rest, as the password, as a lone user, as a value URL hides in the query,
// a path segment, the fragment or a streamid, for a scheme of the RTMP
// family (rtmpFamily) at the end of the stream name, in a URL nested in
// it, or as a whole value: the mask at the end of a query piece, of the
// path or of the fragment, after a '/' or an '=' or alone, which is what
// URL leaves of an encoded nested URL. Such a URL came back from URL, so
// it no longer holds the secret and must not be stored. The last form
// cannot be told from a value that is the mask's five letters of its own
// (http://h/x?mode=xxxxx): that is reported too.
func Masked(rawURL string) bool {
	if noScheme(rawURL) {
		rawURL = placeholder + rawURL
	}
	return maskedDepth(rawURL, 0)
}

// maskedDepth is Masked for a URL nested depth URLs deep.
func maskedDepth(rawURL string, depth int) bool {
	if scheme, ok := noAuthority(rawURL); ok {
		return rawURL[len(scheme)+1:] == Mask // rule 6's form
	}
	if !strings.Contains(rawURL, "://") && !queryOnly(rawURL) {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if u.User != nil {
		if pw, hasPW := u.User.Password(); hasPW {
			if pw == Mask {
				return true
			}
		} else if u.User.Username() == Mask {
			return true
		}
	}
	p := u.Opaque
	if p == "" {
		p = u.EscapedPath()
	}
	f := u.EscapedFragment()
	if maskedQuery(u.RawQuery, depth) || maskedNested(p, pathSpans(p, rtmpFamily(u.Scheme)), depth) ||
		maskedNested(f, fragSpans(f), depth) {
		return true
	}
	if rtmpFamily(u.Scheme) {
		p := strings.TrimRight(u.Path, "/")
		if u.Opaque != "" {
			p = u.Opaque
		}
		return p != "" && strings.HasSuffix(p[strings.LastIndexByte(p, '/')+1:], Mask)
	}
	return false
}
