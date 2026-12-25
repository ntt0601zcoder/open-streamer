package api

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// pathEvents is the live event feed's route (R-CN12).
const pathEvents = "/api/v1/events"

// FeedFrame is one frame of the event feed: an event's ID, its type and
// its events.Encode JSON. A reset has ID "", Type "reset" and Data "{}":
// the resume point is from another boot or older than the feed holds, and
// the client refetches everything.
type FeedFrame struct {
	ID, Type string
	Data     []byte
}

// FeedSub is one subscription to the event feed.
type FeedSub interface {
	// Next returns the next frame, waiting for it. It is false when ctx
	// ends, which loses no frame, or when the subscription ended (the
	// feed closed, or the subscriber fell behind), which is final.
	Next(ctx context.Context) (FeedFrame, bool)
	// Close ends the subscription; the handler calls it once.
	Close()
}

// Feed is the server's event feed (internal/eventfeed, adapted by the
// server).
type Feed interface {
	// Subscribe opens a subscription of the user to the events match takes,
	// resuming after lastID ("" for none). Beyond the feed's limits it is
	// ErrFeedFull.
	Subscribe(user string, match func(events.Type) bool, lastID string) (FeedSub, error)
}

// ErrFeedFull is Feed.Subscribe's error when too many feeds are open, in
// all or for the user: answered 503 with Retry-After 5.
var ErrFeedFull = errors.New("api: event feed full")

// The feed's limits on what a client sends.
const (
	// maxLastID bounds a resume point: an event ID is "<boot>-<seq>", far
	// shorter.
	maxLastID = 64
	// feedWriteWait is the write deadline set before each write of the
	// feed, in place of the listener's WriteTimeout (R-CN12).
	feedWriteWait = 30 * time.Second
	// maxTypes bounds the entries of types. The match closure runs on the
	// event bus goroutine for every event and every subscriber, so its
	// cost must stay small however much a client sends. At the time of
	// writing there are 25 event types, 10 families and "*", 36 distinct
	// patterns at most, so 64 leaves room to grow while a list of
	// everything, even with repeats, is still accepted.
	maxTypes = 64
)

// eventsQuery reads the feed's query: types, a comma list of
// events.ValidPattern patterns ("*" when absent or empty, which leaves out
// the opt-in families), and last_id, each at most once; the resume point
// is last_id when it is sent, else the Last-Event-ID header. On false it
// has answered.
func eventsQuery(w http.ResponseWriter, r *http.Request) (match func(events.Type) bool, lastID string, ok bool) {
	bad := func(msg string) (func(events.Type) bool, string, bool) {
		writeError(w, http.StatusBadRequest, codeBadRequest, msg, nil)
		return nil, "", false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("the query cannot be parsed")
	}
	patterns := []string{"*"}
	lastID = r.Header.Get("Last-Event-ID")
	// The keys in order, the unknown ones first: a query wrong in two
	// ways always gets the same answer.
	keys := slices.Sorted(maps.Keys(q))
	for _, key := range keys {
		if key != "types" && key != "last_id" {
			return bad("the query takes only types and last_id")
		}
	}
	for _, key := range keys {
		vals := q[key]
		if len(vals) != 1 {
			return bad("each query key may appear once")
		}
		v := vals[0]
		switch key {
		case "types":
			if v == "" {
				continue
			}
			// Counted before the split, so a huge list is refused before
			// it is split into entries or any entry is validated
			// (url.ParseQuery has copied the value already). The message
			// never quotes the input (M-18).
			if strings.Count(v, ",") >= maxTypes {
				return bad("types: at most " + strconv.Itoa(maxTypes) + " entries")
			}
			patterns = strings.Split(v, ",")
			for i, p := range patterns {
				if !events.ValidPattern(p) {
					// The entry is never quoted (M-18).
					return bad("types: entry " + strconv.Itoa(i+1) + " is not an event type or family")
				}
			}
			// Repeats add nothing to the match; order is kept.
			seen := make(map[string]struct{}, len(patterns))
			patterns = slices.DeleteFunc(patterns, func(p string) bool {
				if _, dup := seen[p]; dup {
					return true
				}
				seen[p] = struct{}{}
				return false
			})
		case "last_id":
			lastID = v
		}
	}
	if len(lastID) > maxLastID {
		return bad("last_id is not an event ID")
	}
	return func(t events.Type) bool {
		for _, p := range patterns {
			if events.Match(p, t) {
				return true
			}
		}
		return false
	}, lastID, true
}

// streamEvents is GET /api/v1/events (R-CN12): a text/event-stream of the
// events the query takes, a heartbeat every timing.heartbeat, until the
// client goes, the subscription ends, or, at a heartbeat, the users set in
// force is no longer the one the request was let in by. It starts no
// goroutine: Next waits under a context that ends at the next heartbeat.
func (a *API) streamEvents(w http.ResponseWriter, r *http.Request) {
	if a.opt.Feed == nil {
		writeError(w, http.StatusNotFound, codeNotFound, "no event feed", nil)
		return
	}
	match, lastID, ok := eventsQuery(w, r)
	if !ok {
		return
	}
	info := sessionOf(r)
	sub, err := a.opt.Feed.Subscribe(info.user, match, lastID)
	switch {
	case errors.Is(err, ErrFeedFull):
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "too many event feeds are open", nil)
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the event feed is unavailable", nil)
		return
	}
	defer sub.Close()

	rc := http.NewResponseController(w)
	// Belt and braces: net/http already clears the read deadline of a GET
	// with no body once it is read (Go 1.26.11 and 1.27.2), so the
	// listener's ReadTimeout cannot end the request's context; this keeps
	// it so should that change. A writer that cannot (a test's recorder)
	// has none to clear.
	_ = rc.SetReadDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	write := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(feedWriteWait))
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	_ = rc.SetWriteDeadline(time.Now().Add(feedWriteWait))
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}

	ctx := r.Context()
	beat := a.timing.heartbeat
	for {
		wait, cancel := context.WithTimeout(ctx, beat)
		for {
			f, ok := sub.Next(wait)
			if !ok {
				break
			}
			if !write(frameBytes(f)) {
				cancel()
				return
			}
			if wait.Err() != nil {
				// The heartbeat is due: steady traffic must not put off
				// the users check.
				break
			}
		}
		expired := wait.Err() != nil
		cancel()
		switch {
		case ctx.Err() != nil, !expired:
			// The client went, or the subscription ended.
			return
		case a.opt.Users() != info.users:
			// The users were replaced: the stream ends, and the client
			// signs in again against the set in force.
			return
		case info.signIn != nil && !a.signIns.Touch(*info.signIn):
			// The sign-in the stream was opened by ended: signed out, or
			// past a limit. While it lives, the open stream is a use of it.
			return
		case !write([]byte(": keep-alive\n\n")):
			return
		}
	}
}

// frameBytes is the text/event-stream form of f: an id line unless it is
// a reset, the event line, and one data line per line of the data.
func frameBytes(f FeedFrame) []byte {
	var b bytes.Buffer
	if f.ID != "" {
		b.WriteString("id: " + f.ID + "\n")
	}
	b.WriteString("event: " + f.Type + "\n")
	for line := range bytes.SplitSeq(f.Data, []byte("\n")) {
		b.WriteString("data: ")
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}
