package control

import (
	"cmp"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// cbToggled is a server on which every toggle stands at its second value,
// and s-churn is not there.
func cbToggled(t *testing.T) *cbWorld {
	t.Helper()
	w := cbNewWorld(t, func(streams []spec.Stream, policies []spec.Policy) {
		vietnamese := "vi"
		for i := range streams {
			switch d := &streams[i]; d.Name {
			case "s-vod":
				d.AudioLanguage = &vietnamese
			case "s-udp":
				d.Inputs[0].TimeoutSec = 12
			case "s-srtl":
				d.Outputs.HTTPTS = true
			case "abr-sw":
				d.Transcode.Watermark.Text = "soak-vi"
			case "s-httpts":
				d.Layout = []string{"video"}
			case "abr-churn":
				d.Transcode.Renditions[0].BitrateKbps = 320
			case "s-rtmp":
				d.Title, d.Description, d.Tags = "soak-meta-b", "The second of the two sets of edit-meta.", []string{"soak", "set-b"}
			case "s-churn":
				d.Name = "s-other"
			}
		}
		policies[0].DenyUserAgents = []string{"soak-denied-b"}
	})
	w.assets["mark.png"] = []byte("image-b")
	text, err := schedSetThumbnail(w.text, 20)
	require.NoError(t, err)
	w.text = text
	return w
}

func TestSchedulerDerivesStateAtStart(t *testing.T) {
	w := cbToggled(t)
	s := NewScheduler(w.options(1))
	// Until it reads the server, it has what its documents say.
	require.Equal(t, "soak-denied-a", s.DeniedAgent())
	require.Equal(t, "en", s.AudioLanguage("s-vod"))
	for row, word := range map[string]string{
		"edit-outputs": "off/a", "edit-live": "en", "edit-timeout": "10", "edit-rebuild": "both/300",
		"template-rebuild": "10", "asset-refresh": "a", "edit-meta": "a", "reload": "",
	} {
		require.Equal(t, word, s.word(row), row)
	}
	require.True(t, s.now().churn)

	require.NoError(t, s.LoadState(w.ctx))
	require.Equal(t, "soak-denied-b", s.DeniedAgent())
	require.Equal(t, "vi", s.AudioLanguage("s-vod"))
	for row, word := range map[string]string{
		"edit-outputs": "on/b", "edit-live": "vi", "edit-timeout": "12", "edit-rebuild": "video/320",
		"template-rebuild": "20", "asset-refresh": "b", "edit-meta": "b",
	} {
		require.Equal(t, word, s.word(row), row)
	}
	require.Equal(t, schedState{httpts: true, agentB: true, lang: "vi", markLang: "vi", timeout: 12, video: true, bitrate: 320, thumb: 20, markB: true, metaB: true}, s.now())
	// The streams as the viewer, the config's text as the editor.
	for _, r := range w.api.Requests() {
		want := "soak-viewer"
		if r.Path == "/api/v1/config" {
			want = "soak-editor"
		}
		require.Equal(t, want, r.User, r.Path)
		require.Equal(t, http.MethodGet, r.Method)
	}
	require.Equal(t, []string{"GET /api/v1/streams", "GET /api/v1/config", "GET /api/v1/assets/mark.png"}, w.requests(""))

	// Each row's next operation sets the other value, and expects what the
	// server answers to it.
	for _, row := range []string{"edit-live", "edit-timeout", "asset-refresh", "edit-outputs", "edit-rebuild", "template-rebuild", "stream-churn", "edit-meta"} {
		w.operate(s, row)
	}
	for _, e := range w.events("edit", "") {
		require.Equal(t, e.Expect, e.Got, e.Row)
	}
	require.Equal(t, []string{"live>live", "live>live"}, cbPairs(w.events("edit", "edit-live")))
	require.Equal(t, []string{"live>live"}, cbPairs(w.events("edit", "edit-timeout")))
	require.Equal(t, []string{"created>created", "live>live", "failback>failback", "paced>paced"}, cbPairs(w.events("edit", "stream-churn")), "no stream to delete")
	require.NotContains(t, w.requests(""), "DELETE /api/v1/streams/s-churn")
	require.Equal(t, []string{"metadata>metadata"}, cbPairs(w.events("edit", "edit-meta")))
	got := w.stream("s-rtmp")
	require.Equal(t, "soak-meta-a", got.Title)
	got = w.stream("s-vod")
	require.Equal(t, "en", *got.AudioLanguage)
	got = w.stream("abr-sw")
	require.Equal(t, "soak-en", got.Transcode.Watermark.Text)
	got = w.stream("s-udp")
	require.Equal(t, 10, got.Inputs[0].TimeoutSec)
	got = w.stream("s-srtl")
	require.False(t, got.Outputs.HTTPTS)
	got = w.stream("s-httpts")
	require.Empty(t, got.Layout)
	got = w.stream("abr-churn")
	require.Equal(t, 300, got.Transcode.Renditions[0].BitrateKbps, "the operation that gives the audio back edits the ladder")
	require.Equal(t, "image-a", w.mark())
	require.Equal(t, []string{"soak-denied-a"}, w.policy("soak-rules").DenyUserAgents)
	require.Equal(t, 10, w.config().Templates[0].Thumbnail.IntervalSec)
	require.Equal(t, "soak-denied-a", s.DeniedAgent())
	require.Equal(t, "en", s.AudioLanguage("s-vod"))

	// The language of another stream is its document's.
	require.Empty(t, s.AudioLanguage("s-udp"))
	require.Empty(t, s.AudioLanguage("no-such-stream"))
	o := w.options(1)
	french := "fr"
	o.Streams[2].AudioLanguage = &french
	require.Equal(t, "fr", NewScheduler(o).AudioLanguage(o.Streams[2].Name))
}

func TestLoadStateFails(t *testing.T) {
	for _, c := range []struct {
		refuse, answer, body string
		status               int // of the refusal; 0 is 404
		want                 string
	}{
		{refuse: "GET /api/v1/streams", want: "control: load the schedule's state: control: read the streams: http-4xx (status 404)"},
		{answer: "GET /api/v1/streams", body: "{", want: "control: load the schedule's state: control: read the streams: parse (status 200)"},
		{refuse: "GET /api/v1/config", want: "control: load the schedule's state: control: read the config: http-4xx (status 404)"},
		{answer: "GET /api/v1/config", body: "streams: [fixture-secret-in-a-broken-text", want: "control: load the schedule's state: control: read the config: parse"},
		{refuse: "GET /api/v1/assets/{name}", status: 503, want: "control: load the schedule's state: control: read the asset: http-5xx (status 503)"},
		{refuse: "GET /api/v1/assets/{name}", status: 403, want: "control: load the schedule's state: control: read the asset: http-4xx (status 403)"},
	} {
		w := cbNewWorld(t)
		if c.refuse != "" {
			w.refuse[c.refuse] = cmp.Or(c.status, http.StatusNotFound)
		} else {
			w.answer[c.answer] = c.body
		}
		s := NewScheduler(w.options(1))
		err := s.LoadState(w.ctx)
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		require.Equal(t, c.want, err.Error())
		require.NotContains(t, err.Error(), "fixture-secret")
		require.Equal(t, "off/a", s.word("edit-outputs"), "the state stays as it was")
	}

	// A server that cannot be reached.
	w := cbNewWorld(t)
	o := w.options(1)
	o.Viewer = NewClient("http://127.0.0.1:1", o.Viewer.User)
	err := NewScheduler(o).LoadState(w.ctx)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "127.0.0.1")
	// A run that ends while the state is read. The answer is held back until
	// LoadState has returned: a client may take one that comes with the end.
	w = cbNewWorld(t)
	returned := make(chan struct{})
	w.before["GET /api/v1/assets/{name}"] = func() {
		w.cancel()
		<-returned
	}
	err = NewScheduler(w.options(1)).LoadState(w.ctx)
	close(returned)
	require.ErrorIs(t, err, context.Canceled)

	// An asset that is not there yet, or another image: the first one's turn.
	w = cbNewWorld(t)
	delete(w.assets, "mark.png")
	s := w.scheduler(w.options(1))
	require.Equal(t, "a", s.word("asset-refresh"))
	w.operate(s, "asset-refresh")
	require.Equal(t, "image-b", w.mark())
	// A config without the policy and the template: the documents' values.
	w = cbNewWorld(t)
	w.answer["GET /api/v1/config"] = "version: 1\nstreams: []\n"
	s = w.scheduler(w.options(1))
	require.Equal(t, "10", s.word("template-rebuild"))
	require.Equal(t, "soak-denied-a", s.DeniedAgent())
}

func TestSchedSetThumbnail(t *testing.T) {
	const text = `# the soak's config
version: 1
users:
  - name: soak-editor
    password: "********" # masked
templates:
  - name: other
    thumbnail:
      interval_sec: 10
  - name: soak-edit # the one
    inputs:
      - url: copy://s-vod
    thumbnail:
      interval_sec: 10
streams: []
`
	out, err := schedSetThumbnail([]byte(text), 20)
	require.NoError(t, err)
	// One value changed, and nothing else: the masks and the comments stay.
	require.Equal(t, strings.Replace(text, "url: copy://s-vod\n    thumbnail:\n      interval_sec: 10", "url: copy://s-vod\n    thumbnail:\n      interval_sec: 20", 1), string(out))
	back, err := schedSetThumbnail(out, 10)
	require.NoError(t, err)
	require.Equal(t, text, string(back))

	for name, c := range map[string]struct{ from, want string }{
		"no thumbnail":   {"templates:\n  - name: soak-edit\n", "templates:\n  - name: soak-edit\n    thumbnail:\n      interval_sec: 20\n"},
		"a null one":     {"templates:\n  - name: soak-edit\n    thumbnail: null\n", "templates:\n  - name: soak-edit\n    thumbnail:\n      interval_sec: 20\n"},
		"no interval":    {"templates:\n  - name: soak-edit\n    thumbnail:\n      width: 320\n", "templates:\n  - name: soak-edit\n    thumbnail:\n      width: 320\n      interval_sec: 20\n"},
		"a quoted value": {"templates:\n  - name: soak-edit\n    thumbnail:\n      interval_sec: \"10\"\n", "templates:\n  - name: soak-edit\n    thumbnail:\n      interval_sec: 20\n"},
	} {
		out, err := schedSetThumbnail([]byte(c.from), 20)
		require.NoError(t, err, name)
		require.Equal(t, c.want, string(out), name)
	}
	for name, from := range map[string]string{
		"no such template":  "templates:\n  - name: other\n",
		"no templates":      "streams: []\n",
		"templates no list": "templates: 3\n",
		"no mapping":        "- 1\n",
		"an entry no map":   "templates:\n  - soak-edit\n",
		"empty":             "",
		"not YAML":          "templates: [fixture-secret-in-a-broken-text",
	} {
		_, err := schedSetThumbnail([]byte(from), 20)
		var ae *APIError
		require.ErrorAs(t, err, &ae, name)
		require.Equal(t, "control: edit the config: parse", err.Error(), name)
	}
}
