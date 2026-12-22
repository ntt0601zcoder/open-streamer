// Package dvr records a stream's packaged CMAF segments to disk and serves
// them back as time-shifted HLS and DASH (M6.2).
//
// # On-disk format (R-DV7)
//
// A recording is a directory. Its media lives in chunks, each named by its
// first segment's seq as 20 decimal digits:
//
//   - <id>.dat holds init segments and parts, appended;
//   - <id>.idx holds records, appended;
//   - <id>.sum, once the chunk is sealed, is its JSON summary, written
//     atomically.
//
// A record is 4 bytes of big-endian body length, 4 bytes of big-endian
// CRC-32 (IEEE) of the body, and the body as JSON. A body is 2 bytes to
// 1 MiB and decodes to a kind this version knows, by its "t": h (header),
// p (period), k (track of a period, with its init's span in .dat),
// s (segment, with its parts' spans) and y (sync marker). Anything else
// is torn, whatever its CRC. A chunk's first record is its header, which
// names the format version and the chunk's first seq;
// a new record kind raises the version, and a chunk whose version is above
// this build's is never recovered, truncated or deleted (errNewer).
//
// Every record is checked against the ones before it: a segment's seq
// follows the chunk's previous one, its period and its parts' tracks have
// their records earlier in the chunk, each track's part numbers rise, and
// every span lies in .dat. A record that breaks any of these is torn too,
// so an index that loads is one the later tasks can trust.
//
// An optional field needs no version: a reader ignores what it does not
// know, and reads what is absent as its zero value. Those added since
// v2.0.0 are "idr" and "name" of a k record, the label of the ladder's
// rendition, "target" of an s record, and "open" of a part.
//
// # Periods and renditions
//
// A period is one hub epoch of one session, recorded with one choice of
// the ladder's renditions (Session.Renditions). Feed.SetRenditions changes
// the choice at the next segment, which starts a new period: seq, the wall
// and the numbers of the parts run on.
//
// # Crash safety (R-DV8)
//
// Writes are appends: the part bytes to .dat, then the record to .idx. A
// sync fsyncs .dat, appends a y marker, and fsyncs .idx, so everything
// before the last marker is durable. Recovery, for a chunk without a
// summary, reads records until one is torn or names bytes past the end of
// .dat, checks the CRC of every span named after the last marker, truncates
// both files after the last good record, deletes a chunk left without a
// segment, and seals the rest. Recovering a recovered chunk changes nothing.
//
// # Retention (R-DV14)
//
// A sweep moves a recording's floor past every segment that ended before
// now minus its retention hours, then past the oldest sealed chunks while
// what is listed exceeds its size cap; the open chunk is never retired.
// Nothing below the floor is listed. A chunk wholly below it is deleted
// once its grace has passed, by removing .idx, then .dat, then .sum: a
// delete cut short leaves either an intact sealed chunk or a summary with
// no index, which gives counters only, so nothing is ever taken for a
// crashed chunk. The newest summary stays as the counters' witness until
// state.json, or a newer summary, is at or above it. A delete writes
// nothing, so a full disk never stops retention.
package dvr
