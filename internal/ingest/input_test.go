package ingest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The MPEG-TS inputs, which take program and pids, and the others, which refuse them. devTSInputURLs are ParseDev's
// local file forms, which take them too.
var (
	tsInputURLs    = []string{"udp://:5000", "srt://h:9000", "http://h/x", "https://h/x.m3u8", "https+insecure://h/x", "m://a.ts"}
	devTSInputURLs = []string{"file:///a.ts", "/a.ts"}
	nonTSInputURLs = []string{
		"rtmp://h/a/b", "rtmps://h/a/b", "rtmps+insecure://h/a/b", "rtsp://h/s", "rtsps://h/s", "rtsps+insecure://h/s",
		"copy://cam",
	}
)

func TestParseInput(t *testing.T) {
	const (
		errSelection = "program and pids are for MPEG-TS inputs: udp, srt, http, https and a .ts VOD file"
		errHeaders   = "headers are for http and https inputs"
	)
	refused := func(t *testing.T, in Input, msg string) {
		t.Helper()
		_, err := ParseInput(in)
		require.Error(t, err)
		assert.Equal(t, "ingest: parse "+Redact(in.URL)+": "+msg, err.Error())
	}

	// Program and pids: the MPEG-TS inputs only.
	for _, u := range tsInputURLs {
		want, err := Parse(u)
		require.NoError(t, err, u)
		got, err := ParseInput(Input{URL: u, Program: 2, PIDs: []int{256}})
		require.NoError(t, err, u)
		assert.Equal(t, want, got, u)
	}
	for _, u := range devTSInputURLs {
		want, err := ParseDev(u)
		require.NoError(t, err, u)
		p, err := parseInput(Input{URL: u, Program: 2, PIDs: []int{256}}, true)
		require.NoError(t, err, u)
		assert.Equal(t, want, p.spec, u)
	}
	for _, u := range nonTSInputURLs {
		refused(t, Input{URL: u, Program: 2}, errSelection)
		refused(t, Input{URL: u, PIDs: []int{256}}, errSelection)
		refused(t, Input{URL: u, Program: 2, PIDs: []int{256}}, errSelection)
	}

	// Headers: http and https only, a file included in the refusals.
	hdr := NewHeaders(map[string]string{"A": "x"})
	for _, u := range []string{"http://h/x", "https://h/x.m3u8", "https+insecure://h/x.m3u8"} {
		_, err := ParseInput(Input{URL: u, Headers: hdr})
		require.NoError(t, err, u)
	}
	for _, u := range append([]string{"udp://:5000", "srt://h:9000", "m://a.ts"}, nonTSInputURLs...) {
		refused(t, Input{URL: u, Headers: hdr}, errHeaders)
	}
	for _, u := range devTSInputURLs {
		_, err := parseInput(Input{URL: u, Headers: hdr}, true)
		require.EqualError(t, err, "ingest: parse "+Redact(u)+": "+errHeaders, u)
	}

	// Timeout: every scheme takes a positive one; a negative one is refused.
	for _, u := range append(append([]string{}, tsInputURLs...), nonTSInputURLs...) {
		_, err := ParseInput(Input{URL: u, Timeout: 5 * time.Second})
		require.NoError(t, err, u)
		refused(t, Input{URL: u, Timeout: -1}, "invalid timeout -1ns")
	}

	// The ranges, without I/O: nothing listens on these ports and nothing is dialled.
	for _, u := range []string{"udp://:5000", "http://127.0.0.1:1/x"} {
		refused(t, Input{URL: u, Program: -1}, "invalid program -1")
		refused(t, Input{URL: u, Program: 65536}, "invalid program 65536")
		refused(t, Input{URL: u, PIDs: []int{256, 8192}}, "invalid pid 8192")
		refused(t, Input{URL: u, PIDs: []int{-1}}, "invalid pid -1")
		_, err := ParseInput(Input{URL: u, Program: 65535, PIDs: []int{0, 8191}})
		require.NoError(t, err, u)
	}

	// An input with only a URL is Parse, Spec and error.
	for _, tt := range parseRows {
		want, wantErr := Parse(tt.url)
		got, err := ParseInput(Input{URL: tt.url})
		assert.Equal(t, want, got, tt.url)
		assert.Equal(t, wantErr, err, tt.url)
	}
	for _, u := range parseBad {
		_, wantErr := Parse(u)
		require.Error(t, wantErr, u)
		_, err := ParseInput(Input{URL: u})
		require.Error(t, err, u)
		assert.Equal(t, wantErr.Error(), err.Error(), u)
	}

	// A refusal hides the URL's password.
	_, err := ParseInput(Input{URL: "rtsp://u:" + vPW + "@h/s", Program: 2})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), vPW)
	_, err = ParseInput(Input{URL: "rtsp://u:" + vPW + "@h/s", Headers: hdr})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), vPW)

	// The selection, as the demuxer takes it.
	p, err := parseInput(Input{URL: "udp://:5000", Program: 65535, PIDs: []int{8191, 0, 256}}, false)
	require.NoError(t, err)
	assert.Equal(t, selection{program: 65535, pids: []uint16{8191, 0, 256}}, p.selection())
	p, err = parse("udp://:5000")
	require.NoError(t, err)
	assert.Equal(t, selection{}, p.selection())
}

func TestInputEqual(t *testing.T) {
	const u = "http://h/x.m3u8"
	hdr := func(m map[string]string) Headers { return NewHeaders(m) }
	for _, c := range []struct {
		name        string
		a, b        Input
		same, equal bool
	}{
		{"zero", Input{}, Input{}, true, true},
		{"nil and empty pids", Input{URL: u}, Input{URL: u, PIDs: []int{}}, true, true},
		{"zero and NewHeaders(nil)", Input{URL: u}, Input{URL: u, Headers: NewHeaders(nil)}, true, true},
		{"zero and NewHeaders({})", Input{URL: u}, Input{URL: u, Headers: hdr(map[string]string{})}, true, true},
		{"url", Input{URL: u}, Input{URL: u + "?a=1"}, false, false},
		{"program", Input{URL: u, Program: 1}, Input{URL: u, Program: 2}, false, false},
		{"pid order", Input{URL: u, PIDs: []int{256, 257}}, Input{URL: u, PIDs: []int{257, 256}}, false, false},
		{"pids", Input{URL: u, PIDs: []int{256}}, Input{URL: u, PIDs: []int{256, 257}}, false, false},
		{
			"one header value",
			Input{URL: u, Headers: hdr(map[string]string{"A": "1", "B": "2"})},
			Input{URL: u, Headers: hdr(map[string]string{"A": "1", "B": "3"})},
			false, false,
		},
		{
			"a header more",
			Input{URL: u, Headers: hdr(map[string]string{"A": "1"})},
			Input{URL: u, Headers: hdr(map[string]string{"A": "1", "B": "2"})},
			false, false,
		},
		{
			"header and none",
			Input{URL: u, Headers: hdr(map[string]string{"A": "1"})},
			Input{URL: u},
			false, false,
		},
		{
			"name case",
			Input{URL: u, Headers: hdr(map[string]string{"x-a": "1"})},
			Input{URL: u, Headers: hdr(map[string]string{"X-A": "1"})},
			true, true,
		},
		{
			"value case",
			Input{URL: u, Headers: hdr(map[string]string{"X-A": "v"})},
			Input{URL: u, Headers: hdr(map[string]string{"X-A": "V"})},
			false, false,
		},
		{"timeout", Input{URL: u, Timeout: time.Second}, Input{URL: u, Timeout: 2 * time.Second}, true, false},
		{
			"all equal",
			Input{URL: u, Program: 2, PIDs: []int{256}, Headers: hdr(map[string]string{"A": "1"}), Timeout: time.Second},
			Input{URL: u, Program: 2, PIDs: []int{256}, Headers: hdr(map[string]string{"a": "1"}), Timeout: time.Second},
			true, true,
		},
	} {
		assert.Equal(t, c.same, c.a.SameSource(c.b), "%s: SameSource", c.name)
		assert.Equal(t, c.same, c.b.SameSource(c.a), "%s: SameSource reversed", c.name)
		assert.Equal(t, c.equal, c.a.Equal(c.b), "%s: Equal", c.name)
		assert.Equal(t, c.equal, c.b.Equal(c.a), "%s: Equal reversed", c.name)
	}

	// Names that are not tokens are not made canonical; Equal still ignores their ASCII case.
	assert.True(t, hdr(map[string]string{"a b": "1"}).Equal(hdr(map[string]string{"A B": "1"})))
	assert.False(t, hdr(map[string]string{"é": "1"}).Equal(hdr(map[string]string{"É": "1"})))
	assert.Equal(t, 0, Headers{}.Len())
	assert.Equal(t, 2, hdr(map[string]string{"A": "1", "b": "2"}).Len())
}

func TestInputString(t *testing.T) {
	hdr := NewHeaders(map[string]string{"A": "1", "B": "2"})
	assert.Equal(t, "Input(http://h/x.m3u8, program 2, 3 pids, 2 headers, 30s)",
		Input{URL: "http://h/x.m3u8", Program: 2, PIDs: []int{1, 2, 3}, Headers: hdr, Timeout: 30 * time.Second}.String())
	assert.Equal(t, "Input(http://h/x.m3u8)", Input{URL: "http://h/x.m3u8"}.String())
	assert.Equal(t, "Input(udp://:5000, 1 pid)", Input{URL: "udp://:5000", PIDs: []int{256}}.String())
	assert.Equal(t, "Input(http://h/x, 1 header, 1.5s)",
		Input{URL: "http://h/x", Headers: NewHeaders(map[string]string{"A": "1"}), Timeout: 1500 * time.Millisecond}.String())
	assert.Equal(t, "Input(http://u:xxxxx@h/x)", Input{URL: "http://u:" + vPW + "@h/x"}.String())
	assert.Equal(t, "[Input(udp://:5000)]", fmt.Sprint([]Input{{URL: "udp://:5000"}}))
	assert.Equal(t, `"Input(udp://:5000)"`, fmt.Sprintf("%q", Input{URL: "udp://:5000"}))
}

func TestInputHidden(t *testing.T) {
	const secret = "SECRETVALUE"
	m := map[string]string{"Authorization": "Bearer " + secret}
	in := Input{URL: "http://u:" + vPW + "@h/x", Headers: NewHeaders(m)}

	// Unexported fields, as parsed and the pipeline's edit hold an Input.
	type holder struct {
		in   Input
		list []Input
		p    *Input
	}
	forms := []struct {
		name string
		v    any
		own  bool // one of in's own forms, which go through Format or LogValue: no password either
		ownJ bool // its JSON forms too (json.Marshal and the slog JSON handler of a slice write the exported URL)
	}{
		{"in", in, true, false},
		{"&in", &in, true, false},
		{"[]Input", []Input{in}, true, false},
		{"holder", holder{in, []Input{in}, &in}, false, false},
		{"&holder", &holder{in, []Input{in}, &in}, false, false},
		{"in.Headers", in.Headers, true, true},
	}
	type output struct{ how, text string }
	render := func(v any) []output {
		verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X"}
		out := make([]output, 0, len(verbs)+3)
		for _, verb := range verbs {
			out = append(out, output{"fmt " + verb, fmt.Sprintf(verb, v)})
		}
		b, _ := json.Marshal(v)
		out = append(out, output{"json.Marshal", string(b)})
		for _, h := range []struct {
			name string
			new  func(io.Writer) slog.Handler
		}{
			{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
			{"json", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
		} {
			var buf bytes.Buffer
			l := slog.New(h.new(&buf))
			l.Info("attr", "v", v)
			l.Info("group", slog.Group("g", slog.Any("v", v)))
			l.With("w", v).Info("with")
			out = append(out, output{"slog " + h.name, buf.String()})
		}
		return out
	}
	hexSecret := hex.EncodeToString([]byte(secret))
	for _, f := range forms {
		for _, o := range render(f.v) {
			assert.NotContains(t, o.text, secret, "%s, %s", f.name, o.how)
			assert.NotContains(t, strings.ToLower(o.text), hexSecret, "%s, %s: the secret in hex", f.name, o.how)
			isJSON := o.how == "json.Marshal" || o.how == "slog json"
			if f.own && (!isJSON || f.ownJ) {
				assert.NotContains(t, o.text, vPW, "%s, %s", f.name, o.how)
			}
		}
	}
	// in and &in log through LogValue, so the JSON handler writes the redacted URL.
	for _, v := range []any{in, &in} {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "v", v)
		assert.NotContains(t, buf.String(), vPW)
		assert.Contains(t, buf.String(), "Input(http://u:xxxxx@h/x, 1 header)")
	}
	// The JSON of an Input holds no header: Headers marshals as an empty object.
	b, err := json.Marshal(in)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"Headers":{}`)

	// NewHeaders keeps its own copy, and header returns one.
	m["Authorization"] = "changed"
	m["X-More"] = "1"
	assert.Equal(t, []string{"Bearer " + secret}, in.Headers.header()["Authorization"])
	assert.Equal(t, 1, in.Headers.Len())
	h := in.Headers.header()
	h.Set("Authorization", "changed")
	h.Set("X-Other", "1")
	h2 := in.Headers.header()
	assert.Equal(t, []string{"Bearer " + secret}, h2["Authorization"])
	assert.Len(t, h2, 1)
	h2["Authorization"][0] = "changed"
	assert.Equal(t, []string{"Bearer " + secret}, in.Headers.header()["Authorization"])
	assert.Nil(t, Headers{}.header())
	assert.Nil(t, NewHeaders(nil).header())

	// Names are canonical; two spellings of one name keep both values, in a fixed order.
	assert.Equal(t, []string{"Bearer x"}, NewHeaders(map[string]string{"authorization": "Bearer x"}).header()["Authorization"])
	for range 20 {
		assert.Equal(t, []string{"2", "1"}, NewHeaders(map[string]string{"x-a": "1", "X-A": "2"}).header()["X-A"])
	}

	// An open keeps a copy of the PIDs.
	pids := []int{256}
	p, err := parseInput(Input{URL: "udp://:5000", PIDs: pids}, false)
	require.NoError(t, err)
	pids[0] = 257
	assert.Equal(t, []int{256}, p.in.PIDs)
	assert.False(t, strings.Contains(fmt.Sprint(p.in), secret))
}

func TestOpenInputIsOpen(t *testing.T) {
	open := (func(context.Context, string, Env) (Reader, error))(Open) // Open's signature, as before
	now := time.Unix(1000, 0)
	env := Env{Now: func() time.Time { return now }, VOD: fixtureMounts(t)}
	read := func(r Reader, err error) []Frame { // one pass of the VOD input, which loops
		t.Helper()
		require.NoError(t, err)
		defer r.Close()
		return readPass(t, r)
	}
	u := "fixtures://h264_aac_640.ts"
	want := read(open(context.Background(), u, env))
	require.NotEmpty(t, want)
	assert.Equal(t, want, read(OpenInput(context.Background(), Input{URL: u}, env)))
	assert.Equal(t, want, read(OpenInput(context.Background(), Input{URL: u, Timeout: 5 * time.Second}, env)))

	// An option refused by ParseInput fails the open, before any I/O.
	_, err := OpenInput(context.Background(), Input{URL: u, Headers: NewHeaders(map[string]string{"A": "x"})}, env)
	require.EqualError(t, err, "ingest: parse "+u+": headers are for http and https inputs")
}
