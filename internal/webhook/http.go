package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// maxResponseBody is how much of a response body is read, then discarded.
const maxResponseBody = 64 << 10

// httpSink POSTs batches to one URL (R-W10).
type httpSink struct {
	url       string
	secret    []byte
	headers   map[string]string
	timeout   time.Duration
	max       int
	wait      time.Duration
	userAgent string
	now       func() time.Time
	transport *http.Transport
	client    *http.Client
}

// newHTTPSink returns t's sink, with a client of its own that follows no
// redirect.
func newHTTPSink(t Target, s *Service) *httpSink {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 2
	if s.opt.RootCAs != nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.opt.RootCAs}
	}
	h := &httpSink{
		url:       t.URL,
		secret:    []byte(t.Secret),
		headers:   maps.Clone(t.Headers),
		timeout:   t.Timeout,
		max:       t.BatchMax,
		wait:      max(t.BatchWait, 0),
		userAgent: s.userAgent(),
		now:       s.opt.Now,
		transport: tr,
		client: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if h.timeout <= 0 {
		h.timeout = defaultTimeout
	}
	if h.max <= 0 {
		h.max = defaultBatchMax
	}
	return h
}

func (h *httpSink) batchMax() int            { return h.max }
func (h *httpSink) batchWait() time.Duration { return h.wait }
func (h *httpSink) close()                   { h.transport.CloseIdleConnections() }

// deliver sends batch as one POST, bounded whole by the timeout.
func (h *httpSink) deliver(ctx context.Context, batch [][]byte) error {
	size := 1 + len(batch)
	for _, b := range batch {
		size += len(b)
	}
	body := make([]byte, 0, size)
	body = append(body, '[')
	body = append(body, bytes.Join(batch, []byte{','})...)
	body = append(body, ']')

	actx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, h.url, bytes.NewReader(body))
	if err != nil {
		// Its text quotes the URL's bad part: a fixed text instead (R-W18).
		return &failure{reason: ReasonTransport, err: errors.New("the URL does not parse")}
	}
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", h.userAgent)
	if len(h.secret) > 0 {
		ts := strconv.FormatInt(h.now().Unix(), 10)
		mac := hmac.New(sha256.New, h.secret)
		mac.Write([]byte(ts))
		mac.Write([]byte{'.'})
		mac.Write(body)
		req.Header.Set("X-OpenStreamer-Timestamp", ts)
		req.Header.Set("X-OpenStreamer-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	resp, err := h.client.Do(req)
	if err != nil {
		var ne net.Error
		if (errors.Is(actx.Err(), context.DeadlineExceeded) && ctx.Err() == nil) || (errors.As(err, &ne) && ne.Timeout()) {
			return &failure{reason: ReasonTimeout, err: fmt.Errorf("no response within %s", h.timeout)}
		}
		return &failure{reason: ReasonTransport, err: inner(err)}
	}
	// The status is the verdict; the body is drained only to reuse the
	// connection, and never read into an error.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBody))
	_ = resp.Body.Close()
	return outcome(resp.StatusCode)
}

// outcome maps a status to nil (delivered) or a failure.
func outcome(code int) error {
	switch {
	case code >= 200 && code <= 299:
		return nil
	case rejected(code):
		return &failure{reason: ReasonStatus4xx, permanent: true, err: fmt.Errorf("status %d, batch rejected", code)}
	case code >= 300 && code <= 399:
		return &failure{reason: ReasonStatusOther, err: fmt.Errorf("redirect not followed (status %d)", code)}
	case code >= 400 && code <= 499:
		return &failure{reason: ReasonStatus4xx, err: fmt.Errorf("status %d", code)}
	case code >= 500 && code <= 599:
		return &failure{reason: ReasonStatus5xx, err: fmt.Errorf("status %d", code)}
	default:
		return &failure{reason: ReasonStatusOther, err: fmt.Errorf("status %d", code)}
	}
}

// rejected reports whether a status drops the batch: the receiver refused
// this content, and a retry would block the queue forever.
func rejected(code int) bool {
	switch code {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// inner returns the error inside a *url.Error, whose own text holds the
// URL (R-W18), or err itself.
func inner(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

// Origin returns scheme://host[:port] of rawURL, without userinfo, path or
// query (R-W18). It is "" when rawURL does not parse or has no host.
func Origin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
