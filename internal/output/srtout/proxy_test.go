package srtout

import (
	"bytes"
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// proxy relays UDP datagrams between one client and a target on 127.0.0.1,
// with optional random loss (both directions), a byte rate limit on the
// target-to-client direction (a FIFO that delays datagrams and drops those
// that would wait longer than maxDelay), blackholing, and the dropping of
// the target's SRT data packets: all of them, or a run that ends at a key
// refresh. It can also replay the client's last key response to the target
// (ReplayKeyResponse), and lose the target's key announcements
// (DropKeyRequests) or the client's key responses (DropKeyResponses).
type proxy struct {
	front *net.UDPConn // the client's side, on an ephemeral port
	back  *net.UDPConn // connected to the target

	client    atomic.Pointer[net.UDPAddr]
	loss      atomic.Uint64 // math.Float64bits of the loss probability
	blackhole atomic.Bool
	dropData  atomic.Bool  // drop the target's SRT data packets
	dataDrops atomic.Int64 // data packets dropped by dropData

	toSwitch  atomic.Int64 // DropToKeySwitch's n; 0 when not armed
	switched  atomic.Bool  // the armed run reached the key refresh
	keyDrops  atomic.Int64 // data packets dropped by the run
	kk        byte         // the key of the last original data packet (down only)
	inKey     int          // original data packets under kk (down only)
	switching bool         // the run is on (down only)

	rate     atomic.Int64 // bytes per second; 0 means unlimited
	maxDelay atomic.Int64 // nanoseconds

	replayKM  atomic.Int64           // ReplayKeyResponse's preAnnounce; 0 when off
	replayOld atomic.Bool            // ReplayKeyResponse's old
	keyRsp    atomic.Pointer[[]byte] // the client's last key response
	oldRsp    atomic.Pointer[[]byte] // its response to the announcement before
	replays   atomic.Int64           // copies of either sent

	loseKM   atomic.Int64 // DropKeyRequests' n
	kmLost   int64        // announcements dropped since the last key switch (down only)
	kmKey    byte         // the key in use when kmLost was counted (down only)
	kmPassed atomic.Int64 // announcements relayed after a run of n lost ones
	loseRsp  atomic.Bool  // drop the client's key responses
	switches atomic.Int64 // keys the target switched to

	queue chan timed // throttled datagrams, in departure order
	done  chan struct{}
	once  sync.Once
	wg    sync.WaitGroup

	mu   sync.Mutex
	next time.Time // the throttled link is busy until then
}

// timed is a datagram due at a time.
type timed struct {
	at   time.Time
	data []byte
}

// newProxy relays to target and closes with the test.
func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	ctx := context.Background()
	fc, err := new(net.ListenConfig).ListenPacket(ctx, "udp", "127.0.0.1:0")
	require.NoError(t, err)
	var d net.Dialer
	bc, err := d.DialContext(ctx, "udp", target)
	require.NoError(t, err)
	p := &proxy{
		front: fc.(*net.UDPConn), back: bc.(*net.UDPConn),
		queue: make(chan timed, 1<<16), done: make(chan struct{}),
	}
	p.wg.Add(3)
	go p.up()
	go p.down()
	go p.drain()
	t.Cleanup(p.Close)
	return p
}

// Addr is the address the client dials.
func (p *proxy) Addr() string { return p.front.LocalAddr().String() }

// SetLoss drops each datagram, in either direction, with probability v.
func (p *proxy) SetLoss(v float64) { p.loss.Store(math.Float64bits(v)) }

// SetBlackhole drops every datagram while on.
func (p *proxy) SetBlackhole(on bool) { p.blackhole.Store(on) }

// SetDropData drops every SRT data packet from the target while on; control
// packets pass.
func (p *proxy) SetDropData(on bool) { p.dropData.Store(on) }

// DataDrops returns the data packets SetDropData dropped.
func (p *proxy) DataDrops() int64 { return p.dataDrops.Load() }

// DropToKeySwitch arms a one-shot run of drops: once n original data
// packets have passed under the current key, every data packet from the
// target is dropped until the first original under another key, which
// passes. The run ends at a key refresh, so the sender learns of it, and
// retransmits it, only after the refresh.
func (p *proxy) DropToKeySwitch(n int) { p.toSwitch.Store(int64(n)) }

// KeySwitchDrops returns the data packets the run dropped, and whether it
// reached the key refresh.
func (p *proxy) KeySwitchDrops() (int64, bool) { return p.keyDrops.Load(), p.switched.Load() }

// keyRun follows the keys of the target's data packet b and reports
// whether the armed run drops it.
func (p *proxy) keyRun(b []byte) bool {
	kk, retransmitted := b[4]>>3&3, b[4]>>2&1 == 1
	if !retransmitted {
		if kk != p.kk {
			if p.kk != 0 {
				p.switches.Add(1)
			}
			p.kk, p.inKey = kk, 0
			if p.switching {
				p.switching = false
				p.switched.Store(true)
			}
		}
		p.inKey++
		if n := p.toSwitch.Load(); n > 0 && !p.switched.Load() && p.inKey > int(n) {
			p.switching = true
		}
	}
	if p.switching {
		p.keyDrops.Add(1)
	}
	return p.switching
}

// ReplayKeyResponse sends the target copies of the client's last key
// response, or with old of its response to the announcement before, while
// the next key's announcement is near: a target that replaces its key every
// 4*preAnnounce packets announces the next one after 3 of these 4 quarters,
// and the copies go out over the middle of the third. They are what a
// receiver, or a link, half a key period behind (with old, one and a half)
// would deliver there.
func (p *proxy) ReplayKeyResponse(preAnnounce int, old bool) {
	p.replayOld.Store(old)
	p.replayKM.Store(int64(preAnnounce))
}

// keyResponse keeps the client's key response b, and the last one that
// carried another key.
func (p *proxy) keyResponse(b []byte) {
	last := p.keyRsp.Load()
	if last != nil && !bytes.Equal((*last)[16:], b[16:]) { // after the header, which has a timestamp
		p.oldRsp.Store(last)
	}
	rsp := bytes.Clone(b)
	p.keyRsp.Store(&rsp)
}

// KeyResponseReplays returns the copies ReplayKeyResponse has sent.
func (p *proxy) KeyResponseReplays() int64 { return p.replays.Load() }

// replayKeyResponse is called for each data packet from the target.
func (p *proxy) replayKeyResponse() {
	q, rsp := int(p.replayKM.Load()), p.keyRsp.Load()
	if p.replayOld.Load() {
		rsp = p.oldRsp.Load()
	}
	if q == 0 || rsp == nil || p.inKey < 2*q+q/8 || p.inKey > 3*q-q/8 || p.inKey%4 != 0 {
		return
	}
	p.replays.Add(1)
	_, _ = p.back.Write(*rsp)
}

// DropKeyRequests loses the first n copies of every key announcement from
// the target. A sender announces a key a few times before it switches to it;
// an outage, or a burst that overflows the receiver's socket, can lose them
// all.
func (p *proxy) DropKeyRequests(n int) { p.loseKM.Store(int64(n)) }

// KeyRequestsPassed returns the announcements that came through after their
// first n copies were lost.
func (p *proxy) KeyRequestsPassed() int64 { return p.kmPassed.Load() }

// loseKeyRequest reports whether the target's datagram b is an announcement
// to lose.
func (p *proxy) loseKeyRequest(b []byte) bool {
	n := p.loseKM.Load()
	if n == 0 || !isKeyRequest(b) {
		return false
	}
	if p.kk != p.kmKey {
		p.kmKey, p.kmLost = p.kk, 0
	}
	if p.kmLost < n {
		p.kmLost++
		return true
	}
	p.kmPassed.Add(1)
	return false
}

// DropKeyResponses loses every key response of the client.
func (p *proxy) DropKeyResponses() { p.loseRsp.Store(true) }

// KeySwitches returns how often the target has changed the key of its data.
func (p *proxy) KeySwitches() int64 { return p.switches.Load() }

// isKeyRequest reports whether the datagram b is an SRT key announcement: a
// user-defined control packet of subtype 3 (KMREQ).
func isKeyRequest(b []byte) bool {
	return len(b) > 16 && b[0] == 0xFF && b[1] == 0xFF && b[2] == 0 && b[3] == 3
}

// isKeyResponse reports whether the datagram b is an SRT key response: a
// user-defined control packet of subtype 4 (KMRSP).
func isKeyResponse(b []byte) bool {
	return len(b) > 16 && b[0] == 0xFF && b[1] == 0xFF && b[2] == 0 && b[3] == 4
}

// Throttle limits the target-to-client direction to rate bytes per second;
// a datagram that would wait longer than maxDelay is dropped.
func (p *proxy) Throttle(rate int64, maxDelay time.Duration) {
	p.maxDelay.Store(int64(maxDelay))
	p.rate.Store(rate)
}

// Close closes both sockets and waits for the relays: from then on nothing
// reaches either side.
func (p *proxy) Close() {
	p.once.Do(func() {
		close(p.done)
		_ = p.front.Close()
		_ = p.back.Close()
	})
	p.wg.Wait()
}

func (p *proxy) drop() bool {
	if p.blackhole.Load() {
		return true
	}
	v := math.Float64frombits(p.loss.Load())
	return v > 0 && rand.Float64() < v //nolint:gosec // test loss, not security
}

// up relays client datagrams to the target.
func (p *proxy) up() {
	defer p.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, addr, err := p.front.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		p.client.Store(addr)
		if p.drop() {
			continue
		}
		if isKeyResponse(buf[:n]) {
			if p.loseRsp.Load() {
				continue
			}
			p.keyResponse(buf[:n])
		}
		_, _ = p.back.Write(buf[:n])
	}
}

// down relays target datagrams to the client, through the throttle when
// one is set.
func (p *proxy) down() {
	defer p.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, err := p.back.Read(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue // ICMP unreachable before the target is up
		}
		if p.drop() {
			continue
		}
		if n > 16 && buf[0]&0x80 == 0 { // the F bit clear: data
			if p.dropData.Load() {
				p.dataDrops.Add(1)
				continue
			}
			if p.keyRun(buf[:n]) {
				continue
			}
			p.replayKeyResponse()
		} else if p.loseKeyRequest(buf[:n]) {
			continue
		}
		rate := p.rate.Load()
		if rate <= 0 {
			p.send(buf[:n])
			continue
		}
		now := time.Now()
		p.mu.Lock()
		start := p.next
		if start.Before(now) {
			start = now
		}
		if start.Sub(now) > time.Duration(p.maxDelay.Load()) {
			p.mu.Unlock()
			continue // the queue is full: tail drop
		}
		p.next = start.Add(time.Duration(int64(n) * int64(time.Second) / rate))
		p.mu.Unlock()
		select {
		case p.queue <- timed{at: start, data: append([]byte(nil), buf[:n]...)}:
		default:
		}
	}
}

// drain sends throttled datagrams at their departure times.
func (p *proxy) drain() {
	defer p.wg.Done()
	for {
		select {
		case <-p.done:
			return
		case d := <-p.queue:
			if w := time.Until(d.at); w > 0 {
				tm := time.NewTimer(w)
				select {
				case <-p.done:
					tm.Stop()
					return
				case <-tm.C:
				}
			}
			p.send(d.data)
		}
	}
}

func (p *proxy) send(b []byte) {
	if c := p.client.Load(); c != nil {
		_, _ = p.front.WriteToUDP(b, c)
	}
}
