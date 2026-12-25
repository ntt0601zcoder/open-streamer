package control

import (
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// Slot is when a row runs in a rehearsal: At after the run's start.
type Slot struct {
	Row string
	At  time.Duration
}

// schedRehearsal is how far apart the rows of a rehearsal start, at speed 1.
const schedRehearsal = 30 * time.Second

// schedRehearsed are the rows of a rehearsal, in the order of the rows
// table: those of the scheduler, then those that the run itself starts.
var schedRehearsed = []string{
	"failover", "flap", "storm",
	"edit-outputs", "edit-live", "edit-timeout", "edit-meta", "edit-rebuild", "template-rebuild",
	"config-put", "reload", "asset-refresh", "stream-churn", "runtime-churn", "session-kick",
	"restart-stream", "sign-in", "sign-in-revoke", "player-limit", "listener-move", "log-level", "cli-token",
	"churn-players", "conform-long", "decode-probe", "docs", "console-read",
	"snapshot", "secret-scan",
}

// RehearseTimeline is when each row of a rehearsal runs: every row above
// that the plan has the streams of and that skip does not name, once, the
// i-th of them i × 30 s / speed after the run's start. A speed of 0 is 1.
func RehearseTimeline(p soak.Plan, speed float64, skip []string) []Slot {
	if speed <= 0 {
		speed = 1
	}
	var out []Slot
	for _, id := range schedRehearsed {
		row, ok := soak.RowByID(id)
		if !ok || !p.Active(row) || slices.Contains(skip, id) {
			continue
		}
		at := time.Duration(float64(len(out)) * float64(schedRehearsal) / speed)
		out = append(out, Slot{Row: id, At: at})
	}
	return out
}
