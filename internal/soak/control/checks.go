package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// CheckOptions are what the hourly checks run with.
type CheckOptions struct {
	Plan   soak.Plan
	Viewer *Client
	Clock  Clock // nil: RealClock
	Gate   *Gate // nil: always open
	// Speed divides the cadence and the offset, and nothing of a check; 0 is 1.
	Speed  float64
	Skip   []string // rows that never run
	Record func(soak.Record)

	// DeniedAgent is the user agent that the policy soak-rules denies now.
	DeniedAgent func() string
	// PolicyToken signs a play token of the policy soak-token for a stream.
	PolicyToken func(stream string) string
	// Scan searches the server and the tool for secrets.
	Scan func(context.Context) []soak.Scan

	// Dir is the data directory, where the standing sign-ins are kept in
	// sign-ins.json across a restart of the tool; "" keeps them in memory
	// alone.
	Dir string
	// Guard is told of every sign-in token before its first use.
	Guard *soak.Guard
	// FileFed is Matcher.FileFed, and FeedResets how many reset frames the
	// feed has sent so far, the "feed" events with Got "reset". Without
	// FileFed the filter of the file target is not checked.
	FileFed, FeedResets func() uint64

	// awake is the time that the host was awake, from any start; nil: by
	// Clock. Tests part it from the wall clock.
	awake func() time.Duration
}

// The names that the checks know the server's documents by.
const (
	checkRulesPolicy = "soak-rules" // of s-rtmp and s-fo: addresses, countries, a user agent
	checkTokenPolicy = "soak-token" // of s-srtc: a token
	checkDeniedIP    = "127.0.0.9"  // refused by soak-rules
	checkForeignIP   = "127.0.0.10" // of a country that soak-rules does not allow

	checkAgent = "ossoak-check" // the User-Agent of every check but the denied plays
)

const (
	checkWait     = 30 * time.Second // one request; a play is over at its status
	checkPageWait = 90 * time.Second // one page: the first of /docs/ in a server process builds the site
	checkHold     = 2 * time.Second  // the admitted play is read this long
	checkLook     = 200 * time.Millisecond
	checkMaxPage  = 64 << 20

	checkRetention = time.Hour        // of the recording
	checkAsk       = 10 * time.Minute // a playback of s-fo asks for this much of it
	checkSegment   = 15 * time.Second // one request of a playback
	checkPlayback  = 2 * time.Minute  // a whole one, over loopback
	checkHeld      = 30 * time.Second // of a recorded range: with that much in its span, a playback must play
	// An odd hour's playback goes back this far, to a span in which no
	// operation makes a hole, and an even hour's across the failover's hole.
	checkPlainBack = 15 * time.Minute
	checkHoleBack  = 42 * time.Minute
	checkFlapHour  = 4 // its check makes the plain read too, across the flap's hole

	checkLadder         = "abr-loop" // whose recording and settings are read back
	checkLadderHeight   = 240        // of its first rendition, the one that is recorded
	checkLadderAsk      = 2 * time.Minute
	checkLadderSegment  = 4 // seconds, of its live block
	checkLadderSegments = 8 // of its live window
	checkPushStream     = "s-rtsp"
	// A setting that differs is read again for this long: a stream that has
	// just started again fills its window and connects its push first.
	checkSettle      = 45 * time.Second
	checkSettleEvery = 5 * time.Second
)

// checkDocs are the pages that the docs check reads, below /docs/.
var checkDocs = []string{
	"", "getting-started/install/", "how-to/run-as-a-service/", "concepts/architecture/", "reference/config/", "reference/api/",
	"search-index.json",
}

// checkAssets finds the files that the console's page loads.
var checkAssets = regexp.MustCompile(`(?:src|href)="(\./[^"]+)"`)

// checkSignInsRow is the row of the standing sign-ins, which live between the
// checks too.
const checkSignInsRow = "sign-ins"

// checkRow is one of the checks: its row, and what it does.
type checkRow struct {
	row string
	run func(*Checks, context.Context, string)
}

// checkRows are the checks, in the order they run in.
var checkRows = []checkRow{
	{"thumbnail", (*Checks).thumbnail},
	{"watermark", (*Checks).watermark},
	{"dvr", (*Checks).dvr},
	{"dvr-ladder", (*Checks).dvrLadder},
	{"settings", (*Checks).settings},
	{"auth", (*Checks).auth},
	{checkSignInsRow, (*Checks).signIns},
	{"play-token", (*Checks).playToken},
	{"policy", (*Checks).policy},
	{"docs", (*Checks).docs},
	{"console-read", (*Checks).console},
	{"secret-scan", (*Checks).scan},
}

// Checks runs the hourly checks. A check records what it read, beside what
// a sound server answers, and judges nothing: it knows neither the marks
// that another process wrote, nor the pauses, nor the planned windows of
// the ossoak before this one. The judge does.
//
// No check leaves a connection to the server behind, no URL and no text of
// the server reaches a record.
type Checks struct {
	o CheckOptions
	slotPace
	speed float64
	rows  []checkRow
	signs *checkSignIns

	listen  time.Duration // checkHold; tests shorten it
	settle  time.Duration // checkSettle; tests shorten it
	readHLS func(context.Context, string, conform.ReadOptions) (conform.Capture, error)
}

// NewChecks returns the checks of the plan's active rows that are not
// skipped.
func NewChecks(o CheckOptions) *Checks {
	speed := o.Speed
	if speed <= 0 {
		speed = 1
	}
	c := &Checks{
		o: o, slotPace: newSlotPace(o.Clock, o.Gate, speed, o.Record), speed: speed,
		listen: checkHold, settle: checkSettle, readHLS: conform.ReadHLS,
	}
	c.signs = newCheckSignIns(c.clock, o.awake, o.Guard, o.Dir)
	for _, r := range checkRows {
		if c.runs(r.row) {
			c.rows = append(c.rows, r)
		}
	}
	return c
}

// runs reports whether a row is one of the run's.
func (c *Checks) runs(id string) bool {
	row, ok := soak.RowByID(id)
	return ok && c.o.Plan.Active(row) && !slices.Contains(c.o.Skip, id)
}

// Run runs every check once an hour, until ctx ends, and returns ctx's
// error. It opens the standing sign-ins that are missing first, and compares
// the deliveries of the file webhook target from one hour to the next.
func (c *Checks) Run(ctx context.Context) error {
	if c.runs(checkSignInsRow) {
		var keep sync.WaitGroup
		defer keep.Wait()
		keep.Go(func() { c.signs.keep(ctx) })
		c.openSignIns(ctx, checkSignInsRow)
	}
	var filter *checkFilter
	if c.o.FileFed != nil && c.runs(checkFilterRow) {
		filter = &checkFilter{c: c}
	}
	cadence := slotCadenceOf(checkRows[0].row, c.speed)
	for ctx.Err() == nil {
		c.pass(ctx, cadence.next(c.clock.Now()), c.rows, filter)
	}
	return ctx.Err()
}

// Once runs the checks of these rows now, or once the gate has opened, in
// this order, a row given twice twice: the rehearsal's pass over the rows.
// With no row it runs them all. It must not run while Run does.
func (c *Checks) Once(ctx context.Context, rows ...string) {
	run := c.rows
	if len(rows) > 0 {
		run = nil
		for _, row := range rows {
			if i := slices.IndexFunc(c.rows, func(r checkRow) bool { return r.row == row }); i >= 0 {
				run = append(run, c.rows[i])
			}
		}
	}
	c.pass(ctx, c.clock.Now(), run, nil)
}

// pass runs checks one after another, from due on. Each asks the gate: one
// that finds it closed waits, and those behind it with it, each with a hold
// event. With a filter, the pass runs between its two readings.
func (c *Checks) pass(ctx context.Context, due time.Time, rows []checkRow, filter *checkFilter) {
	at, held, ok := c.await(ctx, due)
	switch {
	case !ok:
	case filter != nil:
		filter.around(ctx, func() { c.each(ctx, rows, due, at, held) })
	default:
		c.each(ctx, rows, due, at, held)
	}
}

// each runs the checks of a pass that was due at due and started at at, held
// when it waited for the gate.
func (c *Checks) each(ctx context.Context, rows []checkRow, due, at time.Time, held bool) {
	for _, r := range rows {
		if ctx.Err() != nil {
			return
		}
		if c.gate.Closed() {
			// The check is due now, when the one before it has ended: by the
			// pass's own start it would be late. A pass that was held already
			// goes on counting from there.
			if !held {
				due = c.clock.Now()
			}
			var again, ok bool
			if at, again, ok = c.await(ctx, c.clock.Now()); !ok {
				return
			}
			held = held || again
		}
		if held {
			c.hold(ctx, r.row, due, at)
		}
		r.run(c, ctx, r.row)
	}
}

// check records one check that began at at.
func (c *Checks) check(ctx context.Context, at time.Time, row, expect, got string, value float64) {
	c.event(ctx, soak.Event{At: at, Row: row, Kind: "check", Expect: expect, Got: got, Value: value})
}

// ---- requests ----

// checkTransport sends a check's requests: under its own User-Agent, from
// an address of the loopback when it has one, and each on a connection of
// its own. It keeps the status of the last answer.
type checkTransport struct {
	base   *http.Transport
	agent  string
	status int
}

func newCheckTransport(agent, from string) *checkTransport {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if from != "" {
		d.LocalAddr = &net.TCPAddr{IP: net.ParseIP(from)}
	}
	return &checkTransport{agent: agent, base: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true}}
}

// RoundTrip sends one request.
func (t *checkTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", t.agent)
	resp, err := t.base.RoundTrip(req)
	t.status = 0
	if err == nil {
		t.status = resp.StatusCode
	}
	return resp, err
}

// checkGet is one GET without credentials. read takes the body of an
// answer, whatever its status. It returns the status, or the category of
// what failed. A redirect is an answer like any other.
func checkGet(ctx context.Context, u, agent, from string, read func(*http.Response) error) string {
	client := &http.Client{
		Transport:     newCheckTransport(agent, from),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return clientKind(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return clientKind(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if read != nil {
		if err := read(resp); err != nil {
			return clientKind(err)
		}
	}
	return strconv.Itoa(resp.StatusCode)
}

// media is the URL of a path of the media listener.
func (c *Checks) media(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(c.o.Plan.Ports.HTTP) + path
}

// play is the answer to a play, whose body is not read: a stream that is
// admitted never ends.
func (c *Checks) play(ctx context.Context, path, agent, from string) string {
	ctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	return checkGet(ctx, c.media(path), agent, from, nil)
}

// ask is a GET of the API as the viewer. got is its status, or the category
// of what failed.
func (c *Checks) ask(ctx context.Context, path string) (a clientAnswer, got string) {
	a, err := c.o.Viewer.do(ctx, clientRequest{op: "check a route", method: http.MethodGet, path: path})
	if err != nil {
		return a, checkKind(err)
	}
	return a, strconv.Itoa(a.status)
}

// checkKind is the category of a failed request of the client.
func checkKind(err error) string {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Kind
	}
	return clientKind(err)
}

// ---- the server's features ----

// thumbnail records the age of the last shot of abr-sw, in seconds.
func (c *Checks) thumbnail(ctx context.Context, row string) {
	at := c.clock.Now()
	a, got := c.ask(ctx, "/api/v1/streams/abr-sw/thumbnail.jpg")
	age := 0.0
	if got == "200" {
		shot, err := http.ParseTime(a.header.Get("Last-Modified"))
		if err != nil {
			got = "parse"
		} else {
			age = max(c.clock.Now().Sub(shot).Seconds(), 0)
		}
	}
	c.check(ctx, at, row, "200", got, age)
}

// watermark records whether a ladder's last error is of its watermark.
func (c *Checks) watermark(ctx context.Context, row string) {
	at := c.clock.Now()
	a, got := c.ask(ctx, "/api/v1/status")
	if got == "200" {
		got = c.watermarkOf(a.body)
	}
	c.check(ctx, at, row, "ok", got, 0)
}

// watermarkOf reads the status of every stream: "ok", "error", or "parse",
// also when it leaves out a ladder that the plan has.
func (c *Checks) watermarkOf(body []byte) string {
	var doc struct{ Streams []json.RawMessage }
	if err := json.Unmarshal(body, &doc); err != nil {
		return "parse"
	}
	ladders := []string{"abr-sw", "abr-nv"}
	ladders = slices.DeleteFunc(ladders, func(name string) bool { return !slices.Contains(c.o.Plan.Streams, name) })
	got, read := "ok", 0
	for _, raw := range doc.Streams {
		st, err := clientStreamState(raw)
		if err != nil {
			return "parse"
		}
		if slices.Contains(ladders, st.Name) {
			read++
			if st.LastErr == "watermark" {
				got = "error"
			}
		}
	}
	if read < len(ladders) {
		return "parse"
	}
	return got
}

// auth asks the API for the status without credentials.
func (c *Checks) auth(ctx context.Context, row string) {
	at := c.clock.Now()
	ctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	c.check(ctx, at, row, "401", checkGet(ctx, c.o.Viewer.Base+"/api/v1/status", checkAgent, "", nil), 0)
}

// playToken plays abr-sw without its token.
func (c *Checks) playToken(ctx context.Context, row string) {
	at := c.clock.Now()
	c.check(ctx, at, row, "403", c.play(ctx, checkHLS("abr-sw"), checkAgent, ""), 0)
}

// checkHLS and checkTS are the paths of a stream's HLS playlist and of its
// HTTP-TS output.
func checkHLS(stream string) string { return "/live/" + stream + "/hls/index.m3u8" }
func checkTS(stream string) string  { return "/live/" + stream + "/stream.ts" }

// policy makes the plays that the two policies must refuse and one that
// they must admit, and then reads whether each refusal was counted. s-fo's
// play goes with that stream.
func (c *Checks) policy(ctx context.Context, row string) {
	denied := c.o.DeniedAgent()
	refused := []struct{ path, agent, from, policy, reason string }{
		{checkTS("s-srtc"), checkAgent, "", checkTokenPolicy, "missing"},
		{checkHLS("s-rtmp"), checkAgent, checkDeniedIP, checkRulesPolicy, "ip_denied"},
		{checkHLS("s-rtmp"), checkAgent, checkForeignIP, checkRulesPolicy, "country_not_allowed"},
		{checkHLS("s-rtmp"), denied, "", checkRulesPolicy, "user_agent_denied"},
		{checkTS("s-rtmp"), checkAgent, checkDeniedIP, checkRulesPolicy, "ip_denied"},
		{"/dvr/s-fo/index.m3u8", denied, "", checkRulesPolicy, "user_agent_denied"},
	}
	if !slices.Contains(c.o.Plan.Streams, "s-fo") {
		refused = refused[:len(refused)-1]
	}

	before, first := c.refusals(ctx)
	want := map[[2]string]uint64{}
	for _, p := range refused {
		at := c.clock.Now()
		c.check(ctx, at, row, "403", c.play(ctx, p.path, p.agent, p.from), 0)
		want[[2]string{p.policy, p.reason}]++
	}
	at := c.clock.Now()
	c.check(ctx, at, row, "200", c.admitted(ctx), 0)

	at = c.clock.Now()
	after, got := c.refusals(ctx)
	for key, n := range want {
		if got == "counted" && after[key] < before[key]+n {
			got = "uncounted"
		}
	}
	if first != "counted" {
		got = first
	}
	c.check(ctx, at, row, "counted", got, 0)
}

// refusals reads how many plays each policy refused, by policy and reason.
// got is "counted", or the category of what failed.
func (c *Checks) refusals(ctx context.Context) (counts map[[2]string]uint64, got string) {
	counts = map[[2]string]uint64{}
	for _, code := range []string{checkRulesPolicy, checkTokenPolicy} {
		by, err := c.o.Viewer.PolicyRefused(ctx, code)
		if err != nil {
			return nil, checkKind(err)
		}
		for reason, n := range by {
			counts[[2]string{code, reason}] = n
		}
	}
	return counts, "counted"
}

// admitted plays s-srtc over HTTP-TS with a token of its policy, and looks
// for its session meanwhile. It returns the status, or "no-session".
func (c *Checks) admitted(ctx context.Context) string {
	open, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	u := c.media(checkTS("s-srtc")) + "?token=" + url.QueryEscape(c.o.PolicyToken("s-srtc"))
	listed := true
	got := checkGet(open, u, checkAgent, "", func(resp *http.Response) error {
		if resp.StatusCode != http.StatusOK {
			return nil
		}
		// The body never ends: the end of the hold cuts it.
		read := make(chan struct{})
		go func() {
			defer close(read)
			_, _ = io.Copy(io.Discard, resp.Body)
		}()
		listed = c.listed(ctx)
		cancel()
		<-read
		return nil
	})
	if got == "200" && !listed {
		return "no-session"
	}
	return got
}

// listed reports whether the sessions route lists an HTTP-TS play of s-srtc
// with a policy's token at any time while the hold lasts, and returns at
// its end.
func (c *Checks) listed(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, c.listen)
	defer cancel()
	found := false
	for ctx.Err() == nil {
		if !found {
			sessions, _ := c.o.Viewer.Sessions(ctx) // a failure lists none
			found = slices.ContainsFunc(sessions, func(s Session) bool {
				return s.Stream == "s-srtc" && s.Output == "httpts" && s.Direction == "play" && s.TokenKind == "policy"
			})
		}
		select {
		case <-ctx.Done():
		case <-time.After(checkLook):
		}
	}
	return found
}

// ---- settings ----

// settings reads settings back where they show, one event each.
func (c *Checks) settings(ctx context.Context, row string) {
	until := c.clock.Now().Add(c.settle)
	for _, s := range []struct {
		name string
		read func(context.Context) string
	}{
		{"watermark", c.placed},
		{"live", c.window},
		{"relay", func(ctx context.Context) string { return c.push(ctx, "relay", "publishing") }},
		{"spare", func(ctx context.Context) string { return c.push(ctx, "spare", "disabled") }},
	} {
		at := c.clock.Now()
		got := s.read(ctx)
		for got == "differs" && c.clock.Now().Before(until) && c.clock.Sleep(ctx, checkSettleEvery) == nil {
			at = c.clock.Now()
			got = s.read(ctx)
		}
		c.event(ctx, soak.Event{At: at, Row: row, Kind: "check", Target: s.name, Expect: "set", Got: got})
	}
}

// checkSet is the word of a setting that was read back.
func checkSet(as bool) string {
	if as {
		return "set"
	}
	return "differs"
}

// placed reads whether abr-loop's watermark, with its margins, was applied:
// the stream's last error is of something else, or none.
func (c *Checks) placed(ctx context.Context) string {
	st, err := c.o.Viewer.StreamStatus(ctx, checkLadder)
	if err != nil {
		return checkKind(err)
	}
	return checkSet(st.LastErr != "watermark")
}

// window reads the live block of abr-loop from the media playlist of its
// first variant: the target of its segments, and how many it lists.
func (c *Checks) window(ctx context.Context) string {
	path := checkHLS(checkLadder)
	got, body := c.playlist(ctx, path)
	if got != "200" {
		return got
	}
	master, err := hls.ParseMultivariant(body)
	if err != nil || len(master.Variants) == 0 {
		return "parse"
	}
	base := &url.URL{Path: path}
	variant, err := base.Parse(master.Variants[0].URI)
	if err != nil {
		return "parse"
	}
	if got, body = c.playlist(ctx, variant.RequestURI()); got != "200" {
		return got
	}
	media, err := hls.ParseMedia(body)
	if err != nil {
		return "parse"
	}
	return checkSet(media.TargetDuration == checkLadderSegment && len(media.Segments) >= checkLadderSegments)
}

// push reads whether the push target of s-rtsp with that name has that
// state.
func (c *Checks) push(ctx context.Context, name, state string) string {
	a, got := c.ask(ctx, clientStream(checkPushStream)+"/status")
	if got != "200" {
		return got
	}
	var doc struct {
		Pushes []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"pushes"`
	}
	if json.Unmarshal(a.body, &doc) != nil {
		return "parse"
	}
	for _, p := range doc.Pushes {
		if p.Name == name {
			return checkSet(p.State == state)
		}
	}
	return "differs"
}

// ---- pages ----

// docs reads pages of the documentation site and its search index.
func (c *Checks) docs(ctx context.Context, row string) {
	at := c.clock.Now()
	got, slowest := "200", time.Duration(0)
	for _, page := range checkDocs {
		status, _, took := c.page(ctx, "/docs/"+page)
		slowest = max(slowest, took)
		if got == "200" {
			got = status
		}
	}
	c.check(ctx, at, row, "200", got, checkMillis(slowest))
}

// console reads the console's page and every file that it loads.
func (c *Checks) console(ctx context.Context, row string) {
	at := c.clock.Now()
	got, body, slowest := c.page(ctx, "/console/")
	assets := checkAssets.FindAllSubmatch(body, -1)
	if got == "200" && len(assets) == 0 {
		got = "parse" // a page that loads nothing is not the console
	}
	for _, a := range assets {
		status, _, took := c.page(ctx, "/console/"+string(a[1][len("./"):]))
		slowest = max(slowest, took)
		if got == "200" {
			got = status
		}
	}
	c.check(ctx, at, row, "200", got, checkMillis(slowest))
}

// page reads a whole page of the API's listener, without credentials.
func (c *Checks) page(ctx context.Context, path string) (got string, body []byte, took time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, checkPageWait)
	defer cancel()
	begin := time.Now()
	got = checkGet(ctx, c.o.Viewer.Base+path, checkAgent, "", func(resp *http.Response) (err error) {
		body, err = io.ReadAll(io.LimitReader(resp.Body, checkMaxPage))
		return err
	})
	return got, body, time.Since(begin)
}

// checkMillis is a time in milliseconds.
func checkMillis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// scan records the search for secrets.
func (c *Checks) scan(ctx context.Context, _ string) {
	if c.o.Scan == nil {
		return
	}
	for _, s := range c.o.Scan(ctx) {
		c.write(ctx, soak.Record{Kind: "scan", Scan: &s})
	}
}

// ---- the recording ----

// checkRecording is what the dvr route says of a recording.
type checkRecording struct {
	read      time.Time  // when it said so
	Recording bool       `json:"recording"`
	Oldest    *time.Time `json:"oldest"`
	Newest    *time.Time `json:"newest"`
	Ranges    []struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"ranges"`
	Gaps []struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"gaps"`
}

// dvr records the gaps of s-fo's recording, one event each, and plays 10
// minutes of it back.
func (c *Checks) dvr(ctx context.Context, row string) {
	at := c.clock.Now()
	rec, got := c.recording(ctx, "s-fo")
	gaps := 0
	if rec != nil {
		gaps = len(rec.Gaps)
	}
	c.check(ctx, at, row, "200", got, float64(gaps))
	c.gaps(ctx, at, row, "", rec)

	hour := at.UTC().Hour()
	if hour%2 == 0 {
		c.playback(ctx, row, "s-fo", rec, checkHoleBack, checkAsk)
	}
	if hour%2 != 0 || hour == checkFlapHour {
		c.playback(ctx, row, "s-fo", rec, checkPlainBack, checkAsk)
	}
}

// dvrLadder records whether abr-loop's recording has its first rendition
// alone, whether it goes back no further than its retention, and its gaps,
// and plays 2 minutes of it back.
func (c *Checks) dvrLadder(ctx context.Context, row string) {
	at := c.clock.Now()
	got, variants := c.recorded(ctx)
	c.check(ctx, at, row, "first", got, float64(variants))

	at = c.clock.Now()
	rec, got := c.recording(ctx, checkLadder)
	var span time.Duration
	if rec != nil {
		got = "bounded"
		if rec.Oldest != nil && rec.Newest != nil {
			span = rec.Newest.Sub(*rec.Oldest)
		}
		if span > soak.LadderDVRSpan {
			got = "over"
		}
	}
	c.check(ctx, at, row, "bounded", got, span.Seconds())
	c.gaps(ctx, at, row, checkLadder, rec)
	c.playback(ctx, row, checkLadder, rec, checkPlainBack, checkLadderAsk)
}

// recorded reads which renditions abr-loop's recording has, from its master
// playlist, since the API's route names none: "first", "all" for anything
// but the first alone, or what failed; and how many video variants it lists.
func (c *Checks) recorded(ctx context.Context) (got string, variants int) {
	got, body := c.playlist(ctx, "/dvr/"+checkLadder+"/index.m3u8")
	if got != "200" {
		return got, 0
	}
	master, err := hls.ParseMultivariant(body)
	if err != nil {
		return "parse", 0
	}
	got = "all"
	for _, v := range master.Variants {
		if v.Height > 0 {
			variants++
		}
		if v.Height == checkLadderHeight {
			got = "first"
		}
	}
	if variants != 1 {
		got = "all"
	}
	return got, variants
}

// playlist reads a small text of the media listener.
func (c *Checks) playlist(ctx context.Context, path string) (got string, body []byte) {
	ctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	got = checkGet(ctx, c.media(path), checkAgent, "", func(resp *http.Response) (err error) {
		body, err = io.ReadAll(io.LimitReader(resp.Body, checkMaxPage))
		return err
	})
	return got, body
}

// recording reads the dvr route of a stream; nil with the status, or the
// category of what failed.
func (c *Checks) recording(ctx context.Context, stream string) (*checkRecording, string) {
	a, got := c.ask(ctx, "/api/v1/streams/"+stream+"/dvr")
	if got != "200" {
		return nil, got
	}
	rec := &checkRecording{read: c.clock.Now()}
	if err := json.Unmarshal(a.body, rec); err != nil {
		return nil, "parse"
	}
	return rec, got
}

// gaps records the holes of a recording, one event each, with the stream
// as their target when the row does not say it.
//
// The route lists the holes between two ranges only. One that is still open
// runs from the newest recorded time to the read, and from the end of the
// retention when nothing that it keeps is left.
func (c *Checks) gaps(ctx context.Context, at time.Time, row, target string, rec *checkRecording) {
	if rec == nil {
		return
	}
	gap := func(from, to time.Time) {
		c.event(ctx, soak.Event{
			At: at, Row: row, Kind: "check", Target: target, Expect: "gap", Got: "gap",
			Value: float64(from.UnixMilli()) / 1000, Window: max(to.Sub(from), 0),
		})
	}
	for _, g := range rec.Gaps {
		gap(g.Start, g.End)
	}
	if !rec.Recording {
		from := rec.read.Add(-checkRetention)
		if rec.Newest != nil {
			from = *rec.Newest
		}
		gap(from, rec.read)
	}
}

// playback plays so much of a stream's recording, from back ago on, and
// records the window, and whether it played. It must when the route lists
// 30 s of media in that span, or could not be read (rec is nil). Else a
// playback that fails finds nothing recorded, which is an answer and no
// window: the judge counts the windows that failed.
func (c *Checks) playback(ctx context.Context, row, stream string, rec *checkRecording, back, length time.Duration) {
	at := c.clock.Now()
	from := time.Unix(at.Add(-back).Unix(), 0)
	to := from.Add(length)
	u := c.media("/dvr/" + stream + "/index.m3u8?from=" + strconv.FormatInt(from.Unix(), 10) +
		"&dur=" + strconv.Itoa(int(length/time.Second)))

	// The client follows a redirect: a range that ends after the newest
	// recorded time is answered with one to what there is of it.
	transport := newCheckTransport(checkAgent, "")
	opt := checkReadOptions(soak.ChurnPolicyFor(row))
	opt.Client = &http.Client{Transport: transport}
	limited, cancel := context.WithTimeout(ctx, checkPlayback)
	defer cancel()
	out, err := c.readHLS(limited, u, opt)

	w := soak.Window{
		At: at, Dur: c.clock.Now().Sub(at), Row: row, Frames: len(out.Frames), Resets: out.TimeResets, Rules: map[string]int{},
	}
	for _, v := range out.Violations {
		w.Rules[v.Rule]++
	}
	if err != nil {
		w.Err = checkReadKind(err, transport.status)
	}

	expect, got, gaps := "played", "played", 0
	if err != nil || w.Frames == 0 {
		got = "failed"
	}
	if rec != nil {
		held := false
		for _, r := range rec.Ranges {
			held = held || checkOverlap(from, to, r.From, r.To) >= checkHeld
		}
		if got == "failed" && !held {
			expect, got = "unrecorded", "unrecorded"
		}
		for _, g := range rec.Gaps {
			if checkOverlap(from, to, g.Start, g.End) > 0 {
				gaps++
			}
		}
	}
	if got != "unrecorded" {
		c.write(ctx, soak.Record{Kind: "window", Window: &w})
	}
	c.event(ctx, soak.Event{At: at, Row: row, Kind: "check", Expect: expect, Got: got, Value: float64(gaps), Window: w.Dur})
}

// checkReadOptions are how the recording is read back: each listed segment
// once, told to expect what the policy says.
func checkReadOptions(p soak.ChurnPolicy) conform.ReadOptions {
	return conform.ReadOptions{
		Once: true, Timeout: checkSegment, AlignedSequences: p.Aligned,
		TimeResets: p.TimeResets, MaxStartOffset: p.MaxStartOffset,
	}
}

// checkReadKind is the category of a playback that failed. The reader's
// text quotes the URL; status is that of the last answer, 0 for none.
func checkReadKind(err error, status int) string {
	if kind := clientKind(err); kind != "other" || status == 0 {
		return kind
	}
	if status != http.StatusOK {
		return clientStatusKind(status)
	}
	return "parse"
}

// checkOverlap is how long two spans overlap.
func checkOverlap(from, to, from2, to2 time.Time) time.Duration {
	if from2.After(from) {
		from = from2
	}
	if to2.Before(to) {
		to = to2
	}
	return max(to.Sub(from), 0)
}
