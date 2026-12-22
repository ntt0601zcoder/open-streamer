package config

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// rwSeven is R-W7's example section, both targets, with a real secret and
// header value.
const rwSeven = `webhooks:
  file_root: /var/log/openstreamer
  targets:
    - name: ops
      url: https://hooks.example.com/os
      secret: SECRETVALUE-0123456789
      headers: {Authorization: Bearer HEADERVALUE}
      events: [stream.*, input.switched]
      streams: [cam1]
    - name: audit
      file: /var/log/openstreamer/events.jsonl
`

func TestWebhooksParse(t *testing.T) {
	p := parseOK(t, head()+rwSeven)
	w := p.Doc.Webhooks
	assert.Equal(t, "/var/log/openstreamer", w.FileRoot)
	require.Len(t, w.Targets, 2)
	assert.Equal(t, WebhookTarget{
		Name:    "ops",
		URL:     "https://hooks.example.com/os",
		Secret:  "SECRETVALUE-0123456789",
		Headers: map[string]string{"Authorization": "Bearer HEADERVALUE"},
		Events:  []string{"stream.*", "input.switched"},
		Streams: []string{"cam1"},
	}, w.Targets[0], "the document keeps the section as written")

	r := w.Resolved()
	ops, audit := r.Targets[0], r.Targets[1]
	assert.Equal(t, 10, ops.TimeoutSec)
	assert.Equal(t, 100, ops.BatchMax)
	assert.Equal(t, 1000, ops.BatchWaitMS)
	assert.Equal(t, 10000, ops.Queue)
	assert.Equal(t, 20, ops.MaxAttempts, "absent: 20 attempts, never unlimited")
	assert.Zero(t, ops.MaxBytes)
	assert.Zero(t, ops.Keep)
	assert.Equal(t, int64(104857600), audit.MaxBytes)
	assert.Equal(t, 5, audit.Keep)
	assert.Equal(t, 10000, audit.Queue)
	assert.Equal(t, 20, audit.MaxAttempts, "a file target too")
	assert.Zero(t, audit.TimeoutSec)
	assert.Zero(t, audit.BatchMax)
	assert.Zero(t, audit.BatchWaitMS)
	assert.Zero(t, w.Targets[1].Keep, "Resolved does not change the section it is called on")
	assert.Equal(t, r, r.Resolved())

	f := "/var/log/openstreamer/events.jsonl"
	assert.Equal(t, []string{f + ".1", f + ".2", f + ".3", f + ".4", f + ".5"}, w.Targets[1].RotationNames())
	assert.Equal(t, []string{f + ".1", f + ".2"}, WebhookTarget{File: f, Keep: 2}.RotationNames())
	assert.Nil(t, w.Targets[0].RotationNames(), "an http target has none")
	assert.Nil(t, WebhookTarget{File: f, Keep: 51}.RotationNames())
	assert.Nil(t, WebhookTarget{File: f, URL: "http://h/"}.RotationNames())

	// Values given are kept.
	p = parseOK(t, head()+`webhooks:
  targets:
    - name: a
      url: http://127.0.0.1:9/x?y=1
      timeout_sec: 60
      batch_max: 1
      batch_wait_ms: 60000
      queue: 100000
      max_attempts: 1000
      disabled: true
    - name: b
      url: http://127.0.0.1:9/x
      max_attempts: 1
      streams: []
      except_streams: [test1, not-there]
    - name: c
      url: http://127.0.0.1:9/x
      max_attempts: 0
`)
	rs := p.Doc.Webhooks.Resolved().Targets
	a := rs[0]
	assert.Equal(t, []int{60, 1, 60000, 100000, 1000}, []int{a.TimeoutSec, a.BatchMax, a.BatchWaitMS, a.Queue, a.MaxAttempts})
	assert.True(t, a.Disabled)
	assert.Equal(t, 1, rs[1].MaxAttempts)
	assert.Equal(t, []string{"test1", "not-there"}, rs[1].ExceptStreams, "beside an empty streams, which is none")
	assert.Equal(t, 20, rs[2].MaxAttempts, "0 is the default, not unlimited")
	p = parseOK(t, head()+"webhooks: {file_root: /srv/hooks, targets: [{name: f, file: /srv/hooks/a, max_attempts: 3}]}\n")
	assert.Equal(t, 3, p.Doc.Webhooks.Resolved().Targets[0].MaxAttempts, "file targets take max_attempts")

	// No webhooks key: the zero value.
	p = parseOK(t, head())
	assert.Equal(t, Webhooks{}, p.Doc.Webhooks)
	assert.Equal(t, Webhooks{}, p.Doc.Webhooks.Resolved())
	p = parseOK(t, head()+"webhooks: {}\n")
	assert.Equal(t, Webhooks{}, p.Doc.Webhooks)

	// The lenient parse keeps the section too.
	lp, skipped, err := ParseLenient([]byte(head()+rwSeven), testOpt)
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Equal(t, w, lp.Doc.Webhooks)

	// An unknown key in the section is refused, as anywhere else.
	_, err = Parse([]byte(head()+"webhooks: {targets: [{name: a, url: http://h/, nope: 1}]}\n"), testOpt)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "field nope not found")
}

// hookText is a config whose webhooks section has file_root root (none
// when empty) and the given target entries, each a YAML flow mapping.
func hookText(root string, targets ...string) string {
	s := head() + "webhooks:\n"
	if root != "" {
		s += "  file_root: " + root + "\n"
	}
	s += "  targets:\n"
	for _, t := range targets {
		s += "    - " + t + "\n"
	}
	return s
}

// hookErrors parses text and returns its errors' texts; the parse must
// fail with Errors.
func hookErrors(t *testing.T, text string) []string {
	t.Helper()
	_, err := Parse([]byte(text), testOpt)
	var es Errors
	require.ErrorAs(t, err, &es)
	return texts(es)
}

func TestWebhooksRefused(t *testing.T) {
	const (
		ops    = "webhooks.targets[0] (ops)"
		secret = "SECRETVALUE-0123456789"
		hdr    = "HEADERVALUE"
	)
	http := func(extra string) string { return "{name: ops, url: 'http://hooks.example/p', " + extra + "}" }
	file := func(extra string) string { return "{name: ops, file: /srv/hooks/a.jsonl, " + extra + "}" }
	many := make([]string, MaxWebhookTargets+1)
	for i := range many {
		many[i] = "{name: t" + strconv.Itoa(i) + ", url: 'http://h/'}"
	}
	list := func(n int, f func(i int) string) string { return "[" + strings.Join(seq(n, f), ", ") + "]" }

	rows := []struct {
		name    string
		root    string
		targets []string
		want    string
	}{
		{"ftp", "", []string{"{name: ops, url: 'ftp://h/x'}"}, ops + ".url: want http or https"},
		{"no scheme", "", []string{"{name: ops, url: 'hooks.example/p'}"}, ops + ".url: want http or https"},
		{"no host", "", []string{"{name: ops, url: 'http:///p'}"}, ops + ".url: has no host"},
		{"a port alone", "", []string{"{name: ops, url: 'http://:80/p'}"}, ops + ".url: has no host"},
		{"bad url", "", []string{"{name: ops, url: 'http://h:x" + secret + "/'}"}, ops + ".url: not a valid URL"},
		{"a fragment", "", []string{"{name: ops, url: 'http://h/p#" + secret + "'}"}, ops + ".url: has a fragment, want none"},
		{"an empty fragment", "", []string{"{name: ops, url: 'http://h/p#'}"}, ops + ".url: has a fragment, want none"},
		{"a long url", "", []string{"{name: ops, url: 'http://h/" + strings.Repeat("a", 2040) + "'}"}, ops + ".url: 2049 bytes, want at most 2048"},
		{"a masked url", "", []string{"{name: ops, url: 'http://u:xxxxx@h/'}"}, ops + ".url: " + msgMask},
		{"the bare mask", "", []string{"{name: ops, url: xxxxx}"}, ops + ".url: " + msgMask},
		{"url and file", "/srv/hooks", []string{"{name: ops, url: 'http://h/', file: /srv/hooks/a}"}, ops + ": url and file: want exactly one"},
		{"neither", "", []string{"{name: ops}"}, ops + ": url and file: want exactly one"},
		{"33 targets", "", many, "webhooks.targets: 33 targets, want at most 32"},
		{"a repeated name", "", []string{http(""), http("")}, `webhooks.targets[1] (ops).name: "ops" is repeated (webhooks.targets[0])`},
		{"a name Ops", "", []string{"{name: Ops, url: 'http://h/'}"}, `webhooks.targets[0] ("Ops").name: must match ^[a-z0-9][a-z0-9._-]{0,31}$`},
		{"no name", "", []string{"{url: 'http://h/'}"}, `webhooks.targets[0].name: must match ^[a-z0-9][a-z0-9._-]{0,31}$`},
		{"secret 15 bytes", "", []string{http("secret: " + secret[:15])}, ops + ".secret: 15 bytes, want 16 to 1024"},
		{"secret 1025 bytes", "", []string{http("secret: " + strings.Repeat("s", 1025))}, ops + ".secret: 1025 bytes, want 16 to 1024"},
		{"secret the mask", "", []string{http("secret: xxxxx")}, ops + ".secret: " + msgMask},
		{"secret Bearer mask", "", []string{http("secret: 'Bearer xxxxx'")}, ops + ".secret: " + msgMaskWord},
		{"secret a newline", "", []string{http(`secret: "` + secret + `\n"`)}, ops + ".secret: holds a byte other than printable ASCII"},
		{"secret a tab", "", []string{http(`secret: "` + secret + `\tx"`)}, ops + ".secret: holds a byte other than printable ASCII"},
		{"secret a space at its end", "", []string{http(`secret: "` + secret + ` "`)}, ops + ".secret: starts or ends with a space"},
		{"header Host", "", []string{http("headers: {Host: " + hdr + "}")}, ops + `.headers["Host"]: ` + forbiddenTextForTest},
		{"header X-OpenStreamer-Sig", "", []string{http("headers: {X-OpenStreamer-Sig: " + hdr + "}")}, ops + `.headers["X-OpenStreamer-Sig"]: ` + forbiddenTextForTest},
		{"header content-type", "", []string{http("headers: {content-type: " + hdr + "}")}, ops + `.headers["content-type"]: ` + forbiddenTextForTest},
		{"header User-Agent", "", []string{http("headers: {User-Agent: " + hdr + "}")}, ops + `.headers["User-Agent"]: ` + forbiddenTextForTest},
		{"header X-Requested-By", "", []string{http("headers: {X-Requested-By: " + hdr + "}")}, ops + `.headers["X-Requested-By"]: ` + forbiddenTextForTest},
		{"header value the mask", "", []string{http("headers: {X-Api-Key: xxxxx}")}, ops + `.headers["X-Api-Key"]: ` + msgMask},
		{"17 headers", "", []string{http("headers: {" + strings.Join(seq(17, func(i int) string { return "X-H" + strconv.Itoa(i) + ": " + hdr }), ", ") + "}")}, ops + ".headers: 17 headers, want at most 16"},
		{"events a type not declared", "", []string{http("events: [stream.nope]")}, ops + `.events[0]: "stream.nope", want a declared event type, <family>.* or *`},
		{"events a family not declared", "", []string{http("events: ['nope.*']")}, ops + `.events[0]: "nope.*", want a declared event type, <family>.* or *`},
		{"events a repeat", "", []string{http("events: ['stream.*', input.active, 'stream.*']")}, ops + `.events[2]: "stream.*" is repeated`},
		{"events 65", "", []string{http("events: " + list(65, func(int) string { return "'*'" }))}, ops + ".events: 65 entries, want at most 64"},
		{"streams a bad name", "", []string{http("streams: [Bad Name]")}, ops + `.streams[0]: "Bad Name", want a valid stream name`},
		{"streams a repeat", "", []string{http("streams: [cam, cam]")}, ops + `.streams[1]: "cam" is repeated`},
		{"streams 257", "", []string{http("streams: " + list(257, func(i int) string { return "c" + strconv.Itoa(i) }))}, ops + ".streams: 257 entries, want at most 256"},
		{"except_streams a bad name", "", []string{http("except_streams: [Bad Name]")}, ops + `.except_streams[0]: "Bad Name", want a valid stream name`},
		{"except_streams a repeat", "", []string{http("except_streams: [cam, cam]")}, ops + `.except_streams[1]: "cam" is repeated`},
		{"except_streams 257", "", []string{http("except_streams: " + list(257, func(i int) string { return "c" + strconv.Itoa(i) }))}, ops + ".except_streams: 257 entries, want at most 256"},
		{"except_streams with streams", "", []string{http("streams: [cam], except_streams: [test]")}, ops + ".except_streams: not together with streams"},
		{"timeout_sec 61", "", []string{http("timeout_sec: 61")}, ops + ".timeout_sec: 61, want 1 to 60"},
		{"timeout_sec -1", "", []string{http("timeout_sec: -1")}, ops + ".timeout_sec: -1, want 1 to 60"},
		{"batch_max 1001", "", []string{http("batch_max: 1001")}, ops + ".batch_max: 1001, want 1 to 1000"},
		{"batch_wait_ms 60001", "", []string{http("batch_wait_ms: 60001")}, ops + ".batch_wait_ms: 60001, want 1 to 60000"},
		{"queue 100001", "", []string{http("queue: 100001")}, ops + ".queue: 100001, want 1 to 100000"},
		{"queue -1 on a file target", "/srv/hooks", []string{file("queue: -1")}, ops + ".queue: -1, want 1 to 100000"},
		{"max_attempts 1001", "", []string{http("max_attempts: 1001")}, ops + ".max_attempts: 1001, want 1 to 1000"},
		{"max_attempts -1", "", []string{http("max_attempts: -1")}, ops + ".max_attempts: -1, want 1 to 1000"},
		{"max_attempts -5 on a file target", "/srv/hooks", []string{file("max_attempts: -5")}, ops + ".max_attempts: -5, want 1 to 1000"},
		{"max_attempts 1001 on a file target", "/srv/hooks", []string{file("max_attempts: 1001")}, ops + ".max_attempts: 1001, want 1 to 1000"},
		{"max_bytes 1000", "/srv/hooks", []string{file("max_bytes: 1000")}, ops + ".max_bytes: 1000, want 1048576 to 1099511627776"},
		{"max_bytes over 1 TiB", "/srv/hooks", []string{file("max_bytes: 1099511627777")}, ops + ".max_bytes: 1099511627777, want 1048576 to 1099511627776"},
		{"keep 51", "/srv/hooks", []string{file("keep: 51")}, ops + ".keep: 51, want 1 to 50"},
		{"secret on a file target", "/srv/hooks", []string{file("secret: " + secret)}, ops + ".secret: applies to http targets only"},
		{"headers on a file target", "/srv/hooks", []string{file("headers: {X-A: " + hdr + "}")}, ops + ".headers: applies to http targets only"},
		{"timeout_sec on a file target", "/srv/hooks", []string{file("timeout_sec: 5")}, ops + ".timeout_sec: applies to http targets only"},
		{"batch_max on a file target", "/srv/hooks", []string{file("batch_max: 5")}, ops + ".batch_max: applies to http targets only"},
		{"batch_wait_ms on a file target", "/srv/hooks", []string{file("batch_wait_ms: 5")}, ops + ".batch_wait_ms: applies to http targets only"},
		{"keep on an http target", "", []string{http("keep: 5")}, ops + ".keep: applies to file targets only"},
		{"max_bytes on an http target", "", []string{http("max_bytes: 1048576")}, ops + ".max_bytes: applies to file targets only"},
		{"file_root relative", "relative", []string{http("")}, "webhooks.file_root: want an absolute path"},
		{"file_root unclean", "/a/../b", []string{http("")}, "webhooks.file_root: want a clean path"},
		{"file_root /", "/", []string{http("")}, "webhooks.file_root: may not be the root directory"},
		{"file_root relative with a file target", "relative", []string{file("")}, "webhooks.file_root: want an absolute path"},
		{"a file target without file_root", "", []string{file("")}, ops + ".file: needs webhooks.file_root"},
	}
	for _, r := range rows {
		got := hookErrors(t, hookText(r.root, r.targets...))
		if assert.Len(t, got, 1, "%s: %v", r.name, got) {
			assert.Equal(t, r.want, got[0], r.name)
		}
		for _, g := range got {
			assert.NotContains(t, g, secret, r.name)
			assert.NotContains(t, g, secret[:15], r.name)
			assert.NotContains(t, g, hdr, r.name)
			assert.NotContains(t, g, "hooks.example", r.name)
			assert.NotContains(t, g, "http://", r.name)
		}
	}

	// Every error of the section is reported, not the first.
	got := hookErrors(t, hookText("", http("timeout_sec: 61, keep: 2"), "{name: Ops, url: 'ftp://h/'}"))
	assert.Equal(t, []string{
		ops + ".keep: applies to file targets only",
		ops + ".timeout_sec: 61, want 1 to 60",
		`webhooks.targets[1] ("Ops").name: must match ^[a-z0-9][a-z0-9._-]{0,31}$`,
		`webhooks.targets[1] ("Ops").url: want http or https`,
	}, got)

	// The limits pass.
	parseOK(t, hookText("", http("secret: "+strings.Repeat("s", 1024)+", timeout_sec: 1, batch_max: 1000, batch_wait_ms: 1, queue: 1")))
	parseOK(t, hookText("", http("secret: '"+secret[:16]+"', events: [stream.created]")))
	parseOK(t, hookText("", http("events: [webhook.test, 'stream.*', '*'], streams: "+list(256, func(i int) string { return "c" + strconv.Itoa(i) }))))
	parseOK(t, hookText("/srv/hooks", file("max_bytes: 1048576, keep: 50"), "{name: b, file: /srv/hooks/b, max_bytes: 1099511627776, keep: 1, queue: 100000}"))
	parseOK(t, hookText("", http("secret: 'a b c d e f g h i j', headers: {X-Api-Key: 'Bearer x', Authorization: y}")))
	parseOK(t, hookText("", "{name: a, url: 'https://u:pw@h:8443/p?q=1', headers: {}}"))
}

// seq is f of 0 to n-1.
func seq(n int, f func(i int) string) []string {
	s := make([]string, n)
	for i := range s {
		s[i] = f(i)
	}
	return s
}

// forbiddenTextForTest is spec's text for a header that may not be set.
const forbiddenTextForTest = "may not be set: a framing or hop-by-hop header, or one the reader sets itself"

func TestWebhookFilePath(t *testing.T) {
	const audit = "webhooks.targets[0] (audit).file: "
	target := func(name, file string, extra ...string) string {
		return "{name: " + name + ", file: '" + file + "'" + strings.Join(extra, "") + "}"
	}
	for _, f := range []string{"/srv/hooks/a.jsonl", "/srv/hooks/sub/a.jsonl", "/srv/hooks/..a"} {
		parseOK(t, hookText("/srv/hooks", target("audit", f)))
	}
	for f, want := range map[string]string{
		"a.jsonl":                  "want an absolute path",
		"/srv/hooks":               "must lie inside webhooks.file_root",
		"/srv/hooks/":              "want a clean path",
		"/srv/hooks/../etc/passwd": "want a clean path",
		"/srv/hooks//a":            "want a clean path",
		"/srv/hooks/./a":           "want a clean path",
		"/srv/hooks-evil/a":        "must lie inside webhooks.file_root",
		"/srv/hook":                "must lie inside webhooks.file_root",
		"/srv":                     "must lie inside webhooks.file_root",
		"/etc/passwd":              "must lie inside webhooks.file_root",
	} {
		got := hookErrors(t, hookText("/srv/hooks", target("audit", f)))
		assert.Equal(t, []string{audit + want}, got, f)
	}

	got := hookErrors(t, hookText("/srv/hooks", target("audit", "/srv/hooks/a.jsonl"), target("b", "/srv/hooks/a.jsonl")))
	assert.Equal(t, []string{"webhooks.targets[1] (b).file: is also the file of webhooks.targets[0] (audit)"}, got)

	got = hookErrors(t, hookText("/srv/hooks", target("audit", "/srv/hooks/a.jsonl", ", keep: 5"), target("b", "/srv/hooks/a.jsonl.2")))
	assert.Equal(t, []string{"webhooks.targets[1] (b).file: is a rotation name of webhooks.targets[0] (audit)"}, got)
	got = hookErrors(t, hookText("/srv/hooks", target("audit", "/srv/hooks/a.jsonl"), target("b", "/srv/hooks/a.jsonl.5")))
	assert.Equal(t, []string{"webhooks.targets[1] (b).file: is a rotation name of webhooks.targets[0] (audit)"}, got, "keep defaults to 5")
	got = hookErrors(t, hookText("/srv/hooks", target("b", "/srv/hooks/a.jsonl.1"), target("audit", "/srv/hooks/a.jsonl", ", keep: 1")))
	assert.Equal(t, []string{"webhooks.targets[1] (audit).file: has the file of webhooks.targets[0] (b) among its rotation names"}, got)

	// Past keep, a name is free; so is another directory's.
	parseOK(t, hookText("/srv/hooks", target("audit", "/srv/hooks/a.jsonl", ", keep: 2"), target("b", "/srv/hooks/a.jsonl.3")))
	parseOK(t, hookText("/srv/hooks", target("audit", "/srv/hooks/a.jsonl"), target("b", "/srv/hooks/x/a.jsonl.1")))
	// A disabled target counts as well.
	got = hookErrors(t, hookText("/srv/hooks", target("audit", "/srv/hooks/a", ", disabled: true"), target("b", "/srv/hooks/a")))
	assert.Len(t, got, 1)
}

func TestTargetRef(t *testing.T) {
	entry := func(text string) *yaml.Node {
		var n yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(text), &n))
		return n.Content[0]
	}
	assert.Equal(t, "webhooks.targets[2] (ops)", targetRef(2, entry("{name: ops, url: x}")))
	assert.Equal(t, "webhooks.targets[0] (a.b_c-1)", targetRef(0, entry("{name: a.b_c-1}")))
	assert.Equal(t, `webhooks.targets[1] ("Ops")`, targetRef(1, entry("{name: Ops}")))
	assert.Equal(t, `webhooks.targets[1] ("")`, targetRef(1, entry("{name: ''}")))
	assert.Equal(t, "webhooks.targets[3]", targetRef(3, entry("{url: x}")))
	assert.Equal(t, "webhooks.targets[3]", targetRef(3, entry("[a]")))
	long := strings.Repeat("N", 70)
	assert.Equal(t, fmt.Sprintf("webhooks.targets[0] (%q)", long[:64]+"…"), targetRef(0, entry("{name: "+long+"}")))
}

// Task 3's review, minor items: a control byte in file_root or file is
// refused, the root's error is not hidden by the cap on targets, and a
// document without a webhooks section encodes without one.
func TestWebhooksMinor(t *testing.T) {
	got := hookErrors(t, head()+"webhooks:\n  file_root: \"/srv/ho\\x01oks\"\n  targets: [{name: a, url: 'http://h/'}]\n")
	assert.Equal(t, []string{"webhooks.file_root: holds a control byte"}, got)
	got = hookErrors(t, head()+"webhooks:\n  file_root: /srv/hooks\n  targets: [{name: audit, file: \"/srv/hooks/a\\nb\"}]\n")
	assert.Equal(t, []string{"webhooks.targets[0] (audit).file: holds a control byte"}, got)
	got = hookErrors(t, head()+"webhooks:\n  file_root: /srv/hooks\n  targets: [{name: audit, file: \"/srv/hooks/a\\tb\"}]\n")
	assert.Equal(t, []string{"webhooks.targets[0] (audit).file: holds a control byte"}, got)
	parseOK(t, head()+"webhooks:\n  file_root: /srv/hooks\n  targets: [{name: audit, file: \"/srv/hooks/a\\x7fb c\"}]\n")

	many := make([]string, MaxWebhookTargets+1)
	for i := range many {
		many[i] = "{name: t" + strconv.Itoa(i) + ", url: 'http://h/'}"
	}
	got = hookErrors(t, hookText("relative", many...))
	assert.Equal(t, []string{"webhooks.file_root: want an absolute path", "webhooks.targets: 33 targets, want at most 32"}, got)

	out, err := yaml.Marshal(Document{Version: 1})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "webhooks")
	out, err = yaml.Marshal(Document{Version: 1, Webhooks: Webhooks{FileRoot: "/srv/hooks"}})
	require.NoError(t, err)
	assert.Contains(t, string(out), "webhooks:\n    file_root: /srv/hooks\n")
}
