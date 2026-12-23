package player

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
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
