package config

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Webhooks is the webhooks section (R-W7): the targets events are sent to,
// and the directory every file target writes in. FileRoot takes effect
// only at a restart (R-W9); the targets are applied live.
type Webhooks struct {
	// FileRoot is the directory file targets write in: absolute, clean,
	// not "/". A file target needs it.
	FileRoot string          `yaml:"file_root"`
	Targets  []WebhookTarget `yaml:"targets"`
}

// WebhookTarget is one entry of webhooks.targets: an http target (URL) or
// a file target (File), exactly one. Secret, Headers, TimeoutSec, BatchMax
// and BatchWaitMS are for http targets only, MaxBytes and Keep for file
// targets only; Events, Streams, ExceptStreams (never with Streams), Queue
// and MaxAttempts are for both.
// Zero means the default for every number (Resolved). Secret, the header
// values and the URL's credential are write-only (R-W8).
type WebhookTarget struct {
	Name          string            `yaml:"name"`
	URL           string            `yaml:"url"`
	File          string            `yaml:"file"`
	Secret        string            `yaml:"secret"`
	Headers       map[string]string `yaml:"headers"`
	Events        []string          `yaml:"events"`
	Streams       []string          `yaml:"streams"`
	ExceptStreams []string          `yaml:"except_streams"`
	TimeoutSec    int               `yaml:"timeout_sec"`
	BatchMax      int               `yaml:"batch_max"`
	BatchWaitMS   int               `yaml:"batch_wait_ms"`
	Queue         int               `yaml:"queue"`
	MaxAttempts   int               `yaml:"max_attempts"`
	MaxBytes      int64             `yaml:"max_bytes"`
	Keep          int               `yaml:"keep"`
	Disabled      bool              `yaml:"disabled"`
}

// MaxWebhookTargets is the most targets the webhooks section holds.
const MaxWebhookTargets = 32

// The ranges and defaults of a target's fields (R-W7).
const (
	maxTargetEvents  = 64
	maxTargetStreams = 256
	minSecretBytes   = 16
	maxSecretBytes   = 1024

	defaultTimeoutSec  = 10
	maxTimeoutSec      = 60
	defaultBatchMax    = 100
	maxBatchMax        = 1000
	defaultBatchWaitMS = 1000
	maxBatchWaitMS     = 60000
	defaultQueue       = 10000
	maxQueue           = 100000
	defaultMaxAttempts = 20
	maxMaxAttempts     = 1000

	minMaxBytes     int64 = 1 << 20
	defaultMaxBytes int64 = 100 << 20
	maxMaxBytes     int64 = 1 << 40
	defaultKeep           = 5
	maxKeep               = 50
)

// webhookReserved are the header names a target may not set beyond R-D9's,
// in lower case (R-W7): the sender sets them itself. X-Requested-By keeps a
// target pointed at this server's API from passing its write check (R-W10).
var webhookReserved = []string{"content-type", "user-agent", "x-requested-by", "x-openstreamer-"}

// The texts of a mask where a secret belongs, as the stream checks word
// them.
const (
	msgMask     = "holds the redaction mask, not the secret; send the real value"
	msgMaskWord = "holds the redaction mask as a word, not the secret; send the real value"
)

// isHTTP and isFile report the target's kind as written; a target with
// both or neither is of no kind.
func (t WebhookTarget) isHTTP() bool { return t.URL != "" && t.File == "" }
func (t WebhookTarget) isFile() bool { return t.File != "" && t.URL == "" }

// Resolved returns w with R-W7's defaults filled in for each target of its
// kind: timeout_sec, batch_max and batch_wait_ms for an http target,
// max_bytes and keep for a file target, queue and max_attempts for both.
// A target of no kind gets queue and max_attempts only. w's targets are
// not changed.
func (w Webhooks) Resolved() Webhooks {
	if w.Targets == nil {
		return w
	}
	targets := make([]WebhookTarget, len(w.Targets))
	for i, t := range w.Targets {
		targets[i] = t.resolved()
	}
	w.Targets = targets
	return w
}

// resolved is the target with its defaults filled in (Resolved).
func (t WebhookTarget) resolved() WebhookTarget {
	def := func(p *int, v int) {
		if *p == 0 {
			*p = v
		}
	}
	def(&t.Queue, defaultQueue)
	def(&t.MaxAttempts, defaultMaxAttempts)
	switch {
	case t.isHTTP():
		def(&t.TimeoutSec, defaultTimeoutSec)
		def(&t.BatchMax, defaultBatchMax)
		def(&t.BatchWaitMS, defaultBatchWaitMS)
	case t.isFile():
		if t.MaxBytes == 0 {
			t.MaxBytes = defaultMaxBytes
		}
		def(&t.Keep, defaultKeep)
	}
	return t
}

// RotationNames returns the names the file target's old files take when
// it rotates, <file>.1 to <file>.<keep>, keep resolved; nil for a target
// that is no file target, or whose keep is outside 1 to 50.
func (t WebhookTarget) RotationNames() []string {
	r := t.resolved()
	if !r.isFile() || r.Keep < 1 || r.Keep > maxKeep {
		return nil
	}
	names := make([]string, r.Keep)
	for i := range names {
		names[i] = r.File + "." + strconv.Itoa(i+1)
	}
	return names
}

// targetRef is how errors and Unmask name target entry i:
// "webhooks.targets[2] (ops)", the name quoted when it is not a valid
// target name, "webhooks.targets[2]" without one (entryRef's rule, for
// this section).
func targetRef(i int, e *yaml.Node) string {
	name, ok := entryName(e)
	return targetRefName(i, name, ok)
}

// targetRefName is targetRef for a name already read: has tells whether
// the entry has one.
func targetRefName(i int, name string, has bool) string {
	ref := "webhooks.targets[" + strconv.Itoa(i) + "]"
	switch {
	case !has:
		return ref
	case userNameRE.MatchString(name):
		return ref + " (" + name + ")"
	default:
		if len(name) > 64 {
			name = strings.ToValidUTF8(name[:64], "") + "…"
		}
		return ref + " (" + strconv.Quote(name) + ")"
	}
}

// check returns every error of the section, each naming its key (R-W7,
// R-W8's Parse rule, R-W9's lexical rule). It never looks at the file
// system, and no error quotes a secret, a header value, a URL or a path.
func (w Webhooks) check() []error {
	var errs []error
	rootOK := false
	if w.FileRoot != "" {
		if err := checkAbsClean(w.FileRoot); err != nil {
			errs = append(errs, fmt.Errorf("webhooks.file_root: %w", err))
		} else if w.FileRoot == string(filepath.Separator) {
			errs = append(errs, errors.New("webhooks.file_root: may not be the root directory"))
		} else {
			rootOK = true
		}
	}
	if n := len(w.Targets); n > MaxWebhookTargets {
		// Not looked at one by one, as the users are not; the root's own
		// error is still reported.
		return append(errs, fmt.Errorf("webhooks.targets: %d targets, want at most %d", n, MaxWebhookTargets))
	}
	type fileOf struct {
		ref   string
		file  string
		names []string
	}
	var files []fileOf
	first := make(map[string]int, len(w.Targets))
	for i, t := range w.Targets {
		ref := targetRefName(i, t.Name, t.Name != "")
		if !userNameRE.MatchString(t.Name) {
			errs = append(errs, fmt.Errorf("%s.name: must match %s", ref, userNameRE))
		} else if j, dup := first[t.Name]; dup {
			errs = append(errs, fmt.Errorf("%s.name: %q is repeated (webhooks.targets[%d])", ref, t.Name, j))
		} else {
			first[t.Name] = i
		}
		errs = append(errs, t.check(ref)...)
		if t.isFile() {
			switch err := checkAbsClean(t.File); {
			case w.FileRoot == "":
				errs = append(errs, fmt.Errorf("%s.file: needs webhooks.file_root", ref))
			case err != nil:
				errs = append(errs, fmt.Errorf("%s.file: %w", ref, err))
			case !rootOK:
				// The root's own error is enough.
			case !strictlyInside(t.File, w.FileRoot):
				errs = append(errs, fmt.Errorf("%s.file: must lie inside webhooks.file_root", ref))
			default:
				files = append(files, fileOf{ref: ref, file: t.File, names: t.RotationNames()})
			}
		}
	}
	for j, b := range files {
		for _, a := range files[:j] {
			switch {
			case a.file == b.file:
				errs = append(errs, fmt.Errorf("%s.file: is also the file of %s", b.ref, a.ref))
			case slices.Contains(a.names, b.file):
				errs = append(errs, fmt.Errorf("%s.file: is a rotation name of %s", b.ref, a.ref))
			case slices.Contains(b.names, a.file):
				errs = append(errs, fmt.Errorf("%s.file: has the file of %s among its rotation names", b.ref, a.ref))
			}
		}
	}
	return errs
}

// check returns the errors of one target, named ref, but for its name and
// its file's place, which the section judges.
func (t WebhookTarget) check(ref string) []error {
	var errs []error
	add := func(field, format string, a ...any) {
		errs = append(errs, fmt.Errorf("%s.%s: %s", ref, field, fmt.Sprintf(format, a...)))
	}
	switch {
	case (t.URL == "") == (t.File == ""):
		errs = append(errs, fmt.Errorf("%s: url and file: want exactly one", ref))
	case t.isHTTP():
		if err := checkWebhookURL(t.URL); err != nil {
			add("url", "%v", err)
		}
		if t.MaxBytes != 0 {
			add("max_bytes", "applies to file targets only")
		}
		if t.Keep != 0 {
			add("keep", "applies to file targets only")
		}
	case t.isFile():
		if t.Secret != "" {
			add("secret", "applies to http targets only")
		}
		if len(t.Headers) > 0 {
			add("headers", "applies to http targets only")
		}
		for _, f := range []struct {
			key string
			v   int
		}{{"timeout_sec", t.TimeoutSec}, {"batch_max", t.BatchMax}, {"batch_wait_ms", t.BatchWaitMS}} {
			if f.v != 0 {
				add(f.key, "applies to http targets only")
			}
		}
	}
	r := t.resolved()
	if t.isHTTP() {
		if t.Secret != "" {
			if err := checkSecret(t.Secret); err != nil {
				add("secret", "%v", err)
			}
		}
		if err := spec.CheckHeaderMap(ref+".headers", t.Headers, webhookReserved); err != nil {
			errs = append(errs, err)
		}
		for _, f := range []struct {
			key     string
			v, high int
		}{
			{"timeout_sec", r.TimeoutSec, maxTimeoutSec},
			{"batch_max", r.BatchMax, maxBatchMax},
			{"batch_wait_ms", r.BatchWaitMS, maxBatchWaitMS},
		} {
			if f.v < 1 || f.v > f.high {
				add(f.key, "%d, want 1 to %d", f.v, f.high)
			}
		}
	}
	if t.isFile() {
		if r.MaxBytes < minMaxBytes || r.MaxBytes > maxMaxBytes {
			add("max_bytes", "%d, want %d to %d", r.MaxBytes, minMaxBytes, maxMaxBytes)
		}
		if r.Keep < 1 || r.Keep > maxKeep {
			add("keep", "%d, want 1 to %d", r.Keep, maxKeep)
		}
	}
	if r.Queue < 1 || r.Queue > maxQueue {
		add("queue", "%d, want 1 to %d", r.Queue, maxQueue)
	}
	if r.MaxAttempts < 1 || r.MaxAttempts > maxMaxAttempts {
		add("max_attempts", "%d, want 1 to %d", r.MaxAttempts, maxMaxAttempts)
	}
	errs = append(errs, checkList(ref+".events", t.Events, maxTargetEvents, events.ValidPattern,
		"want a declared event type, <family>.* or *")...)
	errs = append(errs, checkList(ref+".streams", t.Streams, maxTargetStreams, spec.ValidName,
		"want a valid stream name")...)
	if len(t.ExceptStreams) > 0 && len(t.Streams) > 0 {
		add("except_streams", "not together with streams")
	}
	errs = append(errs, checkList(ref+".except_streams", t.ExceptStreams, maxTargetStreams, spec.ValidName,
		"want a valid stream name")...)
	return errs
}

// checkList checks a filter list under field: at most limit entries, each
// valid, none repeated (R-W13).
func checkList(field string, list []string, limit int, valid func(string) bool, want string) []error {
	if len(list) > limit {
		return []error{fmt.Errorf("%s: %d entries, want at most %d", field, len(list), limit)}
	}
	var errs []error
	for i, v := range list {
		switch {
		case !valid(v):
			errs = append(errs, fmt.Errorf("%s[%d]: %s, %s", field, i, spec.Quote(v), want))
		case slices.Contains(list[:i], v):
			errs = append(errs, fmt.Errorf("%s[%d]: %s is repeated", field, i, spec.Quote(v)))
		}
	}
	return errs
}

// checkWebhookURL checks a target's URL (R-W7): at most spec.MaxURLBytes,
// never a mask, http or https, a host, no fragment. Its errors never quote
// the URL, nor the parser's message, which would.
func checkWebhookURL(raw string) error {
	switch {
	case len(raw) > spec.MaxURLBytes:
		return fmt.Errorf("%d bytes, want at most %d", len(raw), spec.MaxURLBytes)
	case raw == redact.Mask || redact.Masked(raw) || redact.HoldsMask(raw):
		return errors.New(msgMask)
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("not a valid URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return errors.New("want http or https")
	case u.Host == "" || u.Hostname() == "":
		return errors.New("has no host")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return errors.New("has a fragment, want none")
	}
	return nil
}

// checkSecret checks an HMAC secret (R-W7): not the mask nor holding it as
// a word, printable ASCII, no space at its ends, 16 to 1024 bytes. Its
// errors never quote it.
func checkSecret(s string) error {
	switch {
	case s == redact.Mask:
		return errors.New(msgMask)
	case slices.Contains(strings.Fields(s), redact.Mask):
		return errors.New(msgMaskWord)
	}
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c > 0x7e {
			return errors.New("holds a byte other than printable ASCII")
		}
	}
	switch {
	case s[0] == ' ' || s[len(s)-1] == ' ':
		return errors.New("starts or ends with a space")
	case len(s) < minSecretBytes || len(s) > maxSecretBytes:
		return fmt.Errorf("%d bytes, want %d to %d", len(s), minSecretBytes, maxSecretBytes)
	}
	return nil
}

// checkAbsClean refuses a path that holds a control byte (below 0x20),
// is not absolute or is not clean (filepath.Clean would change it). Its
// errors never quote the path.
func checkAbsClean(p string) error {
	for i := range len(p) {
		if p[i] < 0x20 {
			return errors.New("holds a control byte")
		}
	}
	switch {
	case !filepath.IsAbs(p):
		return errors.New("want an absolute path")
	case filepath.Clean(p) != p:
		return errors.New("want a clean path")
	}
	return nil
}

// strictlyInside reports whether the clean absolute path p lies inside
// the clean absolute directory root and is not root itself, so that
// /srv/hooks-evil/a is not inside /srv/hooks.
func strictlyInside(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
