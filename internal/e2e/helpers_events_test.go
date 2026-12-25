package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// The event feed, GET /api/v1/events, as a console reads it.

// eventFeed is an open feed. A frame's data is kept as sent, for the
// scenarios that look for a secret in it.
type eventFeed struct {
	mu   sync.Mutex
	raw  []string
	evs  []events.Event
	errs []string // data lines that are no event
}

// openFeed opens the feed of the event types given (a types= list) as the
// viewer, and reads it until the test ends. It returns once the server has
// answered, which is after it subscribed the feed: every later event of
// those types is delivered.
func openFeed(t *testing.T, m *harness, types string) *eventFeed {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+m.addrs.API+"/api/v1/events?types="+types, nil)
	require.NoError(t, err)
	req.SetBasicAuth(viewerUser, viewerPW)
	res, err := sessLong.Do(req) //nolint:bodyclose // the reading goroutine closes it
	if err != nil {
		cancel()
		require.NoError(t, e2eScrubErr(err))
	}
	f, done := &eventFeed{}, make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = res.Body.Close() }()
		f.read(bufio.NewScanner(res.Body))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	require.Equal(t, http.StatusOK, res.StatusCode, "GET /api/v1/events")
	return f
}

// read parses the feed's frames until it ends. Every frame of the server
// has one data line.
func (f *eventFeed) read(sc *bufio.Scanner) {
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev events.Event
		err := json.Unmarshal([]byte(data), &ev)
		f.mu.Lock()
		f.raw = append(f.raw, data)
		if err != nil {
			f.errs = append(f.errs, err.Error())
		} else {
			f.evs = append(f.evs, ev)
		}
		f.mu.Unlock()
	}
}

// text is the data of every frame so far, one per line.
func (f *eventFeed) text() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.raw, "\n")
}

// all returns the events so far, in the order they came.
func (f *eventFeed) all(t *testing.T) []events.Event {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Empty(t, f.errs, "frames that hold no event")
	return slices.Clone(f.evs)
}

// wait waits until the feed holds n events, and returns them.
func (f *eventFeed) wait(t *testing.T, n int) []events.Event {
	t.Helper()
	var evs []events.Event
	pollUntil(t, serverWait, func() bool {
		evs = f.all(t)
		return len(evs) >= n
	}, "%d events on the feed", n)
	return evs
}
