package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/asset"
	"github.com/ntt0601zcoder/open-streamer/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/internal/autopublish"
	"github.com/ntt0601zcoder/open-streamer/internal/certs"
	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/internal/eventfeed"
	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/internal/output/rtmpplay"
	"github.com/ntt0601zcoder/open-streamer/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/internal/webhook"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtsp"
)

const (
	// rtmpTries is how often New resolves and registers an RTMP address
	// whose configured port is 0.
	rtmpTries = 5
	// shutdownWait is how long an HTTP server gets to finish its requests.
	shutdownWait = 2 * time.Second
	// rtspUDPWait is how long New waits for the RTSP server to bind its
	// UDP pair.
	rtspUDPWait = 5 * time.Second
	// headerTimeout is how long a client of an HTTP server gets to send its
	// request header and, on a TLS listener, to finish its handshake.
	headerTimeout = 10 * time.Second
	// transcoderName is the transcoder looked for next to the executable
	// when the config names none.
	transcoderName = "ostranscoder"
	// certPoll is how often Run looks at the certificate files (R-S3).
	certPoll = 30 * time.Second
)

// Options are what New takes beside the config file.
type Options struct {
	Version string
	LogOut  io.Writer // nil means os.Stderr
	// RequiredIterations is passed to config.Options.RequiredIterations; 0
	// means auth.Iterations. Tests only; cmd/openstreamer never sets it.
	RequiredIterations int
	// Open is passed to stream.Env.Open. Tests only (a reader whose Close
	// the test holds is how a teardown is held); nil means ingest.Open.
	// cmd/openstreamer never sets it.
	Open func(ctx context.Context, url string) (ingest.Reader, error)
	// TranscoderEnv is added to the environment of every transcoder child
	// and of the font and encoder probes. Tests only; cmd/openstreamer never
	// sets it.
	TranscoderEnv []string
	// RootCAs is passed to stream.Env.RootCAs: the roots of the streams'
	// TLS clients. Tests only; cmd/openstreamer never sets it.
	RootCAs *x509.CertPool
	// HeaderTimeout is both HTTP servers' ReadHeaderTimeout, which is also
	// their TLS handshake timeout; 0 means 10 s. Tests only;
	// cmd/openstreamer never sets it.
	HeaderTimeout time.Duration
	// CertPoll is how often Run looks at the certificate files (R-S3); 0
	// means 30 s. Tests only; cmd/openstreamer never sets it.
	CertPoll time.Duration

	// DVRTuning is passed to dvr.Options.Tuning, and DVRNow to
	// dvr.Options.Now (nil means time.Now). Tests only; cmd/openstreamer
	// never sets them.
	DVRTuning dvr.Tuning
	DVRNow    func() time.Time

	// ReapHook, when set, is called once by New with the auto-publish
	// reaper's pass (autopublish.Service.Reap), so a test can reap at a
	// time of its choosing. Tests only; cmd/openstreamer never sets it.
	ReapHook func(reap func(now time.Time))

	// ConsoleSite is the site the API listener serves under /console/
	// (console.Options.Site); nil means the embedded one. Tests only;
	// cmd/openstreamer never sets it.
	ConsoleSite fs.FS
	// DocsSite builds the site the API listener serves under /docs/
	// (docsite.Handler calls it at most once, on the first request that
	// needs the site); nil means the embedded sources, built with the
	// API's OpenAPI document and no version (buildDocs, R-DC8). Tests
	// only; cmd/openstreamer never sets it.
	DocsSite func() (fs.FS, error)

	// sessionsNow is the sessions service's clock (sessions.Options.Now);
	// nil means time.Now. Tests only, which drive its event bucket.
	sessionsNow func() time.Time
	// publishNow is the clock of the publish slots and of the auto-publish
	// service (publish.NewRegistry, autopublish.Options.Now); nil means
	// time.Now. Tests only, which reap with it ahead of the wall clock.
	publishNow func() time.Time
}

// Addrs are the listeners' addresses, host:port as bound; "" when off. HTTPS,
// APITLS, RTMPS and RTSPS are the TLS listeners beside HTTP, API, RTMP and
// RTSP.
type Addrs struct{ HTTP, HTTPS, API, APITLS, RTMP, RTMPS, RTSP, RTSPS, SRT string }

// Server is the running process: the listeners, the manager and the config
// in force. It implements api.Backend, api.VODBackend, api.Webhooks and
// api.DVR.
type Server struct {
	log      *slog.Logger
	addrs    Addrs
	parseOpt config.Options
	started  config.Server // the resolved server section the process started with
	// path is the config file's path as New received it, made absolute
	// without following a link (R-V18 is lexical): config.CheckPaths
	// compares it at the start and at every apply, and no file target
	// writes it (protectedFiles).
	path string
	// configNames is the config file's path in every form an error of
	// config.File may hold: as New received it, absolute, and with its
	// links resolved; longest first. An event's error text names it "the
	// config file" instead (hideConfigPath).
	configNames []string
	// fileRoot is the webhooks.file_root the process started with: every
	// file target writes inside it, and a changed one takes effect only at
	// a restart (R-W9).
	fileRoot string

	// bus carries the server's events to hooks, the webhook service. Both
	// are made in New and start no goroutine there: the workers start once
	// New can no longer fail, and Run runs and stops both (R-W16).
	bus   *events.Bus
	hooks *webhook.Service
	// feed is the live event feed of /api/v1/events (R-CN12), the bus's
	// second handler, after hooks: it never blocks the bus. It is made in
	// New and starts no goroutine; Run closes it before the API's shutdown,
	// which ends every open feed's response.
	feed *eventfeed.Feed
	// consoleSite is Options.ConsoleSite, and docsSite Options.DocsSite.
	consoleSite fs.FS
	docsSite    func() (fs.FS, error)

	// sessions tracks the play sessions of every output and is their play
	// gate (M6.4). It is made right after the bus, before any output
	// server, and starts no goroutine there: Run runs runSessions, which
	// is its Run but in tests, and ends it in the stop's step 2a (R-SE18).
	// rewriteFailedFn is rewriteFailed, made once for the gate's calls;
	// rewriteLogged is when it last logged, Unix nanoseconds.
	sessions        *sessions.Service
	runSessions     func(context.Context)
	rewriteFailedFn func(string)
	rewriteLogged   atomic.Int64

	// pubs are the publish slots of the streams' publish:// inputs (R-TP14)
	// and auto is the auto-publish service that routes every publisher of
	// the shared listeners to them (R-TP8). Both are made right after the
	// sessions service, before any output server, and start no goroutine
	// there: Run runs auto's reaper, and at the stop ends it and closes
	// pubs before the streams stop.
	pubs *publish.Registry
	auto *autopublish.Service

	// manager is set once, in New; the output servers' lookups, which a
	// client can reach before New returns, read it through the pointer.
	manager atomic.Pointer[stream.Manager]
	file    *config.File
	users   atomic.Pointer[auth.Users]
	state   atomic.Pointer[state] // the text in force and its status

	// assets is the one Store of server.assets_dir, opened once in New and
	// never again (a second Open would sweep the temp files of the uploads
	// in flight); every method of the Store of no directory is
	// asset.ErrOff. assetsOn is whether there is a directory.
	assets   *asset.Store
	assetsOn bool

	// vod is the VOD library over the mounts in force (Manager.VOD), set
	// once in New.
	vod *vod.Library

	// dvr is the recordings' library of dvr.dir, opened once in New; nil
	// without dvr.dir. startedDVR is the dvr section the process started
	// with: a changed dvr.dir takes effect only at a restart.
	dvr        *dvr.Library
	startedDVR config.DVR
	// dvrMu orders the library's Configure calls (configureDVR): an apply,
	// a runtime stream's start and a runtime stream's end each hand it the
	// streams in force, and the last call must see the last state.
	dvrMu sync.Mutex

	// cfg serialises the writers and guards the fields below.
	cfg           sync.Mutex
	applied       []byte // the text in force
	loadedAt      time.Time
	loadErrs      []string // scrubbed: the entries the start skipped, and the streams that cannot run
	skipped       bool     // the text in force holds entries the start skipped: it does not parse strictly
	lastReloadAt  *time.Time
	lastReloadErr string
	restart       []string
	// geoPath is the sessions.geoip_db that geo was read from; "" with no
	// DB in force.
	geoPath string

	// geo is the GeoIP DB in force (sessions.geoip_db), nil without one.
	// It is swapped whole by an apply and read without a lock; a DB it
	// replaced is never closed (internal/geoip).
	geo atomic.Pointer[geoip.DB]
	// policies are the playback policies in force, sorted by code: set
	// by New from the lenient start's kept ones, then by every apply;
	// never nil after New. Read without a lock.
	policies atomic.Pointer[[]spec.Policy]
	// policySet is the compiled set the sessions service judges by, and
	// policyGen its generation; both guarded by cfg (or New).
	policySet *policy.Set
	policyGen uint64
	// afterPolicySwap, when set, runs at the end of an apply's commit,
	// after the policies were swapped and before the streams take their
	// new specs. Only tests set it; nil in production.
	afterPolicySwap func()

	reloadsOK, reloadsFailed atomic.Uint64
	staleLogged              atomic.Int64 // when a Stale error was last logged, Unix nanoseconds

	// store is the certificate of every TLS listener; nil without
	// server.tls. certPoll is how often Run's watch looks at its files.
	store    *certs.Store
	certPoll time.Duration
	// certMu orders the certificate's log lines; certLogged is the text of
	// the reload error last logged, "" once a reload succeeded; certShown is
	// Info.Changed of the pair last logged as loaded. Never taken with cfg
	// held, nor cfg with it.
	certMu     sync.Mutex
	certLogged string
	certShown  uint64
	// httpsFailures and apiFailures count the failed TLS handshakes of the
	// media and the API listener; the RTMPS and RTSPS listeners count their
	// own.
	httpsFailures, apiFailures atomic.Uint64
	// stopping is set by Run before its first shutdown: a TLS handshake
	// that fails from then on was cut short by the stop, and is neither
	// counted nor logged.
	stopping atomic.Bool

	mediaLn, apiLn     net.Listener
	mediaTLS, apiTLS   *trackListener // the HTTPS listeners; nil when off
	mediaSrv, apiSrv   *http.Server
	apiCtx             context.Context //nolint:containedctx // the API requests' base context, ended at shutdown
	apiCancel          context.CancelFunc
	rtmp               *rtmpplay.Server // nil when both of its listeners are off
	rtsp               *rtspplay.Server // nil when both of its listeners are off
	srt                *srtout.Server   // nil when off
	stopRTMP, stopRTSP func()
	stopSRT            func()
	failed             chan error // a listener that failed after start-up
}

// New opens and parses the config file (leniently for streams, R-D4), binds
// every listener (so Addrs is final when it returns), and loads the streams
// into a Manager whose Env carries the bound addresses. The streams the
// file holds start; Run stops them, so a Server that New returned must be
// Run.
func New(path string, opt Options) (*Server, error) {
	auth.WarmDummy()
	file, text, err := config.Open(path)
	if err != nil {
		return nil, err
	}
	// Listens is the rule that a template with prefixes holds no listen
	// input (R-TP5).
	parseOpt := config.Options{RequiredIterations: opt.RequiredIterations, Listens: ingest.Listens, ListenApp: ingest.ListenApp}
	parsed, skipped, err := config.ParseLenient(text, parseOpt)
	if err != nil {
		return nil, err
	}
	// Abs cleans and never follows a link: the check is lexical (R-V18).
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, errors.New("server: new: the working directory cannot be read to resolve the config file's path")
	}
	if errs := config.CheckPaths(parsed.Doc, abs); errs != nil {
		return nil, config.Errors(errs)
	}
	sec := parsed.Doc.Server.Resolved()
	if err := sec.CheckFiles(); err != nil {
		return nil, err
	}
	out := opt.LogOut
	if out == nil {
		out = os.Stderr
	}
	log, err := logging.New(out, sec.Log.Level, sec.Log.Format)
	if err != nil {
		return nil, fmt.Errorf("server: new: %w", err)
	}
	transcoder := sec.Transcoder.Binary
	if transcoder == "" {
		transcoder = defaultTranscoder()
	}
	// Without a transcoder no font is probed: there is no child to hurt.
	var assetOpt asset.Options
	if transcoder != "" {
		assetOpt.ProbeFont = fontProber(transcoder, opt.TranscoderEnv, fontProbeLimit)
	}
	assets, err := asset.Open(sec.AssetsDir, assetOpt)
	if err != nil {
		return nil, fmt.Errorf("server: new: %w", err)
	}
	s := &Server{
		log:         log,
		parseOpt:    parseOpt,
		started:     sec,
		path:        abs,
		configNames: pathForms(path, abs),
		fileRoot:    parsed.Doc.Webhooks.FileRoot,
		file:        file,
		assets:      assets,
		assetsOn:    sec.AssetsDir != "",
		applied:     text,
		loadedAt:    time.Now(),
		restart:     []string{},
		stopRTMP:    func() {},
		stopRTSP:    func() {},
		stopSRT:     func() {},
		failed:      make(chan error, 4),
		certPoll:    opt.CertPoll,
		feed:        eventfeed.New(),
		consoleSite: opt.ConsoleSite,
		docsSite:    opt.DocsSite,
	}
	if s.certPoll <= 0 {
		s.certPoll = certPoll
	}
	// The bus, the webhook service and the feed are made here, and none
	// starts a goroutine: a New that fails below leaves none. The workers
	// start once nothing can fail any more. The bus hands each event to the
	// webhooks, then to the feed (exactly one feed per bus); neither waits.
	s.hooks = webhook.New(webhook.Options{Logger: log, Version: opt.Version, RootCAs: opt.RootCAs, Protected: s.protectedFiles()})
	host, _ := os.Hostname() // "" leaves the field out
	s.bus = events.New(events.Options{Handler: s.handleEvent, Server: host})
	// The sessions service, before s.listen builds the output servers that
	// take it; its lookup reads the manager through the pointer.
	s.sessions = sessions.New(sessions.Options{
		Lookup: s.playInfo, TimeshiftLookup: s.timeshiftInfo, Events: s.bus, Now: opt.sessionsNow,
		Country: s.country,
	})
	s.sessions.Configure(sessionSettings(parsed.Doc.Sessions))
	// The policies the lenient start kept (a skipped one is left out), in
	// force before any apply.
	s.setPolicies(parsed.Doc.Policies)
	s.runSessions = s.sessions.Run
	// The publish slots and the auto-publish service, before s.listen
	// builds the protocol servers that hand them their publishers. The
	// service reads the manager through the pointer (managerStreams): a
	// publisher that arrives before New stored it is refused as unknown.
	// Exactly one service per registry: New sets the registry's OnExpire,
	// which a second service would replace.
	s.pubs = publish.NewRegistry(opt.publishNow)
	s.auto = autopublish.New(autopublish.Options{
		Streams:  managerStreams{s},
		Sessions: s.sessions,
		Registry: s.pubs,
		Apps:     appsOf(sec),
		OnStart:  func(string) { s.configureDVR() },
		Now:      opt.publishNow,
		Logger:   log,
	})
	if opt.ReapHook != nil {
		opt.ReapHook(s.auto.Reap)
	}
	s.rewriteFailedFn = s.rewriteFailed
	s.users.Store(parsed.Users)
	s.apiCtx, s.apiCancel = context.WithCancel(context.Background())
	if sec.TLS.CertFile != "" {
		if s.store, err = certs.Load(sec.TLS.CertFile, sec.TLS.KeyFile); err != nil {
			return nil, fmt.Errorf("server: tls: %w", err)
		}
		warnKeyMode(log, sec.TLS.KeyFile)
		if sec.HTTP.TLSListen == "" && sec.API.TLSListen == "" && sec.RTMP.TLSListen == "" && sec.RTSP.TLSListen == "" {
			log.Warn("server: tls: a certificate is set and no tls_listen is: nothing is served over TLS; set server.http.tls_listen, server.api.tls_listen, server.rtmp.tls_listen or server.rtsp.tls_listen")
		}
	}
	// The recordings' library, before any listener: its Open does I/O and
	// starts no goroutine, so a failure here leaves nothing to undo.
	// CheckPaths has already refused a dvr.dir inside another path.
	s.startedDVR = parsed.Doc.DVR
	if s.dvr, err = s.openDVR(parsed.Doc.DVR.Dir, opt); err != nil {
		return nil, err
	}
	// The transcoder is asked for its encoders before the ports open, so
	// that no client waits on a server that is still asking.
	var encoders []string
	if transcoder != "" {
		if encoders = probeEncoders(context.Background(), transcoder, opt.TranscoderEnv); encoders == nil {
			log.Warn("server: the transcoder did not list its encoders: no rendition is checked against them", "setting", transcode.BinaryKey)
		}
	}
	reserved, err := s.listen(sec)
	if err != nil {
		s.closeListeners()
		return nil, err
	}

	env := stream.Env{
		Transcoder:    transcoder,
		Encoders:      encoders,
		AssetsDir:     sec.AssetsDir,
		Reserved:      reserved,
		Logger:        log,
		Open:          opt.Open,
		TranscoderEnv: opt.TranscoderEnv,
		RootCAs:       opt.RootCAs,
		VOD:           parsed.Mounts,
		Events:        s.bus,
		DVR:           s.dvr,
		Publish:       s.pubs,
		OnRuntimeEnd:  s.runtimeEnded,
	}
	// The play app is both RTMP listeners': with only the RTMPS one on, an
	// rtmps listen input must still stay out of it.
	if s.addrs.RTMP != "" || s.addrs.RTMPS != "" {
		env.RTMPApp = sec.RTMP.App
	}
	env.RTMPPlay, env.RTMPSPlay = s.addrs.RTMP, s.addrs.RTMPS
	env.RTSPPlay, env.RTSPSPlay = s.addrs.RTSP, s.addrs.RTSPS
	env.SRTPlay = s.addrs.SRT
	m := stream.NewManager(env)
	s.vod = vod.NewLibrary(m.VOD)

	reg := &metrics.Registry{}
	a, err := api.New(api.Options{
		Backend:  s,
		VOD:      s,
		Webhooks: s,
		Sessions: s.sessions,
		DVR:      s,
		Users:    s.users.Load,
		Limiter:  auth.NewLimiter(nil),
		Metrics:  reg.Handler(),
		Version:  opt.Version,
		Logger:   log,
		Feed:     feedAdapter{s.feed},
		// A changed block takes effect at a restart, as every server key
		// does (R-CN5): it is restart_required.
		CORS: corsOptions(sec.API.CORS),
	})
	if err != nil {
		s.closeListeners()
		return nil, fmt.Errorf("server: new: %w", err)
	}
	reg.Register(metrics.Process(time.Now()))
	reg.Register(func(w *metrics.Writer) {
		w.Gauge("openstreamer_build_info", "The version of the server and of Go; always 1.", 1,
			metrics.L("version", opt.Version), metrics.L("goversion", runtime.Version()))
	})
	reg.Register(m.Collect)
	reg.Register(a.Collect)
	reg.Register(s.collect)
	reg.Register(s.bus.Collect)
	reg.Register(s.hooks.Collect)
	reg.Register(s.feed.Collect)
	header := opt.HeaderTimeout
	if header <= 0 {
		header = headerTimeout
	}
	s.apiSrv = &http.Server{
		Handler:           s.apiHandler(a),
		ReadHeaderTimeout: header,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return s.apiCtx },
		ErrorLog:          s.httpErrorLog("api", &s.apiFailures),
	}
	// No ReadTimeout or WriteTimeout: either would cut the long-lived
	// HTTP-TS responses, and each handler sets its own write deadline.
	s.mediaSrv = &http.Server{
		Handler:           s.mediaHandler(),
		ReadHeaderTimeout: header,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          s.httpErrorLog("https", &s.httpsFailures),
	}
	// Each server serves both of its listeners. The TLS ones speak HTTP/1.1
	// only (R-S4): the empty map is how net/http is told to offer no h2.
	if s.store != nil {
		for _, srv := range []*http.Server{s.apiSrv, s.mediaSrv} {
			srv.TLSConfig = s.store.ServerConfig()
			srv.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
		}
	}

	// Nothing fails from here on: Load starts the streams, which only Run
	// stops.
	for _, e := range skipped {
		s.loadErrs = append(s.loadErrs, logging.Scrub(e.Error()))
	}
	s.skipped = len(skipped) > 0
	// A GeoIP DB that cannot be read is one load error, which names the
	// key and never the path: the server runs without one, and every
	// policy with a country rule refuses until an apply reads it (F).
	if db, err := s.geoFor(parsed.Doc.Sessions.GeoIPDB); err != nil {
		s.loadErrs = append(s.loadErrs, err.Error())
	} else {
		s.setGeo(parsed.Doc.Sessions.GeoIPDB, db)
	}
	// The policies are in force before any stream starts, judged with the
	// DB just read: without one, every policy with a country rule refuses
	// with geoip_unavailable (fail closed) until an apply reads it.
	s.policySet = policy.Compile(parsed.Doc.Policies, lookupOf(s.geo.Load()), 1)
	s.policyGen = 1
	s.sessions.SetPolicies(s.policySet)
	// The workers start here, and server.started is queued before any
	// stream's supervisor can publish stream.started.
	s.hooks.Apply(webhookConfig(parsed.Doc.Webhooks, s.fileRoot))
	events.ServerStarted.Publish(s.bus, "", events.ServerInfo{Version: opt.Version})
	// LoadSet fails only on a manager that is closed or not empty, which
	// this new one is not.
	left, _ := m.LoadSet(stream.Set{Streams: parsed.Doc.Streams, VOD: parsed.Mounts, Templates: parsed.Doc.Templates})
	s.loadErrs = append(s.loadErrs, stoppedTexts(left)...)
	for _, e := range s.loadErrs {
		log.Error("server: config: " + e)
	}
	s.warnMounts(vod.Mounts{}, parsed.Mounts)
	warnAPI(log, s.addrs.API)
	s.manager.Store(m)
	// The recordings take the limits and the audio language of every
	// resolved stream in force, inheriting ones included (R-TP17), once
	// the manager holds them. Configure does no I/O: the streams the
	// lenient parse skipped are not named, and their archives keep their
	// own limits (R-DV6). A recording LoadSet began has taken its limits
	// from its stream already (dvr.Library.Begin); its playlists' language
	// comes from here.
	s.configureDVR()
	s.auto.Configure(m.Templates())
	s.publish()
	return s, nil
}

// loopback reports whether the bound address addr is on a loopback
// interface.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// warnAPI logs once, at the start, that the plain API listener is beyond
// loopback: Basic credentials, the config and the stream keys in it cross
// the network in clear there. The API for the network is
// server.api.tls_listen (R-S5).
func warnAPI(log *slog.Logger, addr string) {
	if loopback(addr) {
		return
	}
	log.Warn("server: api.listen is not a loopback address: that listener has no TLS, so passwords and stream keys travel in clear; keep it on loopback and serve the network from server.api.tls_listen",
		"listen", addr)
}

// stoppedTexts returns the reasons of the streams that cannot run, scrubbed.
func stoppedTexts(left []stream.Stopped) []string {
	out := make([]string, len(left))
	for i, st := range left {
		out[i] = logging.Scrub(st.Err.Error())
	}
	return out
}

// defaultTranscoder returns the ostranscoder next to this executable, or ""
// when there is none.
func defaultTranscoder() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return transcoderBeside(exe)
}

// transcoderBeside returns the ostranscoder in the directory of exe, or ""
// when there is none.
func transcoderBeside(exe string) string {
	name := transcoderName
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(filepath.Dir(exe), name)
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return p
}

// lookup returns the hub lookup of one output for its server.
func (s *Server) lookup(out stream.Output) func(string) (*hub.Hub, bool) {
	return func(name string) (*hub.Hub, bool) {
		m := s.manager.Load()
		if m == nil {
			return nil, false
		}
		return m.Hub(out, name)
	}
}

// secureSRT asks the manager in force for the hub of a served name and the
// passphrase its SRT callers must present, from one reading of the stream's
// state. It answers ok == false while there is no manager.
func (s *Server) secureSRT(name string) (*hub.Hub, string, bool) {
	m := s.manager.Load()
	if m == nil {
		return nil, "", false
	}
	return m.SRT(name)
}

// listen binds every listener of sec, fills s.addrs and returns the claims
// of what was bound. On an error the caller closes what was bound so far.
func (s *Server) listen(sec config.Server) ([]stream.Claim, error) {
	var (
		lc       net.ListenConfig
		ctx      = context.Background()
		reserved []stream.Claim
		err      error
	)
	reserve := func(addr string, c stream.Claim) error {
		host, port, err := hostPort(addr)
		if err != nil {
			return fmt.Errorf("server: listen: %w", err)
		}
		c.Host, c.Port, c.Owner = host, port, "server"
		reserved = append(reserved, c)
		return nil
	}

	if s.mediaLn, err = lc.Listen(ctx, "tcp", sec.HTTP.Listen); err != nil {
		return nil, fmt.Errorf("server: http.listen %s: %w", sec.HTTP.Listen, err)
	}
	s.addrs.HTTP = s.mediaLn.Addr().String()
	if err := reserve(s.addrs.HTTP, stream.Claim{}); err != nil {
		return nil, err
	}
	if sec.HTTP.TLSListen != "" {
		ln, err := lc.Listen(ctx, "tcp", sec.HTTP.TLSListen)
		if err != nil {
			return nil, fmt.Errorf("server: http.tls_listen %s: %w", sec.HTTP.TLSListen, err)
		}
		s.mediaTLS = newTrackListener(ln)
		s.addrs.HTTPS = ln.Addr().String()
		if err := reserve(s.addrs.HTTPS, stream.Claim{}); err != nil {
			return nil, err
		}
	}

	if s.apiLn, err = lc.Listen(ctx, "tcp", sec.API.Listen); err != nil {
		return nil, fmt.Errorf("server: api.listen %s: %w", sec.API.Listen, err)
	}
	s.addrs.API = s.apiLn.Addr().String()
	if err := reserve(s.addrs.API, stream.Claim{}); err != nil {
		return nil, err
	}
	if sec.API.TLSListen != "" {
		ln, err := lc.Listen(ctx, "tcp", sec.API.TLSListen)
		if err != nil {
			return nil, fmt.Errorf("server: api.tls_listen %s: %w", sec.API.TLSListen, err)
		}
		s.apiTLS = newTrackListener(ln)
		s.addrs.APITLS = ln.Addr().String()
		if err := reserve(s.addrs.APITLS, stream.Claim{}); err != nil {
			return nil, err
		}
	}

	// One play server for both RTMP listeners, made when either is on.
	if sec.RTMP.Listen != "" || sec.RTMP.TLSListen != "" {
		s.rtmp = rtmpplay.New(s.lookup(stream.OutRTMP), rtmpplay.Options{Sessions: s.sessions})
	}
	if sec.RTMP.Listen != "" {
		addr, stop, err := s.registerRTMP(sec.RTMP.Listen, sec.RTMP.App, nil)
		if err != nil {
			s.rtmp = nil
			return nil, fmt.Errorf("server: rtmp.listen %s: %w", sec.RTMP.Listen, err)
		}
		s.addrs.RTMP, s.stopRTMP = addr, stop
		// An RTMP claim without a path: the listen inputs on this address
		// share the listener.
		if err := reserve(addr, stream.Claim{RTMP: true}); err != nil {
			return nil, err
		}
	}
	if sec.RTMP.TLSListen != "" {
		// The hook runs inside the listener's wait group: it only logs.
		addr, stop, err := s.registerRTMP(sec.RTMP.TLSListen, sec.RTMP.App, &rtmpsrv.TLSOptions{
			Config:  s.store.ServerConfig(),
			OnError: func(remote net.Addr, err error) { s.tlsFailed("rtmps", remote.String(), err.Error()) },
		})
		if err != nil {
			if s.addrs.RTMP == "" {
				s.rtmp = nil
			}
			return nil, fmt.Errorf("server: rtmp.tls_listen %s: %w", sec.RTMP.TLSListen, err)
		}
		plain := s.stopRTMP
		s.addrs.RTMPS, s.stopRTMP = addr, func() { plain(); stop() }
		// The rtmps listen inputs on this address share the listener.
		if err := reserve(addr, stream.Claim{RTMP: true, TLS: true}); err != nil {
			return nil, err
		}
	}

	// One play server for both RTSP listeners, made when either is on.
	if sec.RTSP.Listen != "" || sec.RTSP.TLSListen != "" {
		var ln, tlsLn net.Listener
		if sec.RTSP.Listen != "" {
			if ln, err = lc.Listen(ctx, "tcp", sec.RTSP.Listen); err != nil {
				return nil, fmt.Errorf("server: rtsp.listen %s: %w", sec.RTSP.Listen, err)
			}
		}
		if sec.RTSP.TLSListen != "" {
			if tlsLn, err = lc.Listen(ctx, "tcp", sec.RTSP.TLSListen); err != nil {
				if ln != nil {
					_ = ln.Close()
				}
				return nil, fmt.Errorf("server: rtsp.tls_listen %s: %w", sec.RTSP.TLSListen, err)
			}
		}
		if err := s.startRTSPBoth(ln, tlsLn, sec); err != nil {
			if ln == nil {
				return nil, fmt.Errorf("server: rtsp.tls_listen %s: %w", sec.RTSP.TLSListen, err)
			}
			return nil, fmt.Errorf("server: rtsp.listen %s: %w", sec.RTSP.Listen, err)
		}
		if ln != nil {
			s.addrs.RTSP = ln.Addr().String()
			if err := reserve(s.addrs.RTSP, stream.Claim{}); err != nil {
				return nil, err
			}
		}
		if tlsLn != nil {
			s.addrs.RTSPS = tlsLn.Addr().String()
			if err := reserve(s.addrs.RTSPS, stream.Claim{}); err != nil {
				return nil, err
			}
		}
	}

	if sec.SRT.Listen != "" {
		if err := s.startSRT(sec); err != nil {
			return nil, fmt.Errorf("server: srt.listen %s: %w", sec.SRT.Listen, err)
		}
		s.addrs.SRT = s.srt.Addr().String()
		if err := reserve(s.addrs.SRT, stream.Claim{UDP: true}); err != nil {
			return nil, err
		}
	}
	return reserved, nil
}

// hostPort splits a bound address into the host as a claim has it (a
// wildcard is "", an IP address canonical) and the port.
func hostPort(addr string) (string, int, error) {
	key, err := rtmpsrv.AddrKey(addr)
	if err != nil {
		return "", 0, err
	}
	host, p, err := net.SplitHostPort(key)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.Atoi(p)
	return host, port, err
}

// resolveRTMP returns addr unchanged when its port is not 0. For port 0 it
// binds a TCP listener on the host, reads the port and closes it (R-D13):
// the RTMP registry keys its listeners by the requested address and takes
// no port 0.
func resolveRTMP(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("server: resolve: %w", err)
	}
	if n, err := strconv.Atoi(port); err != nil || n != 0 {
		return addr, nil //nolint:nilerr // not port 0: the registry judges the address
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return "", fmt.Errorf("server: resolve: %w", err)
	}
	bound := ln.Addr().(*net.TCPAddr).Port //nolint:errcheck,forcetypeassert // a TCP listener's address
	if err := ln.Close(); err != nil {
		return "", fmt.Errorf("server: resolve: %w", err)
	}
	return net.JoinHostPort(host, strconv.Itoa(bound)), nil
}

// registerRTMP registers the play server and, after it, the auto-publish
// resolver (R-TP11) on one RTMP listener of the process's registry, both at
// the concrete address registerPlay bound. The returned stop unregisters
// both: the registry is process-wide (rtmpsrv.Default), so a resolver left
// behind would keep the listener open, and route its publishers to this
// server's slots, after the server stopped. On an error nothing stays
// registered.
//
// The resolver is registered once per listener, here, and never again:
// no apply re-registers it. Its unregister waits for every Resolve in
// flight, and a Resolve may wait for Manager.edit in StartRuntime, so the
// stop must never run under that lock nor under s.cfg (an apply holds
// edit within it): it runs only from Run's stop, after the API is shut
// down, and from closeListeners in a New that failed, neither of which
// holds either lock.
func (s *Server) registerRTMP(listen, app string, tlsOpt *rtmpsrv.TLSOptions) (addr string, stop func(), err error) {
	addr, play, err := registerPlay(listen, app, s.rtmp, tlsOpt)
	if err != nil {
		return "", nil, err
	}
	unresolve, err := rtmpsrv.Default.RegisterResolver(addr, s.auto.RTMP())
	if err != nil {
		play()
		return "", nil, err
	}
	return addr, func() { unresolve(); play() }, nil
}

// registerPlay registers the play handler on the process's RTMP registry,
// which the listen inputs share, and returns the concrete address: on an
// RTMPS listener when tlsOpt is set, on a plain one otherwise. When the
// configured port is 0 the pair resolve-and-register is tried up to
// rtmpTries times, on any error: another process may take the port in
// between, and another server of this process may be given the same one,
// which the registry refuses as already registered.
func registerPlay(listen, app string, h rtmpsrv.PlayHandler, tlsOpt *rtmpsrv.TLSOptions) (addr string, stop func(), err error) {
	tries := 1
	if _, port, e := net.SplitHostPort(listen); e == nil && port == "0" {
		tries = rtmpTries
	}
	for range tries {
		if addr, err = resolveRTMP(listen); err != nil {
			continue
		}
		if tlsOpt != nil {
			stop, err = rtmpsrv.Default.RegisterPlayTLS(addr, app, h, rtmp.Config{}, rtmpsrv.Policy{}, *tlsOpt)
		} else {
			stop, err = rtmpsrv.Default.RegisterPlay(addr, app, h, rtmp.Config{}, rtmpsrv.Policy{})
		}
		if err == nil {
			return addr, stop, nil
		}
	}
	return "", nil, err
}

// startRTSP serves RTSP players on the plain listener ln alone.
func (s *Server) startRTSP(ln net.Listener, sec config.Server) error {
	return s.startRTSPBoth(ln, nil, sec)
}

// startRTSPBoth serves RTSP players on ln and RTSPS players on tlsLn with
// one play server; either may be nil, and it owns both from here on. With
// server.rtsp.srtp every RTSPS session carries SRTP; the plain listener's
// never do. server.rtsp.udp binds one UDP pair for the plain listener's
// sessions and, with srtp, for the RTSPS ones; without srtp RTSPS sessions
// are interleaved whatever it says. It returns once the pair, if any, is
// bound.
func (s *Server) startRTSPBoth(ln, tlsLn net.Listener, sec config.Server) error {
	// The auto-publish service decides every ANNOUNCE and records every
	// admitted publisher (R-TP13).
	opt := rtspplay.Options{App: sec.RTSP.App, Sessions: s.sessions, Announce: s.auto.Announce, Record: s.auto.Recorder(), Logger: s.log}
	if tlsLn != nil {
		// The hook runs in the connection's goroutine: it only logs.
		opt.Server.TLSError = func(remote net.Addr, err error) { s.tlsFailed("rtsps", remote.String(), err.Error()) }
		opt.Server.SRTP = sec.RTSP.SRTP
	}
	opt.Server.UDPHost = rtspUDPHost(sec, ln != nil, tlsLn != nil)
	srv := rtspplay.New(s.lookup(stream.OutRTSP), opt)
	// The loops in the order they start: the first binds the UDP pair.
	type loop struct {
		name  string
		ln    net.Listener
		serve func() error
	}
	var loops []loop
	if ln != nil {
		loops = append(loops, loop{"rtsp", ln, func() error { return srv.Serve(ln) }})
	}
	if tlsLn != nil {
		cfg := s.store.ServerConfig()
		loops = append(loops, loop{"rtsps", tlsLn, func() error { return srv.ServeTLS(tlsLn, cfg) }})
	}
	var wg sync.WaitGroup
	for i, l := range loops {
		served := make(chan error, 1)
		go func() { served <- l.serve() }()
		if i == 0 && opt.Server.UDPHost != "" {
			// Serve binds the pair before it accepts; wait for it so that a
			// bind failure is a start-up error.
			if ended, err := waitUDP(srv.UDPPorts, served, rtspUDPWait); err != nil {
				// Serve has returned, or returns for this Close. A Serve that
				// failed to bind the pair has not taken its listener: every
				// listener is closed here.
				_ = srv.Close()
				for _, l := range loops {
					_ = l.ln.Close()
				}
				if !ended {
					<-served
				}
				return err
			}
		}
		wg.Go(func() {
			if err := serveErr(<-served); err != nil {
				s.fail(fmt.Errorf("server: %s: %w", l.name, err))
			}
		})
	}
	if opt.Server.SRTP {
		s.log.Info("server: rtsp: srtp is on: RTSPS sessions carry SRTP with SDES keys; a player that speaks only MIKEY cannot play them")
	}
	s.rtsp = srv
	s.stopRTSP = func() {
		_ = srv.Close()
		wg.Wait()
		// A Serve that had not taken its listener when Close ran returns
		// without closing it: Close closes only the listeners Serve has
		// registered. That is a start-up that fails right after this
		// function returns (a later listener's bind).
		if ln != nil {
			_ = ln.Close()
		}
		if tlsLn != nil {
			_ = tlsLn.Close()
		}
	}
	return nil
}

// rtspUDPHost is where the RTSP server binds its UDP pair, or "" for no
// pair (R-P6): with server.rtsp.udp, on the plain listener's host when it
// is on, else on the TLS listener's when srtp is on; an empty host is
// 0.0.0.0, every interface. Config validation makes the two hosts equal
// when udp, srtp and both listeners are set.
func rtspUDPHost(sec config.Server, plain, secure bool) string {
	var listen string
	switch {
	case !sec.RTSP.UDP:
		return ""
	case plain:
		listen = sec.RTSP.Listen
	case secure && sec.RTSP.SRTP:
		listen = sec.RTSP.TLSListen
	default:
		return ""
	}
	host, _, _ := net.SplitHostPort(listen)
	if host == "" {
		host = "0.0.0.0" // every interface
	}
	return host
}

// waitUDP waits until ports reports the RTSP server's UDP pair bound. It
// fails when Serve returns first (ended is true; also when it returned nil,
// which is a server that stopped without a reason), and when the pair is
// not bound within wait.
func waitUDP(ports func() [2]int, served <-chan error, wait time.Duration) (ended bool, err error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for ports()[0] == 0 {
		select {
		case err := <-served:
			if err == nil {
				err = errors.New("the server stopped before it bound its UDP ports")
			}
			return true, err
		case <-deadline.C:
			return false, fmt.Errorf("the UDP ports were not bound within %s", wait)
		case <-tick.C:
		}
	}
	return false, nil
}

// serveErr is the error of an RTSP Serve that returned after start-up: nil
// for the return Close makes, an error for any other, also a nil one.
func serveErr(err error) error {
	switch {
	case errors.Is(err, rtsp.ErrServerClosed):
		return nil
	case err == nil:
		return errors.New("the server stopped serving")
	}
	return err
}

// startSRT serves SRT receivers on sec's address. It returns once the
// listener is bound.
func (s *Server) startSRT(sec config.Server) error {
	srv := srtout.New(nil, srtout.Options{
		App:      sec.SRT.App,
		Latency:  time.Duration(sec.SRT.LatencyMS) * time.Millisecond,
		Secure:   s.secureSRT,
		Sessions: s.sessions,
		Logger:   s.log,
		Publish:  s.auto.SRT(), // m=publish and publish: stream IDs (R-TP12)
	})
	if err := srv.Listen(sec.SRT.Listen); err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := srv.Serve(); err != nil && !errors.Is(err, srtout.ErrServerClosed) {
			s.fail(fmt.Errorf("server: srt: %w", err))
		}
	})
	s.srt = srv
	s.stopSRT = func() {
		_ = srv.Close()
		wg.Wait()
	}
	return nil
}

// fail reports a listener that failed after start-up; Run ends with the
// first one.
func (s *Server) fail(err error) {
	select {
	case s.failed <- err:
	default:
	}
}

// closeListeners closes what New bound, when it fails before any stream is
// loaded.
func (s *Server) closeListeners() {
	s.apiCancel()
	s.stopRTMP()
	s.stopRTSP()
	s.stopSRT()
	// A publisher a protocol server handed over before it stopped.
	s.pubs.Close()
	if s.apiLn != nil {
		_ = s.apiLn.Close()
	}
	if s.apiTLS != nil {
		_ = s.apiTLS.Close()
	}
	if s.mediaLn != nil {
		_ = s.mediaLn.Close()
	}
	if s.mediaTLS != nil {
		_ = s.mediaTLS.Close()
	}
}

// Addrs returns the listeners' addresses as bound.
func (s *Server) Addrs() Addrs { return s.addrs }

// Manager returns the manager of the streams.
func (s *Server) Manager() *stream.Manager { return s.manager.Load() }

// Run serves until ctx ends, then stops in order and returns nil, or the
// first listener error. It must be called once.
func (s *Server) Run(ctx context.Context) error {
	// The manager outlives ctx: it stops after the API did.
	mctx, stopManager := context.WithCancel(context.WithoutCancel(ctx))
	defer stopManager()
	var mwg, hwg, bwg, wwg sync.WaitGroup
	mwg.Go(func() { s.Manager().Run(mctx) })
	// The bus and the webhook service outlive ctx too: each stops after
	// what publishes into it did (R-W16).
	bctx, stopBus := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBus()
	hctx, stopHooks := context.WithCancel(context.WithoutCancel(ctx))
	defer stopHooks()
	bwg.Go(func() { s.bus.Run(bctx) })
	wwg.Go(func() { s.hooks.Run(hctx) })
	// The sessions service outlives ctx as well: it stops after the
	// streams, before the bus (R-SE18). Its goroutine is not waited for
	// past sessionsStopWait; its context is its cancel path.
	sctx, stopSessions := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSessions()
	// The recordings' sweeps and ticks outlive ctx too: they stop once the
	// streams did, before the library closes.
	dctx, stopDVR := context.WithCancel(context.WithoutCancel(ctx))
	defer stopDVR()
	var dwg sync.WaitGroup
	if s.dvr != nil {
		dwg.Go(func() { s.dvr.Run(dctx) })
	}
	// The auto-publish reaper outlives ctx too: it ends, and the publish
	// slots close, before the streams stop.
	actx, stopAuto := context.WithCancel(context.WithoutCancel(ctx))
	defer stopAuto()
	var awg sync.WaitGroup
	awg.Go(func() { s.auto.Run(actx) })
	sessionsDone := make(chan struct{})
	go func() {
		defer close(sessionsDone)
		s.runSessions(sctx)
	}()
	// The certificate's files are watched until the stop begins, which a
	// listener's failure starts too.
	wctx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	if s.store != nil {
		s.certLoaded()
		hwg.Go(func() { s.store.Watch(wctx, s.certPoll, s.certReport) })
	}
	serve := func(name string, srv *http.Server, ln net.Listener) {
		hwg.Go(func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.fail(fmt.Errorf("server: %s: %w", name, err))
			}
		})
	}
	// The certificate is the TLSConfig's, so ServeTLS is given no files.
	serveTLS := func(name string, srv *http.Server, ln *trackListener) {
		if ln == nil {
			return
		}
		hwg.Go(func() {
			if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.fail(fmt.Errorf("server: %s: %w", name, err))
			}
		})
	}
	serve("api", s.apiSrv, s.apiLn)
	serveTLS("api-tls", s.apiSrv, s.apiTLS)
	serve("http", s.mediaSrv, s.mediaLn)
	serveTLS("https", s.mediaSrv, s.mediaTLS)

	var err error
	select {
	case <-ctx.Done():
	case err = <-s.failed:
	}

	// server.stopping is said first (R-W16), once no runtime stream can be
	// made any more (announceStop). No new edit comes in; then the
	// auto-publish reaper ends and the publish slots close, which closes
	// every parked and current publisher and refuses every later one, so
	// that no publisher is parked into a stopping stream; then the streams
	// stop, which closes every hub and so ends every player and
	// publishes every stream.stopped; then the sessions service ends every
	// session still open with the reason shutdown, waited for at most
	// sessionsStopWait (R-SE18, step 2a); then the bus hands what it holds
	// to the webhook service, whose targets get its ShutdownWait to send
	// it; then the output servers, which wait for their sessions; the
	// media server last. Each stop covers both of its server's listeners.
	// A TLS handshake that fails from here on is the stop's doing.
	s.announceStop()
	stopWatch()
	// The feed closes first: every open /api/v1/events response ends at
	// once, so the API's shutdown does not wait out shutdownWait for them.
	s.feed.Close()
	shutdown(ctx, s.apiSrv, s.apiTLS)
	s.apiCancel() // a request still waiting for a rebuild
	stopAuto()
	awg.Wait()
	s.pubs.Close()
	// Every recording is told first, so the streams' stops close their
	// feeds with server_stopped; once they stopped, the library's writers
	// flush and close (R-DV22). The media server, which stops last, still
	// answers /dvr/ from what the library knew.
	if s.dvr != nil {
		s.dvr.Stopping()
	}
	stopManager()
	mwg.Wait()
	stopDVR()
	dwg.Wait()
	if s.dvr != nil {
		if err := s.dvr.Close(); err != nil { //nolint:contextcheck // ctx has ended: the library bounds its own close (5 s)
			s.log.Warn("server: dvr: the recordings did not all stop in time", "error", err.Error())
		}
	}
	stopSessions()
	wait := time.NewTimer(sessionsStopWait)
	select {
	case <-sessionsDone:
	case <-wait.C:
		s.log.Warn("server: sessions: the service did not stop in time; the stop goes on without it", "wait", sessionsStopWait)
	}
	wait.Stop()
	// The bus's Run returns once it handed its queue on, and the service
	// has not begun its stop then, so all of it is queued to the targets.
	stopBus()
	bwg.Wait()
	stopHooks()
	wwg.Wait()
	s.stopRTMP()
	s.stopRTSP()
	s.stopSRT()
	shutdown(ctx, s.mediaSrv, s.mediaTLS)
	hwg.Wait()
	return err
}

// announceStop begins the stop: no runtime stream is made from here on
// (Manager.CloseRuntime, which waits for one being made), then
// server.stopping is said, and a TLS handshake that fails is the stop's
// doing. A publish that comes now is refused (counted failed) rather than
// making a stream whose stream.created would follow server.stopping.
func (s *Server) announceStop() {
	if m := s.Manager(); m != nil {
		m.CloseRuntime()
	}
	events.ServerStopping.Publish(s.bus, "", events.None{})
	s.stopping.Store(true)
}

// shutdown lets srv finish its requests for shutdownWait, then closes it.
// ctx has ended already; only its values are kept.
//
// tlsLn is srv's HTTPS listener, nil when off. net/http closes a TLS
// connection with a close_notify, which a peer that reads nothing holds up
// for seconds, in Close and in Shutdown's own close of an idle connection
// alike, and so does a connection that closes itself. So the raw connections
// still open are closed here, when Shutdown returns and at shutdownWait
// whatever Shutdown is doing then, and the stop takes shutdownWait at most
// (R-S8).
func shutdown(ctx context.Context, srv *http.Server, tlsLn *trackListener) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWait)
	defer cancel()
	if tlsLn != nil {
		// For a Shutdown that is itself held up by a close_notify.
		defer time.AfterFunc(shutdownWait, tlsLn.closeConns).Stop()
	}
	err := srv.Shutdown(ctx)
	// Whatever Shutdown returned: a connection that was closing itself as
	// Shutdown began is no longer Shutdown's to wait for, so nil does not
	// mean that every raw connection is closed.
	if tlsLn != nil {
		tlsLn.closeConns()
	}
	if err != nil {
		_ = srv.Close()
	}
}
