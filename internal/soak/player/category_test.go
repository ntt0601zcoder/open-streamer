package player

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

func TestCategoryNeverQuotes(t *testing.T) {
	secrets := []string{
		"http://u:k3y-secret@127.0.0.1:1/live/s/hls/index.m3u8?token=abc-k3y-secret",
		"srt://127.0.0.1:1?streamid=live/s&passphrase=k3y-secret",
	}
	wrap := func(u string, err error) error { return fmt.Errorf("conform: read: %s: %w", u, err) }
	plain := errors.New
	for _, u := range secrets {
		for _, tc := range []struct {
			err  error
			want string
		}{
			{wrap(u, io.EOF), "eof"},
			{wrap(u, io.ErrUnexpectedEOF), "eof"},
			{wrap(u, net.ErrClosed), "eof"},
			{&url.Error{Op: "Get", URL: u, Err: syscall.ECONNRESET}, "eof"},
			{wrap(u, syscall.EPIPE), "eof"},
			{&url.Error{Op: "Get", URL: u, Err: syscall.ECONNREFUSED}, "refused"},
			{wrap(u, &rtmp.StatusError{Code: "NetStream.Play.StreamNotFound", Description: u}), "refused"},
			{wrap(u, plain("connection rejected: REJ_BADSECRET")), "refused"},
			{&url.Error{Op: "Get", URL: u, Err: context.DeadlineExceeded}, "timeout"},
			{wrap(u, os.ErrDeadlineExceeded), "timeout"},
			{wrap(u, rtsp.ErrIdle), "timeout"},
			{wrap(u, plain("connection timeout. server didn't respond")), "timeout"},
			{plain("rtsp: describe: no response within 15s"), "timeout"},
			{fmt.Errorf("conform: read: %s: stalled for 15s: %w", u, context.Canceled), "timeout"},
			{wrap(u, errStalled), "timeout"},
			{wrap(u, context.Canceled), "canceled"},
			{plain("conform: read: GET " + u + ": status 429"), "rate-limited"},
			{plain("conform: read: GET " + u + ": status 404"), "http-4xx"},
			{plain("conform: read: GET " + u + ": status 503"), "http-5xx"},
			{plain("conform: read: GET " + u + ": status 204"), "protocol"},
			{wrap(u, &statusError{403}), "http-4xx"},
			{wrap(u, &rtsp.StatusError{Method: "SETUP", Code: 461}), "http-4xx"},
			{wrap(u, x509.UnknownAuthorityError{}), "tls"},
			{&url.Error{Op: "Get", URL: u, Err: &tls.CertificateVerificationError{Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: "h"}}}, "tls"},
			{wrap(u, &net.OpError{Op: "remote error", Err: plain("tls: handshake failure")}), "tls"},
			{wrap(u, plain("hls: missing #EXTM3U header")), "protocol"},
			{wrap(u, errMoved), "protocol"},
			{fmt.Errorf("%w: %w", errTokenExpired, &statusError{403}), "token-expired"},
			{wrap(u, plain("something else")), "other"},
		} {
			got := Category(tc.err)
			assert.Equal(t, tc.want, got, "%T %v", tc.err, tc.err)
			assert.True(t, slices.Contains(soak.Words(), got), got)
		}
	}
	assert.Empty(t, Category(nil))
}
