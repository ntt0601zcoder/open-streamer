package sample_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
)

func TestCategory(t *testing.T) {
	require.Empty(t, sample.Category(nil))
	words := soak.Words()
	for _, c := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "timeout"},
		{&url.Error{Op: "Get", URL: "http://127.0.0.1/", Err: os.ErrDeadlineExceeded}, "timeout"},
		{fmt.Errorf("x: %w", syscall.ETIMEDOUT), "timeout"},
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "refused"},
		{&json.SyntaxError{}, "parse"},
		{&json.UnmarshalTypeError{}, "parse"},
		{&fs.PathError{Op: "open", Path: "/proc/1/fd", Err: syscall.EACCES}, "unreadable"},
		{fs.ErrNotExist, "unreadable"},
		{context.Canceled, "other"},
		{errors.New("eof"), "other"},
	} {
		require.Equal(t, c.want, sample.Category(c.err), "%v", c.err)
		require.Contains(t, words, c.want)
	}
	for status, want := range map[int]string{404: "http-4xx", 429: "http-4xx", 503: "http-5xx", 302: "other"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		_, err := sample.New(fixtureOptions(srv.URL, 5*time.Second)).Snapshot(context.Background())
		srv.Close()
		require.Equal(t, want, sample.Category(err), status)
		require.Contains(t, words, want)
	}
}
