package control

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// What the operations of this file are made of. No speed divides these
// times: they are the server's, the journal's or a burst's own.
const (
	schedFillHold = 25 * time.Second // each player that fills s-vod stays this long: the first is there still when the last comes
	schedOneMore  = 19 * time.Second // the player over the limit comes this long after the first: a burst starts all of its own within 15 s
	schedOneHold  = 2 * time.Second  // and stays this long if it is let in

	schedMoveWindow = 2 * time.Minute  // the RTSP players end at each of the three edits, and are back 30 s after the last
	schedMoveEvery  = 30 * time.Second // from one edit of the listener to the next

	schedLogSettle = 10 * time.Second // a heartbeat's bytes are those since the one before, so a minute starts one later
	schedLogSpan   = time.Minute      // of the journal, before the edit and after each reload

	schedCLIStream = "s-srtc" // the stream of the policy soak-token
	schedCLITTL    = 5 * time.Minute

	schedLogInfo = "info" // the level of the soak's config
	schedLogWarn = "warn"
)

// check records what a check of an operation showed.
func (s *Scheduler) check(op *schedOp, streams []string, expect, got string, value float64) {
	s.event(op, soak.Event{Row: op.row.ID, Kind: "check", Streams: streams, Expect: expect, Got: got, Value: value})
}

// skip ends an operation that the run gave no means for. It did nothing,
// and says so.
func (op *schedOp) skip() { op.end.Got = "skipped" }

// editMeta toggles the title, the description and the tags of s-rtmp, which
// touches nothing that runs.
func (s *Scheduler) editMeta(op *schedOp) {
	st := s.now()
	st.metaB = !st.metaB
	if s.put(op, schedMetaStream, st, "metadata") {
		s.set(func(v *schedState) { v.metaB = st.metaB })
	}
}

// schedStates are the states of a stream in its status.
var schedStates = []string{"stopped", "starting", "running", "no_input", "backoff"}

// restartStream restarts s-churn, which must run again within the recovery
// bound. The server answers before the restart, so the generation tells the
// stream that runs again from the one that runs still.
func (s *Scheduler) restartStream(op *schedOp) {
	streams, within := []string{schedChurnStream}, schedBound("recovery")
	was, _ := s.o.Viewer.StreamStatus(op.ctx, schedChurnStream) // unread, any generation will do
	until := s.clock.Now().Add(within)
	s.planned(op, streams, within)
	_, err := s.o.Editor.ask(op.ctx, clientRequest{
		op: "restart a stream", method: http.MethodPost, path: clientStream(schedChurnStream) + "/restart",
	}, nil)
	s.edit(op, streams, "restarted", schedGot("restarted", err))
	if err != nil {
		return
	}
	got := "timeout"
	for got != "running" && s.clock.Now().Before(until) {
		if s.clock.Sleep(op.ctx, schedPoll) != nil {
			return
		}
		st, err := s.o.Viewer.StreamStatus(op.ctx, schedChurnStream)
		switch {
		case err != nil:
			got = schedKind(err)
		case st.State == "running" && st.Generation == was.Generation:
			got = "unchanged" // not restarted yet
		case slices.Contains(schedStates, st.State):
			got = st.State
		default:
			got = "other"
		}
	}
	s.check(op, streams, "running", got, 0)
}

// playerLimit fills the SRT output of s-vod up to the limit of one stream,
// and sends one player more while all of them are there: the server must
// refuse that one, and count it under the reason limit.
func (s *Scheduler) playerLimit(op *schedOp) {
	if s.o.Fill == nil {
		op.skip()
		return
	}
	streams := op.row.Streams
	before, err := s.limited(op)
	begin := s.clock.Now()
	played := 0
	crowd := s.crew.spawn(func() {
		played, _ = s.o.Fill(op.ctx, op.row.ID, soak.PlayersPerStream, schedFillHold)
	})
	if s.sleepUntil(op.ctx, begin.Add(schedOneMore)) != nil {
		return
	}
	_, failed := s.o.Fill(op.ctx, op.row.ID, 1, schedOneHold)
	var after float64
	if err == nil {
		after, err = s.limited(op)
	}
	crowd.wait(op.ctx)
	if op.ctx.Err() != nil {
		return // played may still be written
	}
	filled := "admitted"
	if played != soak.PlayersPerStream {
		filled = "refused"
	}
	s.check(op, streams, "admitted", filled, float64(played))
	got := "limit"
	switch {
	case failed == 0:
		got = "admitted"
	case err != nil:
		got = schedKind(err)
	case after-before != 1:
		got = "refused" // it failed, and not by the limit alone
	}
	s.check(op, streams, "limit", got, 0)
}

// limited is how many SRT players the server has refused for a limit.
func (s *Scheduler) limited(op *schedOp) (float64, error) {
	r := clientRequest{op: "read the metrics", method: http.MethodGet, path: "/metrics"}
	a, err := s.o.Viewer.ask(op.ctx, r, nil)
	if err != nil {
		return 0, err
	}
	samples, err := metricstest.Parse(bytes.NewReader(a.body))
	if err != nil {
		return 0, r.unreadable(a.status, err)
	}
	v, _ := metricstest.Find(samples, "openstreamer_play_refused_total", "output", "srt", "reason", "limit")
	return v, nil
}

// listenerMove moves the RTSPS listener to the spare port, closes it, and
// opens it again on its own, by three edits of the config, and tries both
// ports after each. Whatever comes of an edit, and though the run ends
// meanwhile, the listener is asked back where it was.
func (s *Scheduler) listenerMove(op *schedOp) {
	if s.o.PlayRTSPS == nil {
		op.skip()
		return
	}
	home, spare := s.o.Plan.Ports.RTSPS, s.o.Plan.Ports.Spare
	begin := s.clock.Now()
	s.planned(op, op.row.Streams, schedMoveWindow)
	back := false
	defer func() {
		if !back {
			s.putBack(op.ctx, schedSetRTSPS(home))
		}
	}()
	for i, to := range []struct {
		port          int // 0: none
		atHome, there string
	}{
		{spare, "closed", "open"},
		{0, "closed", "closed"},
		{home, "open", "closed"},
	} {
		if s.sleepUntil(op.ctx, begin.Add(time.Duration(i)*schedMoveEvery)) != nil {
			return
		}
		moved := s.rewrite(op, schedSetRTSPS(to.port))
		back = moved && to.port == home
		if moved {
			s.port(op, home, to.atHome)
			s.port(op, spare, to.there)
		}
	}
}

// port plays s-rtmp over RTSPS at a port and records whether the port is
// open or closed. A port is closed only when it refuses the connection, and
// open only when the stream plays there: anything else is what was not
// expected.
func (s *Scheduler) port(op *schedOp, port int, expect string) {
	got := expect
	switch failed := s.o.PlayRTSPS(op.ctx, schedPolicyStream, port); {
	case expect == "open" && failed != "":
		got = "closed"
	case expect == "closed" && failed != "refused":
		got = "open"
	}
	s.check(op, []string{schedPolicyStream}, expect, got, float64(port))
}

// logLevel sets the log level to warn by an edit, which a reload must keep:
// the journal then holds next to nothing for a minute, though the requests
// that it has a line for at info go on. Then it sets info in the same way,
// and the lines are back: half of what the minute before the edit had, or four
// times the quiet minute, since the minute before may have been a busy one.
// Whatever comes of it, info is asked for at the end.
func (s *Scheduler) logLevel(op *schedOp) {
	asked := s.clock.Now()
	before, known := s.logged(asked.Add(-schedLogSpan), asked)
	known = known && before > 0 // at info each heartbeat's own requests have lines
	back := false
	defer func() {
		if !back {
			s.putBack(op.ctx, schedSetLevel(schedLogInfo))
		}
	}()
	quiet := s.level(op, schedLogWarn)
	// A real warning has room in the quiet minute.
	enough := (before + 1) / 2
	if quiet && !s.journal(op, "quiet", "lines", known, func(sum int64) bool {
		enough = min(enough, max(4*sum, 1)) // no byte at all is never enough
		return 4*sum < before
	}) {
		return
	}
	back = s.level(op, schedLogInfo)
	if quiet && back {
		s.journal(op, "lines", "quiet", known, func(sum int64) bool { return sum >= enough })
	}
}

// level sets the log level in the config's text, has the server read its
// file again, and records the level that the text has then. It reports
// whether all of that went well.
func (s *Scheduler) level(op *schedOp, level string) bool {
	if !s.rewrite(op, schedSetLevel(level)) {
		return false
	}
	var text []byte
	var reloaded, err error
	s.config(func() {
		if reloaded = s.o.Editor.Reload(op.ctx); reloaded == nil {
			text, _, err = s.o.Editor.Config(op.ctx)
		}
	})
	s.edit(op, nil, "ok", schedDone(reloaded))
	if reloaded != nil {
		return false
	}
	got := "other"
	var cfg schedServer
	switch {
	case err != nil:
		got = schedKind(err)
	case yaml.Unmarshal(text, &cfg) != nil:
		got = "parse"
	case cfg.Server.Log.Level == schedLogInfo || cfg.Server.Log.Level == schedLogWarn:
		got = cfg.Server.Log.Level
	}
	s.check(op, nil, level, got, 0)
	return got == level
}

// journal reads a minute of the journal, which starts 10 s from now, and
// records the word expect when its bytes are as holds asks, else the other
// one. Without the bytes of that minute, or of the one before the edit that
// it is held against (known), the check is skipped: both of its words say so,
// since nothing was expected. It returns false when the run ended meanwhile.
func (s *Scheduler) journal(op *schedOp, expect, other string, known bool, holds func(sum int64) bool) bool {
	from := s.clock.Now().Add(schedLogSettle)
	to := from.Add(schedLogSpan)
	if s.sleepUntil(op.ctx, to) != nil {
		return false
	}
	sum, read := s.logged(from, to)
	if !read || !known {
		s.check(op, nil, "skipped", "skipped", 0)
		return true
	}
	got := expect
	if !holds(sum) {
		got = other
	}
	s.check(op, nil, expect, got, float64(sum))
	return true
}

// logged is how many bytes the server's journal grew by in a span; false
// when the heartbeats do not tell.
func (s *Scheduler) logged(from, to time.Time) (int64, bool) {
	if s.o.LogBytes == nil {
		return 0, false
	}
	return s.o.LogBytes(from, to)
}

// cliToken has the release's own binary sign a token of the policy of
// s-srtc, and plays the stream with it.
func (s *Scheduler) cliToken(op *schedOp) {
	if s.o.SignCLI == nil || s.o.PlayTS == nil {
		op.skip()
		return
	}
	streams := []string{schedCLIStream}
	token, err := s.o.SignCLI(op.ctx, schedCLIStream, schedCLITTL)
	if err != nil || token == "" {
		s.check(op, streams, "admitted", "error", 0)
		return
	}
	s.guard(token, s.clock.Now().Add(schedCLITTL))
	got := "admitted"
	switch failed := s.o.PlayTS(op.ctx, schedCLIStream, token); {
	case failed == "http-4xx":
		got = "refused"
	case failed != "":
		got = failed
	}
	s.check(op, streams, "admitted", got, 0)
}

// schedServer is what the operations read of the server section of the
// config's text.
type schedServer struct {
	Server struct {
		RTSP *struct {
			TLSListen string `yaml:"tls_listen"`
		} `yaml:"rtsp"`
		Log struct {
			Level string `yaml:"level"`
		} `yaml:"log"`
	} `yaml:"server"`
}

// rewrite changes the config's text and writes it back, and records the
// answer: no stream is touched, and nothing waits for a restart of the
// server, which is "differs". It reports whether the server took the text.
func (s *Scheduler) rewrite(op *schedOp, change func(top *yaml.Node) bool) bool {
	var res struct {
		Streams         []struct{ Name, Applied string }
		RestartRequired []string `json:"restart_required"`
	}
	var err error
	s.config(func() {
		text, etag, e := s.o.Editor.Config(op.ctx)
		if e == nil {
			text, e = schedEdit(text, change)
		}
		if e == nil {
			// PutConfig, with the keys that it leaves out of its result.
			_, e = s.o.Editor.ask(op.ctx, clientRequest{
				op: "write the config", method: http.MethodPut, path: "/api/v1/config",
				media: mediaYAML, ifMatch: etag, body: bytes.NewReader(text), size: int64(len(text)),
			}, &res)
		}
		err = e
	})
	applied := map[string]string{}
	for _, st := range res.Streams {
		applied[st.Name] = st.Applied
	}
	streams, got := schedUntouched(applied, err)
	if got == "unchanged" && len(res.RestartRequired) > 0 {
		got = "differs"
	}
	s.edit(op, streams, "unchanged", got)
	return err == nil
}

// schedUntouched is the word of an answer to a write of the whole config
// that should touch no stream: "unchanged", or what happened to the first
// stream that it did touch, with that stream.
func schedUntouched(applied map[string]string, err error) (streams []string, got string) {
	if err != nil {
		return nil, schedKind(err)
	}
	for _, name := range slices.Sorted(maps.Keys(applied)) {
		if applied[name] != "unchanged" {
			return []string{name}, schedGot(applied[name], nil)
		}
	}
	return nil, "unchanged"
}

// putBack changes the config's text back, also when ctx has ended, and
// records nothing. A write that was cut when the run ended may be under way
// on the server still, which a 412 says: the text is read again then.
func (s *Scheduler) putBack(ctx context.Context, change func(top *yaml.Node) bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), schedLetGoIn)
	defer cancel()
	s.config(func() {
		for range 3 {
			text, etag, err := s.o.Editor.Config(ctx)
			if err == nil {
				text, err = schedEdit(text, change)
			}
			if err == nil {
				_, err = s.o.Editor.PutConfig(ctx, text, etag)
			}
			if schedStatus(err) != http.StatusPreconditionFailed {
				return // one that failed is the next run's to put back, or the next operation's
			}
		}
	})
}

// putBackLeft puts back what a run before this one left of listener-move
// and of log-level, as a tool that was killed does: the RTSPS players would
// have no port, and the journal no lines, until the operation of the next
// day.
func (s *Scheduler) putBackLeft(ctx context.Context) {
	row := func(id string) int { return slices.IndexFunc(s.rows, func(r schedRow) bool { return r.ID == id }) }
	move, level := row("listener-move"), row("log-level")
	if move < 0 && level < 0 {
		return
	}
	text, _, err := s.o.Editor.Config(ctx)
	var cfg schedServer
	if err != nil || yaml.Unmarshal(text, &cfg) != nil {
		return
	}
	home := s.o.Plan.Ports.RTSPS
	if move >= 0 && cfg.Server.RTSP != nil && cfg.Server.RTSP.TLSListen != schedRTSPS(home) {
		// The players of both RTSP listeners end, as in the operation.
		s.record(soak.Event{Row: "listener-move", Kind: "planned", Streams: s.rows[move].Streams, Window: schedBound("recovery")})
		s.putBack(ctx, schedSetRTSPS(home))
	}
	if level >= 0 && cfg.Server.Log.Level == schedLogWarn {
		s.putBack(ctx, schedSetLevel(schedLogInfo))
	}
}

// schedRTSPS is the address of the RTSPS listener on a port, as the soak's
// config writes it.
func schedRTSPS(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// schedSetRTSPS gives the RTSPS listener a port, or closes it for 0.
func schedSetRTSPS(port int) func(*yaml.Node) bool {
	return func(top *yaml.Node) bool {
		rtsp := schedValue(schedValue(top, "server"), "rtsp")
		if port == 0 {
			return schedUnset(rtsp, "tls_listen")
		}
		return schedSet(rtsp, "tls_listen", schedRTSPS(port))
	}
}

// schedSetLevel gives the server a log level.
func schedSetLevel(level string) func(*yaml.Node) bool {
	return func(top *yaml.Node) bool {
		return schedSet(schedValue(schedValue(top, "server"), "log"), "level", level)
	}
}

// schedStatus is the status of the answer behind err; 0 without one.
func schedStatus(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}
