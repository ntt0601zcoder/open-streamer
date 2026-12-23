package redact

import (
	"slices"
	"strings"
)

// Text is a text for people that may hold URLs (a stream's title, its
// description, a tag) as a response shows it: Value of it, but a token
// that cannot be read hides itself and not the whole text, so an address
// with a stray '%' or a bad port costs its reader one word. The mask
// stands in the token's place, and in that of what follows it and may
// belong to a secret of it (unreadableEnd). A text whose tokens can all be
// read, and one that Value hides whole for a token that reads (Ahead), is
// Value of it.
//
// A secret with a line break in it is hidden whole only as a password that
// holds one break alone and no '@' before it, and whose first line does not
// read as a port, alone or before a path: after "rtsp://admin:123",
// "rtsp://admin:" or "rtsp://admin:12/3" and a break, nothing is hidden. No
// URL holds a line break: this is for one that was wrapped when it was
// pasted.
//
// The bare mask it writes is no URL, so HoldsMask does not find it: a
// caller that takes the shown text back looks for Mask itself
// (spec.KeepTexts).
func Text(v string) string {
	if !strings.Contains(v, "://") || literal(strings.TrimSpace(v)) {
		return Value(v, false)
	}
	ts := Tokens(v)
	l := NewLookahead(v)
	var broken []TextSpan // the tokens that cannot be read
	var ats []int         // each '@' outside a token that can
	from := 0
	for _, t := range ts {
		_, read := token(v[t.At:t.End])
		if _, ahead := l.Ahead(t); read && ahead {
			return Value(v, false)
		}
		if !read {
			broken = append(broken, t)
			continue
		}
		ats = appendAts(ats, v, from, t.At)
		from = t.End
	}
	ats = appendAts(ats, v, from, len(v))
	var b strings.Builder
	at := 0
	for _, t := range broken {
		if t.At < at {
			continue // hidden with the token before it
		}
		b.WriteString(v[at:t.At])
		b.WriteString(Mask)
		at = unreadableEnd(l, t, ats)
	}
	b.WriteString(v[at:])
	return Value(b.String(), false)
}

// appendAts appends to ats where each '@' of s[from:to] is.
func appendAts(ats []int, s string, from, to int) []int {
	for i := from; i < to; i++ {
		if s[i] == '@' {
			ats = append(ats, i)
		}
	}
	return ats
}

// unreadableEnd is where what the token t of l's text hides ends, t being
// one that cannot be read. Nothing tells where a secret in it would end,
// so it is the last of these:
//   - the end of t;
//   - the end of the run of text that holds the line's last '@' of ats
//     (those in no URL that can be read, in order): what lies between may
//     be a password with white space in it. The next line counts too where a
//     URL may be wrapped inside its password: when t holds none of '/', '?'
//     and '#' and ends its line, and when t holds a ':' and no '@', and the
//     rest of its line none of ats;
//   - the end of the line, when what is hidden so far holds a value that
//     may run on past white space (runsOn).
func unreadableEnd(l *Lookahead, t TextSpan, ats []int) int {
	s, end := l.s, t.End
	_, rest, _ := strings.Cut(s[t.At:end], "://")
	stop := l.nextBreak(end)
	i, _ := slices.BinarySearch(ats, stop)
	open := strings.Contains(rest, ":") && !strings.Contains(rest, "@") && (i == 0 || ats[i-1] < end)
	if open || strings.TrimLeft(s[end:stop], asciiSpace) == "" && !strings.ContainsAny(rest, "/?#") {
		stop = l.wrapEnd(stop)
	}
	if i, _ := slices.BinarySearch(ats, stop); i > 0 && ats[i-1] >= end {
		end, _ = runAt(s, ats[i-1], false)
	}
	if runsOn(s[t.At:end]) {
		end = lineEnd(s, end)
	}
	return end
}

// lineEnd is where the line s[from:] starts in ends: its line break, or
// len(s).
func lineEnd(s string, from int) int {
	return index(s, from, func(r string) int { return strings.IndexAny(r, "\n\r") })
}

// runsOn reports whether tok, a token that cannot be read, holds a value
// URL hides that may hold white space: a stream key, the value of a secret
// name, a stream ID, or anything at all when tok is too long to be looked
// at.
func runsOn(tok string) bool {
	if len(tok) > MaxToken || nestedRTMP(tok) {
		return true
	}
	d := decode(tok)
	for i := range len(d) {
		if d[i] != '=' {
			continue
		}
		n := nameBefore(d, i)
		if j := strings.LastIndexByte(n, '?'); secretText(n) || strings.EqualFold(n[j+1:], "streamid") {
			return true
		}
	}
	return strings.Contains(d, "#!::")
}
