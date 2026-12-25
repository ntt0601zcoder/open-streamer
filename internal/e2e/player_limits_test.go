package e2e

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip/geoiptest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// srtOverload is gosrt's error for a REJX_OVERLOAD (1402) rejection, in the
// base it prints the reason in, as srtUnauthorized.
var srtOverload = "REJECT (" + strconv.FormatUint(1402, 32) + ")"

// limitedOnce plays the row on cam once and requires the answer of a player
// limit: HTTP 503 with a Retry-After, RTMP NetStream.Play.Failed, an RTSP
// PLAY 503, SRT REJX_OVERLOAD.
func limitedOnce(t *testing.T, m *harness, r sessRow) {
	t.Helper()
	u := r.url(m, "cam", "")
	ctx, cancel := context.WithTimeout(context.Background(), readLimit)
	defer cancel()
	switch r.out {
	case sessions.HTTPTS:
		res := doRequest(t, http.MethodGet, u, "", "", nil)
		assert.Equal(t, http.StatusServiceUnavailable, res.code)
		assert.Equal(t, "too many players\n", string(res.body))
		assert.NotEmpty(t, res.header.Get("Retry-After"))
	case sessions.RTMP:
		pc, err := rtmp.Play(ctx, u)
		if err == nil {
			_ = pc.Close()
		}
		var se *rtmp.StatusError
		require.ErrorAs(t, err, &se)
		assert.Equal(t, "NetStream.Play.Failed", se.Code)
	case sessions.RTSP:
		rc, err := rtsp.Dial(ctx, u, rtsp.Config{Transport: r.transport})
		if err == nil {
			_ = rc.Close()
		}
		var se *rtsp.StatusError
		require.ErrorAs(t, err, &se)
		assert.Equal(t, "PLAY", se.Method)
		assert.Equal(t, 503, se.Code)
	case sessions.SRT:
		cfg := srt.DefaultConfig()
		cfg.StreamId = strings.SplitN(u, "streamid=", 2)[1]
		cfg.ConnectionTimeout = 5 * time.Second
		sc, err := srt.Dial("srt", m.addrs.SRT, cfg)
		if err == nil {
			_ = sc.Close()
		}
		require.Error(t, err, "an SRT caller is rejected")
		assert.Contains(t, err.Error(), srtOverload)
	case sessions.HLS, sessions.DASH:
		require.Fail(t, "HLS and DASH have no player limit")
	}
}

// setPlayersPerStream edits max_players_per_stream of m's config from one
// value to another, applied without a restart.
func setPlayersPerStream(t *testing.T, m *harness, from, to int) {
	t.Helper()
	const key = "max_players_per_stream: "
	text, etag := m.configText(t)
	code, res := m.putConfig(t, replaceOnce(t, text, key+strconv.Itoa(from)+"\n", key+strconv.Itoa(to)+"\n"), etag)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, res.RestartRequired)
}

// TestPlayerLimits: with one player of a stream allowed, HTTP-TS, RTMP,
// RTSP and SRT each take one, on their own count, and refuse the second in
// their own words, counted under limit and published as session.refused.
// HLS viewers are not counted. A higher limit admits the second at once,
// and a lower one then ends neither. Every record and event names the
// country of the address.
func TestPlayerLimits(t *testing.T) {
	t.Parallel()
	db := geoiptest.Write(t, t.TempDir(), map[string]string{loopback[0]: "ZZ"})
	m := sessServer(t, sessOpt{sessions: sessSecrets("geoip_db: "+strconv.Quote(db), "max_players_per_stream: 1")})
	sessReady(t, m, sessCam(t, "cam", false))
	feed := openFeed(t, m, "session.started,session.refused")

	rows := []sessRow{sessHTTPTS, sessRTMP, sessRTSP, sessSRT}
	players := make([]*sessClient, 0, 2*len(rows))
	for _, r := range rows {
		c := sessOpen(t, m, r, "", "")
		c.started(t)
		players = append(players, c)
	}
	for _, ev := range feed.wait(t, len(rows)) {
		require.Equal(t, events.SessionStarted.Type(), ev.Type)
		assert.Equal(t, "ZZ", apData[events.Session](t, ev).Country)
	}
	for _, r := range rows {
		seen := len(feed.wait(t, 0))
		limitedOnce(t, m, r)
		// An SRT caller may retransmit its request after the rejection.
		assert.GreaterOrEqual(t, sessRefused(t, m, r.out, "limit"), 1.0, r.name)
		assert.Equal(t, events.Refusal{Served: "cam", Output: string(r.out), Remote: "127.0.0.1", Country: "ZZ", Reason: "stream_limit"},
			apData[events.Refusal](t, feed.wait(t, seen+1)[seen]))
	}
	for _, ua := range []string{"one", "two"} {
		res := doRequest(t, http.MethodGet, sessHLS.url(m, "cam", ""), "", "", nil, "User-Agent", ua)
		assert.Equal(t, http.StatusOK, res.code, "HLS viewers are not counted")
	}
	for _, rec := range sessWait(t, m, "?stream=cam", len(rows)+2, serverWait) {
		assert.Equal(t, "ZZ", rec.Country, "%s", rec.Output)
	}

	setPlayersPerStream(t, m, 1, 2)
	for _, r := range rows {
		c := sessOpen(t, m, r, "", "")
		c.started(t)
		players = append(players, c)
	}
	setPlayersPerStream(t, m, 2, 1)
	time.Sleep(2 * time.Second) // two sweeps
	for _, c := range players {
		assert.NoError(t, c.result(), "%s: a lower limit ends nobody", c.what)
	}
	for _, r := range rows {
		assert.Len(t, sessList(t, m, "?stream=cam&output="+string(r.out)), 2, r.name)
		limitedOnce(t, m, r)
	}
}
