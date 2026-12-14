package dvr

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// The bounds of the bodies a library keeps (R-DV22): their number and their bytes. A 6 h range of a full ladder
// is about a megabyte of MPD, so 256 such bodies would hold hundreds of megabytes without the byte bound.
const (
	maxBodies    = 256
	maxBodyBytes = 64 << 20
)

// bodyCache keeps rendered playlists and MPDs (R-DV22): at most 256 of them and 64 MiB in all, the oldest dropped;
// a body larger than 64 MiB is not kept. A body is kept with the span it lists, so that a response served from the
// cache notes it for retention's grace as a built one does.
type bodyCache struct {
	mu      sync.Mutex
	entries map[string]*cachedBody
	order   []string // keys, the oldest put first
	bytes   int      // the bytes of the bodies kept
}

// cachedBody is one kept body.
type cachedBody struct {
	body  []byte
	span  time.Duration
	until time.Time   // a rolling body's expiry
	valid func() bool // a final body's validity; nil for a rolling one
}

func newBodyCache() *bodyCache { return &bodyCache{entries: map[string]*cachedBody{}} }

// get returns the body kept for key and its span; ok false when none is, or it is no longer valid, which drops it.
// A rolling body is valid until its ttl from its put has passed; a final range's (ttl 0) while valid() holds: the
// recording's floor is at or below the range's first seq and no chunk the range lists has been deleted (R-DV22). A
// segment recorded later changes nothing. valid is called without the cache's lock.
func (c *bodyCache) get(key string, now time.Time) (body []byte, span time.Duration, ok bool) {
	c.mu.Lock()
	e := c.entries[key]
	c.mu.Unlock()
	if e == nil {
		return nil, 0, false
	}
	if e.valid != nil && e.valid() || e.valid == nil && now.Before(e.until) {
		return e.body, e.span, true
	}
	c.mu.Lock()
	if c.entries[key] == e {
		c.removeLocked(key)
	}
	c.mu.Unlock()
	return nil, 0, false
}

// put keeps body for key, replacing what was kept for it: for ttl from now when ttl is above 0, else while valid
// holds. The oldest bodies go while 256 are kept or the new one would take the bytes kept above 64 MiB.
func (c *bodyCache) put(key string, now time.Time, ttl time.Duration, valid func() bool, body []byte, span time.Duration) {
	e := &cachedBody{body: body, span: span}
	if ttl > 0 {
		e.until = now.Add(ttl)
	} else {
		e.valid = valid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		c.removeLocked(key)
	}
	if len(body) > maxBodyBytes {
		return
	}
	for len(c.order) >= maxBodies || c.bytes+len(body) > maxBodyBytes {
		c.removeLocked(c.order[0])
	}
	c.entries[key] = e
	c.order = append(c.order, key)
	c.bytes += len(body)
}

// removeLocked drops key. c.mu is held.
func (c *bodyCache) removeLocked(key string) {
	if e, ok := c.entries[key]; ok {
		c.bytes -= len(e.body)
	}
	delete(c.entries, key)
	if i := slices.Index(c.order, key); i >= 0 {
		c.order = slices.Delete(c.order, i, i+1)
	}
}

// size returns the number of bodies kept.
func (c *bodyCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// keeps returns the validity of a final body that lists seq first to last (R-DV22, N13), built after cutCount
// returned cuts: it holds while the floor is at or below first and every chunk that held a listed segment is still
// listed. It reads cutCount first, which moves only with the floor and with a chunk leaving the index, so a segment
// recorded later costs one comparison; when the count moved, it checks the rule and remembers the count it held
// under. It returns nil, keep nothing, when the count moved while the body was built: what the body lists may be
// gone already.
func (rec *recording) keeps(first, last, cuts uint64) func() bool {
	rec.mu.Lock()
	if rec.cuts != cuts {
		rec.mu.Unlock()
		return nil
	}
	ids := rec.chunkIDsLocked(first, last)
	rec.mu.Unlock()
	var seen atomic.Uint64
	seen.Store(cuts)
	return func() bool {
		if rec.cutCount() == seen.Load() {
			return true
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if rec.floorLocked() > first || !slices.Equal(rec.chunkIDsLocked(first, last), ids) {
			return false
		}
		seen.Store(rec.cuts)
		return true
	}
}

// chunkIDsLocked returns the ids of the listed chunks that hold a seq from first to last. rec.mu is held.
func (rec *recording) chunkIDsLocked(first, last uint64) []uint64 {
	var ids []uint64
	for i := range rec.chunks {
		if e := &rec.chunks[i]; e.last() >= first && e.id <= last {
			ids = append(ids, e.id)
		}
	}
	return ids
}
