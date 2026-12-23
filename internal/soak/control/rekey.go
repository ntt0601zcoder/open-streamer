package control

import (
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

const (
	rekeyRow    = "srt-rekey"
	rekeyPlayer = "out-srt-long" // the row of soak.HeldRows, whose session lives through the changes

	// rekeyStill is how long the player's units stand still when it plays no
	// more.
	rekeyStill = 30 * time.Second
	// rekeyWait is how long after a cut the heartbeat comes that says whether
	// the server started again or the host slept: a server that shuts down
	// ends its sessions first and lives on for a while.
	rekeyWait = 30 * time.Second
)

// Rekey records whether the held SRT session plays on across each change of
// its key. The sender changes the key every soak.SRTKeyPackets packets, those
// it sends again included, which is what Progress.Packets counts. So the k-th
// change of a session lies within soak.SRTKeyMargin of k times that many.
//
// Each change is one check event of srt-rekey with k as its value, "playing"
// or "cut". A session that ended with the server's process or in a pause, or
// that stood still in one, says nothing of its key; nor does one that ended
// far from a change, which starts the count again.
type Rekey struct {
	record func(soak.Record)

	mu   sync.Mutex
	last soak.Progress // the report before
	on   bool          // last is of a session
	done int           // the changes of the session that are recorded
	rose rekeyMark     // when its units rose last
	cut  *rekeyCut     // waits for the heartbeat that explains it
	beat *soak.Sample  // the last one that read the server's process
	any  *soak.Sample  // the last one
	odd  time.Time     // when the server was last seen to have started again, or the host to have paused
}

// rekeyMark is a report in which the units had risen.
type rekeyMark struct {
	at      time.Time
	mono    int64
	packets uint64
}

// rekeyCut is a session that was cut at a change.
type rekeyCut struct {
	at     time.Time // when it was seen
	played time.Time // when it had played last
	change int
}

// NewRekey returns the recorder of srt-rekey.
func NewRekey(record func(soak.Record)) *Rekey { return &Rekey{record: record} }

// Feed takes the run's records in the order they were written, their Mono
// included: it reads the heartbeats and the progress of out-srt-long, and
// passes over the rest. It may be called from the function that takes its own
// records.
func (r *Rekey) Feed(rec soak.Record) {
	for _, e := range r.feed(rec) {
		r.record(soak.Record{Kind: "event", Event: &e})
	}
}

func (r *Rekey) feed(rec soak.Record) []soak.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case rec.Sample != nil:
		return r.sample(rec.Sample)
	case rec.Progress != nil && rec.Progress.Row == rekeyPlayer:
		return r.progress(*rec.Progress)
	}
	return nil
}

// sample notes a pause and another process of the server, and files the cut
// that waits when neither explains it.
func (r *Rekey) sample(s *soak.Sample) []soak.Event {
	if r.any != nil {
		if _, paused := soak.PauseBetween(*r.any, *s); paused {
			r.odd = s.At
		}
	}
	r.any = s
	if s.ProcErr != "" || s.Server.PID == 0 {
		return nil // nobody knows yet which process it is
	}
	if r.beat != nil && (r.beat.Server.PID != s.Server.PID || r.beat.Server.Start != s.Server.Start) {
		r.odd = s.At
	}
	r.beat = s
	if r.cut == nil || s.At.Before(r.cut.at.Add(rekeyWait)) {
		return nil
	}
	cut := *r.cut
	r.cut = nil
	if r.odd.After(cut.played.Add(-rekeyStill)) { // the session may outlive what ended it by its own timeouts
		return nil
	}
	return []soak.Event{rekeyEvent(cut.at, "cut", cut.change)}
}

// progress takes a report of the player.
func (r *Rekey) progress(p soak.Progress) (out []soak.Event) {
	if r.on && (!p.Connected || p.Packets < r.last.Packets || rekeyBegan(p).Sub(rekeyBegan(r.last)) > time.Second) {
		r.over(p.At, rekeyNear(r.last.Packets))
		r.on = false
	}
	if !p.Connected {
		return nil
	}
	began := !r.on
	if began {
		r.on, r.done = true, 0
	}
	rising := began || p.Units > r.last.Units
	r.last = p
	if !rising {
		if time.Duration(p.Mono-r.rose.mono) >= rekeyStill {
			change := rekeyNear(r.rose.packets)
			if change == 0 {
				change = rekeyNear(p.Packets)
			}
			r.over(p.At, change)
		}
		return nil
	}
	r.rose = rekeyMark{at: p.At, mono: p.Mono, packets: p.Packets}
	if p.Packets < soak.SRTKeyMargin {
		return nil
	}
	for passed := int((p.Packets - soak.SRTKeyMargin) / soak.SRTKeyPackets); r.done < passed; {
		r.done++
		out = append(out, rekeyEvent(p.At, "playing", r.done))
	}
	return out
}

// over notes that the session plays no more, seen at at, when that is at a
// change that is not recorded yet; 0 is none.
func (r *Rekey) over(at time.Time, change int) {
	if change > r.done {
		r.done = change
		r.cut = &rekeyCut{at: at, played: r.rose.at, change: change}
	}
}

// rekeyBegan is when the connection of a report began.
func rekeyBegan(p soak.Progress) time.Time {
	return p.At.Add(-time.Duration(p.SessionAge * float64(time.Second)))
}

// rekeyNear is the number of the change that a count of packets is within the
// margin of; 0 for none.
func rekeyNear(packets uint64) int {
	k := (packets + soak.SRTKeyMargin) / soak.SRTKeyPackets
	if k == 0 || packets > k*soak.SRTKeyPackets+soak.SRTKeyMargin {
		return 0
	}
	return int(k)
}

// rekeyEvent is the record of a change.
func rekeyEvent(at time.Time, got string, change int) soak.Event {
	return soak.Event{At: at, Row: rekeyRow, Kind: "check", Expect: "playing", Got: got, Value: float64(change)}
}
