// Package ingest reads media from input URLs and hands it to the pipeline as
// frames in source time.
//
// A Reader emits frames at 90 kHz, unwrapped, with per-track DTS
// non-decreasing within one source timeline; only the Clock maps them to
// stream time. A timeline break the reader knows about is reported once as
// ErrDiscontinuity.
package ingest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// ErrDiscontinuity is returned once by Reader.Read at a timeline break; the
// next Read continues.
var ErrDiscontinuity = errors.New("ingest: discontinuity")

// ErrLoop is the ErrDiscontinuity a looping file input (a VOD input, a dev
// file with loop=1) returns at each end of its file that it reads again:
// errors.Is(ErrLoop, ErrDiscontinuity) holds. A loop is no failure: the
// pipeline keeps a fail-back probe's hold across it.
var ErrLoop = fmt.Errorf("%w: loop", ErrDiscontinuity)

// ErrFileInput is a bare path or a file:// URL given to Parse, ParseInput or
// OpenInput (R-V6): a file is read through a VOD mount. The parse error that
// wraps it reads "ingest: parse <url>: a file is read through a VOD mount:
// write <vod_name>://<path in the VOD>".
var ErrFileInput = errors.New("ingest: a file is read through a VOD mount")

// errPublishForm refuses any publish URL but exactly "publish://" (R-TP7),
// without the URL: what follows the scheme may be a path or a token.
var errPublishForm = errors.New("ingest: parse: a publish input is exactly publish://, in lower case, " +
	"with no host, path, query or userinfo")

// fileInputReason is ErrFileInput's reason in a parse error.
const fileInputReason = "a file is read through a VOD mount: write <vod_name>://<path in the VOD>"

// Spec describes how the pipeline must treat an input.
type Spec struct {
	Pace         bool          // release at real time against epoch anchors (file, HLS pull)
	Live         bool          // the source runs in real time: Clock drift re-anchoring
	Passive      bool          // the source connects to us (UDP, SRT listener)
	StallTimeout time.Duration // raises the pipeline's stall limit for this input; 0 means none
	// ArrivalGranularity is the step between arrivals when the source
	// delivers in chunks (HLS: the target duration, set after open); 0 means
	// per frame. It widens the Clock's drift window.
	ArrivalGranularity time.Duration
}

// Frame is a media frame with its arrival time.
type Frame struct {
	media.Frame
	Arrival time.Time // when the reader received the bytes completing it
}

// Reader reads one input.
type Reader interface {
	// Read returns the next frame in source time. It returns ErrDiscontinuity
	// once per timeline break and io.EOF at the end.
	Read() (Frame, error)
	// Kinds returns the reader's tracks by index; it may grow after a PMT
	// change.
	Kinds() []media.Kind
	// Spec returns the effective spec after open.
	Spec() Spec
	// Stats returns named snake_case counters. It is safe concurrently with
	// Read.
	Stats() map[string]uint64
	// Close releases the input and unblocks a pending Read. It is safe
	// concurrently with Read.
	Close() error
}

// Holder is a Reader that may keep frames it has received for a while
// before Read returns them: an RTMP session holds its first second (see
// flvFrames). While it does, Read returns nothing although the input
// delivers, so the pipeline asks before it takes a Read that did not return
// in time for an input that does not start or has stalled.
type Holder interface {
	// HeldAt returns when the reader took the newest of the frames it still
	// holds, on Env.Now's clock; false when it holds none. It is safe
	// concurrently with Read.
	HeldAt() (time.Time, bool)
}

// LossCounter is a Reader whose current connection measures packet loss.
// ok is false while it has no such connection: a listener without a
// publisher, a publish:// input whose publisher came on RTMP or RTSP, or
// none. The counts start at zero with each connection:
//
//   - SRT (a caller, a listener's current publisher, a publish:// input's
//     SRT publisher): lost is the packets the receiver dropped because they
//     never arrived in time, retransmission having failed to recover them
//     (gosrt's PktRecvDrop); received is the unique packets delivered
//     (PktRecvUnique). A packet that went missing and was retransmitted in
//     time is not lost.
//   - RTSP pull: lost is the RTP sequence-number gaps, received the RTP
//     packets received, duplicates left out.
//
// Loss is safe from any goroutine, also concurrently with Close and after
// it. It takes the reader's own locks (and gosrt's), so a caller holding a
// lock of its own calls it only when that lock may wait on them.
type LossCounter interface {
	Loss() (lost, received uint64, ok bool)
}

// Env carries what readers need from the process.
type Env struct {
	// Lookup finds another stream's hub for copy://; nil disables it.
	Lookup func(stream string) (*hub.Hub, bool)
	// HTTP is the client for HTTP inputs; nil means NewHTTPClient(nil): a
	// 10 s dial and ResponseHeaderTimeout, and the system roots. An input
	// whose Timeout is over 10 s reads through a clone of the client's
	// *http.Transport with that TLS handshake and response header timeout
	// (never a shorter one than the transport's own). Its dial timeout is
	// lengthened only when the client is NewHTTPClient's: any other
	// transport's DialContext is the caller's and is kept, with its own
	// timeout. A transport that is no *http.Transport is used as it is.
	// An https+insecure:// input reads through a clone of the client's
	// *http.Transport that verifies no certificate, for its own host and
	// port alone (insecureTransport); a transport that is no
	// *http.Transport verifies as it does.
	HTTP *http.Client
	// TLS is the base client config of rtmps://, rtsps:// and their +insecure
	// forms; nil means the system roots.
	TLS *tls.Config
	// Now stamps arrivals and times HLS playlist reloads and retries (the
	// waits themselves are real timers); nil means time.Now.
	Now func() time.Time
	// VOD returns the mounts in force; it is called at every pass's open. nil means none.
	VOD func() vod.Mounts
	// Stream is the name of the stream the input belongs to, for
	// publish:// (M6.5); "" none.
	Stream string
	// PublishRequired reports whether the stream's publishers need a
	// token (R-TP9).
	PublishRequired bool
	// Publish is the server's slots, for publish:// (M6.5); nil: publish://
	// fails to open.
	Publish *publish.Registry
}

func (e Env) now() func() time.Time {
	if e.Now != nil {
		return e.Now
	}
	return time.Now
}

// Input URL schemes.
const (
	schemeFile  = "file"
	schemeUDP   = "udp"
	schemeSRT   = "srt"
	schemeHTTP  = "http"
	schemeHTTPS = "https"
	schemeCopy  = "copy"
	schemeRTMP  = "rtmp"
	schemeRTMPS = "rtmps"
	// schemePublish is publish://, written exactly so (R-TP7): the stream's
	// publisher, from the server's shared listeners.
	schemePublish = "publish"
	publishURL    = schemePublish + "://"

	// insecureSuffix on rtmps, rtsps or https turns certificate verification
	// off for that one URL: rtmps+insecure://, rtsps+insecure://,
	// https+insecure:// (its host and port alone: inputClient).
	insecureSuffix = "+insecure"
)

// splitScheme splits a lower-case scheme into its base and whether it
// carries the +insecure suffix.
func splitScheme(scheme string) (base string, insecure bool) {
	return strings.CutSuffix(scheme, insecureSuffix)
}

// parsed is a URL checked and classified by parse.
type parsed struct {
	scheme   string        // lower case, without +insecure
	insecure bool          // rtmps+insecure, rtsps+insecure or https+insecure: the certificate is not verified
	u        *url.URL      // nil for a bare path and a VOD input; an https+insecure URL has the scheme https here
	path     string        // file inputs; a VOD input's path in its mount, as written
	vod      string        // a VOD input's mount name; "" for any other input
	box      vod.Container // a VOD input's container
	spec     Spec
	loop     bool   // file inputs
	iface    string // a UDP input's network interface; "" for the system's choice
	in       Input  // set by OpenInput; the zero Input but for URL when Open was called
}

// tlsDial translates a pull URL for its library, pkg/rtmp or pkg/rtsp, which
// know only rtmps:// and rtsps:// and a *tls.Config: the URL, and base as the
// client config. For a +insecure URL it is the same URL without the suffix,
// byte for byte after the scheme, and a clone of base (a new config when
// nil) with InsecureSkipVerify set, for this URL only; base itself is not
// modified. The suffix never reaches the peer.
//
// rtmppush's insecureTarget is the twin of this translation for
// rtmps+insecure:// push targets; the two change together.
func (p parsed) tlsDial(rawURL string, base *tls.Config) (string, *tls.Config) {
	if !p.insecure {
		return rawURL, base
	}
	// The scheme ends at the first ':' (RFC 3986), as url.Parse reads it.
	dial := p.scheme + rawURL[strings.IndexByte(rawURL, ':'):]
	c := base.Clone()
	if c == nil {
		c = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	c.InsecureSkipVerify = true
	return dial, c
}

// Parse returns the Spec of an input URL without any I/O.
// <vod_name>://<path> is a VOD input (R-V4), its path taken literally; a
// bare path and a file:// URL are refused with ErrFileInput (R-V6).
func Parse(rawURL string) (Spec, error) {
	p, err := parse(rawURL)
	if err != nil {
		return Spec{}, err
	}
	return p.spec, nil
}

// parse is parseURL without the local file forms.
func parse(rawURL string) (parsed, error) {
	return parseURL(rawURL, false)
}

// parseURL is classify and the check of the query (checkQuery).
func parseURL(rawURL string, files bool) (parsed, error) {
	p, err := classify(rawURL, files)
	if err != nil {
		return parsed{}, err
	}
	if err := p.checkQuery(); err != nil {
		return parsed{}, fmt.Errorf("ingest: parse %s: %w", Redact(rawURL), err)
	}
	return p, nil
}

// classify checks and classifies rawURL, but for a query key the server does
// not know: an input that listens does so with one too (Listens, ListenApp).
// files admits HEAD's local file forms, a bare path and
// file://…?loop=&pace= (ParseDev, R-V7); without it either one, in any case,
// with any host and any query, is ErrFileInput.
func classify(rawURL string, files bool) (parsed, error) {
	if rawURL == "" {
		return parsed{}, errors.New("ingest: parse: empty url")
	}
	refuseFile := func() (parsed, error) {
		return parsed{}, fmt.Errorf("ingest: parse %s: %w", redactRefused(rawURL),
			&reasonError{reason: fileInputReason, err: ErrFileInput})
	}
	// publish:// is matched first, on the scheme as url.Parse reads it (the
	// text before the first ':'), in any case, with or without +insecure and
	// whatever follows, so "PUBLISH://", "publish:/x" and
	// "Publish+Insecure:/x" are refused too; a refused form is never echoed:
	// nothing may follow publish://, so what does is no input to show.
	if publishScheme(rawURL) {
		if rawURL != publishURL {
			return parsed{}, errPublishForm
		}
		return parsed{scheme: schemePublish, spec: Spec{Live: true, Passive: true}}, nil
	}
	i := strings.Index(rawURL, "://")
	if !files && (i < 0 || strings.EqualFold(rawURL[:i], schemeFile)) {
		return refuseFile()
	}
	if i < 0 {
		return parsed{scheme: schemeFile, path: rawURL, spec: Spec{Pace: true}}, nil
	}
	if p, ok, err := parseVOD(rawURL, rawURL[:i], rawURL[i+len("://"):]); ok {
		return p, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return parsed{}, fmt.Errorf("ingest: parse: invalid url %s", Redact(rawURL))
	}
	p := parsed{u: u}
	p.scheme, p.insecure = splitScheme(strings.ToLower(u.Scheme))
	if p.scheme == schemePublish {
		return parsed{}, errPublishForm // publish+insecure://…: the form, not the URL
	}
	// The scheme url.Parse finds decides, not the text before the first "://":
	// "file:/a.ts?x=://" is a file URL whose "://" is in its query.
	if !files && p.scheme == schemeFile {
		return refuseFile()
	}
	q := u.Query()
	fail := func(format string, args ...any) (parsed, error) {
		return parsed{}, fmt.Errorf("ingest: parse %s: %s", Redact(rawURL), fmt.Sprintf(format, args...))
	}
	if p.insecure && p.scheme != schemeRTMPS && p.scheme != schemeRTSPS && p.scheme != schemeHTTPS {
		return fail("unsupported scheme %q", u.Scheme)
	}
	switch p.scheme {
	case schemeFile:
		if u.Host != "" && u.Host != "localhost" {
			return fail("file url has host %q", u.Host)
		}
		if u.Path == "" {
			return fail("file url has no path")
		}
		p.path = u.Path
		pace, err := queryBool(q, "pace", true)
		if err != nil {
			return fail("%v", err)
		}
		if p.loop, err = queryBool(q, "loop", false); err != nil {
			return fail("%v", err)
		}
		p.spec = Spec{Pace: pace}
	case schemeUDP:
		if err := checkPort(u.Port()); err != nil {
			return fail("%v", err)
		}
		if p.iface, err = parseUDP(u); err != nil {
			return fail("%v", err)
		}
		p.spec = Spec{Live: true, Passive: true}
	case schemeSRT:
		if strings.Contains(rawURL, "#") {
			// A streamid's "#!::" written as it is starts the fragment: the
			// stream ID would be cut there, its key shown as the fragment.
			return fail("a '#' starts the fragment: write it as %%23")
		}
		if err := checkPort(u.Port()); err != nil {
			return fail("%v", err)
		}
		mode := q.Get("mode")
		if mode == "" && u.Hostname() != "" {
			mode = "caller"
		}
		switch mode {
		case "caller":
			if u.Hostname() == "" {
				return fail("caller mode needs a host")
			}
			p.spec = Spec{Live: true}
		case "listener":
			p.spec = Spec{Live: true, Passive: true}
		case "":
			return fail("no host and no mode")
		default:
			return fail("unsupported mode %q", mode)
		}
	case schemeHTTP, schemeHTTPS:
		if u.Hostname() == "" {
			return fail("no host")
		}
		if p.insecure {
			// What is requested, what a playlist's URIs resolve against, and
			// the origin of the headers: the suffix is ours, not the peer's.
			plain := *u
			plain.Scheme = p.scheme
			p.u = &plain
		}
		p.spec = Spec{Live: true}
		if strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") {
			p.spec.Pace = true
		}
	case schemeCopy:
		if u.Host == "" {
			return fail("no stream name")
		}
		p.spec = Spec{Live: true}
	case schemeRTMP, schemeRTMPS:
		spec, err := parseRTMP(u, q)
		if err != nil {
			return fail("%v", err)
		}
		if p.insecure && spec.Passive {
			return fail("+insecure is for a pull: a listener presents the server's certificate")
		}
		p.spec = spec
	case schemeRTSP, schemeRTSPS:
		spec, err := parseRTSP(u, q)
		if err != nil {
			return fail("%v", err)
		}
		p.spec = spec
	default:
		return fail("unsupported scheme %q", u.Scheme)
	}
	return p, nil
}

// uriScheme returns the text before rawURL's first ':' when it has the
// shape of an RFC 3986 scheme (a letter, then letters, digits, '+', '-' or
// '.'), as url.Parse reads it; ok is false otherwise.
func uriScheme(rawURL string) (scheme string, ok bool) {
	c := strings.IndexByte(rawURL, ':')
	if c <= 0 {
		return "", false
	}
	for i := 0; i < c; i++ {
		b := rawURL[i]
		letter := 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
		if !letter && (i == 0 || (b < '0' || b > '9') && b != '+' && b != '-' && b != '.') {
			return "", false
		}
	}
	return rawURL[:c], true
}

// publishScheme reports whether rawURL's scheme is publish, in any case,
// with or without +insecure.
func publishScheme(rawURL string) bool {
	scheme, ok := uriScheme(rawURL)
	if !ok {
		return false
	}
	base, _ := splitScheme(strings.ToLower(scheme))
	return base == schemePublish
}

// redactRefused is rawURL as the file refusal shows it: Redact, but a
// "scheme:" form without "://" ("rtmp:/h/app/key?token=…", "srt:h?passphrase=…")
// shows its scheme alone, since Redact's URL rules read only "://" forms
// and would show it as written, secrets included.
func redactRefused(rawURL string) string {
	if scheme, ok := uriScheme(rawURL); ok && !strings.Contains(rawURL, "://") {
		return scheme + ":…"
	}
	return Redact(rawURL)
}

// parseRTMP checks an rtmp:// or rtmps:// URL: a pull (the default with a host) or a
// listen (mode=listen or listener, any host) for app[/…]/stream.
func parseRTMP(u *url.URL, q url.Values) (Spec, error) {
	if u.Port() != "" {
		if err := checkPort(u.Port()); err != nil {
			return Spec{}, err
		}
	}
	if path, _ := rtmp.NormalizePath(u.Path, ""); !strings.Contains(path, "/") {
		return Spec{}, errors.New("the path needs an app and a stream name")
	}
	mode := q.Get("mode")
	if mode == "" && u.Hostname() != "" {
		mode = "pull"
	}
	switch mode {
	case "pull":
		if u.Hostname() == "" {
			return Spec{}, errors.New("pull mode needs a host")
		}
		return Spec{Live: true}, nil
	case "listen", "listener":
		return Spec{Live: true, Passive: true}, nil
	case "":
		return Spec{}, errors.New("no host and no mode")
	}
	return Spec{}, fmt.Errorf("unsupported mode %q", mode)
}

func checkPort(port string) error {
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}

func queryBool(q url.Values, key string, def bool) (bool, error) {
	v, ok := q[key]
	if !ok {
		return def, nil
	}
	switch v[0] {
	case "1", "true":
		return true, nil
	case "0", "false":
		return false, nil
	}
	return false, fmt.Errorf("invalid %s=%q", key, v[0])
}

// Listens reports whether rawURL is an input that listens: rtmp(s) mode=listen, srt mode=listener, udp. For config
// (R-TP5). publish:// is passive but listens on no address of its own: it is false, as is any URL that does not parse,
// but for one whose only fault is a query key the server does not know, and for a udp:// one, which listens whatever is
// wrong with it.
func Listens(rawURL string) bool {
	if scheme, _, ok := strings.Cut(rawURL, "://"); ok && strings.EqualFold(scheme, schemeUDP) {
		return true
	}
	p, err := classify(rawURL, false)
	if err != nil || p.vod != "" {
		return false
	}
	switch p.scheme {
	case schemeSRT, schemeRTMP, schemeRTMPS:
		return p.spec.Passive
	}
	return false
}

// ListenApp returns the app of an RTMP listen input, rtmp:// or rtmps:// with mode=listen or listener: its publish path
// as the shared listener routes it (rtmp.NormalizePath), without its last segment, the stream key. ok is false for any
// other input, and for one that does not parse, as Listens reads it. For config: such an input's app may overlap no
// template prefix (R-TP5, R-TP19).
func ListenApp(rawURL string) (app string, ok bool) {
	p, err := classify(rawURL, false)
	if err != nil || p.vod != "" || p.scheme != schemeRTMP && p.scheme != schemeRTMPS || !p.spec.Passive {
		return "", false
	}
	_, raw := rtmpListenTarget(p)
	path, _ := rtmp.NormalizePath(raw, "")
	i := strings.LastIndexByte(path, '/')
	if i <= 0 {
		return "", false
	}
	return path[:i], true
}

// Open is OpenInput of an input with only a URL: OpenInput(ctx, Input{URL: rawURL}, env).
func Open(ctx context.Context, rawURL string, env Env) (Reader, error) {
	return OpenInput(ctx, Input{URL: rawURL}, env)
}

// OpenInput is Open with the input's options, which ParseInput checks first. ctx bounds only the open and handshake
// (up to the first PMT); the returned reader lives until Close. A bare path and a file:// URL are ErrFileInput.
func OpenInput(ctx context.Context, in Input, env Env) (Reader, error) {
	return openInput(ctx, in, env, false)
}

// openInput is OpenInput; files admits the local file forms (OpenDev).
func openInput(ctx context.Context, in Input, env Env, files bool) (Reader, error) {
	p, err := parseInput(in, files)
	if err != nil {
		return nil, err
	}
	rawURL := in.URL
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ingest: open %s: %w", Redact(rawURL), err)
	}
	if p.vod != "" {
		return openVOD(ctx, rawURL, p, env)
	}
	switch p.scheme {
	case schemeFile:
		return openFile(ctx, p, env)
	case schemeSRT:
		return openSRT(ctx, rawURL, p, env)
	case schemeUDP:
		return openUDP(ctx, rawURL, p, env)
	case schemeHTTP, schemeHTTPS:
		return openHTTP(ctx, rawURL, p, env)
	case schemeCopy:
		return openCopy(ctx, rawURL, p, env)
	case schemeRTMP, schemeRTMPS:
		if p.spec.Passive {
			return openRTMPListen(ctx, rawURL, p, env)
		}
		return openRTMPPull(ctx, rawURL, p, env)
	case schemeRTSP, schemeRTSPS:
		return openRTSP(ctx, rawURL, p, env)
	case schemePublish:
		return openPublish(ctx, p, env)
	default:
		return nil, fmt.Errorf("ingest: open %s: %s inputs are not available yet", Redact(rawURL), p.scheme)
	}
}

// Redact returns rawURL with its password and secret query values hidden,
// and for rtmp://, rtmps:// and their +insecure spellings its stream name
// (the last path segment, the stream key) cut to its first 2 characters. The
// scheme is kept as written. rawURL is a whole input URL, so it is
// redact.URLWhole: a literal VOD input is shown as written (R-V15).
func Redact(rawURL string) string {
	return redact.URLWhole(rawURL)
}
