package redact

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TextSpan is the bytes [At, End) of a text.
type TextSpan struct{ At, End int }

// The bounds that keep the work on one token small and fixed: a token
// longer than MaxToken is not read at all and hidden whole, and at most
// MaxPieces URLs between white space that is not ASCII are judged in one
// token.
const (
	MaxToken  = 4 << 10
	MaxPieces = 8
)

// NextToken finds the first URL-shaped token of s at or after from: what
// logging.URLPattern matches in a log line, a scheme, "://" and everything
// to the next white space. With wide false that is ASCII's white space,
// as in a log line and as URL sees a URL; with wide true the token also
// ends at white space that is not ASCII (NEL, a no-break space, U+3000,
// LS, PS and the other separators). A token is judged both ways (Pieces).
// A "://" with no scheme before it that starts with a letter (://u:pw@h,
// 1://, or one after a letter that is not ASCII: U+0130://u:pw@h) starts
// a token too, beyond the pattern, where it may hold a credential
// (credentialAhead): no URL reads it, so it is hidden, while a
// placeholder such as <vod_name>://<path> stays text.
// It is written out, not a regular expression, because it runs over a
// whole config text several times. A caller that finds a text's tokens in
// order uses a Finder, which reads the text a fixed number of times.
func NextToken(s string, from int, wide bool) (TextSpan, bool) {
	return NewFinder(s, wide).Next(from)
}

// A Finder finds the URL-shaped tokens of one text (NextToken), asked
// from places that come in order: it keeps the run it read last, and
// where the next '@', line break and token with a scheme are
// (credentialAhead), so that each part of the text is read a fixed number
// of times however many "://" it holds.
type Finder struct {
	ahead         *Lookahead
	wide          bool
	runAt, runEnd int // the run last read, from runAt to runEnd
	sign          int // its last '=' or '%', or -1
}

// NewFinder returns a Finder over s; with wide, a token also ends at white
// space that is not ASCII.
func NewFinder(s string, wide bool) *Finder {
	return &Finder{ahead: NewLookahead(s), wide: wide, runAt: -1, runEnd: -1, sign: -1}
}

// Next is NextToken of the Finder's text from from.
func (f *Finder) Next(from int) (TextSpan, bool) {
	s := f.ahead.s
	for from < len(s) {
		i := strings.Index(s[from:], "://")
		if i < 0 {
			break
		}
		i += from
		// The scheme: the run of scheme bytes before "://", from its
		// first letter; none, and the token starts at "://".
		at := i
		for at > from && schemeByte(s[at-1]) {
			at--
		}
		for at < i && !isLetter(s[at]) {
			at++
		}
		// A "://" that starts no token is followed by another in the
		// same run, which ends there too: the run is read once
		// (://://… on one line).
		if i+3 < f.runAt || i+3 > f.runEnd {
			f.runEnd, f.sign = runAt(s, i+3, f.wide)
			f.runAt = i + 3
		}
		end := f.runEnd
		if end > i+3 && (at < i || f.sign >= i+3 || f.credentialAhead(i, end)) {
			return TextSpan{at, end}, true
		}
		from = i + 1
	}
	return TextSpan{}, false
}

// runAt returns where the run of s that starts at i ends (tokenSpace,
// with wide as NextToken's), and where its last '=' or '%' is, or -1.
func runAt(s string, i int, wide bool) (end, sign int) {
	end, sign = i, -1
	for end < len(s) {
		r, w := rune(s[end]), 1
		if r >= utf8.RuneSelf {
			if !wide {
				end++
				continue
			}
			r, w = utf8.DecodeRuneInString(s[end:])
		}
		if tokenSpace(r) {
			break
		}
		if r == '=' || r == '%' {
			sign = end
		}
		end += w
	}
	return end, sign
}

// credentialAhead reports whether the "://" at s[i:] with no scheme before
// it, whose token runs to end and holds no '=' or '%' (a secret's name and
// value, escaped or not, which Next asks first), may hold a credential:
// the rest of its line holds an '@' (a userinfo, its secret perhaps
// holding white space, as Ahead follows it) before a token with a scheme
// (NextSchemed) and at most MaxToken bytes past the token. A "://" with no
// scheme may be part of that secret (://u:12 ://x@h), so the look-ahead
// goes on past it. Where the next '@', line break and token with a scheme
// are is kept (Lookahead), so the text is read once for all its "://".
func (f *Finder) credentialAhead(i, end int) bool {
	l := f.ahead
	stop := min(len(l.s), end+MaxToken, l.nextSchemed(i+3), l.nextBreak(i+3))
	return l.nextAt(i+3) < stop
}

// schemedAt reports whether the "://" at s[i:] has a scheme before it, a
// run of scheme bytes after from that starts with a letter, and a byte
// that is no white space after it: a token NextToken would start there.
func schemedAt(s string, from, i int) bool {
	if i+3 >= len(s) || tokenSpace(rune(s[i+3])) {
		return false
	}
	a := i
	for a > from && schemeByte(s[a-1]) {
		a--
	}
	for a < i && !isLetter(s[a]) {
		a++
	}
	return a < i
}

// NextSchemed returns where, in s[from:limit], the next token with a
// scheme starts (a "://" with none before it may be part of a secret that
// holds white space: rtsp://u:123 ://x@cam/s), or limit when there is
// none. Ahead and Scrub end a secret's look-ahead there.
func NextSchemed(s string, from, limit int) int {
	for at := from; at < limit; {
		i := strings.Index(s[at:limit], "://")
		if i < 0 {
			break
		}
		i += at
		if schemedAt(s, from, i) {
			a := i
			for a > from && schemeByte(s[a-1]) {
				a--
			}
			for !isLetter(s[a]) {
				a++
			}
			return a
		}
		at = i + 1
	}
	return limit
}

// tokenSpace reports whether r ends a token: the white space of a regular
// expression's \s and, beyond ASCII, NEL and every Unicode separator.
func tokenSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\f', '\r':
		return true
	}
	return r >= utf8.RuneSelf && (r == 0x85 || unicode.Is(unicode.Z, r))
}

// Pieces returns the URL-shaped tokens inside tok, a token of NextToken,
// when it is cut at white space that is not ASCII too, and whether it
// holds any such white space. ok is false when there are more than
// MaxPieces.
func Pieces(tok string) (ps []TextSpan, cut, ok bool) {
	for i := 0; i < len(tok) && !cut; i++ {
		if tok[i] >= utf8.RuneSelf {
			r, w := utf8.DecodeRuneInString(tok[i:])
			cut = tokenSpace(r)
			i += w - 1
		}
	}
	if !cut {
		return nil, false, true
	}
	f := NewFinder(tok, true)
	for at := 0; ; {
		t, found := f.Next(at)
		if !found {
			return ps, true, true
		}
		if len(ps) == MaxPieces {
			return nil, true, false
		}
		ps, at = append(ps, t), t.End
	}
}

// Tokens returns where the URL-shaped tokens of s are, between ASCII white
// space.
func Tokens(s string) []TextSpan {
	var out []TextSpan
	f := NewFinder(s, false)
	for at := 0; ; {
		t, ok := f.Next(at)
		if !ok {
			return out
		}
		out, at = append(out, t), t.End
	}
}

// Ahead reports whether the URL-shaped token t of s (a token of Tokens,
// cut at ASCII white space) may be the start of a userinfo whose secret
// holds white space, and where that secret ends. Such a token is cut at
// the secret's space, so it reads as a URL with only a host
// (rtsp://tok out of rtsp://tok en@cam/s, gopher://admin:123 out of
// gopher://admin:123 pw@cam/s) or not at all (rtsp://admin:my), and the
// whole does not parse either: neither shows the secret is there. It
// holds when both are true:
//   - the token's authority is open: the text after its "://" holds none
//     of '/', '?' and '#', and either no '@' or URL cannot read the token;
//   - the rest of its line, up to the next URL-shaped token with a scheme
//     (NextSchemed) and at most MaxToken bytes, holds an '@'.
//
// end is then just after the last such '@': the secret runs through it.
// A token with a path, a query, a fragment or a userinfo it reads has no
// look-ahead, so the reason written after an ordinary URL in a log line is
// kept (R-P18). The cost: a URL of a host alone followed on its line by an
// '@' (rtsp://cam failed, mail ops@example.org) loses what lies between.
//
// Ahead asks it of one token; a caller that asks it of each token of a
// text in order uses a Lookahead, which reads the text once.
func Ahead(s string, t TextSpan) (end int, ok bool) {
	return NewLookahead(s).Ahead(t)
}

// Lookahead answers Ahead for the tokens of one text, asked in the order
// they come: it keeps where the next token with a scheme, the next line
// break and the next '@' are, and finds each again only once the tokens
// have passed it. So a text with many tokens and no secret
// (://x ://x …) is read a fixed number of times, not up to MaxToken bytes
// for each token.
type Lookahead struct {
	s                string
	schemed, brk, at int // where each next one is, len(s) for none
	schemedFrom      int // where each was looked for from
	brkFrom, atFrom  int
	wrap, wrapFrom   int // wrapEnd's last answer, and the break it was for
}

// NewLookahead returns a Lookahead over s.
func NewLookahead(s string) *Lookahead {
	return &Lookahead{s: s, schemed: -1, brk: -1, at: -1, wrapFrom: -1}
}

// next returns *pos, found again from from when it lies before from or
// was looked for from after from.
func (l *Lookahead) next(pos, was *int, from int, find func(from int) int) int {
	if *pos < from || *was > from {
		*pos, *was = find(from), from
	}
	return *pos
}

// Ahead is Ahead of the Lookahead's text and t.
func (l *Lookahead) Ahead(t TextSpan) (end int, ok bool) {
	s := l.s
	tok := s[t.At:t.End]
	i := strings.Index(tok, "://")
	if i < 0 {
		return 0, false
	}
	auth := tok[i+len("://"):]
	if strings.ContainsAny(auth, "/?#") || strings.Contains(auth, "@") && URL(tok) != Invalid {
		return 0, false
	}
	stop := min(len(s), t.End+MaxToken, l.nextSchemed(t.End), l.nextBreak(t.End))
	if l.nextAt(t.End) >= stop {
		return 0, false
	}
	return t.End + strings.LastIndexByte(s[t.End:stop], '@') + 1, true
}

// nextSchemed is where the next token with a scheme at or after from
// starts (NextSchemed), or len(s).
func (l *Lookahead) nextSchemed(from int) int {
	return l.next(&l.schemed, &l.schemedFrom, from, func(from int) int { return NextSchemed(l.s, from, len(l.s)) })
}

// nextBreak is where the next line break at or after from is, or len(s).
func (l *Lookahead) nextBreak(from int) int {
	return l.next(&l.brk, &l.brkFrom, from, func(from int) int {
		return index(l.s, from, func(r string) int { return strings.IndexAny(r, "\n\r") })
	})
}

// wrapEnd is where the line that follows the line break at brk ends, empty
// lines left out: its line break, or len(s).
func (l *Lookahead) wrapEnd(brk int) int {
	if l.wrapFrom != brk {
		next := brk
		for next < len(l.s) && (l.s[next] == '\n' || l.s[next] == '\r') {
			next++
		}
		l.wrap, l.wrapFrom = lineEnd(l.s, next), brk
	}
	return l.wrap
}

// nextAt is where the next '@' at or after from is, or len(s).
func (l *Lookahead) nextAt(from int) int {
	return l.next(&l.at, &l.atFrom, from, func(from int) int {
		return index(l.s, from, func(r string) int { return strings.IndexByte(r, '@') })
	})
}

// index is where find finds something in s[from:], as an offset into s,
// or len(s).
func index(s string, from int, find func(string) int) int {
	if j := find(s[from:]); j >= 0 {
		return from + j
	}
	return len(s)
}

// anyAhead reports whether a URL-shaped token of s is one Ahead reports.
func anyAhead(s string) bool {
	l := NewLookahead(s)
	for _, t := range Tokens(s) {
		if _, ok := l.Ahead(t); ok {
			return true
		}
	}
	return false
}

// replaceTokens returns s with each URL-shaped token replaced by f of it.
func replaceTokens(s string, f func(tok string) string) string {
	var b strings.Builder
	at := 0
	for _, t := range Tokens(s) {
		b.WriteString(s[at:t.At])
		b.WriteString(f(s[t.At:t.End]))
		at = t.End
	}
	if at == 0 {
		return s
	}
	b.WriteString(s[at:])
	return b.String()
}

// HidesNew returns URL of v, whether it hid something there that was not
// hidden yet (its form differs from v as net/url alone writes it;
// comparing with v itself would take every escaped space for a secret),
// and whether v could be read as a URL at all. A v that cannot be read
// hides nothing here.
func HidesNew(v string) (r string, hid, read bool) {
	if noScheme(v) {
		r, hid, read = HidesNew(placeholder + v)
		if !read {
			return v, false, false
		}
		return dropScheme(r), hid, true
	}
	u, err := url.Parse(v)
	if err != nil {
		return v, false, false
	}
	if r = URL(v); r == Invalid {
		return v, false, false
	}
	return r, r != u.String(), true
}

// Value is a text value that may hold URLs (a config scalar, a stream's
// URL field) as a response shows it, judged both ways. Each URL-shaped
// token with something to hide is replaced by its redacted form (token)
// and the other tokens keep their bytes. Then a value that starts with a
// URL and runs on past that token's white space is judged whole, as the
// server reads it: when URL hides something in the whole that the tokens
// did not (a secret that holds a space), the value is URL's form of it.
// That is repeated until nothing changes. Before its tokens are judged,
// such a value whose whole form and token form disagree is judged by
// WholeHidesMore: a URL inside another whose secret holds a space is
// URL's form of the whole under a url key, as the stream API shows it,
// and that form or the bare mask anywhere else. The value is the bare mask when
// a token cannot be read or may be the start of a secret that holds white
// space (Ahead), when it does not settle, or when something was
// hidden and the result would not be known for a mask again (Masked,
// HoldsMask).
//
// With isURL, v is a field that holds one URL (a url key), and one that
// does not parse as a whole is the bare mask, whatever it starts with.
// Anywhere else such a value is text, judged by its tokens: a watermark
// text is not lost for holding a URL.
//
// v is a whole field, so rule 0 (URLWhole) comes first: a v whose trimmed
// text is literal, such as the VOD input movies://Phim Hay/tập 1.mp4, is
// shown as it is written, with or without isURL (R-V15).
//
// With isURL, a v whose trimmed text is a network URL without "//" (URL's
// rule 6, rtsp:/user:pw@h/x, or a scheme and '?': srt:?passphrase=s) in
// which URL hides something is URL of it, as the stream API shows it, and
// the bare mask when white space surrounds it, or when the token round
// would change that form: a URL nested in it can end, after its mask, at
// the bytes the whole wrote next, and be read again as a longer token,
// so the form would not settle. It is the bare mask, too, when it holds
// an RTMP URL (nestedRTMP): URL hides that URL's last segment as its key,
// and where the nested URL ends (white space, a folded line) the whole
// cannot tell, so what the server may read as the key could show.
func Value(v string, isURL bool) string {
	if isURL && nestedRTMPKey(strings.TrimSpace(v)) {
		return Mask
	}
	if t := strings.TrimSpace(v); isURL && bare(t) {
		r := URL(t)
		if r == Invalid {
			// As URLWhole shows it: the bare mask.
			return Mask
		}
		if masks(r) > masks(t) {
			if t != v || nestedRTMP(t) || tokenValue(r, isURL) != r {
				return Mask
			}
			return r
		}
	}
	return tokenValue(v, isURL)
}

// nestedRTMP reports whether s, once percent-decoded as URL reads a nested
// URL (findNested), holds "://" after a scheme of the RTMP family, in any
// ASCII case.
func nestedRTMP(s string) bool {
	return rtmpAt(decode(s), false) >= 0
}

// nestedRTMPKey reports whether s, a whole field, holds an RTMP URL nested
// in another one (after its first byte, once percent-decoded) with white
// space of any kind after it: URL takes the nested URL to the field's end
// and hides only its last segment as the key, while where the nested URL
// ends the whole cannot tell (rtsp://h/x?u=rtmp://h/live/<key> 0/0, a
// folded line). Value under a url key and URLWhole show such a field as
// the bare mask, so the config view and the stream API agree.
func nestedRTMPKey(s string) bool {
	d := decode(s)
	a := rtmpAt(d, true)
	return a >= 0 && strings.ContainsFunc(d[a:], func(r rune) bool { return tokenSpace(r) || unicode.IsSpace(r) })
}

// rtmpAt returns where the first scheme of the RTMP family before a "://"
// in d starts, after d's first byte when nested, or -1.
func rtmpAt(d string, nested bool) int {
	for from := 0; ; {
		i := strings.Index(d[from:], "://")
		if i < 0 {
			return -1
		}
		i += from
		a := i
		for a > from && schemeByte(d[a-1]) {
			a--
		}
		for a < i && !isLetter(d[a]) {
			a++
		}
		if a < i && (!nested || a > 0) && rtmpFamily(d[a:i]) {
			return a
		}
		from = i + 3
	}
}

// tokenValue is Value after its rule for a network URL without "//": the
// whole of Value for r, a form URL wrote, where URL of r is r.
func tokenValue(v string, isURL bool) string {
	if !strings.Contains(v, "://") || literal(strings.TrimSpace(v)) {
		return v
	}
	if isURL && wholeURL(strings.TrimSpace(v)) == Invalid {
		return Mask
	}
	r := settle(v, isURL)
	switch {
	case r == v:
		return v
	case isURL && wholeURL(strings.TrimSpace(r)) == Invalid:
		// Hiding a token left a whole that no longer parses: shown
		// again, it would be the bare mask.
		return Mask
	case masks(r) > masks(v) && !Masked(r) && !HoldsMask(r):
		// Something was hidden (the mask was written), and what is left
		// would not be known for a mask again: a write could send it
		// back and have it stored in the secret's place.
		return Mask
	}
	return r
}

// masks counts the mask's text in v, in any case: URL writes a scheme in
// lower case, which can make that text of letters that were there.
func masks(v string) int {
	return strings.Count(strings.ToLower(v), Mask)
}

// settle does Value's rounds; it returns the bare mask when a token cannot
// be read or the value does not settle. A pass first judges the value
// whole (WholeHidesMore): when that hides more than the tokens do, the
// value is that form and the pass has no token round.
func settle(v string, isURL bool) string {
	for range 4 {
		was := v
		// Only ASCII white space around the value is set aside here:
		// what is not ASCII at its end is part of the URL as the server
		// and the stream API read it, and the rest of what a token hid.
		// It is asked with the ASCII white space at the value's end first,
		// which the stream API reads as part of the URL too, then without.
		if form, ok := wholeForm(strings.TrimLeft(v, asciiSpace), isURL); ok {
			if v = form; v == was {
				return v
			}
			continue
		}
		if anyAhead(v) {
			// A token may be the start of a secret that holds white
			// space (Ahead): judged as one that cannot be read.
			return Mask
		}
		whole := false
		v = replaceTokens(v, func(tok string) string {
			r, ok := token(tok)
			whole = whole || !ok
			return r
		})
		if whole {
			return Mask
		}
		// The whole value, when it starts with a URL and is more than
		// that one token: the server and the stream API read it as one
		// URL, white space and all.
		if w := strings.TrimSpace(v); runsPast(w, false) {
			if r, hid, _ := HidesNew(w); hid {
				v = r
			}
		}
		if v == was {
			return v
		}
	}
	return Mask
}

// wholeForm is WholeHidesMore of w, then of w without the ASCII white space
// at its end.
func wholeForm(w string, isURL bool) (form string, ok bool) {
	if form, ok = WholeHidesMore(w, isURL); ok {
		return form, true
	}
	if t := strings.TrimRight(w, asciiSpace); len(t) < len(w) {
		return WholeHidesMore(t, isURL)
	}
	return "", false
}

// asciiSpace is ASCII's white space, as strings.TrimSpace reads it.
const asciiSpace = " \t\n\v\f\r"

// runsPast reports whether w starts with a URL-shaped token and runs on
// past it; with wide the token also ends at white space that is not ASCII
// (NextToken).
func runsPast(w string, wide bool) bool {
	t, ok := NextToken(w, 0, wide)
	return ok && t.At == 0 && t.End < len(w)
}

// wideTokens is Tokens with the tokens also cut at white space that is not
// ASCII.
func wideTokens(s string) []TextSpan {
	var out []TextSpan
	f := NewFinder(s, true)
	for at := 0; ; {
		t, ok := f.Next(at)
		if !ok {
			return out
		}
		out, at = append(out, t), t.End
	}
}

// MaxRests bounds the URL-shaped tokens of a value judged with their rest:
// a value, or a comment's line, with more is judged token by token.
const MaxRests = 4

// WholeHidesMore judges w, which starts with a URL-shaped token and runs
// on past it, as one URL. Its tokens here end at white space of either
// kind (NextToken's wide): a secret may hold a no-break space as it may
// hold a space, and a token between ASCII white space that holds one is
// judged as a first token and its rest too. isURL says w is the value of a
// url key. ok is false, and w is judged by its tokens as before, unless
// all of these hold:
//   - len(w) <= MaxToken, w has at most MaxRests URL-shaped tokens, and
//     token reads every one of them;
//   - the whole has something to hide (HidesNew of w);
//   - the two forms disagree: the whole's form wr is not T, which is
//     net/url's writing (Parse, then String) of w with each token replaced
//     by token's form; a T that does not parse is "no".
//
// Then, the first that applies:
//  1. wr is T with more of it under the mask (onlyHidesMore): wr;
//  2. isURL, w has one token and the one thing hidden runs from inside
//     it into the rest (straddles): wr, which is what the stream API shows
//     of it;
//  3. token's form of the first token ends in the mask and is not the
//     token: the bare mask, since the rest may be the end of what the
//     token hid;
//  4. otherwise ok is false.
//
// The whole's form is shown only where it provably shows nothing the token
// round hid: URL reads the white space into one secret and may show what a
// token's own reading hid.
func WholeHidesMore(w string, isURL bool) (form string, ok bool) {
	if len(w) > MaxToken || !runsPast(w, true) {
		return "", false
	}
	ts := wideTokens(w)
	if len(ts) > MaxRests {
		return "", false
	}
	var b strings.Builder
	at, firstForm := 0, ""
	for i, t := range ts {
		r, read := token(w[t.At:t.End])
		if !read {
			return "", false
		}
		if i == 0 {
			firstForm = r
		}
		b.WriteString(w[at:t.At])
		b.WriteString(r)
		at = t.End
	}
	b.WriteString(w[at:])
	wr, hid, _ := HidesNew(w)
	if !hid {
		return "", false
	}
	u, err := url.Parse(b.String())
	if err != nil {
		return "", false
	}
	tr := u.String()
	if tr == wr {
		return "", false
	}
	first, rest := w[:ts[0].End], w[ts[0].End:]
	switch {
	case onlyHidesMore(wr, tr):
		return wr, true
	case isURL && len(ts) == 1 && straddles(wr, first, rest):
		return wr, true
	case firstForm != first && strings.HasSuffix(firstForm, Mask):
		return Mask, true
	}
	return "", false
}

// onlyHidesMore reports whether wr is tr with more of it under the mask:
// the pieces of wr between its masks are found in tr in order, the first
// at tr's start and the last at tr's end. ASCII case is no difference:
// URL writes a nested URL's scheme in lower case, net/url only the outer
// one.
func onlyHidesMore(wr, tr string) bool {
	wr, tr = asciiLower(wr), asciiLower(tr)
	ps := strings.Split(wr, Mask)
	if len(ps) < 2 || !strings.HasPrefix(tr, ps[0]) || !strings.HasSuffix(tr, ps[len(ps)-1]) {
		return false
	}
	at := len(ps[0])
	for _, p := range ps[1 : len(ps)-1] {
		i := strings.Index(tr[at:], p)
		if i < 0 {
			return false
		}
		at += i + len(p)
	}
	return len(tr)-len(ps[len(ps)-1]) >= at
}

// asciiLower is s with its ASCII capital letters in lower case, and every
// other byte as it is: the same length, so no letter beyond ASCII (the
// Kelvin sign, U+0130) is read as one of ASCII's.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// straddles reports whether wr is a start of the first token, one mask,
// and an end of the rest: the one thing hidden runs from inside the token,
// over the white space after it, into the rest. White space that is not
// ASCII is part of the rest as net/url escapes it.
func straddles(wr, first, rest string) bool {
	if strings.Count(wr, Mask) != 1 {
		return false
	}
	head, tail, _ := strings.Cut(wr, Mask)
	if len(head) >= len(first) || !strings.EqualFold(head, first[:len(head)]) {
		return false
	}
	u, err := url.Parse("x://x/" + strings.TrimLeft(rest, " \t"))
	if err != nil {
		return false
	}
	esc := strings.TrimPrefix(u.String(), "x://x/")
	return len(tail) < len(esc) && strings.HasSuffix(esc, tail) || tail == "" && len(esc) > 0
}

// hides reports whether r, URL of tok, hid something in it. Hiding always
// writes the mask, so a form without the mask's text hid nothing, and a
// form equal to tok is URL's own.
func hides(r, tok string) bool {
	return r != tok && strings.Contains(r, Mask)
}

// token is a value's URL-shaped token as a response shows it, judged both
// ways (BothWays): each URL between white space that is not ASCII goes
// through URL (Pieces), so a URL glued to another by such white space is
// hidden; and the whole token does, so a secret that holds such white
// space is hidden whole and not up to it. That is repeated until nothing
// changes: URL escapes that white space in a URL it changed. ok is false
// when the token is longer than MaxToken, when URL cannot parse it or one
// of its pieces, when it has more than MaxPieces, or when it does not
// settle.
func token(tok string) (out string, ok bool) {
	if len(tok) > MaxToken {
		return tok, false
	}
	strict := func(t string) (string, bool) {
		r := URL(t)
		if r == Invalid {
			return "", false
		}
		if !hides(r, t) {
			r = t
		}
		return r, true
	}
	for range 4 {
		was := tok
		if tok, ok = BothWays(tok, strict); !ok {
			return was, false
		}
		if tok == was {
			return tok, true
		}
	}
	return tok, false
}

// BothWays redacts tok by f in each of its pieces, then as a whole. The
// pieces come first: redacting the whole escapes the white space between
// them, and what was a URL of its own after it would no longer be seen as
// one. ok is false when f fails or there are more than MaxPieces.
func BothWays(tok string, f func(string) (string, bool)) (out string, ok bool) {
	ps, cut, ok := Pieces(tok)
	if !ok {
		return "", false
	}
	if cut {
		var b strings.Builder
		at := 0
		for _, p := range ps {
			r, ok := f(tok[p.At:p.End])
			if !ok {
				return "", false
			}
			b.WriteString(tok[at:p.At])
			b.WriteString(r)
			at = p.End
		}
		b.WriteString(tok[at:])
		tok = b.String()
	}
	return f(tok)
}

// HoldsMask reports whether v holds a URL-shaped token that Masked
// reports, between white space of either kind: a value Value wrote a mask
// into. The white space that is not ASCII is also looked for escaped, as
// URL writes it in a token it changed. A token with more pieces than are
// judged counts when it holds the mask's text.
func HoldsMask(v string) bool {
	if !strings.Contains(v, Mask) {
		return false
	}
	for _, t := range Tokens(v) {
		tok := v[t.At:t.End]
		if Masked(tok) || pieceMasked(tok) || pieceMasked(decode(tok)) {
			return true
		}
	}
	return false
}

// pieceMasked reports whether one of tok's pieces is Masked, or tok has
// more pieces than are judged and holds the mask's text.
func pieceMasked(tok string) bool {
	ps, cut, ok := Pieces(tok)
	if !ok {
		return strings.Contains(tok, Mask)
	}
	for _, p := range ps {
		if cut && Masked(tok[p.At:p.End]) {
			return true
		}
	}
	return false
}
