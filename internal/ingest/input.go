package ingest

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// The ranges of an input's selection options: a program number is 16 bits, a PID 13.
const (
	maxProgram = 0xFFFF
	maxPID     = 0x1FFF
)

// Headers are an HTTP input's request headers. The type is opaque (R-D14): its only field is a func, so nothing that
// formats, marshals or walks a value that holds a Headers can reach a header. The zero Headers has none.
type Headers struct{ get func() http.Header }

// NewHeaders returns the headers of m, copied, their names canonical (textproto.CanonicalMIMEHeaderKey). Two names of
// m that are one canonical name keep both values, in the order of the names as m spells them.
func NewHeaders(m map[string]string) Headers {
	if len(m) == 0 {
		return Headers{}
	}
	h := make(http.Header, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		c := textproto.CanonicalMIMEHeaderKey(k)
		h[c] = append(h[c], m[k])
	}
	return Headers{get: func() http.Header { return h }}
}

// Len returns the number of header names.
func (h Headers) Len() int {
	return len(h.header())
}

// Equal reports whether h and o hold the same names, ASCII case ignored, with the same values.
func (h Headers) Equal(o Headers) bool {
	a, b := foldNames(h.header()), foldNames(o.header())
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !slices.Equal(v, w) {
			return false
		}
	}
	return true
}

// header returns a copy of the headers; nil for none. Len and Equal read it for its names and to compare; only
// headerTransport puts its values on a request.
func (h Headers) header() http.Header {
	if h.get == nil {
		return nil
	}
	return h.get().Clone()
}

// foldNames returns h keyed by its names in ASCII lower case. Names that fold to one keep all their values, in the
// order of the names.
func foldNames(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for _, k := range slices.Sorted(maps.Keys(h)) {
		f := asciiLower(k)
		out[f] = append(out[f], h[k]...)
	}
	return out
}

// asciiLower lowers the ASCII letters of s and leaves every other byte as it is.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Input is one input as a reader opens it: the URL and its options. Compare inputs with Equal or SameSource, never
// reflect.DeepEqual, which is false whenever Headers is set.
type Input struct {
	URL     string
	Program int           // the program of an MPEG-TS input; 0: the first of the PAT
	PIDs    []int         // the program's elementary-stream PIDs to keep; empty: all
	Headers Headers       // of an http(s) input, sent to the URL's host and port
	Timeout time.Duration // the start limit, and a floor under the reader's own open budgets; 0: the defaults
}

// SameSource reports whether in and o read the same thing the same way: the URL and the program equal, the PIDs equal
// in order, the headers Equal; nil and empty are equal. The timeout is not compared.
func (in Input) SameSource(o Input) bool {
	return in.URL == o.URL && in.Program == o.Program && slices.Equal(in.PIDs, o.PIDs) && in.Headers.Equal(o.Headers)
}

// Equal is SameSource and an equal Timeout.
func (in Input) Equal(o Input) bool {
	return in.SameSource(o) && in.Timeout == o.Timeout
}

// String shows the redacted URL and counts: "Input(http://h/x.m3u8, program 2, 3 pids, 2 headers, 30s)"; unset
// options are left out.
func (in Input) String() string {
	var b strings.Builder
	b.WriteString("Input(")
	b.WriteString(Redact(in.URL))
	if in.Program != 0 {
		b.WriteString(", program ")
		b.WriteString(strconv.Itoa(in.Program))
	}
	writeCount(&b, len(in.PIDs), "pid")
	writeCount(&b, in.Headers.Len(), "header")
	if in.Timeout != 0 {
		b.WriteString(", ")
		b.WriteString(in.Timeout.String())
	}
	b.WriteByte(')')
	return b.String()
}

// writeCount writes ", n nouns" to b, the noun singular for one; nothing for zero.
func writeCount(b *strings.Builder, n int, noun string) {
	if n == 0 {
		return
	}
	b.WriteString(", ")
	b.WriteString(strconv.Itoa(n))
	b.WriteByte(' ')
	b.WriteString(noun)
	if n != 1 {
		b.WriteByte('s')
	}
}

// Format writes String under every verb, with the verb's flags and width, for readable output. It is not what keeps
// the headers hidden: the func field of Headers is.
func (in Input) Format(f fmt.State, verb rune) {
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), in.String())
}

// LogValue logs String.
func (in Input) LogValue() slog.Value {
	return slog.StringValue(in.String())
}

// ParseInput is Parse of in.URL, and the rules of the options (R-D3, R-D8): no I/O.
func ParseInput(in Input) (Spec, error) {
	p, err := parseInput(in, false)
	if err != nil {
		return Spec{}, err
	}
	return p.spec, nil
}

// parseInput is parseURL of in.URL, the rules of the options, and in stored in the result.
func parseInput(in Input, files bool) (parsed, error) {
	p, err := parseURL(in.URL, files)
	if err != nil {
		return parsed{}, err
	}
	if err := p.checkOptions(in); err != nil {
		return parsed{}, fmt.Errorf("ingest: parse %s: %w", Redact(in.URL), err)
	}
	in.PIDs = slices.Clone(in.PIDs)
	p.in = in
	return p, nil
}

// checkOptions checks in's options against the range of each and against p's scheme.
func (p parsed) checkOptions(in Input) error {
	if in.Program < 0 || in.Program > maxProgram {
		return fmt.Errorf("invalid program %d", in.Program)
	}
	for _, pid := range in.PIDs {
		if pid < 0 || pid > maxPID {
			return fmt.Errorf("invalid pid %d", pid)
		}
	}
	if in.Timeout < 0 {
		return fmt.Errorf("invalid timeout %v", in.Timeout)
	}
	if p.scheme == schemePublish && (in.Program != 0 || len(in.PIDs) > 0 || in.Headers.Len() > 0) {
		return errors.New("publish:// takes no program, pids or headers")
	}
	if (in.Program != 0 || len(in.PIDs) > 0) && !p.mpegTS() {
		return errors.New("program and pids are for MPEG-TS inputs: udp, srt, http, https and a .ts VOD file")
	}
	if in.Headers.Len() > 0 && p.scheme != schemeHTTP && p.scheme != schemeHTTPS {
		return errors.New("headers are for http and https inputs")
	}
	return nil
}

// mpegTS reports whether p's scheme carries MPEG-TS: udp, srt, http, https and a .ts VOD file, and ParseDev's file
// forms (a bare path too). An http(s) input that turns out to be HLS with fMP4 segments is known only at open.
func (p parsed) mpegTS() bool {
	if p.vod != "" {
		return p.box == vod.ContainerTS
	}
	switch p.scheme {
	case schemeFile, schemeUDP, schemeSRT, schemeHTTP, schemeHTTPS:
		return true
	}
	return false
}

// selection is the program and the PIDs a TS reader keeps, from parsed.in.
type selection struct {
	program uint16   // 0: the first of the PAT
	pids    []uint16 // empty: all
}

// selection returns p.in's program and PIDs as the demuxer takes them. parseInput has bounded both.
func (p parsed) selection() selection {
	s := selection{program: uint16(p.in.Program)} //nolint:gosec // bounded to 0-65535 by checkOptions.
	if len(p.in.PIDs) > 0 {
		s.pids = make([]uint16, len(p.in.PIDs))
		for i, pid := range p.in.PIDs {
			s.pids[i] = uint16(pid) //nolint:gosec // bounded to 0-8191 by checkOptions.
		}
	}
	return s
}
