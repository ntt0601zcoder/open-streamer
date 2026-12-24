package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/pkg/hls"
	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

// The stream's lead over the clock across input switches. An input that
// takes over hands over a backlog at once, and until v2.0.3 the stream ran a
// backlog further ahead of arrival at every switch: the segmented outputs
// list a segment only once its wall time has passed, so after some switches
// they listed fewer and fewer segments, and then none (404).

const (
	leadBacklog = 2 * time.Second // what an origin sends at once to each request
	leadWindow  = 6               // segments in the live window, the default
)

// backlogOrigin serves a TS fixture as an endless HTTP-TS body to each
// request: its first leadBacklog at once, the rest at the pace of its PCRs,
// pass after pass with 100 ms between two (a pass's pictures are shown for a
// little longer than its PCRs span).
func backlogOrigin(t *testing.T, data []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		rc := http.NewResponseController(w)
		const chunk = 7 * mpegts.PacketSize
		due := time.Now().Add(-leadBacklog) // when the pass's first packet is due
		for {
			first, reached := int64(-1), int64(0)
			for off := 0; off < len(data); off += chunk {
				part := data[off:min(off+chunk, len(data))]
				for p := 0; p+mpegts.PacketSize <= len(part); p += mpegts.PacketSize {
					if pcr, ok := pcrOf(part[p : p+mpegts.PacketSize]); ok {
						if first < 0 {
							first = pcr
						}
						reached = max(reached, pcr-first)
					}
				}
				if d := time.Until(due.Add(media.ToDuration(reached))); d > 0 {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(d):
					}
				}
				if _, err := w.Write(part); err != nil {
					return
				}
				if rc.Flush() != nil {
					return
				}
			}
			due = due.Add(media.ToDuration(reached) + 100*time.Millisecond)
		}
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections() // the pulls hold their requests open
		srv.Close()
	})
	return srv.URL + "/live.ts"
}

// leadWatch polls the three segmented outputs of a stream every 250 ms and
// keeps what each answered.
type leadWatch struct {
	cancel context.CancelFunc
	done   chan struct{}
	urls   [3]string // HLS-TS, HLS fMP4 (the video playlist), DASH

	mu     sync.Mutex
	polls  int
	failed []string // the polls that were not answered 200, or not parsed
	least  [3]int   // the fewest segments each listed
	last   [3]int   // what each listed at the last poll
}

func watchLead(t *testing.T, m *harness, name string) *leadWatch {
	t.Helper()
	base := m.live(name)
	ctx, cancel := context.WithCancel(context.Background())
	w := &leadWatch{cancel: cancel, done: make(chan struct{}), least: [3]int{leadWindow, leadWindow, leadWindow}}
	w.urls = [3]string{m.url(stream.OutHLS, name), cmafPlaylists(t, base)[0], m.url(stream.OutDASH, name)}
	go func() {
		defer close(w.done)
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			w.poll(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(w.end)
	return w
}

func (w *leadWatch) end() {
	w.cancel()
	<-w.done
}

func (w *leadWatch) poll(ctx context.Context) {
	var got [3]int
	var failed []string
	for i, u := range w.urls {
		n, err := leadListed(ctx, u, i == 2)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failed = append(failed, fmt.Sprintf("%s: %s: %v", time.Now().Format("15:04:05.000"), srvFormats[i].name, err))
		}
		got[i] = n
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.polls++
	w.failed = append(w.failed, failed...)
	w.last = got
	for i, n := range got {
		w.least[i] = min(w.least[i], n)
	}
}

// state is the watch so far.
func (w *leadWatch) state() (polls int, failed []string, least, last [3]int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.polls, append([]string(nil), w.failed...), w.least, w.last
}

// leadListed is the number of video segments a playlist or an MPD lists.
func leadListed(ctx context.Context, u string, mpd bool) (int, error) {
	body, err := leadGet(ctx, u)
	if err != nil {
		return 0, err
	}
	if !mpd {
		pl, err := hls.ParseMedia(body)
		return len(pl.Segments), err
	}
	m, err := dash.Parse(body)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range m.Periods {
		n += len(leadVideo(p))
	}
	return n, nil
}

func leadGet(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", res.StatusCode)
	}
	return body, nil
}

// leadVideo is the video segments of a period, and leadSpan its video
// template.
func leadVideo(p dash.Period) []dash.Seg {
	if tpl := leadTemplate(p); tpl != nil && tpl.Timeline != nil {
		return tpl.Timeline.Resolve()
	}
	return nil
}

func leadTemplate(p dash.Period) *dash.SegmentTemplate {
	for _, as := range p.AdaptationSets {
		if as.ContentType != "video" && !strings.HasPrefix(as.MimeType, "video/") {
			continue
		}
		if as.SegmentTemplate != nil {
			return as.SegmentTemplate
		}
		for _, r := range as.Representations {
			if r.SegmentTemplate != nil {
				return r.SegmentTemplate
			}
		}
	}
	return nil
}

// TestInputSwitchLeadBounded: a stream on two HTTP-TS inputs whose origins
// send 2 s at once to each request is switched 20 times by the API. Every
// switch to input 1 opens it anew, so it hands over a backlog; input 0, which
// goes on reading beside it, takes over at a key with none. On the way no
// playlist and no MPD is ever answered other than 200 with segments in it.
// At the end HLS-TS, HLS fMP4 and DASH list the window less one segment at
// most: the stream is no further ahead of the clock than the second
// (media.MaxAnchorLead) a new input may start ahead, though ten backlogs
// were handed over. Before the fix it was 2 s further ahead at each of them,
// and listed nothing from the sixth on. The program date-times are never in
// the future and never step back, and the DASH periods do not overlap.
func TestInputSwitchLeadBounded(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	data := fixtureBytes(t, "h264_aac.ts")
	cam := spec.Stream{
		Name:    "cam",
		Inputs:  []spec.Input{{URL: backlogOrigin(t, data)}, {URL: backlogOrigin(t, data)}},
		Outputs: &spec.Outputs{HLS: true, DASH: true},
	}
	hookCreate(t, m, cam)
	m.running(t, "cam")
	// Both inputs open at the start and the first to deliver is active.
	if m.status(t, "cam").ActiveInput != 0 {
		require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, activate(t, m, "cam", 0).code)
	}
	onInput(t, m, 0, -1, 15*time.Second)
	m.listed(t, "cam", 3)
	before := m.status(t, "cam")
	watch := watchLead(t, m, "cam")

	const switches = 20
	for i := range switches {
		to, pin := 1, 1
		if i%2 == 1 {
			to, pin = 0, -1 // nothing ranks above input 0: no pin is left
		}
		require.Equal(t, http.StatusAccepted, activate(t, m, "cam", to).code, "switch %d, to input %d", i+1, to)
		onInput(t, m, to, pin, 15*time.Second)
		time.Sleep(2 * time.Second)
	}
	st := m.status(t, "cam")
	sameGeneration(t, before, st)
	assert.GreaterOrEqual(t, st.Switches, uint64(switches), "input switches")

	// The window fills with whole segments again, 2 s each.
	var last [3]int
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, _, _, last = watch.state()
		if min(last[0], last[1], last[2]) >= leadWindow-1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	watch.end()
	polls, failed, least, _ := watch.state()
	t.Logf("%d polls; the fewest segments listed: %s %d, %s %d, %s %d; at the end: %v",
		polls, srvFormats[0].name, least[0], srvFormats[1].name, least[1], srvFormats[2].name, least[2], last)
	assert.Empty(t, failed, "the polls that failed")
	for i, f := range srvFormats {
		assert.Positive(t, least[i], "%s listed no segment at some poll", f.name)
		assert.GreaterOrEqual(t, last[i], leadWindow-1, "%s lists the window at the end", f.name)
	}

	if t.Failed() {
		return
	}

	// Program date-times: none in the future, and none before the end of
	// the segment before it.
	now := time.Now()
	pl := mediaPlaylist(t, m.url(stream.OutHLS, "cam"))
	doc := mpd(t, m.live("cam"))
	require.NotEmpty(t, pl.Segments)
	var end time.Time
	for i, s := range pl.Segments {
		if s.ProgramDateTime.IsZero() {
			end = end.Add(s.Duration)
			continue
		}
		if !end.IsZero() {
			assert.GreaterOrEqual(t, s.ProgramDateTime.Sub(end), -2*time.Millisecond, "segment %d starts before the one before it ends", i)
		}
		end = s.ProgramDateTime.Add(s.Duration)
	}
	require.False(t, end.IsZero(), "the playlist has program date-times")
	assert.LessOrEqual(t, end.Sub(now), 100*time.Millisecond, "the last segment's program date-time is in the future")

	// DASH: a period's listed video ends where the next period starts, or
	// before.
	require.NotEmpty(t, doc.Periods)
	for i := 1; i < len(doc.Periods); i++ {
		p, next := doc.Periods[i-1], doc.Periods[i]
		require.Greater(t, time.Duration(next.Start), time.Duration(p.Start), "period %d starts after period %d", i, i-1)
		tpl, segs := leadTemplate(p), leadVideo(p)
		if tpl == nil || len(segs) == 0 || tpl.Timescale == 0 {
			continue
		}
		s := segs[len(segs)-1]
		ticks := float64(s.T+s.D) - float64(tpl.PresentationTimeOffset)
		over := time.Duration(p.Start) + time.Duration(ticks/float64(tpl.Timescale)*float64(time.Second)) - time.Duration(next.Start)
		assert.LessOrEqual(t, over, 2*time.Millisecond, "period %d's video runs into period %d", i-1, i)
	}
}
