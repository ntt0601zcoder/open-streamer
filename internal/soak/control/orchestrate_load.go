package control

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/player"
)

const (
	orchTokenLife  = 2 * time.Hour    // of a play token, but for a row of soak.HeldRows
	orchMoment     = 5 * time.Second  // a play that only asks whether media comes
	orchProbeLimit = 45 * time.Second // a probe that lasts longer reads nothing
	orchMeasure    = 30 * time.Second // the decode of what was fetched beside a probe

	orchFillStream  = "s-vod" // the stream that player-limit fills
	orchConfigFile  = "openstreamer.yaml"
	orchVODDir      = "vod"
	orchTokenPrefix = "soak-play-" // the ID of a player's minted token, with its row
)

// ---- the load ----

// load makes the VOD files and starts the sources, or adopts those that run.
func (o *orchRun) load(ctx context.Context) {
	specs := load.Sources(o.plan, o.secrets)
	if o.d.Docker != "" {
		specs = append([]load.Spec{load.MediaMTX(o.plan, o.dir)}, specs...)
		if !o.until(ctx, "look for the containers of the soak", func() error {
			_, err := load.Reconcile(ctx, o.d.Docker, specs)
			return err
		}) {
			return
		}
	}
	if !o.until(ctx, "make the VOD files", func() error { return o.vodFiles(ctx) }) {
		return
	}
	o.supervisor = load.Supervise(ctx, o.d.Runner, specs, o.record)
	close(o.loaded)
	o.supervisor.Wait()
}

// vodFiles makes loop.mp4 and short.mp4 when one is missing. They are made
// beside their directory and moved into it whole, so what a crash cut short
// is never taken for a file.
func (o *orchRun) vodFiles(ctx context.Context) error {
	dir, made := filepath.Join(o.dir, orchVODDir), filepath.Join(o.dir, orchVODDir+".tmp")
	names := []string{"loop.mp4", "short.mp4"}
	if !slices.ContainsFunc(names, func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err != nil
	}) {
		return nil
	}
	if err := errors.Join(os.RemoveAll(made), os.MkdirAll(made, 0o700), os.MkdirAll(dir, 0o700)); err != nil {
		return errors.New("a directory cannot be made")
	}
	p, err := o.d.Runner.Start(ctx, load.VODFile(o.plan, made))
	if err != nil {
		return err
	}
	if err := p.Wait(); err != nil {
		return err
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(made, name), filepath.Join(dir, name)); err != nil {
			return orchPathless(err)
		}
	}
	return orchPathless(os.RemoveAll(made))
}

// shortKbps is the bitrate of short.mp4.
func (o *orchRun) shortKbps() int {
	info, err := os.Stat(filepath.Join(o.dir, orchVODDir, "short.mp4"))
	if err != nil {
		return 0
	}
	return int(info.Size() * 8 / 1000 / soak.ShortVODSeconds)
}

// orchSources are the sources as the scheduler sees them.
type orchSources struct{ o *orchRun }

// Pause is Sources'.
func (s orchSources) Pause(name string, d time.Duration) error {
	return s.o.supervisor.Pause(name, d)
}

// Toggle is Sources'.
func (s orchSources) Toggle(name string, every, total time.Duration) error {
	return s.o.supervisor.Toggle(name, every, total)
}

// RunFor is Sources'.
func (s orchSources) RunFor(n int, d time.Duration) error {
	return s.o.supervisor.RunFor(load.Publisher(s.o.plan, n), d)
}

// ---- where the outputs are ----

// orchAt is host and port of a listener of the soak.
func orchAt(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

// address is where an output of a stream plays, without a token.
func (o *orchRun) address(output, stream string) string {
	p := o.plan.Ports
	switch output {
	case "hls-ts":
		return "http://" + orchAt(p.HTTP) + "/live/" + stream + "/hls/index.m3u8"
	case "hls-cmaf":
		return "http://" + orchAt(p.HTTP) + "/live/" + stream + "/cmaf/master.m3u8"
	case "dash":
		return "http://" + orchAt(p.HTTP) + "/live/" + stream + "/cmaf/index.mpd"
	case "httpts":
		return "http://" + orchAt(p.HTTP) + "/live/" + stream + "/stream.ts"
	case "https":
		return "https://" + orchAt(p.HTTPS) + "/live/" + stream + "/hls/index.m3u8"
	case "rtmp":
		return "rtmp://" + orchAt(p.RTMP) + "/live/" + stream
	case "rtmps":
		return "rtmps://" + orchAt(p.RTMPS) + "/live/" + stream
	case "rtsp":
		return "rtsp://" + orchAt(p.RTSP) + "/live/" + stream
	case "rtsp-udp":
		return "rtsp://" + orchAt(p.RTSP) + "/live/" + stream + "?transport=udp"
	case "rtsps":
		return "rtsps://" + orchAt(p.RTSPS) + "/live/" + stream
	case "srt":
		return "srt://" + orchAt(p.SRT) + "?streamid=live/" + stream
	case "push": // where MediaMTX has it
		return "rtsp://" + orchAt(p.MTXRTSP) + "/live/" + stream
	}
	return ""
}

// target is the output of a player row, as its long-lived player plays it.
func (o *orchRun) target(pl soak.PlayerSpec) player.Target {
	t := player.Target{Row: pl.Row, URL: o.address(pl.Output, pl.Stream), TLS: o.tls, HTTP: o.d.HTTP, Every: o.every}
	if pl.Passphrase {
		t.URL += "&passphrase=" + url.QueryEscape(o.secrets.SRTPassphrase)
	}
	switch {
	case pl.Token:
		t.Token = func(ctx context.Context) (string, time.Time, error) { return o.mint(ctx, pl) }
	case pl.PolicyToken && slices.Contains(soak.HeldRows(), pl.Row):
		t.Token = func(context.Context) (string, time.Time, error) { return o.hold(pl) }
	case pl.PolicyToken:
		t.Token = func(context.Context) (string, time.Time, error) {
			tok := o.sign(pl.Stream, orchTokenLife)
			return tok.value, tok.expiry, nil
		}
	}
	return t
}

// visitor is the output of a row for a session that comes and goes.
func (o *orchRun) visitor(pl soak.PlayerSpec) player.Target {
	t := o.target(pl)
	t.UserAgent = player.ChurnAgent()
	return t
}

// row is a long-lived player of the plan.
func (o *orchRun) row(id string) (soak.PlayerSpec, bool) {
	i := slices.IndexFunc(o.table, func(pl soak.PlayerSpec) bool { return pl.Row == id })
	if i < 0 {
		return soak.PlayerSpec{}, false
	}
	return o.table[i], true
}

// ---- tokens ----

// orchToken is a play token and its end.
type orchToken struct {
	value  string
	expiry time.Time
}

// mint has the server make a play token for a row.
func (o *orchRun) mint(ctx context.Context, pl soak.PlayerSpec) (string, time.Time, error) {
	tok, expiry, err := o.editor.Mint(ctx, pl.Stream, orchTokenPrefix+pl.Row, orchTokenLife)
	if err != nil {
		return "", time.Time{}, err
	}
	o.guard.Add(tok, expiry)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.minted[pl.Row] = true
	return tok, expiry, nil
}

// sign makes a token of the policy soak-token for a stream.
func (o *orchRun) sign(stream string, life time.Duration) orchToken {
	expiry := time.Now().Add(life)
	tok := orchToken{policy.Sign([]byte(o.secrets.PolicySecret), stream, expiry), expiry}
	o.guard.Add(tok.value, expiry)
	return tok
}

// hold is the one token of a row of soak.HeldRows, which outlives the run.
func (o *orchRun) hold(pl soak.PlayerSpec) (string, time.Time, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	tok, ok := o.held[pl.Row]
	if !ok {
		tok = o.sign(pl.Stream, soak.HeldTokenLife)
		o.held[pl.Row] = tok
	}
	return tok.value, tok.expiry, nil
}

// ready reports whether a row can be played: the server has minted a token
// for it, when it needs one of the server's.
func (o *orchRun) ready(row string) bool {
	pl, ok := o.row(row)
	if !ok {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return !pl.Token || o.minted[row]
}

// signCLI has the release's own binary sign a policy token, with the copy of
// the server's config that the data directory holds.
func (o *orchRun) signCLI(ctx context.Context, stream string, ttl time.Duration) (string, error) {
	out, err := o.d.Exec(ctx, filepath.Join(o.plan.ReleaseDir, "openstreamer"), "sign-token",
		"-config", filepath.Join(o.dir, orchConfigFile), "-stream", stream, "-ttl", ttl.String(), "-policy", checkTokenPolicy)
	if err != nil {
		return "", errors.New("control: sign a token with the release's binary: it failed")
	}
	return strings.TrimSpace(string(out)), nil
}

// ---- players ----

// play starts the long-lived players.
func (o *orchRun) play(ctx context.Context) {
	for _, pl := range o.table {
		p, err := o.parts.newPlayer(o.target(pl))
		if err != nil { // an address that no player takes: a mistake of the table
			o.log.print("soak: run: play " + pl.Row + ": " + err.Error())
			continue
		}
		o.mu.Lock()
		o.players[pl.Row] = p
		o.mu.Unlock()
		o.work.Go(func() { _ = p.Run(ctx, func(p soak.Progress) { o.report(ctx, pl, p) }) })
	}
}

// report takes a report of a long-lived player.
func (o *orchRun) report(ctx context.Context, pl soak.PlayerSpec, p soak.Progress) {
	o.mu.Lock()
	wraps := o.progress[pl.Row].Wraps
	o.progress[pl.Row] = p
	o.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	o.record(soak.Record{Kind: "progress", Progress: &p})
	if p.Wraps > wraps {
		o.pace.event(ctx, soak.Event{Row: pl.Row, Kind: "wrap", Value: float64(p.Wraps)})
	}
}

// last is the last report of a row's player.
func (o *orchRun) last(row string) (soak.Progress, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	p, ok := o.progress[row]
	return p, ok
}

// orchPlayers are the players as the scheduler sees them.
type orchPlayers struct{ o *orchRun }

// DropAll is Players'.
func (s orchPlayers) DropAll() {
	s.o.mu.Lock()
	players := maps.Clone(s.o.players)
	s.o.mu.Unlock()
	for row, p := range players {
		if !slices.Contains(soak.HeldRows(), row) {
			p.Drop()
		}
	}
}

// orchBurst are the rows whose outputs a burst plays, one of each protocol.
var orchBurst = []string{"out-hls-ts", "out-dash", "out-httpts", "out-rtmp", "out-rtsp", "out-srt"}

// Burst is Players'.
func (s orchPlayers) Burst(ctx context.Context, perProtocol int, hold time.Duration) (ok, failed int) {
	var mu sync.Mutex
	var all sync.WaitGroup
	for _, row := range orchBurst {
		pl, active := s.o.row(row)
		if !active {
			continue
		}
		all.Go(func() {
			played, not := s.o.parts.burst(ctx, s.o.visitor(pl), perProtocol, hold)
			mu.Lock()
			defer mu.Unlock()
			ok, failed = ok+played, failed+not
		})
	}
	all.Wait()
	return ok, failed
}

// Hold is Players'.
func (s orchPlayers) Hold(ctx context.Context, row, token string, d time.Duration) error {
	pl, ok := s.o.row(row)
	if !ok {
		return errors.New("control: hold a session: the plan has no such player")
	}
	t := s.o.visitor(pl)
	t.URL = s.o.address("hls-ts", pl.Stream)
	t.Token = func(context.Context) (string, time.Time, error) { return token, time.Time{}, nil }
	if played, _ := s.o.parts.burst(ctx, t, 1, d); played == 0 {
		return errors.New("control: hold a session: it did not play")
	}
	return nil
}

// WrapIn is Players'.
func (s orchPlayers) WrapIn(stream string) float64 {
	in := -1.0
	for _, pl := range s.o.table {
		if p, ok := s.o.last(pl.Row); pl.Stream == stream && ok && p.WrapIn >= 0 && (in < 0 || p.WrapIn < in) {
			in = p.WrapIn
		}
	}
	return in
}

// playAs is Options.PlayAs.
func (o *orchRun) playAs(ctx context.Context, stream, agent string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.address("hls-ts", stream), nil)
	if err != nil {
		return 0, err
	}
	v := o.visit(agent)
	defer v.CloseIdleConnections()
	resp, err := v.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	return resp.StatusCode, resp.Body.Close()
}

// fill is Options.Fill.
func (o *orchRun) fill(ctx context.Context, row string, n int, hold time.Duration) (ok, failed int) {
	return o.parts.burst(ctx, player.Target{Row: row, URL: o.address("srt", orchFillStream)}, n, hold)
}

// moment plays an output for a moment, and returns "" or the category of what
// failed.
func (o *orchRun) moment(ctx context.Context, t player.Target) string {
	t.TLS, t.HTTP, t.UserAgent = o.tls, o.d.HTTP, player.ChurnAgent()
	return o.parts.churn(ctx, t, player.ChurnOptions{Duration: orchMoment}).Err
}

// playRTSPS is Options.PlayRTSPS.
func (o *orchRun) playRTSPS(ctx context.Context, stream string, port int) string {
	return o.moment(ctx, player.Target{URL: "rtsps://" + orchAt(port) + "/live/" + stream})
}

// playTS is Options.PlayTS.
func (o *orchRun) playTS(ctx context.Context, stream, token string) string {
	return o.moment(ctx, player.Target{
		URL:   o.address("httpts", stream),
		Token: func(context.Context) (string, time.Time, error) { return token, time.Time{}, nil },
	})
}

// capture is SlotOptions.Capture.
func (o *orchRun) capture(ctx context.Context, c Capture) soak.Window {
	pl, _ := o.row(c.Row)
	return o.parts.churn(ctx, o.visitor(pl), player.ChurnOptions{Duration: c.Duration, Policy: c.Policy, AudioLanguage: c.AudioLanguage})
}

// ---- probes ----

// probe is SlotOptions.Probe: it decodes a row's output for a while and
// records how many lines ffmpeg printed, and then how far the sound is from
// the picture. A probe that did not run to its end has no measure.
//
// Of a DASH output both come from the segments that a player fetches
// meanwhile: ffmpeg's own reader of live DASH prints hundreds of lines at
// times, with its own muxer's output too, so of its probe only the end counts.
func (o *orchRun) probe(ctx context.Context, row string, _ time.Time) {
	pl, ok := o.row(row)
	if !ok {
		return
	}
	var slot int
	select {
	case slot = <-o.probes:
		defer func() { o.probes <- slot }()
	case <-ctx.Done():
		return
	}
	u := o.address(pl.Output, pl.Stream)
	begin := time.Now()

	fetched := make(chan *avdash.Presentation, 1) // nil: the fetch failed
	dash := pl.Output == "dash"
	if dash {
		go func() { fetched <- o.fetched(ctx, u) }()
	}
	lines, out, err := o.decode(ctx, slot, u)
	var pres *avdash.Presentation
	if dash {
		pres = <-fetched
	}
	e := soak.Event{
		At: begin, Row: slotProbe, Kind: "probe", Target: row, Streams: []string{pl.Stream}, Window: time.Since(begin),
		Expect: "ok", Got: "ok", Value: float64(lines),
	}
	if r, _ := soak.RowByID(row); !slices.Contains(o.plan.Streams, pl.Stream) {
		e.Streams = r.Streams // of the push: the stream that is pushed
	}
	if err != nil {
		e.Got = "exit"
	}
	var av load.AV
	switch {
	case dash && err == nil: // its container's name is free again
		av = o.measure(ctx, slot, pres)
		e.Value = float64(av.Lines)
	case dash:
		e.Value = 0
	default:
		av = load.ReadAV(out)
	}
	o.pace.event(ctx, e)
	if err != nil {
		return
	}
	e.Kind, e.Expect, e.Got, e.Value = "av", "paired", av.Got, float64(av.Pairs)
	if av.Got == "paired" {
		e.Value = av.Median
	}
	o.pace.event(ctx, e)
}

// decode runs ffmpeg over an output, and returns how many lines it printed on
// stderr, and what it printed for the measure.
func (o *orchRun) decode(ctx context.Context, slot int, u string) (lines int, out []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, orchProbeLimit)
	defer cancel()
	spec, err := load.Probe(o.plan, slot, u, o.guard)
	if err != nil {
		return 0, nil, err
	}
	p, err := o.d.Runner.Start(ctx, spec)
	if err != nil {
		return 0, nil, err
	}
	err = p.Wait()
	return p.StderrLines(), p.Stdout(), err
}

// fetched is what a player reads of a DASH output, nil when it failed.
func (o *orchRun) fetched(ctx context.Context, u string) *avdash.Presentation {
	ctx, cancel := context.WithTimeout(ctx, load.FetchLimit)
	defer cancel()
	pres, err := o.parts.fetch(ctx, &http.Client{Transport: o.visit(player.ChurnAgent())}, u, load.ProbeSpan)
	if err != nil {
		return nil
	}
	return pres
}

// measure decodes what was read of a DASH output.
func (o *orchRun) measure(ctx context.Context, slot int, pres *avdash.Presentation) load.AV {
	ctx, cancel := context.WithTimeout(ctx, orchMeasure)
	defer cancel()
	return load.MeasureDASH(ctx, o.d.Runner, o.plan, slot, pres, filepath.Join(o.dir, orchStateDir, "av-"+strconv.Itoa(slot)))
}

// orchVisit is a transport whose requests carry one User-Agent: one session
// on the server.
type orchVisit struct {
	base  *http.Transport
	agent string
}

// visit is a transport of its own for one visit to the media listener.
func (o *orchRun) visit(agent string) *orchVisit {
	base := &http.Transport{TLSClientConfig: o.tls}
	if o.d.HTTP != nil {
		if t, ok := o.d.HTTP.Transport.(*http.Transport); ok {
			base = t.Clone()
		}
	}
	return &orchVisit{base: base, agent: agent}
}

// RoundTrip sends one request.
func (v *orchVisit) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", v.agent)
	return v.base.RoundTrip(r)
}

// CloseIdleConnections is for http.Client's, which avdash.Fetch calls.
func (v *orchVisit) CloseIdleConnections() { v.base.CloseIdleConnections() }
