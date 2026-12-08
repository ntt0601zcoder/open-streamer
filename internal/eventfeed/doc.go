// Package eventfeed is the live event feed behind GET /api/v1/events (M6b, R-CN12): the event
// bus's second handler, after the webhooks, fanned out to at most MaxSubs subscribers.
//
// Never blocking. Feed.Handle is called on the bus's goroutine. It holds Feed.mu, a leaf lock (a
// subscriber's match, called under it, must not call back into the feed), for a copy into the
// ring and one select … default send per matching subscriber, and never waits: a subscriber
// whose live buffer (Buffer frames) is full is cut, which ends it, removes it and counts one
// overflow. Its Next is false at once from then on, and what its buffer held is never
// delivered; the client resumes from the last ID it read. The package starts no goroutine.
//
// Resuming. An event ID is "<boot>-<seq>" (internal/events), split at its last "-". The ring
// holds the last Ring events the feed handled, all of one boot (an event of another boot starts
// it again; an event whose ID does not split into a boot and a decimal seq is delivered live
// and never held). A subscription that resumes after lastID gets, before anything live:
//   - nothing, when lastID is "";
//   - the reset frame (Type Reset, ID "", Data "{}") and then only live events, when lastID
//     does not split, its boot is not the ring's, nothing is held, its seq is newer than the
//     newest held, or its seq is older than the last event pushed out of the ring, because then
//     the feed cannot prove nothing was missed and the client refetches everything (a seq the
//     bus dropped is no reason: every event handled after the last one evicted is held);
//   - otherwise the held events after seq that its match takes, a snapshot copied under
//     Feed.mu at Subscribe, so no event falls between the replay and the live buffer. The
//     snapshot is outside the live buffer: a full replay never cuts the subscriber.
//
// Limits. At most MaxSubs subscriptions in all and MaxPerUser per named user; beyond either,
// Subscribe is ErrFull. The user "" (every client when auth is off) has only the MaxSubs cap. A
// subscription's slot is freed when it is closed, cut or the feed closes. After Feed.Close,
// Subscribe is ErrClosed, Handle does nothing and every Next is false.
//
// Shutdown. The server announces server.stopping and then closes the feed at once, before the
// API stops. The bus delivers asynchronously and Close drops every frame not yet read, so
// server.stopping usually never reaches a feed client: the client sees its stream end (a drop),
// not the event. Clients treat a drop as a reason to reconnect, which covers a stop.
//
// Nothing here logs, and a frame carries only what the bus encoded: the event's ID, its type and
// its events.Encode JSON, which holds no secret by construction (R-W6).
package eventfeed
