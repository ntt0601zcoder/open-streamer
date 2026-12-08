package sessions

import (
	"encoding/binary"
	"hash/maphash"
	"maps"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// numShards is the number of shards; a power of two.
const numShards = 64

// shard is one of the 64 parts of the records. No call out of the package
// is made under its mutex, and the only locks taken under it are servedMu
// and streamsMu, by an inferred open's newSession on a served name or a
// stream seen for the first time; neither is held while a shard's mutex is
// taken, so the order is one way. A prune takes streamsMu then servedMu,
// and no shard's.
type shard struct {
	mu       sync.Mutex
	byID     map[string]*Session
	inferred map[httpKey]*Session
	_        [40]byte // keeps two shards' mutexes off one cache line
}

// viewer is the hash of (served name, timeshift, client IP, User-Agent,
// token tag): an inferred session's key without its output, which chooses
// its shard.
type viewer [2]uint64

// httpKey is an inferred session's key (R-SE7).
type httpKey struct {
	v   viewer
	out Output
}

// holdKey is the hash of (stream, output, client IP with an IPv6 address
// cut to its /64, token tag): what a kick holds (R-SE10). A publisher's
// has the direction "publish" in the output's place, so it holds every
// protocol and no player (R-TP15).
type holdKey [2]uint64

// tag is the hash of a verified token's exp and id; zero without one.
type tag [2]uint64

// hasher is two maphash states over the same bytes: 128 bits.
type hasher struct{ a, b maphash.Hash }

// init sets h on the two seeds and starts it with the domain byte d, so
// the three kinds of hash never meet.
func (h *hasher) init(seeds *[2]maphash.Seed, d byte) {
	h.a.SetSeed(seeds[0])
	h.b.SetSeed(seeds[1])
	h.byte(d)
}

func (h *hasher) byte(c byte) {
	_ = h.a.WriteByte(c) // never fails (maphash)
	_ = h.b.WriteByte(c)
}

// u64 writes v's eight bytes, the least significant first.
func (h *hasher) u64(v uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], v)
	h.bytes(b[:])
}

func (h *hasher) bytes(b []byte) {
	_, _ = h.a.Write(b) // never fails (maphash)
	_, _ = h.b.Write(b)
}

func (h *hasher) bool(v bool) {
	if v {
		h.byte(1)
		return
	}
	h.byte(0)
}

// str writes s with its length first, so no two lists of strings hash
// the same bytes.
func (h *hasher) str(s string) {
	h.u64(uint64(len(s)))
	_, _ = h.a.WriteString(s) // never fails (maphash)
	_, _ = h.b.WriteString(s)
}

func (h *hasher) addr(ip netip.Addr) {
	b := ip.As16()
	h.bytes(b[:])
}

func (h *hasher) pair(p [2]uint64) {
	h.u64(p[0])
	h.u64(p[1])
}

func (h *hasher) sum() [2]uint64 { return [2]uint64{h.a.Sum64(), h.b.Sum64()} }

// tagOf returns the token tag of a verified token's exp and id.
func (s *Service) tagOf(exp time.Time, id string) tag {
	var h hasher
	h.init(&s.seeds, 't')
	h.u64(uint64(exp.Unix()))
	h.str(id)
	return h.sum()
}

// viewerOf returns the viewer of an HLS or DASH request (R-SE7). The
// client IP is unmapped.
func (s *Service) viewerOf(served string, timeshift bool, ip netip.Addr, userAgent string, t tag) viewer {
	var h hasher
	h.init(&s.seeds, 'v')
	h.str(served)
	h.bool(timeshift)
	h.addr(ip.Unmap())
	h.str(userAgent)
	h.pair(t)
	return h.sum()
}

// holdOf returns the hold key of (stream, output, client IP, token tag)
// (R-SE10). publishHold is the output of a publisher's key.
func (s *Service) holdOf(stream string, out Output, ip netip.Addr, t tag) holdKey {
	var h hasher
	h.init(&s.seeds, 'h')
	h.str(stream)
	h.str(string(out))
	h.addr(holdIP(ip))
	h.pair(t)
	return h.sum()
}

// publishHold stands in a publisher's hold key for the output: it is no
// Output's name, so it meets no player's key.
const publishHold = DirPublish

// holdOfGrant returns g's hold key: a publisher's by direction, a
// player's by output.
func (s *Service) holdOfGrant(g Grant) holdKey {
	out := g.Output
	if g.Publish {
		out = Output(publishHold)
	}
	return s.holdOf(g.Stream, out, g.Remote.Addr(), g.tag)
}

// holdIP is the address a hold counts: IPv4 exact, IPv6 by its /64, as
// every per-IP cap in the tree counts it.
func holdIP(ip netip.Addr) netip.Addr {
	ip = ip.Unmap()
	if ip.Is6() {
		p, _ := ip.Prefix(64) // never fails for an IPv6 address and 64
		return p.Addr()
	}
	return ip
}

// shardOf returns the shard of an inferred session's viewer.
func (s *Service) shardOf(v viewer) (*shard, int) {
	i := int(v[0] & (numShards - 1))
	return &s.shards[i], i
}

// shardOfID returns the shard an ID names by its first byte.
func (s *Service) shardOfID(id string) (*shard, bool) {
	if len(id) != 32 {
		return nil, false
	}
	hi, ok1 := unhex(id[0])
	lo, ok2 := unhex(id[1])
	if !ok1 || !ok2 {
		return nil, false
	}
	return &s.shards[(hi<<4|lo)&(numShards-1)], true
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

// hold is one held key: until when, and its place in the order of kicks.
type hold struct {
	until int64 // unix nanoseconds
	seq   uint64
}

// holdRef is a key in the order it was held; a ref whose seq is no
// longer its key's is stale.
type holdRef struct {
	key holdKey
	seq uint64
}

// holdTable is the writers' side of the holds: the order of kicks. The
// readers see only the immutable map behind Service.holds.
type holdTable struct {
	mu    sync.Mutex
	seq   uint64
	order []holdRef
	m     atomic.Pointer[map[holdKey]hold] // nil with no hold in force
}

// held reports whether hold is held now: an atomic load and, while holds
// exist, a lookup in an immutable map; never a lock.
func (s *Service) held(h holdKey) bool {
	m := s.holds.m.Load()
	if m == nil {
		return false
	}
	e, ok := (*m)[h]
	return ok && s.clock.Load() < e.until
}

// addHold holds h until now+KickHold, dropping the oldest past MaxHolds.
func (s *Service) addHold(h holdKey, now time.Time) {
	t := &s.holds
	t.mu.Lock()
	defer t.mu.Unlock()
	m := map[holdKey]hold{}
	if p := t.m.Load(); p != nil {
		m = maps.Clone(*p)
	}
	t.seq++
	m[h] = hold{until: now.Add(KickHold).UnixNano(), seq: t.seq}
	t.order = append(t.order, holdRef{key: h, seq: t.seq})
	for len(m) > MaxHolds {
		ref := t.order[0]
		t.order = t.order[1:]
		if e, ok := m[ref.key]; ok && e.seq == ref.seq {
			delete(m, ref.key)
		}
	}
	t.compact(m)
	t.m.Store(&m)
}

// pruneHolds drops the holds that lapsed at now; the map is replaced only
// when one did, and is nil when none is left.
func (s *Service) pruneHolds(now time.Time) {
	t := &s.holds
	p := t.m.Load()
	if p == nil {
		return
	}
	at := now.UnixNano()
	lapsed := false
	for _, e := range *p {
		if e.until <= at {
			lapsed = true
			break
		}
	}
	if !lapsed {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p = t.m.Load()
	if p == nil {
		return
	}
	m := make(map[holdKey]hold, len(*p))
	for k, e := range *p {
		if e.until > at {
			m[k] = e
		}
	}
	t.compact(m)
	if len(m) == 0 {
		t.m.Store(nil)
		return
	}
	t.m.Store(&m)
}

// compact drops the stale refs from the order once they outnumber the
// live ones, so the order stays within twice the map.
func (t *holdTable) compact(m map[holdKey]hold) {
	if len(t.order) <= 2*len(m)+16 {
		return
	}
	order := make([]holdRef, 0, len(m))
	for _, ref := range t.order {
		if e, ok := m[ref.key]; ok && e.seq == ref.seq {
			order = append(order, ref)
		}
	}
	t.order = order
}
