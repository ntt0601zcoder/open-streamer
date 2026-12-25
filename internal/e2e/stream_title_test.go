package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// TestStreamTitleEdit: with a reader on every output of cam and a push,
// its title, description and tags are set by a stream PUT, changed by hand
// in the file and reloaded, and cleared. Each answer is "metadata", the
// list and the status carry the texts at once, and no session, no push and
// no frame is touched. A restart brings them back from the file.
func TestStreamTitleEdit(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	cam := m.camAndSink(t)
	r := openRow(t, m, "cam", outputRowOpt{watch: stream.OutHLS})
	before := m.status(t, "cam")
	shows := func(m *harness, title string, tags ...string) {
		t.Helper()
		st := m.status(t, "cam")
		assert.Equal(t, title, st.Title)
		assert.Equal(t, tags, st.Tags)
		code, body := m.get(t, "/api/v1/streams")
		require.Equal(t, http.StatusOK, code)
		var list struct {
			Streams []spec.Stream `json:"streams"`
		}
		require.NoError(t, json.Unmarshal(body, &list))
		require.Equal(t, "cam", list.Streams[0].Name)
		assert.Equal(t, title, list.Streams[0].Title)
		assert.Equal(t, tags, list.Streams[0].Tags)
	}

	sleepUntil(r.start.Add(apiEdit))
	titled := cam.Clone()
	titled.Title = "Kênh Thể thao 1 📺"
	titled.Description = "Nguồn: đài phát.\nLiên hệ: phòng kỹ thuật."
	titled.Tags = []string{"thể thao", "HD"}
	putApplied(t, m, titled, "metadata")
	r.edited()
	shows(m, titled.Title, "thể thao", "HD")

	m.handEdit(t, func(text string) string { return replaceOnce(t, text, "Kênh Thể thao 1", "Kênh Thể thao 2") })
	assert.Equal(t, []stream.Outcome{{Name: "cam", Applied: "metadata"}, {Name: "sink", Applied: "unchanged"}}, m.reload(t).Streams)
	r.edited()
	titled.Title = "Kênh Thể thao 2 📺"
	shows(m, titled.Title, "thể thao", "HD")

	sleepUntil(r.start.Add(2 * apiEdit))
	putApplied(t, m, cam, "metadata")
	r.edited()
	shows(m, "")
	putApplied(t, m, titled, "metadata")
	r.edited()

	after := m.status(t, "cam")
	assert.Equal(t, before.Generation, after.Generation)
	assert.Zero(t, after.Rebuilds+after.Restarts)
	r.settled(t)
	r.end(t)
	assertUninterrupted(t, r)

	// The row deleted cam: it is made again, and read back after a restart.
	code, applied := m.put(t, titled)
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, "created", applied)
	m.stop()
	m2 := startServer(t, m.path)
	shows(m2, titled.Title, "thể thao", "HD")
	var got spec.Stream
	for _, sp := range m2.srv.Manager().List() {
		if sp.Name == "cam" {
			got = sp
		}
	}
	assert.True(t, got.SameMetadata(titled), "%+v", got)
}
