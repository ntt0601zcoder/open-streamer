package dvr

import (
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
)

// stats is what Collect reads of one recording.
type stats struct {
	info        Info
	segments    uint64 // segments ever written: the next seq
	retiredAge  uint64
	retiredSize uint64
	deleted     uint64
	recoveries  uint64
}

func (rec *recording) stats() stats {
	in := rec.info()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return stats{
		info:        in,
		segments:    rec.next,
		retiredAge:  rec.retiredAge,
		retiredSize: rec.retiredSize,
		deleted:     rec.deleted,
		recoveries:  rec.recoveries,
	}
}

// Collect writes R-DV17's families: one series per open recording (and per reason), labelled with the stream's name
// only, never a path.
func (l *Library) Collect(w *metrics.Writer) {
	l.mu.Lock()
	recs := l.recsLocked()
	l.mu.Unlock()
	for _, rec := range recs {
		select {
		case <-rec.ready():
		default:
			continue
		}
		if rec.opened() != nil {
			continue
		}
		s := rec.stats()
		st := metrics.L("stream", rec.name)
		recording := 0.0
		if s.info.Recording {
			recording = 1
		}
		span := 0.0
		if !s.info.Oldest.IsZero() {
			span = s.info.Newest.Sub(s.info.Oldest).Seconds()
		}
		w.Gauge("openstreamer_dvr_recording", "Whether media is arriving at the recording: a feed is attached and the newest media is recent.", recording, st)
		w.Gauge("openstreamer_dvr_bytes", "Bytes the recording's chunks hold on disk.", float64(s.info.Bytes), st)
		w.Gauge("openstreamer_dvr_span_seconds", "Seconds from the oldest to the newest listed media.", span, st)
		w.Counter("openstreamer_dvr_segments_total", "Segments written to the recording since its archive began: its next segment number.", float64(s.segments), st)
		for _, d := range []struct {
			reason string
			n      uint64
		}{{"queue", s.info.Dropped.Queue}, {"write", s.info.Dropped.Write}, {"empty", s.info.Dropped.Empty}} {
			w.Counter("openstreamer_dvr_dropped_segments_total", "Segments the recorder dropped, by reason.", float64(d.n), st, metrics.L("reason", d.reason))
		}
		w.Counter("openstreamer_dvr_retired_segments_total", "Segments retention moved the floor past, by reason.", float64(s.retiredAge), st, metrics.L("reason", "age"))
		w.Counter("openstreamer_dvr_retired_segments_total", "Segments retention moved the floor past, by reason.", float64(s.retiredSize), st, metrics.L("reason", "size"))
		w.Counter("openstreamer_dvr_deleted_bytes_total", "Bytes of the chunks retention deleted.", float64(s.deleted), st)
		w.Counter("openstreamer_dvr_recoveries_total", "Recoveries that truncated a torn chunk tail.", float64(s.recoveries), st)
	}
}
