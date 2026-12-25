package sample

import (
	"context"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// Scan searches what the server and the soak show for secrets: the journals
// since the last Scan, one body of /metrics, and one of each document of the
// API. It gives one Scan for each place, with counts and never a text. A
// place that cannot be read, whole, is Blind.
func (s *Sampler) Scan(ctx context.Context) []soak.Scan {
	var out []soak.Scan
	if s.o.Unit != "" {
		out = append(out, s.scanJournal(ctx, "journal", s.o.UserUnit, s.o.Unit, scanCursor))
		if s.o.ToolUnit != "" {
			out = append(out, s.scanJournal(ctx, "tool-journal", true, s.o.ToolUnit, toolScanCursor))
		}
	}
	for _, p := range []struct {
		where, path string
		as          soak.User
		allow       []string
	}{
		{"metrics", "/metrics", s.o.User, nil},
		{"status", "/api/v1/status", s.o.User, nil},
		{"sessions", "/api/v1/sessions?limit=10000", s.o.User, nil},
		{"streams", "/api/v1/streams", s.o.User, nil},
		{"policies", "/api/v1/policies", s.o.User, nil},
		// The config names the layout's paths, to an editor alone.
		{"config", "/api/v1/config", s.o.Editor, []string{"layout-path"}},
	} {
		sc := s.newScan(p.where)
		body, err := s.get(ctx, s.once, p.path, p.as, nil)
		sc.Blind, sc.Bytes = err != nil, int64(len(body))
		for _, kind := range s.o.Guard.FindBody(body, p.allow...) {
			sc.Kinds[kind]++
		}
		out = append(out, sc)
	}
	return out
}

func (s *Sampler) newScan(where string) soak.Scan {
	return soak.Scan{At: wall(s.o.Now()), Where: where, Kinds: map[string]int{}}
}

// scanJournal searches what the processes of a unit wrote. An entry's other
// fields, and what the service manager says of the unit, quote its command
// line and its paths by design. It reads batch after batch to the journal's
// end. One that fails ends it, and the next Scan goes on from there.
func (s *Sampler) scanJournal(ctx context.Context, where string, user bool, unit, cursor string) soak.Scan {
	sc := s.newScan(where)
	for more := true; more; {
		var entries []journalEntry
		var err error
		entries, more, err = s.journal(ctx, user, unit, cursor)
		sc.Blind = sc.Blind || err != nil
		for _, e := range entries {
			if e.transport != fromUnit {
				continue
			}
			sc.Bytes += int64(len(e.message))
			for _, kind := range s.o.Guard.Find(e.message) {
				sc.Kinds[kind]++
			}
		}
	}
	return sc
}
