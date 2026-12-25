package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/console"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/eventfeed"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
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
// console handler (R-CN3), the documentation's to the docs handler (R-DC8),
// and every other path to a, whose wrapper (CORS, auth, the request
// counter, the log) is then the only way in to an API route. Both are
// routed before that wrapper, so neither is counted or logged by it, asks
// for a login or sends a CORS header. The console's site is
// Options.ConsoleSite, the embedded one when nil; the docs' is built by
// Options.DocsSite, buildDocs when nil, on the first request that needs it.
//
// Each has its switch, and the two are independent (R-DC12). With
// server.api.console false the console's paths are the API's, so "/",
// "/console" and "/console/…" answer as any path no route has, and
// nothing of the console, its headers included, is sent. With
// server.api.docs false the same holds for "/docs" and "/docs/…", and the
// site is never built. With both false apiHandler returns a itself. The
// keys are read once, from the section the process started with: a change
// is restart_required.
func (s *Server) apiHandler(a http.Handler) http.Handler {
	consoleOn, docsOn := s.started.ConsoleOn(), s.started.DocsOn()
	if !consoleOn && !docsOn {
		return a
	}
	var con, doc http.Handler
	if consoleOn {
		con = console.Handler(console.Options{Site: s.consoleSite})
	}
	if docsOn {
		site := s.docsSite
		if site == nil {
			site = buildDocs
		}
		doc = docsite.Handler(site)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case con != nil && isConsolePath(p):
			con.ServeHTTP(w, r)
		case doc != nil && isDocsPath(p):
			doc.ServeHTTP(w, r)
		default:
			a.ServeHTTP(w, r)
		}
	})
}

// handleEvent is the bus's handler: each event goes to the webhooks, then
// to the feed. Neither blocks: the webhooks queue it, and the feed cuts a
// subscriber whose live buffer is full.
func (s *Server) handleEvent(ev events.Event, body []byte) {
	s.hooks.Handle(ev, body)
	s.feed.Handle(ev, body)
}

// corsOptions maps the server.api.cors block to the API's (R-CN5), resolved
// first: the defaults filled in, so MaxAgeSec is never nil.
func corsOptions(c config.CORS) api.CORS {
	c = c.Resolved()
	return api.CORS{
		Origins:     c.Origins,
		Methods:     c.Methods,
		Headers:     c.Headers,
		Expose:      c.ExposeHeaders,
		Credentials: c.Credentials,
		MaxAgeSec:   *c.MaxAgeSec,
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
