package soak

import (
	"strings"
	"testing"
)

func TestLedgerPending(t *testing.T) {
	g, l := NewGuard(nil), &Ledger{}
	fn := func(Position, Record) error { return nil }
	requirePending(t, map[string]func(){
		"OpenLedger":   func() { _, _ = OpenLedger(t.TempDir(), g, nil) },
		"Write":        func() { _ = l.Write(rec(heartbeat(t0))) },
		"Close":        func() { _ = l.Close() },
		"ScanLedger":   func() { _, _ = ScanLedger(t.TempDir(), Position{}, fn) },
		"scanLines":    func() { _, _ = scanLines(strings.NewReader(""), "20261215.jsonl", 0, fn) },
		"LastRunStart": func() { _, _, _ = LastRunStart(t.TempDir()) },
		"AppendMark":   func() { _ = AppendMark(t.TempDir(), g, Mark{}) },
	})
}
