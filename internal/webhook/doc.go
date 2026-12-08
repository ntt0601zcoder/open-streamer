// Package webhook delivers the event bus's events to the configured
// targets: HTTP receivers and local files.
//
// Delivery (R-W10). A batch of 1 to batch_max events is one POST whose
// body is the JSON array of the events, with Content-Type
// application/json, User-Agent openstreamer/<version> and the target's
// headers. With a secret, X-OpenStreamer-Timestamp holds the unix
// seconds and X-OpenStreamer-Signature is sha256=<hex HMAC-SHA256(secret,
// timestamp + "." + body)>. timeout_sec bounds each attempt whole. A 2xx
// is delivered. 400, 413, 415 and 422 reject the batch, which is dropped
// and counted. Everything else is retried after a backoff of 1 s that
// doubles up to 60 s and starts again at 1 s after a success or an edit of
// the target (a new worker): other statuses, timeouts, transport errors
// and redirects, which are never followed. A batch gets
// at most max_attempts attempts (20 by default), retried as it was; after
// the last one fails it is dropped and counted, and the next batch is
// tried after the backoff. File targets follow the same loop.
//
// Queues and the guarantee (R-W11). Each enabled target has one FIFO
// queue of at most queue encoded events. When it is full, the oldest
// events not in flight are dropped; when every queued event is in flight,
// the new one is. The batch in flight is pinned at the head until it is
// delivered or rejected. Delivery is at least once while the process runs
// and the event stays queued, so receivers deduplicate by id; it is at
// most once across a restart. Every drop is counted by reason: overflow,
// rejected, removed, shutdown or attempts.
//
// Live edits (R-W12). Apply diffs the targets by name and never waits for
// a worker. The queue and the counters belong to the name and outlive the
// workers. A changed target gets a worker of the next generation on the
// same queue at once; an acknowledgement from an older generation is
// ignored, so a worker cancelled while blocked changes nothing when it
// wakes. The failed attempts of the head batch also belong to the queue,
// so an edit of max_attempts decides the next attempt with the new value.
// Handle, Status and Collect read an immutable snapshot behind an atomic
// pointer and take no Service lock.
//
// Files (R-W9). A file target appends each batch as JSON lines, one open,
// one write and one close per batch, inside the file_root the server
// started with: the path is judged lexically, then every operation goes
// through an os.Root on that root. The open is non-blocking and only a
// regular file is written; the opened file is compared, by os.SameFile,
// with the protected files (the config and TLS files). A cut last line is
// ended from the file's own last byte. Before a write that would pass
// max_bytes, the file is rotated to <name>.1, keeping keep old files. A
// file target is shown, in the status, the logs and every error, by its
// path relative to the root, never by a host path.
//
// Origins only (R-W18). Outside the config text a webhook URL is shown as
// its origin, scheme://host[:port]: in the status, the logs and every
// error. An error's text takes the inner error of every *url.Error, and
// never holds a response body, a header value or the secret.
package webhook
