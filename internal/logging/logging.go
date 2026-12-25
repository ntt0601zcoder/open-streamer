package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"reflect"
	"regexp"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// URLPattern matches a URL-shaped substring: a scheme, "://" and everything
// to the next white space. It runs to the next white space because net/url
// accepts quotes and most punctuation in the userinfo, so stopping earlier
// would leave the tail of a password in the log. White space here is
// ASCII's. config.Mask finds the same tokens in the config text with a
// finder of its own (a test there holds the two equal), and judges each
// a second time cut at white space that is not ASCII, which Scrub does
// not. Beyond the pattern, Scrub also judges a "://" with no scheme before
// it where it may hold a credential (redact.NextToken): net/url reads no
// such URL and quotes it in its error.
var URLPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`)

// secretKeys are the lower-cased attribute names whose values are always
// hidden, beside every redact.SecretName.
var secretKeys = map[string]bool{
	"token": true, "password": true, "passphrase": true, "secret": true, "authorization": true,
	"key": true, "api_key": true, "stream_key": true, "streamkey": true, "passwd": true,
}

// New returns a logger writing to w. level is "debug", "info", "warn" or
// "error" ("" means info); format is "json" or "text" ("" means json).
// Anything else is an error.
func New(w io.Writer, level, format string) (*slog.Logger, error) {
	lv, err := ParseLevel(level)
	if err != nil {
		return nil, err
	}
	return NewLeveled(w, lv, format)
}

// ParseLevel returns the level named "debug", "info", "warn" or "error"; ""
// means info. Anything else is an error.
func ParseLevel(level string) (slog.Level, error) {
	switch level {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("logging: level: unknown level %q", level)
}

// NewLeveled is New with a level the caller keeps: every line, of the
// logger and of every logger derived from it, is judged by what level
// returns when the line is written. A *slog.LevelVar is a level that
// changes while the logger is in use.
func NewLeveled(w io.Writer, level slog.Leveler, format string) (*slog.Logger, error) {
	opts := &slog.HandlerOptions{Level: level}
	var inner slog.Handler
	switch format {
	case "", "json":
		inner = slog.NewJSONHandler(w, opts)
	case "text":
		inner = slog.NewTextHandler(w, opts)
	default:
		return nil, fmt.Errorf("logging: format: unknown format %q", format)
	}
	return slog.New(&handler{inner: inner}), nil
}

// Scrub returns s with every URL-shaped substring (URLPattern, the tokens
// of redact.Tokens) judged by redact.URL:
//   - a token in which redact.URL hides nothing new (redact.HidesNew)
//     keeps its own bytes, so a URL is shown as it was written
//     (movies://tập/a.mp4 is not re-spelled movies://t%E1%BA%ADp/a.mp4);
//   - a token redact.URL hides something in is its redacted form;
//   - a token redact.URL cannot read is redact.Invalid, followed by the ':'
//     the token ended in, which ends the URL in an error's text;
//   - a token that may be the start of a userinfo whose secret holds white
//     space (redact.Ahead) is written as its scheme, "://", redact.Mask
//     and '@' in place of everything through the secret's '@', and that is
//     joined with what follows the '@' to the next white space and judged
//     by redact.URL as one URL: rtsp://tok en@cam/s?token=abc is
//     rtsp://xxxxx@cam/s?token=xxxxx.
//
// Then each word (between white space, after any of the quotes and
// brackets "'`([<{ and before any of "'`)]>},;:) that is a network URL without "//" holding '@', '?'
// or '#' (redact.BareURL: rtsp:/user:pw@h/x, srt:?passphrase=s) is what
// redact.URL makes of it, so that an error that quotes such a URL raw
// shows no credential either. Last, a user's password hash is redact.Mask
// (redact.Hashes), and so is a sign-in token of the API
// (redact.SignInTokens), wherever a client put one.
func Scrub(s string) string {
	return redact.SignInTokens(redact.Hashes(scrubBare(scrubTokens(s))))
}

// scrubTokens is Scrub's pass over the "://" tokens.
func scrubTokens(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	ts := redact.Tokens(s)
	if len(ts) == 0 {
		return s
	}
	var b strings.Builder
	at := 0
	ahead := redact.NewLookahead(s) // the text read once for all its tokens
	for _, t := range ts {
		if t.At < at {
			// Already written as part of a secret's rest.
			continue
		}
		b.WriteString(s[at:t.At])
		at = t.End
		if end, ok := ahead.Ahead(t); ok {
			stop := end
			for stop < len(s) && !asciiSpace(s[stop]) {
				stop++
			}
			// The next token with a scheme is judged on its own; one with
			// none may be the rest of the secret.
			stop = redact.NextSchemed(s, end, stop)
			tok := s[t.At:t.End]
			scheme := tok[:strings.Index(tok, "://")]
			b.WriteString(scrubToken(scheme + "://" + redact.Mask + "@" + s[end:stop]))
			at = stop
			continue
		}
		b.WriteString(scrubToken(s[t.At:t.End]))
	}
	b.WriteString(s[at:])
	return b.String()
}

// scrubBare is Scrub's pass over the words that are network URLs without
// "//" (redact.BareURL).
func scrubBare(s string) string {
	if strings.IndexByte(s, ':') < 0 {
		return s
	}
	var b strings.Builder
	at, changed := 0, false
	for i := 0; i < len(s); {
		if asciiSpace(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && !asciiSpace(s[j]) {
			j++
		}
		w, e := i, j
		for w < e && strings.IndexByte("\"'`([<{", s[w]) >= 0 {
			w++
		}
		for e > w && strings.IndexByte("\"'`)]>},;:", s[e-1]) >= 0 {
			e--
		}
		if word := s[w:e]; redact.BareURL(word) {
			if r := redact.URL(word); r != word {
				b.WriteString(s[at:w])
				b.WriteString(r)
				at, changed = e, true
			}
		}
		i = j
	}
	if !changed {
		return s
	}
	b.WriteString(s[at:])
	return b.String()
}

// scrubToken is a token of Scrub as it is shown: its own bytes when
// redact.URL hides nothing new in it, its redacted form when it does, and
// redact.Invalid when it cannot be read, with the ':' the token ended in.
func scrubToken(tok string) string {
	r, hid, read := redact.HidesNew(tok)
	switch {
	case !read:
		if strings.HasSuffix(tok, ":") {
			return redact.Invalid + ":"
		}
		return redact.Invalid
	case !hid:
		return tok
	}
	return r
}

// asciiSpace reports whether c is ASCII white space as URLPattern's \S
// reads it.
func asciiSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// handler scrubs every record before the wrapped handler writes it.
type handler struct {
	inner slog.Handler
}

// Enabled delegates to the wrapped handler.
func (h *handler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.inner.Enabled(ctx, l)
}

// Handle writes r with its message and attributes scrubbed.
func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	nr := slog.NewRecord(r.Time, r.Level, Scrub(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		nr.AddAttrs(scrubAttr(a))
		return true
	})
	return h.inner.Handle(ctx, nr)
}

// WithAttrs scrubs attrs before handing them to the wrapped handler.
func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = scrubAttr(a)
	}
	return &handler{inner: h.inner.WithAttrs(out)}
}

// WithGroup delegates to the wrapped handler.
func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{inner: h.inner.WithGroup(name)}
}

// scrubAttr returns a with LogValuers resolved, strings and errors scrubbed,
// groups scrubbed recursively and the value of an attribute whose key is in
// secretKeys or is a redact.SecretName replaced by redact.Mask.
func scrubAttr(a slog.Attr) slog.Attr {
	if secretKeys[strings.ToLower(a.Key)] || redact.SecretName(a.Key) {
		return slog.String(a.Key, redact.Mask)
	}
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Scrub(v.String()))
	case slog.KindGroup:
		src := v.Group()
		dst := make([]slog.Attr, len(src))
		for i, g := range src {
			dst[i] = scrubAttr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(dst...)}
	case slog.KindAny:
		switch x := v.Any().(type) {
		case error:
			return slog.String(a.Key, Scrub(safeString(x, x.Error)))
		case url.URL:
			return slog.String(a.Key, Scrub(safeString(&x, x.String)))
		case fmt.Stringer:
			return slog.String(a.Key, Scrub(safeString(x, x.String)))
		default:
			if rendered := fmt.Sprintf("%+v", x); strings.Contains(rendered, "://") {
				return slog.String(a.Key, Scrub(rendered))
			}
		}
	case slog.KindBool, slog.KindDuration, slog.KindFloat64, slog.KindInt64,
		slog.KindTime, slog.KindUint64, slog.KindLogValuer:
	}
	return slog.Attr{Key: a.Key, Value: v}
}

// safeString calls f, which is a method of recv. A panic in it yields "<nil>"
// when recv is a nil pointer, as slog does, and "!PANIC" otherwise.
func safeString(recv any, f func() string) (s string) {
	defer func() {
		if recover() == nil {
			return
		}
		if rv := reflect.ValueOf(recv); rv.Kind() == reflect.Pointer && rv.IsNil() {
			s = "<nil>"
			return
		}
		s = "!PANIC"
	}()
	return f()
}
