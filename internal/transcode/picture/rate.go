package picture

// clockRate is the 90 kHz tick every PTS counts.
const clockRate = 90000

// RateGate keeps the pictures of a rung of rate num/den from a source of a
// higher rate, evenly (D2 of the v2.0.1 rendition amendment). The first
// picture is kept. After it, a picture is kept when its PTS reaches the next
// due time, minus half a source frame so that a rounded timestamp does not
// miss it, and the due time then steps by the rung's frame duration,
// exactly: a duration that is no whole number of ticks (24000/1001 fps)
// never drifts. A forced picture is always kept and restarts the gate, so
// that rungs of every rate keep the pictures the host keys. So does a
// picture more than a frame of the rung late, as after a hole in the source:
// the gate never makes up for what is missing.
//
// It answers once per picture and never repeats one: a rate at or above the
// source's keeps them all. The zero RateGate, a rate of 0, keeps every
// picture too.
type RateGate struct {
	period, frac int64 // the rung's frame duration: period + frac/num ticks
	num          int64
	half         int64 // half a source frame
	due, rem     int64 // the next due time: due + rem/num
	on           bool  // a picture was kept
}

// NewRateGate returns the gate of a rung at num/den frames per second, for a
// source whose frames last srcTicks of 90 kHz. A num or den of 0 or less is
// the source's rate: the gate keeps every picture.
func NewRateGate(num, den int, srcTicks int64) RateGate {
	if num <= 0 || den <= 0 {
		return RateGate{}
	}
	ticks := clockRate * int64(den)
	return RateGate{period: ticks / int64(num), frac: ticks % int64(num), num: int64(num), half: srcTicks / 2}
}

// Keep reports whether the rung encodes the picture at pts, the next one in
// presentation order. forced is the host's keyframe.
func (g *RateGate) Keep(pts int64, forced bool) bool {
	switch {
	case g.num == 0:
		return true
	case forced, !g.on, pts-g.due > g.period+g.half:
		g.on, g.due, g.rem = true, pts, 0
	case pts < g.due-g.half:
		return false
	}
	g.due += g.period
	if g.rem += g.frac; g.rem >= g.num {
		g.rem -= g.num
		g.due++
	}
	return true
}
