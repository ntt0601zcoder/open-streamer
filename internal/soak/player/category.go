package player

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"syscall"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// Why a session ended, besides what a library answers. The first four are
// the player's own doing: no error, and no reconnect that counts.
var (
	errDropped  = errors.New("player: dropped")
	errReminted = errors.New("player: a new token")
	errHeld     = errors.New("player: the hold is over")
	errOver     = errors.New("player: the session is over")

	errStalled      = errors.New("player: nothing read within the read timeout")
	errTokenExpired = errors.New("player: refused after its token expired")
	errProtocol     = errors.New("player: protocol")
	errMoved        = errors.New("player: the playlist went past the next segment, or back")
)

// statusError is an HTTP answer that is not 200.
type statusError struct{ code int }

func (e *statusError) Error() string { return "player: status " + strconv.Itoa(e.code) }

// The texts of errors that have no type of their own: they are matched here
// and never repeated, since they may quote a URL.
var (
	textTimeout  = regexp.MustCompile(`stalled for |no response within |connection timeout|timed out| timeout\b`)
	textRefused  = regexp.MustCompile(`connection rejected`)
	textStatus   = regexp.MustCompile(`\bstatus (\d{3})\b`)
	textProtocol = regexp.MustCompile(`\b(hls|dash|mpegts|ts|rtmp|rtsp|srt|conform: (init|segment)): |unsupported handshake|wrong magic number`)
)

// Category puts an error into one of the fixed words of soak.Words, and nil
// into "". It never returns any of the error's text: a library's error may
// quote a URL with a token or a passphrase in it.
func Category(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var timeout net.Error
	switch {
	case errors.Is(err, errTokenExpired):
		return "token-expired"
	// Before "canceled": a reader that gave up on a stall cancels itself.
	case errors.Is(err, errStalled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, rtsp.ErrIdle),
		errors.As(err, &timeout) && timeout.Timeout(), textTimeout.MatchString(text):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if code := statusOf(err, text); code != 0 {
		switch {
		case code == http.StatusTooManyRequests:
			return "rate-limited"
		case code >= 400 && code < 500:
			return "http-4xx"
		case code >= 500 && code < 600:
			return "http-5xx"
		}
		return "protocol"
	}
	var refusal *rtmp.StatusError
	switch {
	case errors.Is(err, syscall.ECONNREFUSED), errors.As(err, &refusal), textRefused.MatchString(text):
		return "refused"
	case isTLS(err):
		return "tls"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "eof"
	case errors.Is(err, errProtocol), errors.Is(err, errMoved), textProtocol.MatchString(text):
		return "protocol"
	}
	return "other"
}

// statusOf returns the HTTP or RTSP status that an error carries, else 0. The
// conform readers write it at the end of their text, after the URL.
func statusOf(err error, text string) int {
	var own *statusError
	if errors.As(err, &own) {
		return own.code
	}
	var refused *rtsp.StatusError
	if errors.As(err, &refused) {
		return refused.Code
	}
	all := textStatus.FindAllStringSubmatch(text, -1)
	if len(all) == 0 {
		return 0
	}
	code, _ := strconv.Atoi(all[len(all)-1][1])
	return code
}

// isTLS reports whether an error is one of a TLS handshake.
func isTLS(err error) bool {
	var (
		verify    *tls.CertificateVerificationError
		record    tls.RecordHeaderError
		alert     tls.AlertError
		authority x509.UnknownAuthorityError
		host      x509.HostnameError
		invalid   x509.CertificateInvalidError
		op        *net.OpError
	)
	return errors.As(err, &verify) || errors.As(err, &record) || errors.As(err, &alert) ||
		errors.As(err, &authority) || errors.As(err, &host) || errors.As(err, &invalid) ||
		errors.As(err, &op) && (op.Op == "remote error" || op.Op == "local error")
}
