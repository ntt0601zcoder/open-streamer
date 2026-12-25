package sessions

import (
	"encoding/json"
	"net/netip"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// countries is an Options.Country of 192.0.2.0/24 and how often it was
// asked, by address.
type countries struct {
	mu    sync.Mutex
	asked map[netip.Addr]int
}

func (c *countries) of(a netip.Addr) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asked == nil {
		c.asked = map[netip.Addr]int{}
	}
	c.asked[a]++
	if netip.MustParsePrefix("192.0.2.0/24").Contains(a) {
		return "VN"
	}
	return ""
}

func (c *countries) times(a string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked[netip.MustParseAddr(a)]
}

// A record and its events carry the country of the address, looked up once,
// when the session starts: a connection's, an inferred session's whatever
// its requests, and a publisher's.
func TestSessionCountry(t *testing.T) {
	c := &countries{}
	rec := &recorder{}
	s := New(Options{Events: runBus(t, rec), Country: c.of})

	conn := s.Open(playerOf(RTMP, false, "cam", "[::ffff:192.0.2.1]:5000"), Detail{}, nil)
	pub := playerOf(SRT, false, "cam", "192.0.2.2:5000")
	pub.Publish = true
	publisher := s.OpenPublish(pub, nil)
	viewer := inferred(t, s, playerOf(HLS, false, "cam", "192.0.2.3:0"), "ua")
	for range 5 {
		assert.Same(t, viewer, inferred(t, s, playerOf(HLS, false, "cam", "192.0.2.3:0"), "ua"))
		viewer.Add(100)
	}
	away := s.Open(playerOf(RTSP, false, "cam", "203.0.113.1:5000"), Detail{}, nil)

	want := map[string]string{conn.ID(): "VN", publisher.ID(): "VN", viewer.ID(): "VN", away.ID(): ""}
	recs, _ := s.List(Filter{})
	require.Len(t, recs, len(want))
	for _, r := range recs {
		assert.Equal(t, want[r.ID], r.Country, "%s", r.Output)
	}
	for _, x := range []*Session{conn, publisher, viewer, away} {
		x.Close()
	}
	rec.wait(t, 2*len(want))
	for _, ev := range rec.all() {
		var got events.Session
		switch d := ev.Data.(type) {
		case events.Session:
			got = d
		case events.SessionEnd:
			got = d.Session
		}
		assert.Equal(t, want[got.ID], got.Country, "%s of %s", ev.Type, got.Output)
	}
	for _, a := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "203.0.113.1"} {
		assert.Equal(t, 1, c.times(a), "lookups of %s", a)
	}
}

// An unknown country is left out of a record and of an event, and so is
// every country without a lookup.
func TestSessionCountryAbsent(t *testing.T) {
	s, _, _ := newTest(t, nil)
	x := s.Open(playerOf(RTMP, false, "cam", "192.0.2.1:5000"), Detail{}, nil)
	r, ok := s.Get(x.ID())
	require.True(t, ok)
	for _, v := range []any{r, x.data(), events.Refusal{}} {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "country")
	}
}

// session.refused names the country too, of a refusal of a limit and of
// the gate.
func TestRefusalCountry(t *testing.T) {
	c := &countries{}
	rec := &recorder{}
	s := New(Options{Events: runBus(t, rec), Country: c.of, Lookup: func(served string) (Info, bool) {
		return Info{Stream: served, PlayAuth: true}, true
	}})
	s.Configure(Settings{Limits: Limits{PerStream: 1}})
	g := playerOf(RTMP, false, "cam", "192.0.2.1:5000")
	take(t, s, g, 1)
	full(t, s, g)
	_, err := s.Authorize(Request{Output: RTMP, Served: "cam", Remote: g.Remote})
	require.ErrorIs(t, err, ErrForbidden)
	rec.wait(t, 2)
	evs := rec.of(events.SessionRefused.Type())
	require.Len(t, evs, 2)
	for _, ev := range evs {
		assert.Equal(t, "VN", ev.Data.(events.Refusal).Country)
	}
}
