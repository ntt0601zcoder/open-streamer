package publish

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// describedRecord is a fakeRecord with an announced SDP.
type describedRecord struct {
	*fakeRecord
	desc rtsp.Description
}

func (d describedRecord) Announced() rtsp.Description { return d.desc }

// describedPub is a fake publisher with an Announced method of its own.
type describedPub struct {
	*fakePub
	desc rtsp.Description
}

func (d describedPub) Announced() rtsp.Description { return d.desc }

func TestAnnounced(t *testing.T) {
	desc := rtsp.Description{Media: []rtsp.Media{{Index: 0, Codec: rtsp.CodecAAC, ClockRate: 48000}}}

	// NewRTP over a session that announced, directly and through a slot's handle.
	p := NewRTP(describedRecord{fakeRecord: newFakeRecord(), desc: desc})
	t.Cleanup(func() { _ = p.Close() })
	got, ok := Announced(p)
	require.True(t, ok)
	require.Equal(t, desc, got)

	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	h, err := s.Next(ctx)
	require.NoError(t, err)
	got, ok = Announced(h)
	require.True(t, ok)
	require.Equal(t, desc, got)

	// A record session without the method, another protocol, and a fake that has it.
	bare := NewRTP(newFakeRecord())
	t.Cleanup(func() { _ = bare.Close() })
	_, ok = Announced(bare)
	require.False(t, ok)
	_, ok = Announced(newFakePub(time.Now()))
	require.False(t, ok)
	got, ok = Announced(describedPub{fakePub: newFakePub(time.Now()), desc: desc})
	require.True(t, ok)
	require.Equal(t, desc, got)
}
