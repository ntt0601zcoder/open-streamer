package sample_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestTakeReadsSessions(t *testing.T) {
	const list = `{"sessions":[
		{"direction":"play","stream":"s-vod","output":"hls"},{"direction":"play","stream":"s-vod","output":"hls"},
		{"direction":"play","stream":"s-vod","output":"srt"},{"direction":"publish","stream":"soakrt-c1","output":"rtmp"},
		{"direction":"play","stream":"soakrt-c1","output":"rtmp"}],"total":5}`
	take := func(h http.HandlerFunc) (soak.Sample, *soaktest.API) {
		api := soaktest.NewAPI(t, with(cleanAPI(), "GET /api/v1/sessions", h))
		return sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now()), api
	}
	got, api := take(answer(list))
	require.Empty(t, got.APIErr)
	require.Equal(t, map[string]int{"s-vod/hls": 2, "s-vod/srt": 1, "soakrt-c1/rtmp": 1}, got.Sessions)
	i := slices.IndexFunc(api.Requests(), func(r soaktest.Request) bool { return r.Path == "/api/v1/sessions" })
	require.Equal(t, "play", api.Requests()[i].Query.Get("direction"))
	require.Equal(t, "10000", api.Requests()[i].Query.Get("limit"))

	// No session is a reading too: an empty map, where nil is none.
	got, _ = take(answer(`{"sessions":[],"total":0}`))
	require.Empty(t, got.APIErr)
	require.NotNil(t, got.Sessions)
	require.Empty(t, got.Sessions)

	for body, word := range map[string]string{`{"error":{}}`: "parse", `{"sessions":[`: "parse"} {
		got, _ = take(answer(body))
		require.Equal(t, word, got.APIErr)
		require.Nil(t, got.Sessions)
		require.NotEmpty(t, got.Streams)
	}
	got, _ = take(nil)
	require.Equal(t, "http-5xx", got.APIErr)
	require.Nil(t, got.Sessions)
}

func TestTakeStatusRefused(t *testing.T) {
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /api/v1/status", answer(`{}`)))
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Equal(t, "parse", got.APIErr)

	o := fixtureOptions(api.URL, 5*time.Second)
	o.User.Password = "wrong"
	got = sample.New(o).Take(context.Background(), time.Now())
	require.True(t, got.Healthz)
	require.Equal(t, "http-4xx", got.APIErr)
	require.Equal(t, "http-4xx", got.MetricsErr)
}

// TestTakeStateWord keeps a state that the soak has no word for out of the
// record.
func TestTakeStateWord(t *testing.T) {
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /api/v1/status", answer(`{"streams":[{"name":"s-vod","state":"quoted-text"}]}`)))
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Len(t, got.Streams, 1)
	require.Equal(t, "other", got.Streams[0].State)
}
