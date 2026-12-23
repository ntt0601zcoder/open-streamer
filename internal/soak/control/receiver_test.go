package control

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/internal/soak/soaktest"
)

const (
	caHookSecret = "fixture-hook-secret-0123456789"
	caHookHeader = "fixture-hook-header-0123456789"
)

// caSign is the signature of a body, as docs/how-to/send-webhooks.md has it.
func caSign(secret, stamp, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "." + body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// caReceiver is a receiver on a free port, and its matcher and records.
type caReceiver struct {
	t    *testing.T
	srv  *http.Server
	m    *Matcher
	recs soaktest.Recorder[soak.Record]
}

func caNewReceiver(t *testing.T, g *soak.Guard) *caReceiver {
	t.Helper()
	x := &caReceiver{t: t}
	x.m = NewMatcher(newFakeClock(caT0), x.recs.Record)
	srv, err := Receiver("127.0.0.1:0", caHookSecret, caHookHeader, g, x.m, x.recs.Record)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Close() })
	x.srv = srv
	return x
}

// post sends a body signed now, after edit has changed its headers, and
// returns the status.
func (x *caReceiver) post(body string, edit func(http.Header)) int {
	x.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+x.srv.Addr+"/hooks", strings.NewReader(body))
	require.NoError(x.t, err)
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("X-Soak-Key", caHookHeader)
	req.Header.Set("X-OpenStreamer-Timestamp", stamp)
	req.Header.Set("X-OpenStreamer-Signature", caSign(caHookSecret, stamp, body))
	if edit != nil {
		edit(req.Header)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(x.t, err)
	require.NoError(x.t, resp.Body.Close())
	return resp.StatusCode
}

func TestReceiverVerifiesSignature(t *testing.T) {
	x := caNewReceiver(t, soak.NewGuard(nil, caHookHeader))
	const body = `[{"version":1,"id":"boot-1","type":"stream.started","data":{}},{"id":"boot-2","data":{}}]`
	x.m.Fed("boot-1", caT0)
	x.m.Fed("boot-2", caT0)
	require.Equal(t, http.StatusNoContent, x.post(body, nil))
	require.Empty(t, x.m.fed)
	require.EqualValues(t, 2, x.m.matched)
	require.Empty(t, x.recs.All())

	old := strconv.FormatInt(time.Now().Add(-6*time.Minute).Unix(), 10)
	ahead := strconv.FormatInt(time.Now().Add(6*time.Minute).Unix(), 10)
	refused := map[string]func(http.Header){
		"no signature": func(h http.Header) { h.Del("X-OpenStreamer-Signature") },
		"another secret": func(h http.Header) {
			h.Set("X-OpenStreamer-Signature", caSign("x", h.Get("X-OpenStreamer-Timestamp"), body))
		},
		"another time": func(h http.Header) { h.Set("X-OpenStreamer-Timestamp", strconv.FormatInt(time.Now().Unix()-60, 10)) },
		"no time":      func(h http.Header) { h.Del("X-OpenStreamer-Timestamp") },
		"an old request": func(h http.Header) {
			h.Set("X-OpenStreamer-Timestamp", old)
			h.Set("X-OpenStreamer-Signature", caSign(caHookSecret, old, body))
		},
		"one of tomorrow": func(h http.Header) {
			h.Set("X-OpenStreamer-Timestamp", ahead)
			h.Set("X-OpenStreamer-Signature", caSign(caHookSecret, ahead, body))
		},
		"no header":      func(h http.Header) { h.Del("X-Soak-Key") },
		"a wrong header": func(h http.Header) { h.Set("X-Soak-Key", "wrong") },
	}
	x.m.Fed("boot-3", caT0)
	for name, edit := range refused {
		before := len(x.recs.All())
		require.Equal(t, http.StatusUnauthorized, x.post(strings.ReplaceAll(body, "boot-1", "boot-3"), edit), name)
		recs := x.recs.All()
		require.Len(t, recs, before+1, name)
		e := *recs[before].Event
		require.WithinDuration(t, time.Now(), e.At, time.Minute)
		e.At = time.Time{}
		require.Equal(t, soak.Event{Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "bad-signature"}, e, name)
	}
	require.Len(t, x.m.fed, 1, "a refused delivery delivers nothing")
	line, err := json.Marshal(x.recs.All())
	require.NoError(t, err)
	require.NotContains(t, string(line), caHookHeader)
	require.NotContains(t, string(line), "boot-")
}

func TestReceiverOddRequests(t *testing.T) {
	x := caNewReceiver(t, soak.NewGuard(nil))
	require.Equal(t, http.StatusBadRequest, x.post(`{"id":"boot-1"}`, nil), "signed, and no array")
	require.Empty(t, x.recs.All())

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+x.srv.Addr+"/hooks", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	// A delivery that is cut short is the server's to send again.
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", x.srv.Addr)
	require.NoError(t, err)
	_, err = conn.Write([]byte("POST /hooks HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n["))
	require.NoError(t, err)
	require.NoError(t, conn.(*net.TCPConn).CloseWrite())
	answer := make([]byte, 64)
	n, err := conn.Read(answer)
	require.NoError(t, err)
	require.Contains(t, string(answer[:n]), " 400 ")
	require.NoError(t, conn.Close())
	require.Empty(t, x.recs.All())
}

func TestReceiverGuarded(t *testing.T) {
	x := caNewReceiver(t, soak.NewGuard(nil, "fixture-secret-0123456789"))
	body := `[{"id":"boot-1","data":{"error":"fixture-secret-0123456789"}}]`
	require.Equal(t, http.StatusNoContent, x.post(body, nil))
	recs := x.recs.All()
	require.Len(t, recs, 1)
	require.Equal(t, "scan", recs[0].Kind)
	require.Equal(t, "webhooks", recs[0].Scan.Where)
	require.Equal(t, map[string]int{"secret": 1}, recs[0].Scan.Kinds)
	require.EqualValues(t, len(body), recs[0].Scan.Bytes)
	require.Contains(t, soak.Words(), recs[0].Scan.Where)
}

func TestReceiverRefusesToStart(t *testing.T) {
	g, m, rec := soak.NewGuard(nil), NewMatcher(newFakeClock(caT0), nil), func(soak.Record) {}
	_, err := Receiver("127.0.0.1:0", "", caHookHeader, g, m, rec)
	require.Error(t, err)
	_, err = Receiver("127.0.0.1:0", caHookSecret, "", g, m, rec)
	require.Error(t, err)
	x := caNewReceiver(t, g)
	_, err = Receiver(x.srv.Addr, caHookSecret, caHookHeader, g, m, rec)
	require.Error(t, err, "the port is taken")
}
