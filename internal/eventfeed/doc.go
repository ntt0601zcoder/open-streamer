// Package eventfeed is the live event feed behind GET /api/v1/events (M6b, R-CN12): the event
// bus's second handler, after the webhooks, fanned out to at most MaxSubs subscribers.
//
// Never blocking. Feed.Handle is called on the bus's goroutine. It holds Feed.mu, a leaf lock,
// for a copy into the ring and one select … default send per matching subscriber, and never
// waits: a subscriber whose live buffer (Buffer frames) is full is cut, which ends it, removes
// it and counts one overflow. Its Next is false at once from then on, and what its buffer held
// is never delivered; the client resumes from the last ID it read. The package starts no
// goroutine.
//
// Resuming. An event ID is "<boot>-<seq>" (internal/events), split at its last "-". The ring
// holds the last Ring events the feed handled, all of one boot (an event of another boot starts
// it again; an event whose ID does not split into a boot and a decimal seq is delivered live
// and never held). A subscription that resumes after lastID gets, before anything live:
//   - nothing, when lastID is "";
//   - the reset frame (Type Reset, ID "", Data "{}") and then only live events, when lastID
//     does not split, its boot is not the ring's, nothing is held, its seq is newer than the
//     newest held, or seq+1 is older than the oldest held, because then the feed cannot prove
//     nothing was missed and the client refetches everything;
//   - otherwise the held events after seq that its match takes, a snapshot copied under
//     Feed.mu at Subscribe, so no event falls between the replay and the live buffer. The
//     snapshot is outside the live buffer: a full replay never cuts the subscriber.
//
// Limits. At most MaxSubs subscriptions in all and MaxPerUser per user; beyond either,
// Subscribe is ErrFull. A subscription's slot is freed when it is closed, cut or the feed
// closes. After Feed.Close, Subscribe is ErrClosed, Handle does nothing and every Next is false.
//
// Nothing here logs, and a frame carries only what the bus encoded: the event's ID, its type and
// its events.Encode JSON, which holds no secret by construction (R-W6).
package eventfeed
