package control

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

const (
	hookKeyHeader = "X-Soak-Key"    // the header that the soak's config adds to each delivery
	hookMaxAge    = 5 * time.Minute // a signature's age at most, as the guide on webhooks asks
	hookMaxBody   = 64 << 20
)

// Receiver starts the receiver of the server's webhook on addr, and returns
// it serving, with the address it is bound to in Addr. The caller closes it.
//
// Each event of a delivery that is signed with secret and carries header in
// X-Soak-Key goes to m.Delivered, and what g finds in its body is a Scan of
// counts. Any other delivery is refused with a 401, so that the server
// sends it again, and recorded as "bad-signature". rec is called from
// several goroutines at once.
func Receiver(addr, secret, header string, g *soak.Guard, m *Matcher, rec func(soak.Record)) (*http.Server, error) {
	if secret == "" || header == "" {
		return nil, errors.New("control: receiver: it needs the webhook's secret and its header's value")
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("control: receiver: %w", err)
	}
	h := &hookHandler{secret: []byte(secret), header: []byte(header), max: hookMaxBody, guard: g, matcher: m, rec: rec}
	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	// A connection that the server keeps is an FD and goroutines of it, which
	// op-leak would count at one quiet beat and not at another.
	srv.SetKeepAlivesEnabled(false)
	go func() { _ = srv.Serve(ln) }() // until the caller closes srv
	return srv, nil
}

type hookHandler struct {
	secret, header []byte
	max            int64 // bytes of a body
	guard          *soak.Guard
	matcher        *Matcher
	rec            func(soak.Record)
}

// ServeHTTP takes one delivery.
func (h *hookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.max))
	if err != nil { // there is nothing to verify
		status := http.StatusInternalServerError // cut short: the server sends it again
		var long *http.MaxBytesError
		if errors.As(err, &long) {
			status = http.StatusRequestEntityTooLarge // it would be too long each time: the server drops it
		}
		w.WriteHeader(status)
		return
	}
	now := time.Now()
	if !h.verified(r.Header, body, now) {
		h.rec(matchRecord(now, "bad-signature", 0))
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	guardScan(h.guard, "webhooks", body, now, h.rec)
	var events []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &events) != nil {
		// The server drops a batch that gets a 400, and the matcher then
		// finds its events missing.
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for _, e := range events {
		h.matcher.Delivered(e.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// verified reports whether a delivery carries the header's value and a
// signature of its body that is not old.
func (h *hookHandler) verified(header http.Header, body []byte, now time.Time) bool {
	if subtle.ConstantTimeCompare([]byte(header.Get(hookKeyHeader)), h.header) != 1 {
		return false
	}
	stamp := header.Get("X-OpenStreamer-Timestamp")
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || now.Sub(time.Unix(seconds, 0)).Abs() > hookMaxAge {
		return false
	}
	mac := hmac.New(sha256.New, h.secret)
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(header.Get("X-OpenStreamer-Signature")))
}

// guardScan records what g finds in text, by kind and never as text, as a
// Scan of the place where. Clean text gives no record.
func guardScan(g *soak.Guard, where string, text []byte, at time.Time, rec func(soak.Record)) {
	found := g.Find(text)
	if len(found) == 0 {
		return
	}
	kinds := make(map[string]int, len(found))
	for _, k := range found {
		kinds[k] = 1
	}
	rec(soak.Record{Kind: "scan", Scan: &soak.Scan{At: at, Where: where, Kinds: kinds, Bytes: int64(len(text))}})
}
