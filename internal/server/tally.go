package server

import (
	"reflect"
	"slices"
	"sync"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
)

// tally keeps the counters of the units that left, so that the series of
// a replaced server go on from where they were. mu also orders a swap of
// the snapshot with the scrapes: a scrape sees each unit once, in the
// snapshot or among the leaving ones, never in neither.
type tally struct {
	mu sync.Mutex
	// rtsp and srt sum the final counters of the units that left and
	// stopped; leaving are those that left the snapshot and are being
	// stopped, counted as they go.
	rtsp    rtspplay.Stats
	srt     srtout.Stats
	leaving []unit
	// rtmps counts the failed handshakes of the RTMPS listeners that left.
	rtmps uint64
}

// swap makes next the snapshot in force; gone are the units it no longer
// holds, counted as leaving until fold. The caller holds cfg.
func (s *Server) swap(next *listeners, gone []unit) {
	s.tally.mu.Lock()
	defer s.tally.mu.Unlock()
	for _, u := range gone {
		if r, ok := u.(*rtmpUnit); ok {
			// The listener of an RTMPS unit that only changed its app goes
			// on under the new unit, and its count with it.
			if next.addr(kindRTMPS, 0) != r.addr {
				s.countRTMPS(r)
			}
			continue
		}
		s.tally.leaving = append(s.tally.leaving, u)
	}
	s.live.Store(next)
}

// countRTMPS adds the failed handshakes of the RTMPS listener of u to the
// tally, once, before the listener closes: from then on the unit is not
// asked again. The caller holds tally.mu.
func (s *Server) countRTMPS(u *rtmpUnit) {
	if !u.keys.tls || u.counted {
		return
	}
	u.counted = true
	s.tally.rtmps += rtmpsrv.Default.Stats(u.addr).TLSHandshakeFailures
}

// fold adds the final counters of u, a unit that left and has stopped, to
// the tally.
func (s *Server) fold(u unit) {
	s.tally.mu.Lock()
	defer s.tally.mu.Unlock()
	i := slices.Index(s.tally.leaving, u)
	if i < 0 {
		return
	}
	s.tally.leaving = slices.Delete(s.tally.leaving, i, i+1)
	switch u := u.(type) {
	case *rtspUnit:
		sum(&s.tally.rtsp, u.srv.Stats())
	case *srtUnit:
		sum(&s.tally.srt, u.srv.Stats())
	}
}

// outputStats returns the snapshot in force and the counters of the RTSP
// and the SRT servers and of the RTMPS listeners' handshakes since the
// start: those of the units that left, of the ones leaving, and of the
// ones in force.
func (s *Server) outputStats() (cur *listeners, rtsp rtspplay.Stats, srt srtout.Stats, rtmps uint64) {
	s.tally.mu.Lock()
	defer s.tally.mu.Unlock()
	cur = s.live.Load()
	rtsp, srt, rtmps = s.tally.rtsp, s.tally.srt, s.tally.rtmps
	units := append(slices.Clone(s.tally.leaving), cur.units[kindRTSP], cur.units[kindSRT])
	for _, u := range units {
		switch u := u.(type) {
		case *rtspUnit:
			sum(&rtsp, u.srv.Stats())
		case *srtUnit:
			sum(&srt, u.srv.Stats())
		}
	}
	if u, ok := cur.units[kindRTMPS].(*rtmpUnit); ok && !u.counted {
		rtmps += rtmpsrv.Default.Stats(u.addr).TLSHandshakeFailures
	}
	return cur, rtsp, srt, rtmps
}

// sum adds every number of src, a struct of numbers and of such structs,
// to the same field of *dst.
func sum[T any](dst *T, src T) {
	addFields(reflect.ValueOf(dst).Elem(), reflect.ValueOf(src))
}

// addFields is sum on reflected values.
func addFields(dst, src reflect.Value) {
	//nolint:exhaustive // the counters are integers and structs of them
	switch dst.Kind() {
	case reflect.Struct:
		for i := range dst.NumField() {
			addFields(dst.Field(i), src.Field(i))
		}
	case reflect.Int, reflect.Int64:
		dst.SetInt(dst.Int() + src.Int())
	case reflect.Uint64:
		dst.SetUint(dst.Uint() + src.Uint())
	default:
		panic("server: sum: a counter of kind " + dst.Kind().String())
	}
}
