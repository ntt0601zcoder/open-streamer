package config

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// passphraseKey is the key of a stream's SRT passphrase, whose value Mask
// hides whole and Unmask resolves.
const passphraseKey = "srt_passphrase"

// tokenSecretKey is the key of the sessions section's HMAC key, write-only
// (R-SE3): one of secretKeys.
const tokenSecretKey = "token_secret"

// passwordKey is the key of a user's password hash, write-only: one of
// secretKeys, resolved by resolveUsers.
const passwordKey = "password"

// secretKeys are the keys under which Mask hides every scalar, in any case,
// anywhere, and after which it hides the rest of a comment's line
// (passRests). srt_passphrase's comment rule is today's; every other key
// must not follow a token character (but a quote, a '#' or a '.'), so a
// comment's client_secret: is not taken by the secret entry, while a key
// path such as targets[0].secret: is; and password as a pair of a URL's
// query or path (http://h/x?password=) is left to the URL's own rules. A
// key may extend another: every key is tried at each place (restAt). A
// later section adds its write-only key here and a resolver to resolvers,
// nothing else (X6a).
var secretKeys = []string{passphraseKey, secretKey, tokenSecretKey, passwordKey}

// headersKey is the key under which Mask hides every value.
const headersKey = "headers"

// tokenTail are the bytes cut from the end of a raw token before it is
// judged (R-T8): in the text, the URL pattern's "everything to the next
// white space" takes YAML's own closing punctuation with it.
const tokenTail = "\"',]}"

// ETag is the config's entity tag (R-T12): `"` + the first 32 hex digits
// of redact.Tag(text) + `"`. It is the same for the same text within one
// process and changes when the server restarts; no guess of the text can
// be tested against it.
func ETag(text []byte) string {
	return `"` + hex.EncodeToString(redact.Tag(text))[:32] + `"`
}

// Mask returns text as an API response shows it (R-T8). In every scalar,
// keys and values, each URL-shaped token whose redact.URL form carries a
// mask is replaced by that form, a value that starts with a URL is also
// judged whole (maskValue), and a scalar holding a token redact.URL cannot
// parse becomes redact.Mask whole, but for a stream's title, description and
// tags, which keep the text around such a token (redact.Text); every
// non-empty scalar under a key of secretKeys (srt_passphrase, a webhook's
// secret, sessions.token_secret, a user's password hash), in any case and
// anywhere, becomes redact.Mask, and so does every !!binary scalar; under a
// headers key, in any case, every value becomes redact.Mask and the names
// of its mapping are shown (R-D10), but for server.api.cors.headers, a list
// of names (corsHeaderNames); in
// every comment each URL-shaped token goes through redact.URL, a password
// hash becomes the mask (redact.Hashes), whatever follows a key of
// secretKeys on a line (passRests) becomes the mask, and so does what
// headerRest finds on a line (R-D11): what follows the word headers, and
// the value of a lone pair whose name reads as a credential's or a
// header's. Everything else is copied byte for byte, and a text that
// needs nothing hidden is returned as it is, the same slice. When a scalar
// cannot be replaced in place, or the output's bytes still hold a
// URL-shaped token with something to hide (a comment the parser dropped),
// the document is re-encoded through the node tree, as SetStream does;
// when that text still holds such a token, once more with every scalar
// that holds a URL or a '#' in double quotes. A text in UTF-16 is always
// re-encoded, to UTF-8, also when it holds no secret. It returns an error,
// and no text, when the text is not YAML or when the re-encoded bytes
// still hold such a token.
//
// Whatever path it took, the text it returns was decoded again and holds
// nothing Mask would hide, so Mask of it is the same text. The work grows
// with the text's length and no faster than n log n (the changes are
// sorted): a token is read at most a fixed number of times, one longer
// than 4 KiB not at all, and a scalar's place on its line is found from
// an index of the line, also when the whole config is one line.
func Mask(text []byte) ([]byte, error) {
	root, err := decodeNode(text)
	if err != nil {
		return nil, &SyntaxError{Err: err}
	}
	seen := newScan()
	m := masker{scan: seen, names: corsHeaderNames(root), texts: textNodes(root)}
	m.node(root)
	if !m.changed() {
		if seen.rawClean(text, root) {
			return text, nil
		}
	} else if out, ok := m.patch(text, root); ok && seen.shown(out, root) {
		return out, nil
	}
	// The node tree now holds what must be shown: encode it. The second
	// round puts every URL in double quotes, where its bytes are judged
	// by its value and YAML's punctuation cannot touch it.
	for _, quote := range []bool{false, true} {
		if quote {
			quoteHidable(root)
		}
		if out, err := encode(root, "mask"); err == nil && seen.shown(out, nil) {
			return out, nil
		}
	}
	return nil, errors.New("config: mask: the text cannot be shown with its secrets hidden")
}

// shown reports whether out is fit for a response: it decodes, to want
// when that is given, the tree holds nothing Mask would hide and neither
// do the bytes.
func shown(out []byte, want *yaml.Node) bool {
	return (*scan)(nil).shown(out, want)
}

func (s *scan) shown(out []byte, want *yaml.Node) bool {
	root, err := decodeNode(out)
	if err != nil || (want != nil && !sameTree(root, want)) {
		return false
	}
	m := masker{scan: s, names: corsHeaderNames(root), texts: textNodes(root)}
	m.node(root)
	return !m.changed() && s.rawClean(out, root)
}

// change is one scalar whose value the tree now holds differently from
// the text: old is the value the text holds.
type change struct {
	n   *yaml.Node
	old string
}

// passRests finds the keys of secretKeys in the lines of s, in any ASCII
// case, each where restAt finds it, with an optional closing quote and a
// ':' or '=' after it, and returns what follows each on its line: the
// first on a line, since what follows it runs to the line's end. A line
// ends at any of YAML's line breaks.
func passRests(s string) []span {
	var out []span
	inURL := false // s[i] is in a token, between white space, after its "://"
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\r':
			inURL = false
		case ':':
			inURL = inURL || strings.HasPrefix(s[i:], "://")
		}
		j, ok := restAt(s, i, inURL)
		if !ok {
			continue
		}
		end := j
		for end < len(s) && s[end] != '\n' && s[end] != '\r' && wideBreak(s[end:]) == 0 {
			end++
		}
		out = append(out, span{j, end})
		i, inURL = end-1, false
	}
	return out
}

// restAt reports whether a key of secretKeys is written at s[i:], in any
// ASCII case, followed by an optional closing quote, blanks and a ':' or
// '=', and returns where what follows that starts. Bytes are folded by
// themselves, never as runes of another length. srt_passphrase may follow
// anything; every other key follows the text's start or a byte that is no
// token character, a quote, a '#' (headerRest's rule a) or a '.', which
// ends a key path such as targets[0].secret, the server's own notation in
// its error texts. The one exception is password= right after a '?', a '/'
// or a ';' inside a URL (inURL): a pair of its query or path, of which
// redact.URL hides the value and keeps the rest. Outside one, "; password"
// is an INI comment's. Every key is tried, so a key that extends another
// one of the list ("secret", "secret_key") is found too.
func restAt(s string, i int, inURL bool) (rest int, ok bool) {
	for _, k := range secretKeys {
		// The first byte alone rules out most places, cheaply: this runs at
		// every byte of a comment.
		if len(s)-i < len(k) || s[i]|0x20 != k[0] || !strings.EqualFold(s[i:i+len(k)], k) {
			continue
		}
		if k != passphraseKey && i > 0 && tokenChar(s[i-1]) && s[i-1] != '\'' && s[i-1] != '#' && s[i-1] != '.' {
			continue
		}
		j := i + len(k)
		if j < len(s) && (s[j] == '"' || s[j] == '\'') {
			j++
		}
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		if j == len(s) || s[j] != ':' && s[j] != '=' {
			continue
		}
		if k == passwordKey && inURL && j == i+len(k) && s[j] == '=' && strings.IndexByte("?/;", s[i-1]) >= 0 {
			continue
		}
		return j + 1, true
	}
	return 0, false
}

// mayHoldKey reports whether s may hold a key of secretKeys for passRests:
// it holds a '_', as srt_passphrase does, or another key in any ASCII case.
// A text it reports false for has no rest passRests would find.
func mayHoldKey(s string) bool {
	if strings.Contains(s, "_") {
		return true
	}
	for _, k := range secretKeys {
		if strings.Contains(k, "_") {
			continue // the '_' already answered
		}
		for i := 0; i+len(k) <= len(s); i++ {
			if strings.EqualFold(s[i:i+len(k)], k) {
				return true
			}
		}
	}
	return false
}

// wideBreak is the length of the NEL, LS or PS that s starts with, or 0.
func wideBreak(s string) int {
	for _, b := range wideBreaks {
		if strings.HasPrefix(s, string(b)) {
			return len(b)
		}
	}
	return 0
}

// The bounds that keep the work on one token small and fixed: a token
// longer than maxToken is not read at all and hidden whole; at most
// maxTail closing bytes are cut from a token's end, and at most tailTries
// of the prefixes that leaves are tried; and at most maxNested URLs, each
// after a '#' inside the one before, are judged in one token, and at most
// maxPieces URLs between white space that is not ASCII.
const (
	maxToken  = redact.MaxToken
	maxTail   = 12
	tailTries = 4
	maxNested = 8
	maxPieces = redact.MaxPieces
)

// The rules for a value that may hold URLs are redact's, which the stream
// API shows a URL by too (spec.Stream.Redacted): one implementation, so
// the config view and the stream view of a value agree. These give them
// this file's span.

// nextToken is redact.NextToken.
func nextToken(s string, from int, wide bool) (span, bool) {
	return nextFrom(redact.NewFinder(s, wide), from)
}

// nextFrom is f's next token from from (redact.Finder), as a span.
func nextFrom(f *redact.Finder, from int) (span, bool) {
	t, ok := f.Next(from)
	return span{t.At, t.End}, ok
}

// pieces is redact.Pieces.
func pieces(tok string) (ps []span, cut, ok bool) {
	rs, cut, ok := redact.Pieces(tok)
	for _, r := range rs {
		ps = append(ps, span{r.At, r.End})
	}
	return ps, cut, ok
}

// tokens returns where the URL-shaped tokens of s are (redact.Tokens).
func tokens(s string) []span {
	ts := redact.Tokens(s)
	out := make([]span, 0, len(ts))
	for _, t := range ts {
		out = append(out, span{t.At, t.End})
	}
	return out
}

// bothWays is redact.BothWays.
func bothWays(tok string, f func(string) (string, bool)) (out string, ok bool) {
	return redact.BothWays(tok, f)
}

// hidesNew is redact.HidesNew.
func hidesNew(v string) (r string, hid, read bool) { return redact.HidesNew(v) }

// maskValue is a scalar's value as a response shows it (redact.Value).
func maskValue(v string) string { return maskScalar(v, false) }

// maskScalar is maskValue; with url, v is the value of a url key, which
// the stream API shows by the same rule.
func maskScalar(v string, url bool) string { return redact.Value(v, url) }

// maskedComment is what a comment that is hidden whole reads.
const maskedComment = "# " + redact.Mask

// commentChange is a line comment the tree now holds as maskedComment.
type commentChange struct {
	n   *yaml.Node
	old string
}

// masker hides the secrets of a node tree and records what it changed.
type masker struct {
	changes []change
	// comments is set when a comment's text was changed (commentLine).
	comments bool
	// lines are the line comments that were hidden whole.
	lines []commentChange
	// scan remembers the tokens of the text being masked; it may be nil.
	scan *scan
	// url is the value of the url key being walked.
	url *yaml.Node
	// aliased are the alias targets already hidden under a passphrase
	// key.
	aliased map[*yaml.Node]bool
	// recoded is set when something changed that no edit of the bytes
	// can follow: a tag was dropped, or a value was reached through an
	// alias.
	recoded bool
	// names is the value of server.api.cors.headers (corsHeaderNames), or
	// nil: a list of header names, not of values, walked as every list is.
	names *yaml.Node
	// texts are the streams' texts for people (textNodes).
	texts map[*yaml.Node]bool
}

func (m *masker) changed() bool {
	return len(m.changes) > 0 || len(m.lines) > 0 || m.comments || m.recoded
}

// node hides the secrets under n.
func (m *masker) node(n *yaml.Node) {
	n.HeadComment = m.comment(n.HeadComment)
	n.LineComment = m.comment(n.LineComment)
	n.FootComment = m.comment(n.FootComment)
	if strings.Contains(n.Tag, "://") && (maskValue(n.Tag) != n.Tag || !cleanRaw(n.Tag)) {
		// A tag that is a URL with a secret, or one the scan of the text
		// would not accept (a literal URL that does not parse,
		// movies://a:b/c.ts, which a value shows as written): nothing
		// reads it, it goes.
		n.Tag, n.Style, m.recoded = "", n.Style&^yaml.TaggedStyle, true
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.ShortTag() == binaryTag {
			// Its value is base64 of what the decoder hands on: what it
			// holds cannot be judged by its text, so it is hidden whole.
			if n.Value != "" {
				m.hide(n)
			}
			return
		}
		if m.texts[n] {
			m.set(n, redact.Text(n.Value))
			return
		}
		m.set(n, maskScalar(n.Value, n == m.url))
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			switch {
			case passKey(k):
				m.lineComment(k)
				m.under(v)
			case keyIs(k, headersKey) && v == m.names:
				// The names are shown, and the comments beside the key,
				// the list and each name go whole, as under any headers
				// key: the raw scan judges a headers line the same way.
				m.lineComment(k)
				m.lineComment(v)
				for _, e := range v.Content {
					m.lineComment(e)
				}
			case keyIs(k, headersKey):
				m.lineComment(k)
				m.headers(v)
			}
			m.node(k)
			if k.Kind == yaml.ScalarNode && k.Value == "url" {
				m.url = v
			}
			m.node(v)
		}
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			m.node(c)
		}
	case yaml.AliasNode:
		// Its target is hidden where it is written.
	}
}

// corsHeaderNames returns the value of server.api.cors.headers in the
// document root when it is a list of plain scalars: the header names a
// browser may send cross-origin (R-CN5), which hold no value and which an
// editor must see to edit. Hidden under the headers rule, every write of
// the config editor would store the mask as a header name, since Unmask
// resolves only the sections that hold secrets. Its scalars are still
// walked as every scalar is, and every line comment beside the key, the
// list or a name is hidden whole, as under any headers key. Any other
// shape, a key written another way (in another case, in base64, behind an
// alias) and any other headers key is hidden as before; nil when there is
// no such list.
func corsHeaderNames(root *yaml.Node) *yaml.Node {
	h := child(child(child(child(topMapping(root), "server"), "api"), "cors"), headersKey)
	if h == nil || h.Kind != yaml.SequenceNode {
		return nil
	}
	for _, e := range h.Content {
		if e.Kind != yaml.ScalarNode || e.ShortTag() == binaryTag {
			return nil
		}
	}
	return h
}

// textNodes are the title, description and tags scalars of the document's
// streams and templates, the ones resolve gives spec.KeepTexts: they are
// shown by redact.Text, as the stream API shows them.
func textNodes(root *yaml.Node) map[*yaml.Node]bool {
	out := make(map[*yaml.Node]bool)
	for _, seq := range []*yaml.Node{streamsNode(root), templatesNode(root)} {
		if seq == nil {
			continue
		}
		for _, e := range seq.Content {
			var s secrets
			s.addTexts(e)
			for _, n := range slices.Concat(s.title, s.description, s.tags) {
				out[n] = true
			}
		}
	}
	return out
}

// binaryTag is the tag of a scalar written in base64.
const binaryTag = "!!binary"

// passKey reports whether the mapping key k is one of secretKeys (keyIs).
func passKey(k *yaml.Node) bool {
	text, ok := keyText(k)
	if !ok {
		return false
	}
	for _, name := range secretKeys {
		if strings.EqualFold(text, name) {
			return true
		}
	}
	return false
}

// keyIs reports whether the mapping key k is the key named name as the
// decoder reads it: in any case, also behind an alias or written in
// base64.
func keyIs(k *yaml.Node, name string) bool {
	text, ok := keyText(k)
	return ok && strings.EqualFold(text, name)
}

// keyText is the text of the mapping key k as the decoder reads it, behind
// an alias or written in base64; ok is false when k is no scalar or its
// base64 does not decode.
func keyText(k *yaml.Node) (text string, ok bool) {
	for range 8 {
		if k.Kind != yaml.AliasNode || k.Alias == nil {
			break
		}
		k = k.Alias
	}
	if k.Kind != yaml.ScalarNode {
		return "", false
	}
	text = k.Value
	if k.ShortTag() == binaryTag {
		b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(text), ""))
		if err != nil {
			return "", false
		}
		text = string(b)
	}
	return text, true
}

// headers hides the values under the value v of a headers key (R-D10).
// When v, after its aliases, is a mapping, each of its values is hidden as
// under hides one, with the line comment beside its name; the names stay,
// and are walked as every scalar is. Anything else is hidden whole, as
// under hides it: a headers key that holds no mapping holds no name. The
// line comment beside v goes whatever v is, as the one beside the key
// does (node): an old value is often left after a flow mapping's brace.
func (m *masker) headers(v *yaml.Node) {
	m.lineComment(v)
	target := v
	for range 8 {
		if target.Kind != yaml.AliasNode || target.Alias == nil {
			break
		}
		target = target.Alias
	}
	if target.Kind != yaml.MappingNode {
		m.under(v)
		return
	}
	if target != v {
		// The mapping is written elsewhere: what changes in it is a
		// change no edit at this place can follow, as in under.
		if m.aliased[target] {
			return
		}
		if m.aliased == nil {
			m.aliased = make(map[*yaml.Node]bool)
		}
		m.aliased[target] = true
	}
	before := len(m.changes) + len(m.lines)
	for i := 0; i+1 < len(target.Content); i += 2 {
		m.lineComment(target.Content[i])
		m.under(target.Content[i+1])
	}
	if target != v {
		m.recoded = m.recoded || len(m.changes)+len(m.lines) > before
	}
}

// under hides everything under the value v of a key of secretKeys: every
// scalar that is not empty, keys included, whatever v's shape (a scalar, a
// list, a mapping, an alias of any of them), and the line comments beside
// them, where an old passphrase is often left. A plain null stays.
func (m *masker) under(v *yaml.Node) {
	if v.Kind == yaml.AliasNode && v.Alias != nil {
		m.lineComment(v)
		if m.aliased[v.Alias] {
			return // already hidden, or an alias of what holds it
		}
		if m.aliased == nil {
			m.aliased = make(map[*yaml.Node]bool)
		}
		m.aliased[v.Alias] = true
		before := len(m.changes) + len(m.lines)
		m.under(v.Alias)
		m.recoded = m.recoded || len(m.changes)+len(m.lines) > before
		return
	}
	m.lineComment(v)
	if v.Kind == yaml.ScalarNode {
		null := v.ShortTag() == "!!null" && v.Style&yaml.TaggedStyle == 0
		if v.Value != "" && v.Value != redact.Mask && !null {
			m.hide(v)
		}
		return
	}
	for _, c := range v.Content {
		m.under(c)
	}
}

// hide makes the scalar n the bare mask, a string: a written tag goes.
func (m *masker) hide(n *yaml.Node) {
	m.changes = append(m.changes, change{n, n.Value})
	if n.Style&yaml.TaggedStyle != 0 {
		n.Style, m.recoded = n.Style&^yaml.TaggedStyle, true
	}
	n.Value, n.Tag = redact.Mask, "!!str"
}

// lineComment hides n's line comment whole.
func (m *masker) lineComment(n *yaml.Node) {
	if n.LineComment != "" && n.LineComment != maskedComment {
		m.lines = append(m.lines, commentChange{n, n.LineComment})
		n.LineComment = maskedComment
	}
}

// set gives the scalar n the value v, which is text.
func (m *masker) set(n *yaml.Node, v string) {
	if v == n.Value {
		return
	}
	m.changes = append(m.changes, change{n, n.Value})
	setText(n, v)
}

// setText gives the scalar n the string v: a scalar that was a number
// without a written tag is a string now.
func setText(n *yaml.Node, v string) {
	n.Value = v
	if n.Style&yaml.TaggedStyle == 0 {
		n.Tag = "!!str"
	}
}

// scalarText is the scalar's value as a string field takes it: empty for
// a null.
func scalarText(n *yaml.Node) string {
	if n.ShortTag() == "!!null" {
		return ""
	}
	return n.Value
}

// comment returns the comment c as a response shows it, line by line
// (commentLine).
func (m *masker) comment(c string) string {
	if !strings.Contains(c, "://") && !strings.Contains(c, "_") && !strings.ContainsAny(c, ":=") && redact.Hashes(c) == c {
		// No URL, no password hash, no ':' or '=' that a key of
		// secretKeys or headerRest needs after it.
		return c
	}
	lines := strings.Split(c, "\n")
	for i, line := range lines {
		lines[i] = m.scan.commentLine(line)
	}
	if r := strings.Join(lines, "\n"); r != c {
		c, m.comments = r, true
	}
	return c
}

// commentLine is one line of a comment as a response shows it. First each
// password hash is hidden (redact.Hashes): a user's old one is often left
// in a comment, wherever it stands. Then what runs from a token to the end
// of the line is judged as one URL where that hides more than the tokens do
// (wholeRest). Each URL-shaped token is redacted (commentToken); then, as a
// scalar's value is judged whole, what runs from a token to the end of the
// line is (restOfLine): a commented-out URL whose secret holds a space;
// then whatever follows a key of secretKeys is hidden (maskPassText); then
// what headerRest finds is (maskHeaderText). That is repeated until nothing
// changes, and a line that does not settle is hidden whole: what a comment
// shows is what the scan accepts of a line.
func (s *scan) commentLine(line string) string {
	return s.regionLine(line, true)
}

// regionLine is commentLine for what follows a '#' of the text on its
// line (commentRegions). comment is false when the parser starts no
// comment at that '#' (commentStart): the bytes are then part of a scalar,
// "http://h/x#start-offset=10", and rule b' of headerRest, which reads the
// line from its '#', is not applied there. Every other rule is, as before.
func (s *scan) regionLine(line string, comment bool) string {
	line = redact.Hashes(line)
	if !strings.Contains(line, "://") && !mayHoldKey(line) {
		// Only the header rule can apply: it reads the line once.
		return maskHeaderText(line, comment)
	}
	cache := (map[string]string)(nil)
	if s != nil {
		if cache = s.lines; !comment {
			cache = s.glued
		}
		if r, ok := cache[line]; ok {
			return r
		}
	}
	out := line
	settled := false
	for range 4 {
		was := out
		out = maskHeaderText(maskPassText(restOfLine(s.commentTokens(atRest(wholeRest(out))))), comment)
		if settled = out == was; settled {
			break
		}
	}
	if !settled {
		out = "# " + redact.Invalid
	}
	if s != nil {
		cache[line] = out
	}
	return out
}

// region is what the region r of the text str (commentRegions) reads as
// in a response: regionLine of it; or, when it is a comment on the line of
// a headers key, after nothing but the opening of a flow collection
// ("headers: { # the old value"), maskedComment. The parser drops that
// comment, so the tree does not show it; beside the key or after the
// closing brace it is a line comment, which masker.headers hides the same
// way.
func (s *scan) region(str string, r span) string {
	line := str[r.at:r.end]
	start := commentStart(str, r.at)
	if start && headersOpen(str[:r.at]) {
		if strings.TrimRight(line, " \t") == maskedComment {
			return line
		}
		return maskedComment
	}
	return s.regionLine(line, start)
}

// headersOpen reports whether before, the text before a '#', ends with a
// headers key, in any ASCII case, its ':' and then nothing but blanks, the
// opening brackets of flow collections and their tags and anchors. The
// key is not preceded by a token character other than a quote, as in
// headerRest's rule a. Only the line of the '#' is read: every walk back
// stops at a line's end, so the work on a region is bounded by its line.
func headersOpen(before string) bool {
	i := len(before)
	for {
		for i > 0 && strings.IndexByte(" \t{[", before[i-1]) >= 0 {
			i--
		}
		// A tag or an anchor of the collection: "headers: !!map {".
		j := i
		for j > 0 && strings.IndexByte(" \t{[\n\r", before[j-1]) < 0 {
			j--
		}
		if j == i || before[j] != '!' && before[j] != '&' {
			break
		}
		i = j
	}
	if i == 0 || before[i-1] != ':' {
		return false
	}
	i--
	for i > 0 && (before[i-1] == ' ' || before[i-1] == '\t') {
		i--
	}
	if i > 0 && (before[i-1] == '"' || before[i-1] == '\'') {
		i--
	}
	if i < len(headersKey) || !strings.EqualFold(before[i-len(headersKey):i], headersKey) {
		return false
	}
	i -= len(headersKey)
	return i == 0 || !tokenChar(before[i-1]) || before[i-1] == '\''
}

// commentStart reports whether the parser may start a comment at the '#'
// at s[at]: at the start of a line, or after a blank, a flow indicator or
// a closing quote; and anywhere on a directive's line, one that starts
// with '%', where the parser ends a word at a '#' ("%YAML 1.1#a comment").
// After anything else the '#' is a byte of a scalar.
func commentStart(s string, at int) bool {
	if at == 0 {
		return true
	}
	if strings.IndexByte("\n\r \t,[]{}\"'", s[at-1]) >= 0 {
		return true
	}
	for _, b := range wideBreaks {
		if strings.HasSuffix(s[:at], string(b)) {
			return true
		}
	}
	line := 0 // where the line of the '#' starts
	if i := strings.LastIndexAny(s[:at], "\n\r"); i >= 0 {
		line = i + 1
	}
	return s[line] == '%'
}

// commentTokens returns a comment's line with each URL-shaped token
// redacted (commentToken). Where a token cannot be read, the line ends
// with redact.Invalid in its place: what follows may be the rest of a
// secret that holds a space ("rtsp://admin:my pw@cam/s"), and a scalar
// with such a token is hidden whole too. So it does where redact.Ahead
// finds a token may be the start of such a secret, as Scrub reads a log
// line, however many tokens the line has (restOfLine reads the first
// maxRests): a "://" in the secret ("rtsp://u:12 ://x@cam/s") is a token
// of its own.
func (s *scan) commentTokens(line string) string {
	var b strings.Builder
	at := 0
	ahead := redact.NewLookahead(line)
	for _, t := range tokens(line) {
		if _, ok := ahead.Ahead(redact.TextSpan{At: t.at, End: t.end}); ok {
			b.WriteString(line[at:t.at])
			b.WriteString(redact.Invalid)
			return b.String()
		}
		r := s.commentToken(line[t.at:t.end])
		b.WriteString(line[at:t.at])
		b.WriteString(r)
		at = t.end
		if r == redact.Invalid {
			return b.String()
		}
	}
	if at == 0 {
		return line
	}
	b.WriteString(line[at:])
	return b.String()
}

// maxRests is how many URL-shaped tokens of a comment's line are judged
// together with the rest of the line.
const maxRests = redact.MaxRests

// wholeRest judges a comment's line before its tokens are redacted: from
// each of its URL-shaped tokens, in order, to the end of the line, as a
// scalar that is not under a url key is judged whole
// (redact.WholeHidesMore). The first rest that hides more as one URL than
// by its tokens replaces the line from its token on, by redact.URL's form
// of it or the bare mask: a commented-out URL inside another, whose secret
// holds a space. The tokens end at white space that is not ASCII too, as
// redact.WholeHidesMore reads them, so that a secret with a no-break space
// is hidden as one with a space is; a line with more than maxRests of
// those is judged from its tokens between ASCII white space. A tab is read
// as a space, as restOfLine reads it. A line longer than maxToken, or with
// more than maxRests tokens, is left to its tokens.
func wholeRest(line string) string {
	if len(line) > maxToken {
		return line
	}
	ts := tokens(line)
	if len(ts) > maxRests {
		return line
	}
	if wide := wideTokens(line, maxRests); wide != nil {
		ts = wide
	}
	for _, t := range ts {
		rest := strings.TrimRight(line[t.at:], " \t\r")
		if len(rest) <= t.end-t.at {
			continue
		}
		if form, ok := redact.WholeHidesMore(strings.ReplaceAll(rest, "\t", " "), false); ok {
			return line[:t.at] + form
		}
	}
	return line
}

// wideTokens returns where the URL-shaped tokens of s are when they end at
// white space that is not ASCII too, or nil when there are more than limit.
func wideTokens(s string, limit int) []span {
	var out []span
	f := redact.NewFinder(s, true)
	for at := 0; ; {
		t, ok := nextFrom(f, at)
		if !ok {
			return out
		}
		if len(out) == limit {
			return nil
		}
		out, at = append(out, t), t.end
	}
}

// restOfLine judges a comment's line as a scalar's whole value is judged:
// from each of its URL-shaped tokens, the first maxRests, to the end of
// the line. When redact.URL hides something in that (hidesNew) which it
// did not hide in the token alone, the rest of the line is replaced by
// redact.URL's form. So "# - url: https://c/x?token=AA BB" loses BB, as
// the scalar it was does. When that text cannot be read as a URL and what
// follows the token holds an '@', the token may itself be the start of a
// password ("rtsp://admin:12 34@cam/s", whose token reads as a host and a
// port): the line ends with redact.Invalid in the token's place, as an
// unreadable token ends its line (commentTokens). When the token had
// something hidden in it (it carries the mask), the line ends with the
// token. The cost is prose: the words after an RTMP URL or a query secret
// go with it, and a URL before a mail address is not shown. A line longer
// than maxToken, or with more tokens, is judged token by token only.
func restOfLine(line string) string {
	if len(line) > maxToken {
		return line
	}
	ts := tokens(line)
	if len(ts) > maxRests {
		return line
	}
	for _, t := range ts {
		rest := strings.TrimRight(line[t.at:], " \t\r")
		if len(rest) == t.end-t.at {
			continue
		}
		// A tab is no part of a URL, and may be part of a secret as a
		// space is: the rest is read with a space in its place.
		r, hid, read := hidesNew(strings.ReplaceAll(rest, "\t", " "))
		switch {
		case hid:
			return line[:t.at] + r
		case !read && strings.Contains(line[t.end:], "@"):
			// The token itself may be the start of a password.
			return line[:t.at] + redact.Invalid
		case !read && strings.Contains(line[t.at:t.end], redact.Mask):
			return line[:t.end]
		}
	}
	return line
}

// atRest is restOfLine's rule for a token that may be the start of a
// password, applied before the tokens are redacted: when the rest of the
// line from a token cannot be read as a URL and what follows the token
// holds an '@', the line ends with redact.Invalid in the token's place.
// A later token that cannot be read is redacted to redact.Invalid and ends
// the line (commentTokens), taking that '@' with it: a "://" with no
// scheme in the secret (rtsp://u:12 ://:A/@cam/s) starts such a token.
func atRest(line string) string {
	if len(line) > maxToken || !strings.Contains(line, "@") {
		return line
	}
	ts := tokens(line)
	if len(ts) > maxRests {
		return line
	}
	for _, t := range ts {
		rest := strings.TrimRight(line[t.at:], " \t\r")
		if len(rest) == t.end-t.at || !strings.Contains(line[t.end:], "@") {
			continue
		}
		if _, hid, read := hidesNew(strings.ReplaceAll(rest, "\t", " ")); !hid && !read {
			return line[:t.at] + redact.Invalid
		}
	}
	return line
}

// maskPassText returns the comment c with whatever follows a key of
// secretKeys and its ':' or '=' on a line (passRests) replaced by the mask:
// a passphrase or a secret commented out, or noted beside its replacement.
func maskPassText(c string) string {
	if !mayHoldKey(c) {
		return c
	}
	var b strings.Builder
	at := 0
	for _, rest := range passRests(c) {
		if passTextShown(c[rest.at:rest.end]) {
			continue
		}
		b.WriteString(c[at:rest.at])
		b.WriteString(" " + redact.Mask)
		at = rest.end
	}
	if at == 0 {
		return c
	}
	b.WriteString(c[at:])
	return b.String()
}

// passTextShown reports whether rest, what follows a key of secretKeys on
// a line, may be shown: nothing, or the mask.
func passTextShown(rest string) bool {
	rest = strings.Trim(rest, " \t")
	return rest == "" || rest == redact.Mask
}

// headerRest finds, in a comment's line (from its '#'), what R-D11 hides:
// what follows the word headers and its ':' or '=' (rule a), or the value
// of a lone pair whose name credentialName reports (rule b'). ok is false
// when the line has neither, or when the rest is blank or already the
// mask. comment is false when the line's '#' starts no comment for the
// parser (commentStart): rule b' then does not apply. The rest runs to the
// line's end, and is the earlier of the two when both rules find one: then
// nothing before it is hidden by either, and one replacement settles the
// line.
//
// Rule a: the word, in any ASCII case, is not preceded by a token
// character other than "'" and '#', so response_headers: and x-headers:
// are not taken; an optional closing quote and blanks may stand before the
// ':' or '='.
//
// Rule b': after the '#'s, then any further runs of blanks, of '#' (a
// line commented out twice) and of "- ", and an optional opening quote, the
// name runs over token characters to an optional closing quote and blanks;
// a ':' must be followed by a blank or the line's end ("X-Time:12" is no
// pair), a '=' need not be.
//
// The line is read by its bytes and folded over ASCII only, never with
// strings.ToLower: that changes the length of a text that is not UTF-8,
// and the span would index another text.
func headerRest(line string, comment bool) (rest span, ok bool) {
	if comment {
		rest, ok = pairRest(line)
	}
	for i := 0; i+len(headersKey) <= len(line) && (!ok || i < rest.at); i++ {
		if !strings.EqualFold(line[i:i+len(headersKey)], headersKey) {
			continue
		}
		if i > 0 && tokenChar(line[i-1]) && line[i-1] != '\'' && line[i-1] != '#' {
			continue
		}
		j := i + len(headersKey)
		if j < len(line) && (line[j] == '"' || line[j] == '\'') {
			j++
		}
		j = skipBlanks(line, j)
		if j == len(line) || line[j] != ':' && line[j] != '=' || passTextShown(line[j+1:]) {
			continue
		}
		if !ok || j+1 < rest.at {
			rest, ok = span{j + 1, len(line)}, true
		}
		break
	}
	return rest, ok
}

// pairRest is rule b' of headerRest: where the value of the line's lone
// pair is, when the pair's name is a credentialName and the value is
// neither blank nor the mask.
func pairRest(line string) (rest span, ok bool) {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i == 0 {
		return span{}, false
	}
	for more := true; more; {
		i = skipBlanks(line, i)
		more = i < len(line) && line[i] == '#' ||
			i+1 < len(line) && line[i] == '-' && (line[i+1] == ' ' || line[i+1] == '\t')
		if more {
			i++
		}
	}
	quoted := i < len(line) && (line[i] == '"' || line[i] == '\'')
	if quoted {
		i++
	}
	start := i
	// "'" is a token character and a quote: in quotes it ends the name.
	for i < len(line) && tokenChar(line[i]) && (!quoted || line[i] != '\'') {
		i++
	}
	name := line[start:i]
	if quoted && i < len(line) && (line[i] == '"' || line[i] == '\'') {
		i++
	}
	i = skipBlanks(line, i)
	if i >= len(line) || (line[i] != ':' && line[i] != '=') || !credentialName(name) {
		return span{}, false
	}
	if line[i] == ':' && i+1 < len(line) && line[i+1] != ' ' && line[i+1] != '\t' {
		return span{}, false
	}
	if passTextShown(line[i+1:]) {
		return span{}, false
	}
	return span{i + 1, len(line)}, true
}

// credentialName is rule b' of R-D11: a token without '_' that holds a
// '-', or is Cookie, or is a redact.SecretName other than the bare "key";
// ASCII case ignored. No config key holds a '-' and every config key of
// several words holds a '_', so a hyphenated name is a header's, and
// tls_key and srt_passphrase are never taken by this rule. name holds
// token characters only, which are ASCII.
func credentialName(name string) bool {
	if name == "" || strings.IndexByte(name, '_') >= 0 {
		return false
	}
	return strings.IndexByte(name, '-') >= 0 || strings.EqualFold(name, "cookie") ||
		(redact.SecretName(name) && !strings.EqualFold(name, "key"))
}

// tokenChar reports whether c is a tchar of RFC 9110, what a header's name
// is made of.
func tokenChar(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// skipBlanks returns the index of the first byte of s from i on that is
// neither a space nor a tab.
func skipBlanks(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// maskHeaderText returns a comment's line with what headerRest finds in it
// replaced by the mask. A line break the comment's line may still hold, a
// lone CR or one that is not ASCII (wideBreak), ends a line for it, as it
// does for passRests: the parser ends a comment there, and what follows,
// from its own '#', is judged by itself. comment is headerRest's, for the
// line's first '#'.
func maskHeaderText(line string, comment bool) string {
	if !strings.ContainsAny(line, ":=") {
		return line
	}
	var b strings.Builder
	done := 0 // line[:done] is written to b
	for at := 0; at < len(line); {
		end, next := at, len(line) // the line is line[at:end], the next one starts at next
		for ; end < len(line); end++ {
			if line[end] == '\r' {
				next = end + 1
				break
			}
			if line[end] < 0xC2 {
				continue
			}
			if n := wideBreak(line[end:]); n > 0 {
				next = end + n
				break
			}
		}
		from := skipBlanks(line, at)
		// Only the first line's '#' may be one that starts no comment.
		if rest, ok := headerRest(line[from:end], comment || at > 0); ok {
			b.WriteString(line[done : from+rest.at])
			b.WriteString(" " + redact.Mask)
			done = end
		}
		at = next
	}
	if done == 0 {
		return line
	}
	b.WriteString(line[done:])
	return b.String()
}

// cleanURL reports whether redact.URL reads p and hides nothing new in it.
// Hiding always writes the mask, so a form without the mask's text hid
// nothing, and a form equal to p is redact.URL's own.
func cleanURL(p string) bool {
	r := redact.URL(p)
	return r != redact.Invalid && (r == p || !strings.Contains(r, redact.Mask))
}

// nested returns where the URL-shaped tokens of tok start that the scan
// judges: tok itself at 0, then the one after the first '#' of the one
// before. ok is false when there are more than maxNested.
func nested(tok string) (starts []int, ok bool) {
	starts = append(starts, 0)
	f := redact.NewFinder(tok, false)
	for {
		at := starts[len(starts)-1]
		i := strings.IndexByte(tok[at:], '#')
		if i < 0 {
			return starts, true
		}
		m, found := nextFrom(f, at+i+1)
		if !found {
			return starts, true
		}
		if len(starts) == maxNested {
			return nil, false
		}
		starts = append(starts, m.at)
	}
}

// prefixes calls try with the prefixes of tok the tail rule allows, until
// it returns true: tok itself, then tok without its trailing bytes of
// tokenTail (at most maxTail of them), then that with one closing byte
// back, and so on, tailTries prefixes after the first. The shortest comes
// before the ones between because it is the URL without YAML's
// punctuation; the next ones are a URL that ends in such a byte itself
// (http://[::1]).
func prefixes(tok string, try func(p string) bool) bool {
	if try(tok) {
		return true
	}
	end := len(tok)
	for end > 0 && len(tok)-end < maxTail && strings.IndexByte(tokenTail, tok[end-1]) >= 0 {
		end--
	}
	for n := 0; end < len(tok) && n < tailTries; end, n = end+1, n+1 {
		if try(tok[:end]) {
			return true
		}
	}
	return false
}

// redactTail returns tok with the first of its prefixes that redact.URL
// parses redacted and the cut tail kept; ok is false when none parses.
func redactTail(tok string) (out string, ok bool) {
	ok = prefixes(tok, func(p string) bool {
		r := redact.URL(p)
		if r == redact.Invalid {
			return false
		}
		out = tok
		if r != p && strings.Contains(r, redact.Mask) {
			out = r + tok[len(p):]
		}
		return true
	})
	return out, ok
}

// maskCommentToken is a comment's URL-shaped token as a response shows it.
// A token the scan finds clean (cleanRaw) keeps its bytes. Otherwise it
// is redacted both ways, as a scalar's token is (redact.Value): as it is,
// and in each URL between white space that is not ASCII, each time by
// redactNested, until nothing changes. It is redact.Invalid when the
// token is longer than maxToken, holds more than maxNested URLs or
// maxPieces pieces, when one of them does not parse, or when the scan
// would still not find the result clean: what a comment shows is always
// what the scan accepts.
func maskCommentToken(tok string) string {
	return (*scan)(nil).commentToken(tok)
}

// cleanToken is the scan's rule for a raw token (R-T8): it is clean when
// the token, or a prefix of it made by cutting trailing bytes of tokenTail
// (prefixes), parses and gets no new mask from redact.URL. Only the tail
// is ever cut, so a secret is inside every prefix. A token longer than
// maxToken is never clean.
func cleanToken(tok string) bool {
	return len(tok) <= maxToken && prefixes(tok, cleanURL)
}

// cleanNested is cleanToken for a token of the text or of a comment, where
// a '#' may start a comment: the parser takes one after a closing quote, a
// bracket or a comma without white space between, so the URL-shaped token
// after the first '#' is judged by itself as well, and so on inside it
// (nested). ('b://h'#rtsp://u:pw@h is, to redact.URL, one URL with a
// fragment and nothing to hide.) A token with more than maxNested of them
// is never clean.
func cleanNested(tok string) bool {
	starts, ok := nested(tok)
	if !ok {
		return false
	}
	for _, at := range starts {
		if !cleanToken(tok[at:]) {
			return false
		}
	}
	return true
}

// cleanRaw is the scan's whole rule for a token of the text or of a
// comment: it is clean when cleanNested finds it so both as it is and in
// each of the URLs between white space that is not ASCII (pieces). A token
// longer than maxToken or with more than maxPieces is never clean.
func cleanRaw(tok string) bool {
	if len(tok) > maxToken || !cleanNested(tok) {
		return false
	}
	ps, _, ok := pieces(tok)
	if !ok {
		return false
	}
	for _, p := range ps {
		if !cleanNested(tok[p.at:p.end]) {
			return false
		}
	}
	return true
}

// redactNested redacts each URL of tok that cleanNested judges by
// redactTail, the innermost first, while it can still be read as a URL:
// redacting the one around it may take its "://" away. ok is false when
// there are more than maxNested or one does not parse.
func redactNested(tok string) (out string, ok bool) {
	starts, ok := nested(tok)
	if !ok {
		return "", false
	}
	for _, at := range slices.Backward(starts) {
		r, ok := redactTail(tok[at:])
		if !ok {
			return "", false
		}
		tok = tok[:at] + r
	}
	return tok, true
}

// scan remembers what was found of each token while one text is masked:
// the tree is walked and the bytes are searched once per text Mask
// produces, and they hold the same tokens. A nil scan remembers nothing.
type scan struct {
	clean    map[string]bool
	redacted map[string]string
	lines    map[string]string
	glued    map[string]string // regionLine's, for a '#' that starts no comment
}

func newScan() *scan {
	return &scan{clean: make(map[string]bool), redacted: make(map[string]string), lines: make(map[string]string), glued: make(map[string]string)}
}

// cleanRaw is cleanRaw, remembered.
func (s *scan) cleanRaw(tok string) bool {
	if s == nil {
		return cleanRaw(tok)
	}
	c, ok := s.clean[tok]
	if !ok {
		c = cleanRaw(tok)
		s.clean[tok] = c
	}
	return c
}

// commentToken is maskCommentToken, remembered.
func (s *scan) commentToken(tok string) string {
	if len(tok) > maxToken {
		return redact.Invalid
	}
	if s != nil {
		if r, ok := s.redacted[tok]; ok {
			return r
		}
	}
	r := s.redactToken(tok)
	if s != nil {
		s.redacted[tok] = r
	}
	return r
}

// redactToken does commentToken's work.
func (s *scan) redactToken(tok string) string {
	if s.cleanRaw(tok) {
		return tok
	}
	for range 4 {
		was := tok
		var ok bool
		if tok, ok = bothWays(tok, redactNested); !ok {
			return redact.Invalid
		}
		if tok == was {
			break
		}
	}
	if !s.cleanRaw(tok) {
		return redact.Invalid
	}
	return tok
}

// The line breaks of YAML that are not ASCII: NEL, LS and PS.
var wideBreaks = [][]byte{{0xC2, 0x85}, {0xE2, 0x80, 0xA8}, {0xE2, 0x80, 0xA9}}

// rawClean is the postcondition on the bytes (R-T8): no URL-shaped token
// of text has something to hide (cleanRaw), and no '#' is followed on its
// line by a key of secretKeys with anything but the mask after it. root is
// text decoded. The bytes of a quoted scalar are not judged: that scalar's
// value was, in the tree; what follows its closing quote is judged as a
// token of its own. Those of a plain or a block scalar are, so one that
// holds a '#' and such a key ("a#password: b" in a block of text) makes
// Mask encode the document again, which shows the value and loses the
// text's blank lines. A text in UTF-16 is never clean: its bytes cannot be
// searched, and encoding it again writes UTF-8.
func rawClean(text []byte, root *yaml.Node) bool {
	return (*scan)(nil).rawClean(text, root)
}

func (s *scan) rawClean(text []byte, root *yaml.Node) bool {
	if bytes.HasPrefix(text, []byte{0xFF, 0xFE}) || bytes.HasPrefix(text, []byte{0xFE, 0xFF}) {
		return false
	}
	urls, hash := bytes.Contains(text, []byte("://")), bytes.IndexByte(text, '#') >= 0
	if !urls && !hash {
		return true
	}
	str := string(blankQuoted(text, root))
	if urls {
		for _, t := range tokens(str) {
			if t.end-t.at > maxToken || !s.cleanRaw(str[t.at:t.end]) {
				return false
			}
		}
	}
	if hash {
		// What follows a '#' on its line is, or may be, a comment: it
		// must read as a comment's line is shown.
		clean := true
		commentRegions(str, func(r span) {
			clean = clean && s.region(str, r) == str[r.at:r.end]
		})
		return clean
	}
	return true
}

// commentRegions calls f with each part of s that runs from the first
// '#' of a line to the line's end.
func commentRegions(s string, f func(span)) {
	for at := 0; at < len(s); {
		i := strings.IndexByte(s[at:], '#')
		if i < 0 {
			return
		}
		at += i
		end := at
		for end < len(s) && s[end] != '\n' && s[end] != '\r' {
			end++
		}
		f(span{at, end})
		at = end
	}
}

// span is the bytes [at, end) of a text.
type span struct{ at, end int }

// blankQuoted returns text with the quoted scalars that hold a URL or a
// '#' (quotedSpans) blanked, line ends kept; text itself when there is none.
func blankQuoted(text []byte, root *yaml.Node) []byte {
	quoted := quotedSpans(text, root)
	if len(quoted) == 0 {
		return text
	}
	text = bytes.Clone(text)
	for _, q := range quoted {
		for i := q.at; i < q.end; i++ {
			if text[i] != '\n' && text[i] != '\r' {
				text[i] = ' '
			}
		}
	}
	return text
}

// quotedSpans returns where the quoted scalars under root that hold "://" or a '#' are written in text, from the opening quote to the
// closing one, in order. A span is only returned when its bytes, decoded by
// themselves, are the node's value: then they hold nothing the value does
// not, wherever the node's position was taken from.
func quotedSpans(text []byte, root *yaml.Node) []span {
	at := newLines(text)
	var out []span
	var visit func(n *yaml.Node)
	visit = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 && hidable(n.Value) {
			if s, ok := quotedSpan(text, at.offset(n.Line, n.Column)); ok {
				var v string
				if yaml.Unmarshal(text[s.at:s.end], &v) == nil && v == n.Value {
					out = append(out, s)
				}
			}
		}
		for _, c := range n.Content {
			visit(c)
		}
	}
	visit(root)
	slices.SortFunc(out, func(a, b span) int { return a.at - b.at })
	return out
}

// quotedSpan finds the quoted scalar written at i, after its anchor and
// tag if it has them on the same line: from its opening quote to the first
// one that is not escaped, by a backslash in double quotes, by doubling it
// in single ones.
func quotedSpan(text []byte, i int) (span, bool) {
	if i < 0 {
		return span{}, false
	}
	for i < len(text) && (text[i] == '&' || text[i] == '!') {
		for i < len(text) && text[i] != ' ' && text[i] != '\t' && text[i] != '\n' && text[i] != '\r' {
			i++
		}
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
	}
	if i >= len(text) || text[i] != '"' && text[i] != '\'' {
		return span{}, false
	}
	quote := text[i]
	for j := i + 1; j < len(text); j++ {
		switch {
		case quote == '"' && text[j] == '\\':
			j++
		case quote == '\'' && text[j] == quote && j+1 < len(text) && text[j+1] == quote:
			j++
		case text[j] == quote:
			return span{i, j + 1}, true
		}
	}
	return span{}, false
}

// lineStarts returns the offset of the first byte of each line of text,
// with the parser's line breaks: LF, CR, CRLF, NEL, LS and PS. A byte
// order mark is before the first line.
func lineStarts(text []byte) []int {
	i := 0
	if bytes.HasPrefix(text, []byte{0xEF, 0xBB, 0xBF}) {
		i = 3
	}
	starts := []int{i}
	for i < len(text) {
		switch {
		case text[i] == '\n':
			i++
		case text[i] == '\r':
			i++
			if i < len(text) && text[i] == '\n' {
				i++
			}
		case bytes.HasPrefix(text[i:], wideBreaks[0]):
			i += 2
		case bytes.HasPrefix(text[i:], wideBreaks[1]), bytes.HasPrefix(text[i:], wideBreaks[2]):
			i += 3
		default:
			i++
			continue
		}
		starts = append(starts, i)
	}
	return starts
}

// lines finds where a node's Line and Column point in a text. A column
// counts characters, so a line that is not ASCII is indexed once, the
// first time a position on it is asked for: finding each of the thousands
// of scalars of a config written on one line by walking the line from its
// start would be quadratic.
type lines struct {
	text   []byte
	starts []int
	// marks holds, for each line asked about, the offset of every
	// markEvery-th character; nil for a line that is ASCII, where a
	// character is a byte.
	marks map[int][]int
}

const markEvery = 64

func newLines(text []byte) *lines {
	return &lines{text: text, starts: lineStarts(text), marks: make(map[int][]int)}
}

// offset returns where line and column, which count from 1, point in the
// text; -1 when they point nowhere.
func (l *lines) offset(line, column int) int {
	if line < 1 || line > len(l.starts) || column < 1 {
		return -1
	}
	at, end := l.starts[line-1], len(l.text)
	if line < len(l.starts) {
		end = l.starts[line]
	}
	marks, ok := l.marks[line]
	if !ok {
		ascii := true
		for i := at; i < end && ascii; i++ {
			ascii = l.text[i] < utf8.RuneSelf
		}
		if !ascii {
			for i, n := at, 0; i < end; n++ {
				if n%markEvery == 0 {
					marks = append(marks, i)
				}
				_, w := utf8.DecodeRune(l.text[i:end])
				i += w
			}
		}
		l.marks[line] = marks
	}
	i := at + column - 1
	if marks != nil {
		k := (column - 1) / markEvery
		if k >= len(marks) {
			return -1
		}
		i = marks[k]
		for n := k * markEvery; n < column-1 && i < end; n++ {
			_, w := utf8.DecodeRune(l.text[i:end])
			i += w
		}
	}
	if i >= end || i >= len(l.text) {
		return -1
	}
	return i
}

// patch is the bytes [at, end) of a text replaced by text.
type patch struct {
	span
	text string
}

// patch returns text with every change written in place: each changed
// scalar at its position, each line comment that was hidden whole on its
// node's line, and, when a comment's text changed, what follows the first
// '#' of each line as a comment's line is shown (commentLine), a '#' inside
// a quoted scalar of root apart. ok is false
// when one of the first two cannot be written in place. Where two overlap
// the earlier kind stands. The caller decodes the result and compares it
// with the tree: that, not the replacement, is what the result rests on.
func (m *masker) patch(text []byte, root *yaml.Node) (out []byte, ok bool) {
	if m.recoded {
		return nil, false
	}
	patches, ok := scalarPatches(text, m.changes)
	if !ok {
		return nil, false
	}
	kinds := make([]int, len(patches)) // the kind of each patch; a lower one stands
	add := func(kind int, p patch) {
		patches, kinds = append(patches, p), append(kinds, kind)
	}
	if len(m.lines) > 0 {
		starts := lineStarts(text)
		for _, c := range m.lines {
			// The comment is on the line the node starts on, at its end.
			if c.n.Line < 1 || c.n.Line > len(starts) {
				return nil, false
			}
			at := starts[c.n.Line-1]
			end := len(text)
			if c.n.Line < len(starts) {
				end = starts[c.n.Line]
			}
			i := bytes.LastIndex(text[at:end], []byte(c.old))
			if i < 0 {
				return nil, false
			}
			add(1, patch{span{at + i, at + i + len(c.old)}, maskedComment})
		}
	}
	if m.comments {
		// A quoted scalar that changed is not blanked, its value being
		// another one now: the scalar's own patch stands there.
		str := string(blankQuoted(text, root))
		commentRegions(str, func(r span) {
			if shown := m.scan.region(str, r); shown != str[r.at:r.end] {
				add(2, patch{r, shown})
			}
		})
	}
	if len(patches) > len(m.changes) {
		order := make([]int, len(patches))
		for i := range order {
			order[i] = i
		}
		slices.SortFunc(order, func(a, b int) int {
			if c := patches[a].at - patches[b].at; c != 0 {
				return c
			}
			return kinds[a] - kinds[b]
		})
		kept := make([]patch, 0, len(patches))
		last := -1 // the kind of the last patch kept
		for _, i := range order {
			p := patches[i]
			if n := len(kept); n > 0 && p.at < kept[n-1].end {
				if kinds[i] >= last {
					continue
				}
				// A patch of an earlier kind starts inside a later
				// kind's: it must not reach back into the one before.
				if n > 1 && p.at < kept[n-2].end {
					return nil, false
				}
				kept = kept[:n-1]
			}
			kept, last = append(kept, p), kinds[i]
		}
		patches = kept
	}
	return applyPatches(text, patches), true
}

// scalarPatches returns the patches that write every change in place, in
// the text's order; ok is false when one cannot be written in place or two
// overlap.
func scalarPatches(text []byte, changes []change) (patches []patch, ok bool) {
	at := newLines(text)
	for _, c := range changes {
		p, ok := scalarPatch(text, at.offset(c.n.Line, c.n.Column), c)
		if !ok {
			return nil, false
		}
		patches = append(patches, p)
	}
	slices.SortFunc(patches, func(a, b patch) int { return a.at - b.at })
	for i := 1; i < len(patches); i++ {
		if patches[i].at < patches[i-1].end {
			return nil, false
		}
	}
	return patches, true
}

// scalarPatch writes the scalar c.n, which text holds at i with the value
// c.old, with its new value, in the style it has. It can when the scalar
// is written on one line with no escape: plain, in single quotes, or in
// double quotes with neither a backslash nor a quote in the old and the
// new value. A plain scalar whose new value is no plain string (a
// passphrase of digits) is written in double quotes. An anchored or
// tagged scalar's position is its anchor's or tag's, so it never matches.
func scalarPatch(text []byte, i int, c change) (patch, bool) {
	if i < 0 || c.old == "" || !printable(c.n.Value) {
		return patch{}, false
	}
	rest := text[i:]
	var was, now string
	switch c.n.Style {
	case 0:
		was, now = c.old, c.n.Value
		if !plain(now) {
			b, err := json.Marshal(now)
			if err != nil {
				return patch{}, false
			}
			now = string(b)
		}
	case yaml.SingleQuotedStyle:
		was = "'" + strings.ReplaceAll(c.old, "'", "''") + "'"
		now = "'" + strings.ReplaceAll(c.n.Value, "'", "''") + "'"
	case yaml.DoubleQuotedStyle:
		if strings.ContainsAny(c.old, `\"`) || strings.ContainsAny(c.n.Value, `\"`) {
			return patch{}, false
		}
		was, now = `"`+c.old+`"`, `"`+c.n.Value+`"`
	case yaml.TaggedStyle, yaml.LiteralStyle, yaml.FoldedStyle, yaml.FlowStyle:
		return patch{}, false
	default:
		return patch{}, false
	}
	if !bytes.HasPrefix(rest, []byte(was)) {
		return patch{}, false
	}
	return patch{span{i, i + len(was)}, now}, true
}

// printable reports whether v can be written between quotes as it is: no
// control character, no line break of any kind and valid UTF-8.
func printable(v string) bool {
	for _, r := range v {
		if r < 0x20 || r == 0x7F || r == 0x85 || r == 0x2028 || r == 0x2029 || r == 0xFEFF || r == utf8.RuneError {
			return false
		}
	}
	return v != ""
}

// plain reports whether v, written as a plain scalar after a key, is read
// back as the string v. A value that fails only inside a flow collection
// is found by the caller's comparison.
func plain(v string) bool {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("k: "+v+"\n"), &doc); err != nil {
		return false
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return false
	}
	m := doc.Content[0]
	if m.Kind != yaml.MappingNode || len(m.Content) != 2 {
		return false
	}
	n := m.Content[1]
	return n.Kind == yaml.ScalarNode && n.Style == 0 && n.ShortTag() == "!!str" && n.Value == v &&
		n.HeadComment == "" && n.LineComment == "" && n.FootComment == "" && m.FootComment == ""
}

// applyPatches returns text with the patches, which are in order and do
// not overlap, written.
func applyPatches(text []byte, patches []patch) []byte {
	out := make([]byte, 0, len(text)+16*len(patches))
	at := 0
	for _, p := range patches {
		out = append(out, text[at:p.at]...)
		out = append(out, p.text...)
		at = p.end
	}
	return append(out, text[at:]...)
}

// sameTree reports whether two node trees are the same document: kinds,
// tags, values, anchors and comments, whatever their styles and positions.
func sameTree(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.ShortTag() != b.ShortTag() || a.Value != b.Value || a.Anchor != b.Anchor ||
		a.HeadComment != b.HeadComment || a.LineComment != b.LineComment || a.FootComment != b.FootComment ||
		len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameTree(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

// hidable reports whether the bytes of a scalar with the value v must be
// kept from the scan: it holds a URL, or a '#' that the scan could take
// for the start of a comment.
func hidable(v string) bool {
	return strings.Contains(v, "://") || strings.Contains(v, "#")
}

// quoteHidable puts every scalar under root that is hidable in double
// quotes.
func quoteHidable(root *yaml.Node) {
	if root.Kind == yaml.ScalarNode && hidable(root.Value) {
		root.Style = root.Style&yaml.TaggedStyle | yaml.DoubleQuotedStyle
	}
	for _, c := range root.Content {
		quoteHidable(c)
	}
}

// Unmask returns sent with every inputs[i].url, outputs.push[j].url and
// outputs.srt_passphrase of a stream entry that holds the mask replaced by
// the value the entries of the same name in stored hold for it (R-T4:
// spec.KeepSecrets for the inputs and spec.KeepPushes for the pushes, their
// order rules included), and then every
// value of an inputs[i].headers mapping that is the mask replaced by the
// stored header it stands for, which only a stored input of the same name
// and the same URL holds (R-D10: spec.KeepHeaders, against the URLs just
// resolved); one that stands for none is refused as
// `inputs[0].headers["Authorization"]`. When sent equals
// Mask(stored) byte for byte it returns stored, the same slice. A sent
// text without a mask is returned as it is, the same slice. A sent text
// that is not YAML is returned as it is: Parse reports it. A mask that
// cannot be replaced is an Errors, one per place, as
// "streams[3] (cam): inputs[0].url: holds the redaction mask and the
// stored stream has no one secret it stands for; send the real value".
//
// A URL that holds a masked token beside other text is a mask too
// (spec.KeepSecrets): it takes the stored value that is shown as it, a
// value of several URLs, and is refused in the same words when there is
// none. So is an entry of inputs or of outputs.push that holds a masked
// token anywhere but in its url, named "inputs[0]" (R-T8): the values of
// an inputs entry's headers mapping that are the bare mask are the one
// exception, and a header's name, a headers key that holds no mapping and
// a headers key of a push entry are not.
//
// The targets of the webhooks section are resolved in the same write
// (resolveWebhooks, R-W8): each against the stored target of its name, its
// url by spec.KeepSecrets, its secret by spec.KeepPassphrase only when the
// resolved URL has the stored target's origin, and its header values by
// spec.KeepHeaders only when the resolved URL is the stored one. A mask it
// cannot replace is refused as "webhooks.targets[0] (ops).secret: holds the
// redaction mask and the stored target has no one secret it stands for;
// send the real value", and a mask anywhere else in a target entry refuses
// it whole, as "webhooks.targets[0] (ops)". Within one target the
// refusals come in the order url, secret, headers; every section's
// refusals are reported together, in the order of resolvers. A
// sessions.token_secret that is the mask takes the stored one (resolveSessions),
// and a policy's token_secret the one stored under its code
// (resolvePolicies). A user's password that is the mask takes the hash
// stored under its name (resolveUsers).
// The entries of the templates section are resolved as stream entries
// are, each against the stored templates of its name, and refused as
// "templates[0] (cams).outputs.srt_passphrase: …" (resolveTemplates).
//
// A stream entry's title, description and tags are free text, resolved by
// spec.KeepTexts: one shown with the secret of a URL in it hidden takes the
// stored text back, one that holds a mask of another is refused, and a mask
// that hides nothing stored is text.
//
// Nothing else is looked at: a mask under any other key is stored as
// sent. The values are written in place, and the result is decoded and
// compared; when one cannot be written in place the document is
// re-encoded through the node tree, as SetStream does.
func Unmask(sent, stored []byte) ([]byte, error) {
	shown, err := Mask(stored)
	if err != nil {
		shown = nil
	}
	return UnmaskWith(sent, stored, shown)
}

// UnmaskWith is Unmask for a caller that already holds shown, Mask(stored):
// the server keeps the masked form of the text in force, and masking a
// large config a second time on every write is work for nothing. shown is
// nil when stored cannot be masked.
func UnmaskWith(sent, stored, shown []byte) ([]byte, error) {
	// First, and also for a text without a mask: Mask may have dropped a
	// comment from a text that holds no other secret.
	if shown != nil && bytes.Equal(shown, sent) {
		return stored, nil
	}
	if !bytes.Contains(sent, []byte(redact.Mask)) {
		return sent, nil
	}
	root := tree(sent)
	if root == nil {
		return sent, nil
	}
	kept := tree(stored) // nil when stored is not YAML
	changes, refused := resolveAll(root, kept)
	if len(refused) > 0 {
		return nil, Errors(cappedErrors(refused))
	}
	if len(changes) == 0 {
		return sent, nil
	}
	if patches, ok := scalarPatches(sent, changes); ok {
		out := applyPatches(sent, patches)
		if got := tree(out); got != nil && sameTree(got, root) {
			return out, nil
		}
	}
	out, err := encode(root, "unmask")
	if err != nil {
		return nil, err
	}
	if unresolved(out, kept) {
		return nil, errors.New("config: unmask: the resolved text still holds a mask")
	}
	return out, nil
}

// unresolved reports whether text, which Unmask is about to return after
// encoding it, does not decode or still holds a mask in a place a resolver
// resolves, against the stored document kept (a document root, or nil).
func unresolved(text []byte, kept *yaml.Node) bool {
	got := tree(text)
	if got == nil {
		return true
	}
	changes, refused := resolveAll(got, kept)
	return len(changes) > 0 || len(refused) > 0
}

// resolver replaces the masks of one section of the document sent by what
// the stored document holds; both are document roots, stored may be nil.
// It returns the scalars it changed and one error per mask it could not
// replace.
type resolver func(sent, stored *yaml.Node) (changes []change, refused []error)

// resolvers are run in order by UnmaskWith and by unresolved. A later
// section appends its resolver function here and its key to secretKeys,
// nothing else (X6a).
var resolvers = []resolver{resolveStreams, resolveWebhooks, resolveSessions, resolvePolicies, resolveUsers, resolveTemplates}

// resolveAll runs every resolver on sent against stored and joins what
// they return, in the order of resolvers.
func resolveAll(sent, stored *yaml.Node) (changes []change, refused []error) {
	for _, r := range resolvers {
		c, e := r(sent, stored)
		changes, refused = append(changes, c...), append(refused, e...)
	}
	return changes, refused
}

// resolveStreams resolves the masks of the streams section: resolve of
// the two documents' streams sequences.
func resolveStreams(sent, stored *yaml.Node) ([]change, []error) {
	var kept *yaml.Node
	if stored != nil {
		kept = streamsNode(stored)
	}
	return resolve(streamsNode(sent), kept, "stream", func(i int, e *yaml.Node) string { return entryRef(i, e) + ": " })
}

// resolveTemplates resolves the masks of the templates section as
// resolveStreams does the streams': a template entry's inputs,
// outputs.push and outputs.srt_passphrase against the stored templates of
// its name, refused as "templates[0] (cams).outputs.srt_passphrase: holds
// the redaction mask and the stored template has no one secret it stands
// for; send the real value" (R-TP5).
func resolveTemplates(sent, stored *yaml.Node) ([]change, []error) {
	var kept *yaml.Node
	if stored != nil {
		kept = templatesNode(stored)
	}
	return resolve(templatesNode(sent), kept, "template", func(i int, e *yaml.Node) string { return templateRef(i, e) + "." })
}

// resolveSessions is the resolver of the sessions section: a
// sessions.token_secret of sent that is the mask takes the stored
// document's value at the same place, and is refused as
// "sessions.token_secret: holds the redaction mask and no secret is
// stored; send the real value" when stored is nil or holds none. The
// section has one secret, so nothing else need match.
func resolveSessions(sent, stored *yaml.Node) (changes []change, refused []error) {
	s := scalarChild(child(topMapping(sent), "sessions"), tokenSecretKey)
	if s == nil {
		return nil, nil
	}
	kept := ""
	if stored != nil {
		if o := scalarChild(child(topMapping(stored), "sessions"), tokenSecretKey); o != nil {
			kept = scalarText(o)
		}
	}
	out, ok := spec.KeepPassphrase(scalarText(s), kept)
	switch {
	case !ok:
		refused = append(refused, errors.New("sessions."+tokenSecretKey+": holds the redaction mask and no secret is stored; send the real value"))
	case out != scalarText(s):
		changes = append(changes, change{s, s.Value})
		setText(s, out)
	}
	return changes, refused
}

// resolvePolicies resolves the masks of the policies section as
// resolveTemplates does the templates': a policy entry's token_secret that
// is the mask takes the one distinct secret the stored entries of its
// code hold, and is refused as "policies[0] (geo).token_secret: holds the
// redaction mask and no secret is stored; send the real value" when they
// hold none, or more than one. A policy has no other secret.
func resolvePolicies(sent, stored *yaml.Node) (changes []change, refused []error) {
	seq := policiesNode(sent)
	if seq == nil {
		return nil, nil
	}
	kept := storedSecrets(stored, "policies", "code", tokenSecretKey)
	for i, e := range seq.Content {
		v := scalarChild(e, tokenSecretKey)
		if v == nil {
			continue
		}
		old := ""
		if code, ok := entryKey(e, "code"); ok && len(kept[code]) == 1 {
			old = kept[code][0]
		}
		out, ok := spec.KeepPassphrase(scalarText(v), old)
		switch {
		case !ok:
			refused = append(refused, errors.New(policyRef(i, e)+"."+tokenSecretKey+": holds the redaction mask and no secret is stored; send the real value"))
		case out != scalarText(v):
			changes = append(changes, change{v, v.Value})
			setText(v, out)
		}
	}
	return changes, refused
}

// resolveUsers resolves the masks of the users section: a user's password
// that is the mask takes the one distinct hash the stored users of exactly
// its name hold, wherever either stands in its list and whatever else of
// the user changed. It is refused as `users[1].password: user "eve": holds
// the redaction mask and no password hash is stored for that name; send
// the real value` when they hold none (a new or a renamed user), or more
// than one. Two users of one name in sent each take that name's hash, and
// Parse then refuses the second. A user has no other secret.
func resolveUsers(sent, stored *yaml.Node) (changes []change, refused []error) {
	seq := sectionNode(sent, "users")
	if seq == nil {
		return nil, nil
	}
	kept := storedSecrets(stored, "users", "name", passwordKey)
	for i, e := range seq.Content {
		v := scalarChild(e, passwordKey)
		if v == nil {
			continue
		}
		name, ok := entryName(e)
		old := ""
		if ok && len(kept[name]) == 1 {
			old = kept[name][0]
		}
		out, ok := spec.KeepPassphrase(scalarText(v), old)
		switch {
		case !ok:
			refused = append(refused, fmt.Errorf("users[%d].%s: %sholds the redaction mask and no password hash is stored for that name; send the real value", i, passwordKey, userRef(name)))
		case out != scalarText(v):
			changes = append(changes, change{v, v.Value})
			setText(v, out)
		}
	}
	return changes, refused
}

// storedSecrets returns, by the value of its key id, the distinct
// non-empty scalars that the entries of the top-level list section of
// stored (nil for none) hold under field, read once. At most two are kept
// of an id: two are as good as any number, since a mask then stands for no
// one of them.
func storedSecrets(stored *yaml.Node, section, id, field string) map[string][]string {
	kept := make(map[string][]string)
	if stored == nil {
		return kept
	}
	seq := sectionNode(stored, section)
	if seq == nil {
		return kept
	}
	for _, e := range seq.Content {
		key, ok := entryKey(e, id)
		if !ok {
			continue
		}
		v := scalarChild(e, field)
		if v == nil {
			continue
		}
		if t := scalarText(v); t != "" && len(kept[key]) < 2 && !slices.Contains(kept[key], t) {
			kept[key] = append(kept[key], t)
		}
	}
	return kept
}

// tree is text decoded, or nil when it is not one YAML document.
func tree(text []byte) *yaml.Node {
	root, err := decodeNode(text)
	if err != nil {
		return nil
	}
	return root
}

// resolve replaces the masks in the stream entries of seq by the values
// the entries of the same name in stored hold (either may be nil). It
// returns the scalars it changed and one error per mask it could not
// replace, in the file's order of entries, each led by ref(i, e) (entryRef
// and ": ", templateRef and ".") and worded for kind, "stream" or
// "template" (spec.MaskRefusalOf): a template entry's places are a stream
// entry's.
func resolve(seq, stored *yaml.Node, kind string, ref func(i int, e *yaml.Node) string) (changes []change, refused []error) {
	if seq == nil {
		return nil, nil
	}
	// The stored entries' places by name, read once: a text may hold any
	// number of entries, of one name too.
	kept := make(map[string]*secrets)
	if stored != nil {
		for _, e := range stored.Content {
			if name, ok := entryName(e); ok {
				if kept[name] == nil {
					kept[name] = new(secrets)
				}
				kept[name].add(e)
			}
		}
	}
	for i, e := range seq.Content {
		if e.Kind != yaml.MappingNode {
			continue
		}
		var old secrets
		if name, ok := entryName(e); ok {
			if s := kept[name]; s != nil {
				old = *s
			}
		}
		var now secrets
		now.add(e)
		refuse := func(field string) {
			refused = append(refused, errors.New(ref(i, e)+spec.MaskRefusalOf(kind, field)))
		}
		keep := func(list string, sent, stored []item) {
			if len(sent) > maxList || len(stored) > maxList {
				// No stream has so many: nothing is resolved, and the
				// work stays linear in the text.
				for j, it := range sent {
					field := list + "[" + strconv.Itoa(j) + "]"
					switch {
					case it.stray:
						refuse(field)
						continue
					case it.url == redact.Mask || redact.Masked(it.url) || redact.HoldsMask(it.url):
						refuse(field + ".url")
					}
					for _, h := range it.headers {
						if h.n.Value == redact.Mask {
							refuse(spec.HeaderField(j, h.name))
						}
					}
				}
				return
			}
			// An input has neither name nor switch, and KeepPushes is then
			// KeepSecrets.
			out, bad := spec.KeepPushes(targets(sent), targets(stored))
			for j, it := range sent {
				field := list + "[" + strconv.Itoa(j) + "]"
				switch {
				case it.stray:
					refuse(field)
				case slices.Contains(bad, j):
					refuse(field + ".url")
				case out[j] != it.url:
					changes = append(changes, change{it.n, it.n.Value})
					setText(it.n, out[j])
				}
			}
			// The headers, against the URLs as resolved (R-D10). Only an
			// inputs list holds any (items).
			inputs, masked := headerInputs(sent, out)
			if !masked {
				return
			}
			olds := make([]string, len(stored))
			for j, it := range stored {
				olds[j] = it.url
			}
			was, _ := headerInputs(stored, olds)
			// What KeepHeaders could not resolve it leaves as the mask.
			resolved, _ := spec.KeepHeaders(inputs, was)
			for j, it := range sent {
				if it.stray {
					continue // refused whole, above
				}
				for _, h := range it.headers {
					if h.n.Value != redact.Mask {
						continue
					}
					// An entry without a url scalar has no URL to be the
					// same as a stored one's.
					v := resolved[j].Headers[h.name]
					if it.n == nil || v == redact.Mask {
						refuse(spec.HeaderField(j, h.name))
						continue
					}
					changes = append(changes, change{h.n, h.n.Value})
					setText(h.n, v)
				}
			}
		}
		text := func(field func(i int) string, sent, stored []*yaml.Node) {
			out, bad := spec.KeepTexts(scalarTexts(sent), scalarTexts(stored))
			for j, n := range sent {
				switch {
				case slices.Contains(bad, j):
					refuse(field(j))
				case out[j] != scalarText(n):
					changes = append(changes, change{n, n.Value})
					setText(n, out[j])
				}
			}
		}
		text(func(int) string { return "title" }, now.title, old.title)
		text(func(int) string { return "description" }, now.description, old.description)
		text(spec.TagField, now.tags, old.tags)
		keep("inputs", now.inputs, old.inputs)
		keep("outputs.push", now.pushes, old.pushes)
		if p := now.passphrase; p != nil {
			kept := ""
			if len(old.passphrases) == 1 {
				kept = old.passphrases[0]
			}
			out, ok := spec.KeepPassphrase(scalarText(p), kept)
			switch {
			case !ok:
				refuse("outputs." + passphraseKey)
			case out != scalarText(p):
				changes = append(changes, change{p, p.Value})
				setText(p, out)
			}
		}
	}
	return changes, refused
}

// targets is the list as spec.KeepPushes takes it.
func targets(list []item) []spec.Push {
	out := make([]spec.Push, len(list))
	for j, it := range list {
		out[j] = spec.Push{URL: it.url, Name: it.name, Disabled: it.disabled}
	}
	return out
}

// headerInputs is the list as spec.KeepHeaders takes it: entry j with the
// URL urls[j] and its headers by name. masked reports whether a value of
// the list is the mask. An entry without a url scalar holds no header
// here: it is no candidate for a mask, whatever its URL reads as.
func headerInputs(list []item, urls []string) (inputs []spec.Input, masked bool) {
	inputs = make([]spec.Input, len(list))
	for j, it := range list {
		inputs[j].URL = urls[j]
		for _, h := range it.headers {
			masked = masked || h.n.Value == redact.Mask
		}
		if it.n == nil || len(it.headers) == 0 {
			continue
		}
		inputs[j].Headers = make(map[string]string, len(it.headers))
		for _, h := range it.headers {
			inputs[j].Headers[h.name] = scalarText(h.n)
		}
	}
	return inputs, masked
}

// maxList is the longest inputs or outputs.push list, of a sent entry or
// of the stored entries of its name together, that Unmask resolves. The
// spec allows far fewer in a stream.
const maxList = 64

// item is one entry of an inputs or outputs.push list, as KeepSecrets and
// KeepPushes take it.
type item struct {
	n   *yaml.Node // the url scalar, or nil
	url string     // its value
	// name and disabled are a push entry's keys, which tell apart the
	// targets whose URLs are shown alike.
	name     string
	disabled bool
	// stray is set when the entry holds a mask neither KeepSecrets nor
	// KeepHeaders sees: a masked token outside its url, but the bare mask
	// as a value of headers, or an entry that is a scalar.
	stray   bool
	headers []headerValue // the scalar values, not !!binary, of the entry's headers mapping, in order
}

// headerValue is one value scalar of an inputs entry's headers mapping.
type headerValue struct {
	name string     // the key's text
	n    *yaml.Node // the value scalar
}

// secrets are the places of stream entries that Unmask resolves.
type secrets struct {
	title, description, tags []*yaml.Node // the text scalars

	inputs, pushes []item
	passphrase     *yaml.Node
	passphrases    []string // the distinct passphrases of the entries added, none empty
}

// add adds the stream entry e's places.
func (s *secrets) add(e *yaml.Node) {
	s.addTexts(e)
	s.inputs = append(s.inputs, items(child(e, "inputs"), true)...)
	outputs := child(e, "outputs")
	s.pushes = append(s.pushes, items(child(outputs, "push"), false)...)
	if p := child(outputs, passphraseKey); p != nil && p.Kind == yaml.ScalarNode && p.ShortTag() != binaryTag {
		if s.passphrase == nil {
			s.passphrase = p
		}
		// Two different ones are as good as any number: the mask then
		// stands for no one of them.
		if v := scalarText(p); v != "" && len(s.passphrases) < 2 && !slices.Contains(s.passphrases, v) {
			s.passphrases = append(s.passphrases, v)
		}
	}
}

// addTexts adds the title, the description and the tags of e.
func (s *secrets) addTexts(e *yaml.Node) {
	s.title = appendText(s.title, child(e, "title"))
	s.description = appendText(s.description, child(e, "description"))
	if tags := child(e, "tags"); tags != nil && tags.Kind == yaml.SequenceNode {
		s.tags = appendText(s.tags, tags.Content...)
	}
}

// appendText appends to list the ones of nodes that are text scalars, up to
// one more than spec.KeepTexts resolves: the stored entries of one name may
// be any number, and are read again for each sent one.
func appendText(list []*yaml.Node, nodes ...*yaml.Node) []*yaml.Node {
	for _, n := range nodes {
		if len(list) > spec.MaxTags {
			break
		}
		if n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() != binaryTag {
			list = append(list, n)
		}
	}
	return list
}

// scalarTexts are the scalars' values.
func scalarTexts(nodes []*yaml.Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = scalarText(n)
	}
	return out
}

// child returns the value of m's first key named key, or nil when m is
// nil, is no mapping or has no such key.
func child(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key && k.ShortTag() != binaryTag {
			return m.Content[i+1]
		}
	}
	return nil
}

// items returns the entries of the list seq (nil for anything else). With
// headers, the list is an inputs list: each entry's header values are
// listed, and the ones that are the bare mask are not stray.
func items(seq *yaml.Node, headers bool) []item {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	out := make([]item, len(seq.Content))
	for i, e := range seq.Content {
		it := &out[i]
		if u := child(e, "url"); u != nil && u.Kind == yaml.ScalarNode && u.ShortTag() != binaryTag {
			it.n, it.url = u, u.Value
		}
		var h *yaml.Node
		if !headers {
			if n := scalarChild(e, "name"); n != nil {
				it.name = scalarText(n)
			}
			if d := scalarChild(e, "disabled"); d != nil {
				_ = d.Decode(&it.disabled) // Parse reports a value that is no boolean
			}
		}
		if headers {
			if h = child(e, headersKey); h != nil && h.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(h.Content); j += 2 {
					k, v := h.Content[j], h.Content[j+1]
					if k.Kind == yaml.ScalarNode && k.ShortTag() != binaryTag && v.Kind == yaml.ScalarNode && v.ShortTag() != binaryTag {
						it.headers = append(it.headers, headerValue{name: k.Value, n: v})
					}
				}
			}
		}
		it.stray = strayMask(e, it.n, h)
	}
	return out
}

// holdsMask reports whether v holds a URL-shaped token that redact.Masked
// reports (redact.HoldsMask).
func holdsMask(v string) bool { return redact.HoldsMask(v) }

// strayMask reports whether the list entry e holds a mask outside its url
// scalar: a scalar entry that is the bare mask, or any scalar under it
// but url, key or value, that holds a masked token. headers is the
// entry's headers value, or nil: when it is a mapping, its scalar values
// that are the bare mask, the ones item.headers lists, are not stray
// (R-D10). Its names are, and so is a masked URL token in a value.
func strayMask(e, url, headers *yaml.Node) bool {
	if e == url {
		return false
	}
	if e.Kind == yaml.ScalarNode && (e.Value == redact.Mask || holdsMask(e.Value)) {
		return true
	}
	if e == headers && e.Kind == yaml.MappingNode {
		for i, c := range e.Content {
			value := i%2 == 1 && c.Kind == yaml.ScalarNode && c.ShortTag() != binaryTag && c.Value == redact.Mask &&
				e.Content[i-1].Kind == yaml.ScalarNode && e.Content[i-1].ShortTag() != binaryTag
			if !value && strayMask(c, url, nil) {
				return true
			}
		}
		return false
	}
	for _, c := range e.Content {
		if strayMask(c, url, headers) {
			return true
		}
	}
	return false
}
