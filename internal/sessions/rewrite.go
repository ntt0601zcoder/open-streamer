package sessions

import (
	"bytes"
	"errors"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// maxRewrite is the largest playlist or manifest the wrapper rewrites; a
// larger one is answered 500, never served without the token.
const maxRewrite = 4 << 20

// The rewriter's errors. They quote nothing of the body or the token.
var (
	errRewriteSize    = errors.New("sessions: rewrite: body over 4 MiB")
	errRewriteElement = errors.New("sessions: rewrite: the manifest holds a URI the token cannot reach")
	errRewriteXML     = errors.New("sessions: rewrite: malformed manifest")
	errRewriteAttr    = errors.New("sessions: rewrite: the playlist holds a URI the token cannot reach")
)

// suffix is what rewrite appends to a URI, built once per document:
// "?token=T", and amp + "token=T" for a URI that has a query already.
type suffix struct{ q, amp []byte }

// rewrite appends to dst[:0] body with tok appended to every URI it holds
// (R-SE6): an MPD's when mpd, else an M3U8's. tok is a verified token's
// text, made of [A-Za-z0-9._-] only, so it needs no escaping in either.
// dst is reused when it is large enough, so a caller that keeps it
// allocates nothing in the steady state. What it cannot make safe (a URI
// the token would not reach) is an error, never a document served without
// the token.
func rewrite(dst, body []byte, tok string, mpd bool) ([]byte, error) {
	if len(body) > maxRewrite {
		return nil, errRewriteSize
	}
	amp := "&"
	if mpd {
		amp = "&amp;"
	}
	var qb, ab [len("&amp;token=") + token.MaxBytes]byte
	sfx := suffix{
		q:   append(append(qb[:0], "?token="...), tok...),
		amp: append(append(append(ab[:0], amp...), "token="...), tok...),
	}
	out := slices.Grow(dst[:0], len(body)+len(body)/2+256)
	if mpd {
		return rewriteMPD(out, body, &sfx)
	}
	return rewriteM3U8(out, body, &sfx)
}

// rewriteM3U8 appends the suffix to every URI line (not blank and not
// starting with "#") and to the quoted value of every URI attribute of an
// #EXT tag. Line ends, CR included, and everything else are kept byte for
// byte. A tag with another attribute whose name ends in URI (SERVER-URI,
// X-ASSET-URI), or a URI attribute that is not a closed quoted string, is
// an error.
func rewriteM3U8(out, body []byte, sfx *suffix) ([]byte, error) {
	from := 0 // body[from:] is not copied yet: untouched lines are copied in runs
	for pos := 0; pos < len(body); {
		end, next := len(body), len(body)
		if i := bytes.IndexByte(body[pos:], '\n'); i >= 0 {
			end, next = pos+i, pos+i+1
		}
		if end > pos && body[end-1] == '\r' {
			end--
		}
		content := body[pos:end]
		switch {
		case isBlank(content):
		case content[0] == '#':
			if !bytes.HasPrefix(content, []byte("#EXT")) || !bytes.Contains(content, []byte("URI")) {
				break // a comment, or a tag with no URI attribute: EXTINF and most tags
			}
			out = append(out, body[from:pos]...)
			var err error
			if out, err = appendTag(out, content, sfx); err != nil {
				return nil, err
			}
			from = end
		default:
			// Blanks around the URI stay where they are.
			lead, trail := 0, len(content)
			for content[lead] == ' ' || content[lead] == '\t' {
				lead++
			}
			for content[trail-1] == ' ' || content[trail-1] == '\t' {
				trail--
			}
			at, q, ok := insertAt(content[lead:trail])
			if !ok {
				break
			}
			at += pos + lead
			out = append(out, body[from:at]...)
			out = sfx.append(out, q)
			from = at
		}
		pos = next
	}
	return append(out, body[from:]...), nil
}

// isBlank reports whether b holds nothing but spaces and tabs.
func isBlank(b []byte) bool {
	for _, c := range b {
		if c != ' ' && c != '\t' {
			return false
		}
	}
	return true
}

// appendTag appends an #EXT tag line, with the suffix appended to the
// quoted value of each URI attribute of its attribute list (RFC 8216
// §4.2: name=value pairs separated by commas, a quoted value holding no
// quote). A part whose name is no attribute name ([A-Z0-9-], blanks
// around it aside), such as an EXTINF title, is copied as it is.
func appendTag(out, line []byte, sfx *suffix) ([]byte, error) {
	colon := bytes.IndexByte(line, ':')
	if colon < 0 {
		return append(out, line...), nil
	}
	out = append(out, line[:colon+1]...)
	rest := line[colon+1:]
	for len(rest) > 0 {
		// The attribute's name runs to "=" or ","; a part without "=" (the
		// duration and title of EXTINF) is no attribute.
		i := indexAttrEnd(rest)
		if i < 0 {
			return append(out, rest...), nil
		}
		if rest[i] == ',' {
			out = append(out, rest[:i+1]...)
			rest = rest[i+1:]
			continue
		}
		name := bytes.Trim(rest[:i], " \t")
		isURI := false
		if attrName(name) && bytes.HasSuffix(name, []byte("URI")) {
			if len(name) != len("URI") {
				return nil, errRewriteAttr
			}
			isURI = true
		}
		out = append(out, rest[:i+1]...)
		rest = rest[i+1:]
		if len(rest) > 0 && rest[0] == '"' {
			j := bytes.IndexByte(rest[1:], '"')
			if j < 0 {
				if isURI {
					return nil, errRewriteAttr
				}
				return append(out, rest...), nil
			}
			val := rest[1 : 1+j]
			out = append(out, '"')
			if isURI {
				out = appendURI(out, val, sfx)
			} else {
				out = append(out, val...)
			}
			out = append(out, '"')
			rest = rest[2+j:]
		} else if isURI {
			return nil, errRewriteAttr
		}
		if k := bytes.IndexByte(rest, ','); k >= 0 {
			out = append(out, rest[:k+1]...)
			rest = rest[k+1:]
			continue
		}
		return append(out, rest...), nil
	}
	return out, nil
}

// attrName reports whether b is an HLS attribute name: [A-Z0-9-]+.
func attrName(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// appendURI appends uri with the suffix in its query, before a fragment.
func appendURI(out, uri []byte, sfx *suffix) []byte {
	at, q, ok := insertAt(uri)
	if !ok {
		return append(out, uri...)
	}
	out = append(out, uri[:at]...)
	out = sfx.append(out, q)
	return append(out, uri[at:]...)
}

// append appends sfx.amp when query, else sfx.q.
func (sfx *suffix) append(out []byte, query bool) []byte {
	if query {
		return append(out, sfx.amp...)
	}
	return append(out, sfx.q...)
}

// insertAt returns where in uri the suffix goes (before a fragment) and
// whether uri has a query already; ok is false for a URI left as it is:
// an empty one, one with a scheme and one starting with "//".
func insertAt(uri []byte) (at int, query, ok bool) {
	if len(uri) == 0 || hasScheme(uri) || (len(uri) > 1 && uri[0] == '/' && uri[1] == '/') {
		return 0, false, false
	}
	// One loop over a URI that is a few bytes long: cheaper than two
	// IndexByte calls.
	for i, c := range uri {
		switch c {
		case '#':
			return i, query, true
		case '?':
			query = true
		}
	}
	return len(uri), query, true
}

// hasScheme reports whether uri starts with an RFC 3986 scheme and ":".
func hasScheme(uri []byte) bool {
	for i, c := range uri {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'):
		case i > 0 && c == ':':
			return true
		default:
			return false
		}
	}
	return false
}

// rewriteMPD appends tok to the value of every unprefixed media and
// initialization attribute, in one pass over the bytes, with no XML
// parser: comments, processing instructions, CDATA and text (a BaseURL's
// included) are copied as they are. A manifest that holds a URI the token
// would not reach (a SegmentURL, Location or PatchLocation element; a
// sourceURL, index or href attribute; a bitstreamSwitching that is a URL
// template rather than a boolean), a DOCTYPE (whose entities could hold
// one) or that is malformed is an error.
func rewriteMPD(out, body []byte, sfx *suffix) ([]byte, error) {
	for len(body) > 0 {
		i := bytes.IndexByte(body, '<')
		if i < 0 {
			return append(out, body...), nil
		}
		out = append(out, body[:i]...)
		body = body[i:]
		var open, skip string // a markup copied as it is: its start and its end
		switch {
		case bytes.HasPrefix(body, []byte("<!--")):
			open, skip = "<!--", "-->"
		case bytes.HasPrefix(body, []byte("<![CDATA[")):
			open, skip = "<![CDATA[", "]]>"
		case bytes.HasPrefix(body, []byte("<?")):
			open, skip = "<?", "?>"
		case bytes.HasPrefix(body, []byte("<!")):
			return nil, errRewriteElement // a DOCTYPE: its entities could hold a URI
		case bytes.HasPrefix(body, []byte("</")):
			open, skip = "</", ">"
		}
		if skip != "" {
			j := bytes.Index(body[len(open):], []byte(skip))
			if j < 0 {
				return nil, errRewriteXML
			}
			n := len(open) + j + len(skip)
			out = append(out, body[:n]...)
			body = body[n:]
			continue
		}
		var err error
		out, body, err = appendElement(out, body, sfx)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// appendElement appends the start tag body starts with ("<name attrs>" or
// "<name attrs/>") and returns what follows it.
func appendElement(out, body []byte, sfx *suffix) ([]byte, []byte, error) {
	n := 1 + nameLen(body[1:])
	if n == 1 {
		return nil, nil, errRewriteXML
	}
	switch string(localName(body[1:n])) {
	case "SegmentURL", "Location", "PatchLocation":
		return nil, nil, errRewriteElement
	}
	out = append(out, body[:n]...)
	body = body[n:]
	for {
		ws := 0
		for ws < len(body) && isSpace(body[ws]) {
			ws++
		}
		out = append(out, body[:ws]...)
		body = body[ws:]
		switch {
		case len(body) == 0:
			return nil, nil, errRewriteXML
		case body[0] == '>':
			return append(out, '>'), body[1:], nil
		case bytes.HasPrefix(body, []byte("/>")):
			return append(out, "/>"...), body[2:], nil
		case ws == 0:
			return nil, nil, errRewriteXML
		}
		k := nameLen(body)
		if k == 0 {
			return nil, nil, errRewriteXML
		}
		name := body[:k]
		switch {
		case string(name) == "sourceURL", string(name) == "index", string(localName(name)) == "href":
			return nil, nil, errRewriteElement
		}
		p := k
		for p < len(body) && isSpace(body[p]) {
			p++
		}
		if p >= len(body) || body[p] != '=' {
			return nil, nil, errRewriteXML
		}
		p++
		for p < len(body) && isSpace(body[p]) {
			p++
		}
		if p >= len(body) || (body[p] != '"' && body[p] != '\'') {
			return nil, nil, errRewriteXML
		}
		q := body[p]
		e := bytes.IndexByte(body[p+1:], q)
		if e < 0 {
			return nil, nil, errRewriteXML
		}
		val := body[p+1 : p+1+e]
		if string(name) == "bitstreamSwitching" && string(val) != "true" && string(val) != "false" {
			return nil, nil, errRewriteElement // a SegmentTemplate's bitstream switching segment URL
		}
		out = append(out, body[:p+1]...)
		if string(name) == "media" || string(name) == "initialization" {
			if bytes.Contains(val, []byte("&#")) {
				return nil, nil, errRewriteElement // a character reference could hide a "?" or a "#"
			}
			out = appendURI(out, val, sfx)
		} else {
			out = append(out, val...)
		}
		out = append(out, q)
		body = body[p+2+e:]
	}
}

// nameLen is the length of the XML name b starts with: what runs to a
// space, "=", "/", ">" or a quote.
func nameLen(b []byte) int {
	for i, c := range b {
		if isSpace(c) || c == '=' || c == '/' || c == '>' || c == '"' || c == '\'' || c == '<' {
			return i
		}
	}
	return len(b)
}

// localName is a qualified name without its prefix.
func localName(name []byte) []byte {
	if i := bytes.LastIndexByte(name, ':'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// indexAttrEnd is the index of the first "=" or "," of b, or -1.
func indexAttrEnd(b []byte) int {
	for i, c := range b {
		if c == '=' || c == ',' {
			return i
		}
	}
	return -1
}
