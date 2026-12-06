// Package publish holds the publishers that push to the server (RTMP, SRT,
// RTSP record) and the named slots the publish:// readers take them from
// (M6.5's R-TP14).
//
// Pumps. NewRTMP, NewTS and NewRTP each start one goroutine, the pump, that
// reads the transport (rtmp.ServerConn.ReadMedia; the gosrt conn's
// ReadPacket, never Read; RecordSource.ReadPacket) into a channel of
// PumpDepth units, stamping each unit's arrival (LastUnit). When the
// channel is full the pump stops reading: RTMP then holds the encoder (TCP
// loses nothing; the stream resumes late by the pause), while SRT and RTP
// lose what their own queues below the pump drop. The pump sends with a
// select on Close's done channel, so Close ends a pump blocked on a full
// channel as surely as one blocked in a read; Close closes done, then the
// transport, and never waits on the peer. The pump ends at Close or at the
// transport's end, whose error is the last Next result once the queued
// units are taken (io.EOF on a clean end). Every unit is the pump's own
// memory: RTMP payloads are ReadMedia's fresh allocations, and a TS pump
// copies each gosrt payload before decommissioning the packet (gosrt pools
// payloads). No goroutine but the pump reads a transport, so a reader that
// stops leaves no read in flight.
//
// TS. Each SRT payload is cut into whole 188-byte packets, the remainder
// carried to the next payload; at the start and after a hand-over the pump
// first finds a packet boundary (a sync byte with another a packet later).
// The pump tracks gosrt's sequence numbers: a gap in steady state is passed
// on and counted (Counters "seq_gaps"), never a resync. gosrt returns io.EOF
// once for an out-of-order packet it skipped, and at once, every time, on a
// closed conn, so only 64 in a row with no packet between end the pump.
//
// Slots. A Registry holds one slot per stream name. The publish:// reader
// Attaches (one reader per name, ErrAttached) saying whether its stream
// needs a token, and takes publishers with Slot.Next; the protocol side
// Offers each with its grant. A slot without a reader parks one publisher:
// a fresh offer for ParkTimeout, a publisher whose reader closed for
// ReparkTimeout (a rebuild); then it is closed with ErrNoReader and
// reported through OnExpire. A reader that closes re-parks its current
// publisher, which the next reader of the name continues with no new
// handshake. A reader whose stream needs a token closes, instead of taking,
// a publisher offered without one, so a tokenless publisher of a runtime
// stream, re-parked when a configured stream replaced it, is never adopted
// by it.
//
// Takeover. Busy is true while the current publisher sent within
// TakeoverIdle, and while a publisher is parked (its pump reads nothing, so
// its idle clock is paused); otherwise a newer offer replaces the current
// publisher, which is closed. An authorized offer with the parked
// publisher's non-empty token ID replaces it at once (a camera that
// reconnected during a rebuild); a current, sending publisher is never
// replaced by ID. Retire is the reaper's atomic idle test-and-set; a
// retired slot refuses offers and closes its publisher when its reader
// closes. RetireAbsent retires a name with no slot (a slot is made and
// kept, refusing offers), and Unretire clears either mark. A slot with
// neither reader nor publisher is removed, unless RetireAbsent keeps it.
//
// Hand-over. Slot.Next returns a handle of the publisher, whose Next stops
// at that slot's Close: a unit is the next reader's once the slot closed.
// When a publisher reaches a second reader, Slot.Next only signals it, and
// waits for the earlier reader's last Next to return:
//   - A TS or RTP pump, in its own goroutine, drops the unit in hand and
//     everything it queued, does its transport's discard and queues one
//     Unit{Resync: true} before what follows. The TS discard drops the
//     carried bytes and reads ahead, holding packets until the first read
//     slower than 1 ms (gosrt's queue was empty: what is held is kept, late
//     as RTMP's is) or 1024 packets and one more since the last gap
//     (gosrt's queue size: kept). Every sequence gap on the way (gosrt
//     dropped there, behind its full queue or for a loss inside it) drops
//     what was held before it and the read-ahead goes on, so the last gap
//     wins and what is kept is the newest contiguous run. The RTP
//     discard is RecordSource.DiscardQueued (Counters "discarded"). The
//     reader resyncs on the next PAT/PMT or key frame, never on stale media.
//   - An RTMP publisher drops nothing: the new reader first gets the codec
//     configuration (the last onMetaData message, as ReadMedia yields it
//     with "@setDataFrame" stripped, and the last video and audio sequence
//     headers) in force before the oldest unit it will read, then that unit
//     and the rest in order. Each queued unit carries the configuration it
//     was read under, so a codec change during a park replays the older
//     configuration for the older frames; the newer headers then follow in
//     the stream as they were sent.
//
// Locks. The registry has one mutex for its map and its slots' fields; each
// slot has a channel of capacity 1 for its parked publisher. OnExpire and
// publishers' Close are called with no lock held. An RTMP publisher's
// replay state is under its own small mutex, which the reader's Next takes
// and the pump never does.
//
// Nothing here logs. No error carries a stream name, a path or a token; a
// transport's end error is returned as the transport gave it, which may
// name an IP address. String, Format, LogValue and MarshalJSON carry none
// of these: publishers format as "publish.<protocol>" and units as
// "publish.Unit(<protocol>)".
package publish
