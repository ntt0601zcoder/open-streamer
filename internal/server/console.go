package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/console"
	"github.com/ntt0601zcoder/open-streamer/internal/eventfeed"
	"github.com/ntt0601zcoder/open-streamer/internal/events"
)

// consolePrefix is the path the embedded console is served under (R-CN3).
const consolePrefix = "/console/"

// isConsolePath reports whether the API listener's request path p is the
// console's: "/" (a redirect), "/console" (a redirect) and "/console/…".
// Every other path, every API route included, is the API's. p is the
// request's path as received, never cleaned: a "/console/../api/…" stays
// the console's, which refuses it (a ".." segment is a 404 there).
func isConsolePath(p string) bool {
	return p == "/" || p == strings.TrimSuffix(consolePrefix, "/") || strings.HasPrefix(p, consolePrefix)
}

// apiHandler is the API listener's handler: the console's paths go to the
// console handler (R-CN3) and every other path to a, whose wrapper (CORS,
// auth, the request counter, the log) is then the only way in to an API
// route. The console is routed before that wrapper, so it is neither
// counted nor logged by it. The console's site is Options.ConsoleSite, the
// embedded one when nil.
func (s *Server) apiHandler(a http.Handler) http.Handler {
	con := console.Handler(console.Options{Site: s.consoleSite})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isConsolePath(r.URL.Path) {
			con.ServeHTTP(w, r)
			return
		}
		a.ServeHTTP(w, r)
	})
}

// handleEvent is the bus's handler: each event goes to the webhooks, then
// to the feed. Neither blocks: the webhooks queue it, and the feed cuts a
// subscriber whose live buffer is full.
func (s *Server) handleEvent(ev events.Event, body []byte) {
	s.hooks.Handle(ev, body)
	s.feed.Handle(ev, body)
}

// corsOptions maps the resolved server.api.cors block to the API's (R-CN5).
// c is from config.Server.Resolved, which always sets MaxAgeSec; a nil one
// would be the default 600 there, and is 600 here too.
func corsOptions(c config.CORS) api.CORS {
	maxAge := 600
	if c.MaxAgeSec != nil {
		maxAge = *c.MaxAgeSec
	}
	return api.CORS{
		Origins:     c.Origins,
		Methods:     c.Methods,
		Headers:     c.Headers,
		Expose:      c.ExposeHeaders,
		Credentials: c.Credentials,
		MaxAgeSec:   maxAge,
	}
}

// feedAdapter is the eventfeed.Feed as the API's Feed. It changes nothing
// of the feed's behaviour: ErrFull becomes api.ErrFeedFull, and any other
// error (ErrClosed, once the stop has begun) is passed on as it is.
type feedAdapter struct{ f *eventfeed.Feed }

// Subscribe opens a subscription of the feed.
func (a feedAdapter) Subscribe(user string, match func(events.Type) bool, lastID string) (api.FeedSub, error) {
	sub, err := a.f.Subscribe(user, match, lastID)
	switch {
	case errors.Is(err, eventfeed.ErrFull):
		return nil, api.ErrFeedFull
	case err != nil:
		return nil, err
	}
	return feedSub{sub}, nil
}

// feedSub is an eventfeed.Sub as an api.FeedSub. Next is the Sub's, frame
// for frame (its contract is the one api.streamEvents relies on); only the
// frame's form changes.
type feedSub struct{ s *eventfeed.Sub }

// Next returns the Sub's next frame as an api.FeedFrame.
func (s feedSub) Next(ctx context.Context) (api.FeedFrame, bool) {
	fr, ok := s.s.Next(ctx)
	if !ok {
		return api.FeedFrame{}, false
	}
	if fr.Type == eventfeed.Reset {
		return api.FeedFrame{ID: "", Type: string(eventfeed.Reset), Data: []byte("{}")}, true
	}
	return api.FeedFrame{ID: fr.ID, Type: string(fr.Type), Data: fr.Data}, true
}

// Close ends the subscription.
func (s feedSub) Close() { s.s.Close() }
