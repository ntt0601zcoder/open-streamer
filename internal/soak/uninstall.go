package soak

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Uninstall is the measure: what uninstall.sh --measure read of the disk and
// of the journal while the server and the load ran.
type Uninstall struct {
	MeasuredAt                                                    time.Time
	DVRBytes, StateOtherBytes, WebhookFileBytes, WebhookFileLimit int64
	SecretFiles, SecretJournalLines                               int
}

// uninstallKeys are the keys of the measure's lines, in the script's order.
var uninstallKeys = []string{
	"measured-at", "dvr-bytes", "state-other-bytes", "webhook-file-bytes", "webhook-file-limit", "secret-files", "secret-journal-lines",
}

// ParseUninstall reads the seven "key value" lines of the measure, each
// exactly once. An error names a key at most, and never a value. A value
// below 0 is refused as well: the removal prints -1 for what it could not
// read, and that must not pass for a small one.
func ParseUninstall(b []byte) (Uninstall, error) {
	values := map[string]int64{}
	for line := range strings.Lines(string(b)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		if key == "" && value == "" {
			continue
		}
		if !slices.Contains(uninstallKeys, key) {
			if !uninstallKeyLike(key) {
				return Uninstall{}, errors.New("soak: the measure has a line that is no key and value")
			}
			return Uninstall{}, fmt.Errorf("soak: the measure has an unknown key %s", key)
		}
		if _, ok := values[key]; ok {
			return Uninstall{}, fmt.Errorf("soak: the measure has %s twice", key)
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return Uninstall{}, fmt.Errorf("soak: the measure's %s is not a number", key)
		}
		if n < 0 {
			return Uninstall{}, fmt.Errorf("soak: the measure's %s was not read", key)
		}
		values[key] = n
	}
	for _, key := range uninstallKeys {
		if _, ok := values[key]; !ok {
			return Uninstall{}, fmt.Errorf("soak: the measure has no %s", key)
		}
	}
	return Uninstall{
		MeasuredAt: time.Unix(values["measured-at"], 0).UTC(),
		DVRBytes:   values["dvr-bytes"], StateOtherBytes: values["state-other-bytes"],
		WebhookFileBytes: values["webhook-file-bytes"], WebhookFileLimit: values["webhook-file-limit"],
		SecretFiles: int(values["secret-files"]), SecretJournalLines: int(values["secret-journal-lines"]),
	}, nil
}

// uninstallKeyLike reports whether a word can be shown as a key: short, and
// made of letters and dashes alone. What is not could be a value.
func uninstallKeyLike(key string) bool {
	return key != "" && len(key) <= 32 && strings.Trim(key, "abcdefghijklmnopqrstuvwxyz-") == ""
}

const (
	// uninstallNear is how far from the measure a sample of the recording's
	// size may be, on either side, to be read beside it.
	uninstallNear = time.Minute
	// uninstallKept is how long before the last heartbeat a measure counts,
	// and how much heartbeat time of the recording's size is kept.
	uninstallKept = 3 * time.Hour
	// uninstallLeast is the recording's size on the disk that says nothing
	// when the metric is 0.
	uninstallLeast = 1 << 20
)

// uninstallSample is one reading of the recording's size.
type uninstallSample struct {
	At    time.Time
	Beat  time.Duration // the heartbeat time of the run
	Bytes float64
}

// uninstallStale reports whether a measure is too old to be judged beside
// the last heartbeat.
func uninstallStale(u Uninstall, last time.Time) bool { return last.Sub(u.MeasuredAt) > uninstallKept }

// uninstallBeside is the recording's size that the measure is held against:
// the largest sample near it, else the peak of all that are kept.
func uninstallBeside(u Uninstall, kept []uninstallSample) float64 {
	near, peak, found := 0.0, 0.0, false
	for _, s := range kept {
		peak = max(peak, s.Bytes)
		if s.At.Sub(u.MeasuredAt).Abs() <= uninstallNear {
			near, found = max(near, s.Bytes), true
		}
	}
	if found {
		return near
	}
	return peak
}

// uninstallRatio is n over of; false when that is no number.
func uninstallRatio(n int64, of float64) (ratio float64, ok bool) {
	if of <= 0 {
		return 0, false
	}
	return float64(n) / of, true
}

// uninstallFile files the four bounds of a measure.
func uninstallFile(e judgeEnv, u Uninstall, kept []uninstallSample) {
	overNothing := func(bound string) float64 { // an infinite ratio is no JSON number
		b, _ := BoundByID(bound)
		return b.S1
	}
	dvr, ok := uninstallRatio(u.DVRBytes, uninstallBeside(u, kept))
	if !ok && u.DVRBytes >= uninstallLeast {
		dvr = overNothing("dvr-disk")
	}
	e.file("dvr-disk", "dvr", u.MeasuredAt, dvr)
	e.file("state-other", "disk", u.MeasuredAt, float64(u.StateOtherBytes)/(1<<20))
	webhooks, ok := uninstallRatio(u.WebhookFileBytes, float64(u.WebhookFileLimit))
	if !ok && u.WebhookFileBytes > 0 {
		webhooks = overNothing("webhook-file-size")
	}
	e.file("webhook-file-size", "webhook-file", u.MeasuredAt, webhooks)
	e.file("secret", "secret-scan", u.MeasuredAt, float64(u.SecretFiles)+float64(u.SecretJournalLines))
}

// uninstallTable shows the measure's lines, and the two ratios.
func uninstallTable(u Uninstall, kept []uninstallSample) Table {
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	ratio := func(v int64, of float64) string {
		r, ok := uninstallRatio(v, of)
		if !ok {
			return "-"
		}
		return strconv.FormatFloat(r, 'f', 2, 64)
	}
	return Table{Title: reportMeasure, Head: []string{"Line", "Value", "Ratio"}, Rows: [][]string{
		{"measured-at", reportTime(u.MeasuredAt), "-"},
		{"dvr-bytes", n(u.DVRBytes), ratio(u.DVRBytes, uninstallBeside(u, kept))},
		{"state-other-bytes", n(u.StateOtherBytes), "-"},
		{"webhook-file-bytes", n(u.WebhookFileBytes), ratio(u.WebhookFileBytes, float64(u.WebhookFileLimit))},
		{"webhook-file-limit", n(u.WebhookFileLimit), "-"},
		{"secret-files", strconv.Itoa(u.SecretFiles), "-"},
		{"secret-journal-lines", strconv.Itoa(u.SecretJournalLines), "-"},
	}}
}
