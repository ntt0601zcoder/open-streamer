package soak

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// jvMeasure are the lines of a clean measure, as the script prints them.
const jvMeasure = `measured-at 1765769800
dvr-bytes 600000000
state-other-bytes 2048
webhook-file-bytes 4100000
webhook-file-limit 4194304
secret-files 0
secret-journal-lines 0
`

func TestParseUninstall(t *testing.T) {
	want := Uninstall{
		MeasuredAt: time.Unix(1765769800, 0).UTC(), DVRBytes: 600000000, StateOtherBytes: 2048,
		WebhookFileBytes: 4100000, WebhookFileLimit: 4194304,
	}
	got, err := ParseUninstall([]byte(jvMeasure))
	require.NoError(t, err)
	require.Equal(t, want, got)
	want.SecretFiles, want.SecretJournalLines = 3, 7
	got, err = ParseUninstall([]byte(strings.NewReplacer("files 0", "files 3", "lines 0", "lines 7").Replace(jvMeasure)))
	require.NoError(t, err)
	require.Equal(t, want, got)

	for _, key := range uninstallKeys {
		at := strings.Index(jvMeasure, key+" ")
		require.GreaterOrEqual(t, at, 0, key)
		line := jvMeasure[at : at+strings.Index(jvMeasure[at:], "\n")+1]
		for what, text := range map[string]string{
			"missing":      strings.Replace(jvMeasure, line, "", 1),
			"twice":        jvMeasure + line,
			"no number":    strings.Replace(jvMeasure, line, key+" 77x\n", 1),
			"no value":     strings.Replace(jvMeasure, line, key+"\n", 1),
			"was not read": strings.Replace(jvMeasure, line, key+" -1\n", 1),
		} {
			_, err := ParseUninstall([]byte(text))
			require.ErrorContains(t, err, key, what)
			require.NotContains(t, err.Error(), "77", what)
			require.NotContains(t, err.Error(), strings.Fields(line)[1]+" ", what)
		}
	}
	_, err = ParseUninstall([]byte(jvMeasure + "dvr-files 77\n"))
	require.ErrorContains(t, err, "dvr-files")
	require.NotContains(t, err.Error(), "77")
	_, err = ParseUninstall([]byte(jvMeasure + "Hunter2 77\n"))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "Hunter2", "it is no key: it could be a value")
}

// jvMeasured is a clean measure at a time.
func jvMeasured(at time.Time) *Uninstall {
	return &Uninstall{MeasuredAt: at, DVRBytes: 600e6, StateOtherBytes: 2048, WebhookFileBytes: 4e6, WebhookFileLimit: 4 << 20}
}

func TestVerdictDVRDisk(t *testing.T) {
	last := t0.Add(4 * time.Hour)
	// kept feeds 4 h of heartbeats whose recording has the size that size
	// gives, and returns what a measure files.
	filed := func(t *testing.T, size func(at time.Time) float64, u *Uninstall) (Verdict, []Finding) {
		t.Helper()
		r := newJvRun(plan)
		r.edit = func(rec *Record) bool {
			if rec.Sample != nil {
				rec.Sample.Metrics[evidenceDVRKey] = size(rec.Sample.At)
				if rec.Sample.Metrics[evidenceDVRKey] < 0 {
					rec.Sample.MetricsErr = "timeout"
				}
			}
			return true
		}
		r.beats(4*time.Hour + SampleEvery)
		require.Equal(t, last, r.m.s.At)
		require.LessOrEqual(t, len(r.m.s.DVR), 1080)
		v, _ := r.verdict(u)
		return v, r.e.findings()
	}
	at := last.Add(-40 * time.Minute)
	sawtooth := func(high, low float64, drop time.Time) func(time.Time) float64 {
		return func(x time.Time) float64 {
			if x.Before(drop) {
				return high
			}
			return low
		}
	}
	measure := func(at time.Time, dvr int64) *Uninstall {
		u := jvMeasured(at)
		u.DVRBytes = dvr
		return u
	}

	// The metric at the measure counts, not the last sample.
	saw := sawtooth(805e6, 460e6, at)
	_, f := filed(t, saw, measure(at.Add(10*time.Second), 800e6))
	require.Empty(t, f)
	_, f = filed(t, saw, measure(at, 1.5*805e6))
	require.Len(t, f, 1)
	require.Equal(t, FindingID("dvr-disk", "dvr", at), f[0].ID)
	require.Equal(t, S2, f[0].Severity)
	require.InDelta(t, 1.5, f[0].Value, 0.001)
	v, f := filed(t, saw, measure(at, 2*805e6))
	require.Equal(t, S1, f[0].Severity)
	require.Contains(t, v.Reasons, "finding:"+f[0].ID)
	require.NotContains(t, v.Pending, "uninstall-dvr-disk")

	// A chunk deleted between the measure and the next sample.
	drop := at.Add(2 * time.Second)
	_, f = filed(t, sawtooth(805e6, 455e6, drop), measure(at.Add(4*time.Second), 800e6))
	require.Empty(t, f)

	// A metric of 0 makes no ratio.
	zero := func(time.Time) float64 { return 0 }
	_, f = filed(t, zero, measure(at, 4096))
	require.Empty(t, f)
	_, f = filed(t, zero, measure(at, 2<<20))
	require.Len(t, f, 1)
	require.Equal(t, S1, f[0].Severity)
	require.Equal(t, 2.0, f[0].Value)
	_, err := json.Marshal(f[0])
	require.NoError(t, err)

	// The tool was down around the measure: the peak of three hours.
	down := func(x time.Time) float64 {
		switch {
		case x.Sub(at).Abs() <= 5*time.Minute:
			return -1
		case x.Before(at):
			return 810e6
		}
		return 460e6
	}
	_, f = filed(t, down, measure(at, 800e6))
	require.Empty(t, f)
	_, f = filed(t, down, measure(at, 1100e6))
	require.Len(t, f, 1)
	require.Equal(t, S2, f[0].Severity)

	// A larger one 5 min before the measure is not beside it.
	_, f = filed(t, sawtooth(2000e6, 600e6, at.Add(-5*time.Minute)), measure(at, 1000e6))
	require.Len(t, f, 1)
	require.Equal(t, S2, f[0].Severity)

	// Three hours before the last heartbeat is fresh, and longer is stale.
	v, f = filed(t, saw, measure(last.Add(-3*time.Hour), 3000e6))
	require.Len(t, f, 1)
	require.NotContains(t, v.Pending, "uninstall-secret")
	v, f = filed(t, saw, measure(last.Add(-4*time.Hour), 3000e6))
	require.Empty(t, f)
	require.Subset(t, v.Pending, UninstallConditions())
}

func TestVerdictMeasureBounds(t *testing.T) {
	r := newJvRun(plan)
	r.beats(time.Minute)
	at := r.m.s.At
	for name, c := range map[string]struct {
		edit  func(u *Uninstall)
		bound string
		row   string
		sev   Severity
	}{
		"state 15 MiB":   {edit: func(u *Uninstall) { u.StateOtherBytes = 15 << 20 }},
		"state 17 MiB":   {func(u *Uninstall) { u.StateOtherBytes = 17 << 20 }, "state-other", "disk", S2},
		"webhooks 1.00":  {edit: func(u *Uninstall) { u.WebhookFileBytes = 4 << 20 }},
		"webhooks 1.02":  {func(u *Uninstall) { u.WebhookFileBytes = 102 * (4 << 20) / 100 }, "webhook-file-size", "webhook-file", S2},
		"webhooks of 0":  {func(u *Uninstall) { u.WebhookFileLimit = 0 }, "webhook-file-size", "webhook-file", S1},
		"a secret file":  {func(u *Uninstall) { u.SecretFiles = 1 }, "secret", "secret-scan", S1},
		"a journal line": {func(u *Uninstall) { u.SecretJournalLines = 1 }, "secret", "secret-scan", S1},
	} {
		t.Run(name, func(t *testing.T) {
			r := r.clone(t)
			u := jvMeasured(at)
			c.edit(u)
			v, _ := r.verdict(u)
			if c.bound == "" {
				require.Empty(t, r.e.findings())
				return
			}
			require.Len(t, r.e.findings(), 1)
			f := r.e.findings()[0]
			require.Equal(t, []any{c.bound, c.row, c.sev}, []any{f.Bound, f.Row, f.Severity})
			require.Contains(t, v.Reasons, "finding:"+f.ID)
		})
	}
}

// ForTestMeasured are the findings of a verdict over a minute of a clean run
// and a clean measure that edit changes.
var ForTestMeasured = func(t *testing.T, edit func(u *Uninstall)) []Finding {
	t.Helper()
	r := newJvRun(plan)
	r.beats(time.Minute)
	u := jvMeasured(r.m.s.At)
	edit(u)
	v, _ := r.verdict(u)
	return v.Findings
}
