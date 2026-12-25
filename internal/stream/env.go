package stream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/certs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// Output names one output of a stream.
type Output string

// The outputs a stream can be served on.
const (
	OutHLS    Output = "hls"
	OutDASH   Output = "dash"
	OutHTTPTS Output = "httpts"
	OutRTMP   Output = "rtmp"
	OutRTSP   Output = "rtsp"
	OutSRT    Output = "srt"
)

// Env is what a supervisor needs from the server.
type Env struct {
	Lookup     func(name string) (*hub.Hub, bool) // copy:// inputs; the Manager sets it
	Transcoder string                             // path of ostranscoder; "" means none
	AssetsDir  string                             // "" means no assets
	// Encoders are the libavcodec names of the rendition encoders the
	// transcoder has (its -probe encoders); nil means unknown: Check then
	// judges no rendition by them.
	Encoders []string
	// RTMPPlay is the server's RTMP play address, as bound; "" means off.
	// RTMPApp is the play app of both RTMP listeners, set whenever either is
	// on, for Check's publish-path rule.
	RTMPPlay, RTMPApp string
	// RTSPPlay and SRTPlay are the addresses of the server's RTSP and SRT
	// servers, as bound; "" means off. Check refuses a stream that turns on
	// an output whose servers are all off (RTMP and RTSP have two each, plain
	// and TLS): nobody could play it.
	RTSPPlay, SRTPlay string
	// RTMPSPlay and RTSPSPlay are the server's RTMPS and RTSPS addresses, as
	// bound; "" means off. An rtmps listen input must be on RTMPSPlay.
	RTMPSPlay, RTSPSPlay string
	// RootCAs are the roots of every TLS client of the streams (rtmps and
	// rtsps inputs, https inputs, rtmps pushes); nil means the system's.
	// Tests only; cmd/openstreamer never sets it.
	RootCAs *x509.CertPool
	// Reserved are the server's own listeners as bound (HTTP, API, RTMP,
	// RTSP and SRT, and the TLS sibling of each of the first four); the
	// Manager's claims start from them. They and the play addresses above
	// are the Manager's first Listeners: an edit may bring others
	// (Set.Listeners), and a Manager's copy of these fields is not updated
	// by edits, as with VOD. The RTMP listener's claim is
	// {RTMP: true} and the RTMPS listener's {RTMP: true, TLS: true}, each
	// without a path: the listen inputs of its kind on that address share
	// it.
	Reserved []Claim
	Logger   *slog.Logger // nil discards
	// Now and After drive the supervisor's own timing and nothing else: the
	// restart backoff (After) and the 60 s rule that resets it (Now). They
	// are NOT passed to the pipeline, the transcoder or the thumbnailer,
	// which keep real timers: a fake clock must not run their stall, respawn
	// or pacing rules. nil means time.Now and time.After.
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
	// Open is for tests; nil means ingest.Open.
	Open func(ctx context.Context, url string) (ingest.Reader, error)
	// TranscoderArgs and TranscoderEnv are for tests: the fake child.
	TranscoderArgs, TranscoderEnv []string
	// VOD is the mounts Check judges a VOD input against, and NewManager's
	// first set. A Manager's edits change the set in force (LoadSet,
	// ReplaceSet; Manager.VOD), and a Manager's copy of this field is not
	// updated by edits: its judge sets it per edit, and its readers reach
	// the set in force through mounts, never through this field.
	VOD vod.Mounts
	// Events is the bus the Manager and the supervisors publish the
	// streams' lifecycle on (R-W5); nil publishes nothing. Publish never
	// waits on a consumer.
	Events *events.Bus
	// DVR is the server's recording library; nil when the server runs
	// without dvr.dir. A stream that asks for a recording then runs without
	// one, and says so in its last error (R-DV4).
	DVR *dvr.Library
	// Publish is the server's publish slots, copied into every
	// generation's ingest.Env for its publish:// input (R-TP7); nil: a
	// publish:// input fails to open.
	Publish *publish.Registry
	// OnRuntimeEnd, when set, is called once per runtime stream that left
	// the set (StopRuntime, or an edit that ended it), with its name, its
	// template, the end reason (EndIdle, EndReplaced, EndTemplateRemoved,
	// EndLimit) and its creation number (RuntimeInfo.Seq), in the order
	// they left, after the edit lock is released: it may do work, and call
	// the Manager. It is not called at shutdown.
	//
	// Being called after the lock, it may arrive once a newer stream of
	// the same name has started (a new runtime stream, or a configured
	// one). A consumer that keeps state by name must therefore ignore an
	// end whose seq is not that of the stream it holds for the name: the
	// state it would clear is the newer stream's. Seq numbers are never
	// reused within a Manager, and a configured stream has none.
	OnRuntimeEnd func(name, template, reason string, seq uint64)

	// openPublish is set, and true, for a runtime stream of a template
	// without publish_auth: its publish:// input takes a publisher without
	// a token (R-TP9). The Manager gives each runtime supervisor its own,
	// and stores it at every edit; each build reads it. nil is false.
	openPublish *atomic.Bool

	// mounts returns the mounts in force, which a VOD reader opens its
	// file through at every pass: the Manager's VOD. nil means VOD.
	mounts func() vod.Mounts

	// clients are the TLS clients of RootCAs, built once by NewManager for
	// all of its supervisors (withClients); nil until then.
	clients *clients
}

// clients are the TLS clients of the streams, built from Env.RootCAs.
type clients struct {
	tls  *tls.Config  // the base config of rtmps and rtsps inputs and rtmps pushes; never modified
	http *http.Client // HTTP inputs; nil means ingest's default client (the system's roots)
}

// withClients returns env with its clients built from RootCAs, unless they
// already are.
func (e Env) withClients() Env {
	if e.clients == nil {
		c := &clients{tls: certs.Client(e.RootCAs, false)}
		if e.RootCAs != nil {
			c.http = ingest.NewHTTPClient(e.RootCAs)
		}
		e.clients = c
	}
	return e
}

// publishRequired reports whether the stream's publishers need a token: a
// configured stream's always do, a runtime stream's as its template's
// publish_auth is now (R-TP9).
func (e Env) publishRequired() bool { return e.openPublish == nil || !e.openPublish.Load() }

// vodMounts returns the getter of the mounts in force, for ingest.Env.VOD:
// the Manager's when env is one of its own, else env.VOD.
func (e Env) vodMounts() func() vod.Mounts {
	if e.mounts != nil {
		return e.mounts
	}
	set := e.VOD
	return func() vod.Mounts { return set }
}

// pushOptions returns the options of every pusher: the TLS client of an
// rtmps:// target, the one of withClients when env has it.
func (e Env) pushOptions() rtmppush.Options {
	if e.clients == nil {
		return rtmppush.Options{RTMP: rtmp.Config{TLS: certs.Client(e.RootCAs, false)}}
	}
	return rtmppush.Options{RTMP: rtmp.Config{TLS: e.clients.tls}}
}

// Listeners are the server's own media listeners, as bound: what Check
// judges a stream's outputs and its RTMP listen inputs against (the fields
// of the same names in Env), and the claims that the streams' listen inputs
// must leave alone (Env.Reserved). A Manager starts with the ones of its
// Env, and an edit whose Set has Listeners puts those in force.
type Listeners struct {
	RTMPPlay, RTMPSPlay, RTMPApp string
	RTSPPlay, RTSPSPlay, SRTPlay string
	Reserved                     []Claim
}

// listeners returns the listeners e holds.
func (e Env) listeners() Listeners {
	return Listeners{
		RTMPPlay: e.RTMPPlay, RTMPSPlay: e.RTMPSPlay, RTMPApp: e.RTMPApp,
		RTSPPlay: e.RTSPPlay, RTSPSPlay: e.RTSPSPlay, SRTPlay: e.SRTPlay,
		Reserved: e.Reserved,
	}
}

// withListeners returns e with l in the place of its listeners.
func (e Env) withListeners(l Listeners) Env {
	e.RTMPPlay, e.RTMPSPlay, e.RTMPApp = l.RTMPPlay, l.RTMPSPlay, l.RTMPApp
	e.RTSPPlay, e.RTSPSPlay, e.SRTPlay = l.RTSPPlay, l.RTSPSPlay, l.SRTPlay
	e.Reserved = l.Reserved
	return e
}

// normal returns l with its claims as the Manager compares them: each
// host as normalHost writes it, each owner the server unless it has one.
// The claims are a copy.
func (l Listeners) normal() Listeners {
	out := make([]Claim, len(l.Reserved))
	for i, c := range l.Reserved {
		c.Host = normalHost(c.Host)
		if c.Owner == "" {
			c.Owner = serverOwner
		}
		out[i] = c
	}
	l.Reserved = out
	return l
}

// same reports whether l and o, both normal, are the same listeners.
func (l Listeners) same(o Listeners) bool {
	return l.RTMPPlay == o.RTMPPlay && l.RTMPSPlay == o.RTMPSPlay && l.RTMPApp == o.RTMPApp &&
		l.RTSPPlay == o.RTSPPlay && l.RTSPSPlay == o.RTSPSPlay && l.SRTPlay == o.SRTPlay &&
		slices.Equal(l.Reserved, o.Reserved)
}

// Claim is one listen address: a server listener's, or a stream's listen
// input's (R-D11).
type Claim struct {
	UDP   bool   // the family: UDP (UDP and SRT listen inputs, the SRT server) or TCP
	Host  string // "" is the wildcard (0.0.0.0, ::, or no host)
	IPv4  bool   // a wildcard of IPv4 alone: an SRT listener on 0.0.0.0. Every other wildcard counts for both versions (AnyIPv4)
	Port  int
	RTMP  bool   // an RTMP listener: RTMP claims on the same Host and Port share it
	TLS   bool   // an RTMPS listener: shares only with RTMP claims that are TLS too
	Group bool   // a multicast group, Host: UDP claims that are groups too share the port
	Path  string // an RTMP publish path; "" for a play listener and for every other claim
	Owner string // a stream name, or "server"
}

// checkError is a Check failure: its text is scrubbed of URL secrets, and it
// still unwraps to its cause.
type checkError struct {
	msg   string
	cause error
}

func (e *checkError) Error() string { return e.msg }
func (e *checkError) Unwrap() error { return e.cause }

// checkErr returns "stream: check: <what>: <err>", scrubbed.
func checkErr(what string, err error) error {
	return &checkError{msg: logging.Scrub(fmt.Sprintf("stream: check: %s: %v", what, err)), cause: err}
}

// Check reports why sp cannot run under env (R-D11). sp has passed Validate.
// Listen-address overlaps are not checked here: they are the Manager's
// claims, which see every stream and the server's listeners.
//
// A VOD input must name a mount of env.VOD, whatever env.Open is (R-V6);
// its file is not looked at: a missing file is the input's failure at
// open, which the pipeline retries (R-V11).
func Check(sp spec.Stream, env Env) error {
	var srcs []ingest.Input // read only through ParseInput, so only without the env.Open seam
	if env.Open == nil {
		srcs = sourcesOf(sp)
	}
	for i, in := range sp.Inputs {
		// The mounts first: a local file form's refusal names them (R-V6), as ParseInput's does not.
		if err := checkMountsOf(i, in, env.VOD); err != nil {
			return err
		}
		if env.Open == nil {
			if _, err := ingest.ParseInput(srcs[i]); err != nil {
				return checkErr(fmt.Sprintf("inputs[%d]", i), err)
			}
		}
		if err := checkListenInput(in.URL, env); err != nil {
			return checkErr(fmt.Sprintf("inputs[%d]", i), err)
		}
	}
	if _, err := layoutOf(sp); err != nil {
		return checkErr("layout", err)
	}
	out := sp.Out()
	if err := checkOutputListeners(sp, env); err != nil {
		return err
	}
	scratch := hub.New(hub.Options{})
	defer scratch.Close()
	if sp.Ladder() != nil {
		opt, err := ladderOf(sp, env)
		if err != nil {
			return checkErr("transcode", err)
		}
		if i, err := missingEncoder(sp, env.Encoders); err != nil {
			return checkErr(fmt.Sprintf("transcode.renditions[%d].encoder", i), err)
		}
		tr, err := transcode.New(scratch, opt)
		if err != nil {
			return checkErr("transcode", err)
		}
		closeHubs(tr)
	}
	// A written thumbnail is checked on or off; only one that is on needs
	// the transcoder.
	if sp.Thumbnail != nil {
		if sp.Thumbnails() && env.Transcoder == "" {
			return checkErr("thumbnail", errors.New("thumbnails need the transcoder, which is not configured"))
		}
		if err := thumbnailOf(sp).Validate(); err != nil {
			return checkErr("thumbnail", err)
		}
		if sp.Thumbnails() && !encodes(sp) {
			if _, err := transcode.NewThumbnailer(scratch, thumbnailerOf(sp, env)); err != nil {
				return checkErr("thumbnail", err)
			}
		}
	}
	// A target that is switched off is checked too, so that switching it on
	// cannot fail.
	for i, p := range out.Push {
		if _, err := rtmppush.New(scratch, p.URL, env.pushOptions()); err != nil {
			return checkErr(fmt.Sprintf("outputs.push[%d]", i), err)
		}
	}
	return nil
}

// checkOutputListeners refuses a stream that turns on an output whose
// listeners are all off under env: nobody could play it. The keys apply
// without a restart, so the repair is an edit either way.
func checkOutputListeners(sp spec.Stream, env Env) error {
	out := sp.Out()
	for _, o := range []struct {
		on   bool
		off  bool // every listener of the output is off
		name string
		keys string // the keys that turn one on
	}{
		{out.RTMP, env.RTMPPlay == "" && env.RTMPSPlay == "", "rtmp", "server.rtmp.listen or server.rtmp.tls_listen"},
		{out.RTSP, env.RTSPPlay == "" && env.RTSPSPlay == "", "rtsp", "server.rtsp.listen or server.rtsp.tls_listen"},
		{out.SRT, env.SRTPlay == "", "srt", "server.srt.listen"},
	} {
		if o.on && o.off {
			return checkErr("outputs."+o.name, fmt.Errorf("the server's %s listener is off: set %s, or turn the output off", o.name, o.keys))
		}
	}
	return nil
}

// checkListeners is the part of Check that depends on the server's
// listeners alone: the RTMP listen inputs (checkListenInput) and the
// outputs whose listeners are off (checkOutputListeners). The Manager asks
// it of every stream an edit leaves as it is when the edit changes the
// listeners (Set.Listeners).
func checkListeners(sp spec.Stream, env Env) error {
	for i, in := range sp.Inputs {
		if err := checkListenInput(in.URL, env); err != nil {
			return checkErr(fmt.Sprintf("inputs[%d]", i), err)
		}
	}
	return checkOutputListeners(sp, env)
}

// missingEncoder returns the first rendition of sp that the transcoder has
// no software encoder for, have being the encoders it has (Env.Encoders),
// and an error that names the encoder. An nvenc rendition needs its codec's
// too, which it falls back to, unless it sets no_fallback. With have nil,
// unknown, none is missing.
func missingEncoder(sp spec.Stream, have []string) (int, error) {
	if have == nil {
		return 0, nil
	}
	for i, r := range sp.Ladder() {
		c, ok := codecs.Of(r.Codec)
		if r.Copy || r.NoFallback || !ok {
			continue
		}
		if name := codecs.LibName(c, codecs.Software(c)); !slices.Contains(have, name) {
			return i, fmt.Errorf("the transcoder has no %s", name)
		}
	}
	return 0, nil
}

// checkMountsOf is Check's rule for input i of a stream: a VOD input names
// a mount of mounts, and no input is a bare path or a file:// URL.
func checkMountsOf(i int, in spec.Input, mounts vod.Mounts) error {
	if err := ingest.CheckMounts(ingest.Input{URL: in.URL}, mounts); err != nil {
		return checkErr(fmt.Sprintf("inputs[%d]", i), err)
	}
	return nil
}

// closeHubs closes the hubs of a transcoder that will never run.
func closeHubs(tr *transcode.Transcoder) {
	for _, h := range tr.Hubs() {
		h.Close()
	}
	if p := tr.Presentation(); p != nil {
		p.Close()
	}
}

// checkListenInput refuses an RTMP listen input that could never open, or
// that would shadow a play path. An rtmps listen input must be on the
// server's RTMPS listener, by its listener key (rtmpsrv.AddrKey), which is
// how the registry finds it: a stream cannot open an RTMPS listener of its
// own, because the certificate is the server's (R-S6). Then checkPublishPath
// applies to it on that listener, as it does to a plain one on RTMPPlay.
func checkListenInput(input string, env Env) error {
	addr, path, secure, ok := rtmpListenKey(input)
	if !ok {
		return nil
	}
	if !secure {
		return checkPublishPath(addr, path, env.RTMPPlay, env.RTMPApp)
	}
	if env.RTMPSPlay == "" {
		return errors.New("the server's RTMPS listener is off: set server.rtmp.tls_listen; a server.tls the server did not start with needs a restart")
	}
	key, err := rtmpsrv.AddrKey(env.RTMPSPlay)
	if err != nil {
		key = env.RTMPSPlay
	}
	if addr != key {
		return fmt.Errorf("an rtmps listen input must be on the server's RTMPS listener %s", key)
	}
	return checkPublishPath(addr, path, env.RTMPSPlay, env.RTMPApp)
}

// checkPublishPath refuses an RTMP listen input, of listener key addr and
// publish path path, on the server's play address play that publishes under
// the play app: a publish path is never playable, so a publisher at
// <playApp>/<anything> would shadow the play path of whichever stream has,
// or later gets, that name. Refusing the whole app is the rule that does not
// depend on other streams. play "" is off.
func checkPublishPath(addr, path, play, playApp string) error {
	if play == "" {
		return nil
	}
	key, err := rtmpsrv.AddrKey(play)
	if err != nil {
		return nil //nolint:nilerr // no play listener to share: the server reports its own address
	}
	if addr != key {
		return nil
	}
	app := ""
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		app = path[:i]
	}
	if norm, _ := rtmp.NormalizePath(playApp, ""); norm != "" && app == norm {
		return fmt.Errorf("an RTMP listen input on the play address may not publish under the play app %q: publish under another app", norm)
	}
	return nil
}

// rtmpListenKey returns the listener key and the publish path of an RTMP
// listen input, rtmp:// or rtmps://, and whether it is rtmps:// (on the
// server's RTMPS listener; ingest.TLSListen); ok is false for any other
// input, an rtmps+insecure:// one included, which ingest refuses.
func rtmpListenKey(input string) (addr, path string, secure, ok bool) {
	if addr, path, ok := ingest.TLSListen(input); ok {
		return addr, path, true, true
	}
	u, err := url.Parse(input)
	if err != nil || !strings.EqualFold(u.Scheme, "rtmp") {
		return "", "", false, false
	}
	if mode := u.Query().Get("mode"); mode != "listen" && mode != "listener" {
		return "", "", false, false
	}
	port := u.Port()
	if port == "" {
		port = "1935"
	}
	addr, err = rtmpsrv.AddrKey(net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return "", "", false, false
	}
	path, _ = rtmp.NormalizePath(u.Path, "")
	return addr, path, false, true
}

// The functions below turn a spec into options. Check and the generation's
// build share them, so they cannot disagree on the spec.

// layoutOf maps the spec's layout to track kinds; an empty layout is video,
// audio.
func layoutOf(sp spec.Stream) ([]media.Kind, error) {
	if len(sp.Layout) == 0 {
		return []media.Kind{media.KindVideo, media.KindAudio}, nil
	}
	out := make([]media.Kind, 0, len(sp.Layout))
	for _, l := range sp.Layout {
		switch l {
		case "video":
			out = append(out, media.KindVideo)
		case "audio":
			out = append(out, media.KindAudio)
		default:
			return nil, fmt.Errorf("unknown kind %q, want video or audio", l)
		}
	}
	return out, nil
}

// inputsOf returns the spec's input URLs, by priority.
func inputsOf(sp spec.Stream) []string {
	out := make([]string, len(sp.Inputs))
	for i, in := range sp.Inputs {
		out[i] = in.URL
	}
	return out
}

// sourcesOf returns the spec's inputs as the pipeline opens them, by
// priority: each URL with its options. The PIDs and the headers are copies
// (ingest.NewHeaders copies), so the result shares nothing with sp.
func sourcesOf(sp spec.Stream) []ingest.Input {
	out := make([]ingest.Input, len(sp.Inputs))
	for i, in := range sp.Inputs {
		out[i] = ingest.Input{
			URL:     in.URL,
			Program: in.Program,
			PIDs:    slices.Clone(in.PIDs),
			Headers: ingest.NewHeaders(in.Headers),
			Timeout: time.Duration(in.TimeoutSec) * time.Second,
		}
	}
	return out
}

// encodes reports whether the spec's ladder needs the transcoder child: a
// rendition or the audio is encoded. A spec without a ladder encodes
// nothing.
func encodes(sp spec.Stream) bool {
	if sp.Ladder() == nil {
		return false
	}
	enc := !sp.AudioOf().Copy
	for _, r := range sp.Ladder() {
		enc = enc || !r.Copy
	}
	return enc
}

var positions = map[string]picture.Position{
	"": picture.TopLeft, "tl": picture.TopLeft, "tr": picture.TopRight,
	"bl": picture.BottomLeft, "br": picture.BottomRight, "c": picture.Center,
}

// ladderOf returns the transcoder options of a spec with a ladder: rendition
// i is named <name>_<label>, the presentation hub is on, and a watermark's
// image and font are read from env.AssetsDir, so the assets must exist now.
// The codec, shape, framerate, profile and level of each rendition and the
// settings of transcode.video go as the document has them; transcode.New
// knows their defaults.
func ladderOf(sp spec.Stream, env Env) (transcode.Options, error) {
	a, v := sp.AudioOf(), sp.VideoOf()
	opt := transcode.Options{
		Binary: env.Transcoder, Args: env.TranscoderArgs, Env: env.TranscoderEnv,
		Audio: transcode.Audio{
			Copy: a.Copy, BitrateKbps: a.BitrateKbps,
			SampleRate: a.SampleRate, Channels: a.Channels, GainTenths: a.GainTenths(),
		},
		Presentation:     true,
		Deinterlace:      v.Deinterlace,
		KeyframeInterval: int64(v.KeyframeIntervalSec) * media.ClockRate,
		Logger:           env.Logger,
	}
	for i, r := range sp.Ladder() {
		// Validate has refused both; neither may pass as its default.
		codec, ok := codecs.Of(r.Codec)
		if !ok {
			return opt, fmt.Errorf("renditions[%d]: unknown codec %q", i, r.Codec)
		}
		num, den, ok := spec.ParseFramerate(r.Framerate)
		if !ok {
			return opt, fmt.Errorf("renditions[%d]: unknown framerate %q", i, r.Framerate)
		}
		opt.Renditions = append(opt.Renditions, transcode.Rendition{
			Name: sp.Name + "_" + r.Label,
			Video: transcode.Video{
				Copy: r.Copy, Codec: codec, Width: r.Width, Height: r.Height, Resize: r.ResizeMode,
				FPSNum: num, FPSDen: den, BitrateKbps: r.BitrateKbps, MaxBitrateKbps: r.MaxBitrateKbps,
				BFrames: bframesOf(r), Preset: r.Preset, Encoder: r.Encoder, NoFallback: r.NoFallback,
				Profile: r.Profile, Level: r.Level,
			},
		})
	}
	if encodes(sp) && env.Transcoder == "" {
		return opt, errors.New("encoding needs the transcoder, which is not configured")
	}
	w, err := watermarkOf(sp, env)
	if err != nil {
		return opt, fmt.Errorf("watermark: %w", err)
	}
	opt.Watermark = w
	if sp.Thumbnails() && encodes(sp) {
		th := thumbnailOf(sp)
		opt.Thumbnail = &th
	}
	return opt, nil
}

// bframesOf returns the B-frames of a rendition as the transcoder takes
// them: 0 for the default, which the document leaves out, and -1 for none,
// which it writes as 0 or -1.
func bframesOf(r spec.Rendition) int {
	switch {
	case r.BFrames == nil:
		return 0
	case *r.BFrames <= 0:
		return -1
	}
	return *r.BFrames
}

// thumbnailOf returns the thumbnail setting of a spec that has one.
func thumbnailOf(sp spec.Stream) picture.Thumbnail {
	return picture.Thumbnail{
		IntervalSec: sp.Thumbnail.IntervalSec, Height: sp.Thumbnail.Height, Quality: sp.Thumbnail.Quality,
	}
}

// thumbnailerOf returns the options of the Thumbnailer of a spec with a
// thumbnail and no child that encodes. A ladder of copies has its
// deinterlacer too: the shots are the only pictures it decodes.
func thumbnailerOf(sp spec.Stream, env Env) transcode.ThumbnailerOptions {
	return transcode.ThumbnailerOptions{
		Binary: env.Transcoder, Args: env.TranscoderArgs, Env: env.TranscoderEnv,
		Thumbnail: thumbnailOf(sp), Deinterlace: sp.VideoOf().Deinterlace, Logger: env.Logger,
	}
}
