package player

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

func TestSRTPlayerPassphrase(t *testing.T) {
	const passphrase = "correct-horse-battery"
	body := newTSOut(t).frames(1<<33-second, 50, false).buf.Bytes()
	mint := func(context.Context) (string, time.Time, error) { return "t0ken", time.Time{}, nil }
	addr, asked := srtPeer(t, "live/s?token=t0ken", passphrase, body)
	good := Target{URL: addr + "?streamid=live/s&passphrase=" + passphrase, Token: mint}
	p := start(t, good).until("every picture", units(100))
	assert.EqualValues(t, 1, p.Wraps)
	assert.Zero(t, p.Jumps)
	assert.Zero(t, p.Lost)
	assert.Equal(t, []string{"live/s?token=t0ken"}, asked())

	bad := good
	bad.URL = addr + "?streamid=live/s&passphrase=wrong-horse-battery"
	p = start(t, bad).until("the refusal", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "refused", p.Err)
	assert.Zero(t, p.Units)
}

// TestSRTPackets: an SRT player reports the data packets of its connection,
// which is what the sender counts the life of a key by.
func TestSRTPackets(t *testing.T) {
	const passphrase = "correct-horse-battery"
	const size = 9 * mpegts.PacketSize
	body := newTSOut(t).frames(second, 2, false).buf.Bytes()[:size]
	// Each write is a packet, however short, as the server's are.
	payloads := [][]byte{body[:mpegts.PacketSize], body[mpegts.PacketSize : 8*mpegts.PacketSize], body[8*mpegts.PacketSize:]}
	const query = "?streamid=live/s&passphrase=" + passphrase
	played := func(n uint64) func(soak.Progress) bool {
		return func(p soak.Progress) bool { return p.Bytes >= n*size }
	}

	t.Run("each connection counts its own", func(t *testing.T) {
		addr, _ := srtPeerOf(t, "live/s?token=t0ken", passphrase, payloads...)
		var refuse atomic.Bool
		r := start(t, Target{URL: addr + query, Token: func(context.Context) (string, time.Time, error) {
			if refuse.Load() {
				return "", time.Time{}, errors.New("no token now")
			}
			return "t0ken", time.Time{}, nil
		}})
		assert.EqualValues(t, 3, r.until("the first connection", played(1)).Packets)
		refuse.Store(true)
		r.p.Drop()
		r.until("no connection", func(p soak.Progress) bool { return !p.Connected && p.Bytes >= size })
		refuse.Store(false)
		p := r.until("the second connection", played(2))
		assert.True(t, p.Connected)
		assert.EqualValues(t, 3, p.Packets)
		for _, p := range r.all() {
			if !p.Connected {
				assert.Zero(t, p.Packets)
			}
		}
	})

	t.Run("those sent again included", func(t *testing.T) {
		addr, _ := srtPeerOf(t, "live/s", passphrase, payloads...)
		r := start(t, Target{URL: srtTwice(t, addr) + query})
		p := r.until("both copies", func(p soak.Progress) bool { return p.Bytes >= size && p.Packets >= 6 })
		assert.EqualValues(t, 6, p.Packets)
		assert.EqualValues(t, size, p.Bytes)
		assert.Zero(t, p.Lost)
	})

	t.Run("none for another protocol", func(t *testing.T) {
		_, p := playTS(t, body)
		assert.True(t, p.Connected)
		assert.Zero(t, p.Packets)
	})
}
