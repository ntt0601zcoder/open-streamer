package spec

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// withInput is the minimal valid document with in as its only input.
func withInput(in Input) Stream {
	return Stream{Name: "cam", Inputs: []Input{in}, Outputs: &Outputs{HLS: true}}
}

// headerInput is an http input with the headers h.
func headerInput(h map[string]string) Input {
	return Input{URL: "http://h/a.ts", Headers: h}
}

func TestValidateInputOptions(t *testing.T) {
	nPIDs := func(n int) []int {
		p := make([]int, n)
		for i := range p {
			p[i] = 256 + i
		}
		return p
	}
	nHeaders := func(n int) map[string]string {
		h := make(map[string]string, n)
		for i := range n {
			h["X-H"+strconv.Itoa(i)] = "v"
		}
		return h
	}

	for name, in := range map[string]Input{
		"program 1":           {URL: "udp://:5000", Program: 1},
		"program 65535":       {URL: "udp://:5000", Program: 65535},
		"pids [0]":            {URL: "udp://:5000", PIDs: []int{0}},
		"pids [8191]":         {URL: "udp://:5000", PIDs: []int{8191}},
		"32 pids":             {URL: "udp://:5000", PIDs: nPIDs(MaxPIDs)},
		"timeout_sec 1":       {URL: "udp://:5000", TimeoutSec: 1},
		"timeout_sec 300":     {URL: "udp://:5000", TimeoutSec: MaxTimeoutSec},
		"16 headers":          headerInput(nHeaders(MaxHeaders)),
		"a 64-byte name":      headerInput(map[string]string{strings.Repeat("n", MaxHeaderNameBytes): "v"}),
		"a 2048-byte value":   headerInput(map[string]string{"A": strings.Repeat("v", MaxHeaderValueBytes)}),
		"inner space and tab": headerInput(map[string]string{"A": "Bearer a b\tc"}),
		"the mask in a word":  headerInput(map[string]string{"A": "Bearer " + redact.Mask + "y x" + redact.Mask}),
		"every tchar":         headerInput(map[string]string{"X-Api_Key.v2~": "v", "!#$%&'*+-.^_`|~09AZaz": "v"}),
		"all four":            {URL: "http://h/a.ts", Program: 2, PIDs: []int{256, 257}, Headers: map[string]string{"Authorization": "Bearer x"}, TimeoutSec: 30},
		"the zero options":    {URL: "udp://:5000", PIDs: []int{}, Headers: map[string]string{}},
	} {
		assert.NoError(t, withInput(in).Validate(), name)
	}

	forbidden := []string{
		"Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "Proxy-Connection",
		"Proxy-Authorization", "Upgrade", "TE", "Trailer", "Expect", "Range", "Accept-Encoding",
	}
	type refusal struct {
		in   Input
		want string // the error text after "spec: validate: "
	}
	refusals := map[string]refusal{
		"program -1":      {Input{URL: "udp://:5000", Program: -1}, "inputs[0].program: -1, want 0 to 65535"},
		"program 65536":   {Input{URL: "udp://:5000", Program: 65536}, "inputs[0].program: 65536, want 0 to 65535"},
		"pids [8192]":     {Input{URL: "udp://:5000", PIDs: []int{8192}}, "inputs[0].pids[0]: 8192, want 0 to 8191"},
		"pids [-1]":       {Input{URL: "udp://:5000", PIDs: []int{-1}}, "inputs[0].pids[0]: -1, want 0 to 8191"},
		"pids [5, 5]":     {Input{URL: "udp://:5000", PIDs: []int{5, 5}}, "inputs[0].pids[1]: 5 is repeated"},
		"33 pids":         {Input{URL: "udp://:5000", PIDs: nPIDs(MaxPIDs + 1)}, "inputs[0].pids: 33 pids, want at most 32"},
		"timeout_sec -1":  {Input{URL: "udp://:5000", TimeoutSec: -1}, "inputs[0].timeout_sec: -1, want 0 to 300"},
		"timeout_sec 301": {Input{URL: "udp://:5000", TimeoutSec: 301}, "inputs[0].timeout_sec: 301, want 0 to 300"},
		"17 headers":      {headerInput(nHeaders(MaxHeaders + 1)), "inputs[0].headers: 17 headers, want at most 16"},
		"name empty":      {headerInput(map[string]string{"": "v"}), "inputs[0].headers: a header name is not a token"},
		"name a b":        {headerInput(map[string]string{"a b": "v"}), "inputs[0].headers: a header name is not a token"},
		"name é":          {headerInput(map[string]string{"é": "v"}), "inputs[0].headers: a header name is not a token"},
		"name a:b":        {headerInput(map[string]string{"a:b": "v"}), "inputs[0].headers: a header name is not a token"},
		"name of 65 bytes": {
			headerInput(map[string]string{strings.Repeat("n", MaxHeaderNameBytes+1): "v"}),
			"inputs[0].headers: a header name is 65 bytes, want at most 64",
		},
		"a repeat by case": {headerInput(map[string]string{"X-A": "v", "x-a": "w"}), `inputs[0].headers["x-a"]: is repeated (names are compared without case)`},
		"value empty":      {headerInput(map[string]string{"A": ""}), `inputs[0].headers["A"]: the value is empty`},
		"value space x":    {headerInput(map[string]string{"A": " x"}), `inputs[0].headers["A"]: the value starts or ends with a space or a tab`},
		"value x space":    {headerInput(map[string]string{"A": "x "}), `inputs[0].headers["A"]: the value starts or ends with a space or a tab`},
		"value tab x":      {headerInput(map[string]string{"A": "\tx"}), `inputs[0].headers["A"]: the value starts or ends with a space or a tab`},
		"value CRLF":       {headerInput(map[string]string{"A": "a\r\nb"}), `inputs[0].headers["A"]: the value holds a byte other than visible ASCII, a space or a tab`},
		"value LF":         {headerInput(map[string]string{"A": "a\nb"}), `inputs[0].headers["A"]: the value holds a byte other than visible ASCII, a space or a tab`},
		"value NUL":        {headerInput(map[string]string{"A": "a\x00b"}), `inputs[0].headers["A"]: the value holds a byte other than visible ASCII, a space or a tab`},
		"value é":          {headerInput(map[string]string{"A": "é"}), `inputs[0].headers["A"]: the value holds a byte other than visible ASCII, a space or a tab`},
		"value DEL":        {headerInput(map[string]string{"A": "a\x7fb"}), `inputs[0].headers["A"]: the value holds a byte other than visible ASCII, a space or a tab`},
		"value of 2049 bytes": {
			headerInput(map[string]string{"A": strings.Repeat("v", MaxHeaderValueBytes+1)}),
			`inputs[0].headers["A"]: the value is 2049 bytes, want at most 2048`,
		},
		"value the mask": {headerInput(map[string]string{"A": redact.Mask}), `inputs[0].headers["A"]: ` + maskNotSecret},
		"value Bearer mask": {
			headerInput(map[string]string{"A": "Bearer " + redact.Mask}),
			`inputs[0].headers["A"]: ` + maskWordNotSecret,
		},
		"value mask tab x": {headerInput(map[string]string{"A": redact.Mask + "\tx"}), `inputs[0].headers["A"]: ` + maskWordNotSecret},
		"value a  mask b":  {headerInput(map[string]string{"A": "a  " + redact.Mask + " b"}), `inputs[0].headers["A"]: ` + maskWordNotSecret},
		"second input": {
			Input{URL: "http://h/b.ts", Headers: map[string]string{"A": "v", "B": ""}},
			`inputs[1].headers["B"]: the value is empty`,
		},
	}
	for _, name := range forbidden {
		for _, spelling := range []string{name, strings.ToLower(name), mixedCase(name)} {
			refusals["forbidden "+spelling] = refusal{
				headerInput(map[string]string{spelling: "v"}),
				`inputs[0].headers["` + spelling + `"]: ` + forbiddenText,
			}
		}
	}
	for _, spelling := range []string{"If-None-Match", "if-range", "IF-MATCH", "If-"} {
		refusals["forbidden "+spelling] = refusal{
			headerInput(map[string]string{spelling: "v"}),
			`inputs[0].headers["` + spelling + `"]: ` + forbiddenText,
		}
	}
	for name, r := range refusals {
		s := withInput(r.in)
		if name == "second input" {
			s.Inputs = []Input{{URL: "http://h/a.ts"}, r.in}
		}
		err := s.Validate()
		if assert.Error(t, err, name) {
			assert.Equal(t, "spec: validate: "+r.want, err.Error(), name)
		}
	}

	// The first failure among the headers is stable: names in byte order.
	for range 20 {
		err := withInput(headerInput(map[string]string{"B": "", "A": " ", "C": ""})).Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), `headers["A"]`)
	}

	// No error quotes a value, nor a name that is not a token.
	for name, in := range map[string]Input{
		"a value in a name's place": headerInput(map[string]string{"Bearer SECRETVALUE": "v"}),
		"a long token as a name":    headerInput(map[string]string{"SECRETVALUE" + strings.Repeat("n", MaxHeaderNameBytes): "v"}),
		"a value with CRLF":         headerInput(map[string]string{"Authorization": "SECRETVALUE\r\n"}),
		"a value too long":          headerInput(map[string]string{"Authorization": "SECRETVALUE" + strings.Repeat("v", MaxHeaderValueBytes)}),
		"a value on a forbidden":    headerInput(map[string]string{"Host": "SECRETVALUE"}),
		"a value on a repeat":       headerInput(map[string]string{"X-A": "SECRETVALUE", "x-a": "SECRETVALUE"}),
		"a value beside a bad one":  headerInput(map[string]string{"A": "SECRETVALUE", "B": " "}),
	} {
		err := withInput(in).Validate()
		if assert.Error(t, err, name) {
			assert.NotContains(t, err.Error(), "SECRETVALUE", name)
		}
	}
	err := withInput(headerInput(map[string]string{"Bearer SECRETVALUE": "v"})).Validate()
	require.Error(t, err)
	assert.Equal(t, "spec: validate: inputs[0].headers: a header name is not a token", err.Error())
}

// mixedCase alternates the case of s's letters, starting in lower case.
func mixedCase(s string) string {
	b := []byte(strings.ToUpper(s))
	for i := 0; i < len(b); i += 2 {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func TestHeaderGrammar(t *testing.T) {
	for _, s := range []string{"A", "X-Api_Key.v2~", "!#$%&'*+-.^_`|~", "0", strings.Repeat("a", 200)} {
		assert.True(t, headerName(s), s)
	}
	for _, s := range []string{"", "a b", "a:b", "é", "a\tb", "a\"b", "(a)", "a/b", "a@b", "a\x00", "a\x7f"} {
		assert.False(t, headerName(s), "%q", s)
	}
	for _, s := range []string{"v", "a b\tc", "!~", strings.Repeat("v", 3000)} {
		assert.True(t, headerValue(s), "%q", s)
	}
	for _, s := range []string{"", " v", "v ", "\tv", "v\t", "a\rb", "a\nb", "a\x00b", "a\x7fb", "é", "a\x80"} {
		assert.False(t, headerValue(s), "%q", s)
	}
	for _, s := range []string{"host", "TE", "te", "If-Modified-Since", "if-", "accept-ENCODING"} {
		assert.True(t, forbiddenHeader(s), s)
	}
	for _, s := range []string{"Authorization", "Accept", "User-Agent", "Cookie", "Hosts", "TEE", "If", "Iff-X", "X-If-Match"} {
		assert.False(t, forbiddenHeader(s), s)
	}
}

func TestHeaderField(t *testing.T) {
	assert.Equal(t, `inputs[1].headers["X-Key"]`, HeaderField(1, "X-Key"))
	assert.Equal(t, `inputs[0].headers["`+strings.Repeat("n", 64)+`"]`, HeaderField(0, strings.Repeat("n", 64)))
	for _, name := range []string{"", "Bearer SECRETVALUE", "a:b", "é", strings.Repeat("n", 65)} {
		assert.Equal(t, "inputs[2].headers", HeaderField(2, name), "%q is not a name: not quoted", name)
	}
}

func TestRedactedHeaders(t *testing.T) {
	s := withInput(Input{
		URL: "http://h/a.ts", Program: 2, PIDs: []int{256, 257}, TimeoutSec: 30,
		Headers: map[string]string{"Authorization": "Bearer s3cret", "Accept": "*/*", "User-Agent": "os"},
	})
	s.Inputs = append(s.Inputs, Input{URL: "udp://:5000"}, Input{URL: "udp://:5001", Headers: map[string]string{}})

	r := s.Redacted()
	assert.Equal(t, Input{
		URL: "http://h/a.ts", Program: 2, PIDs: []int{256, 257}, TimeoutSec: 30,
		Headers: map[string]string{"Authorization": redact.Mask, "Accept": redact.Mask, "User-Agent": redact.Mask},
	}, r.Inputs[0])
	assert.Nil(t, r.Inputs[1].Headers, "no headers: a nil map")
	assert.Nil(t, r.Inputs[1].PIDs)
	assert.Equal(t, map[string]string{}, r.Inputs[2].Headers, "an empty map stays empty")
	assert.Equal(t, "Bearer s3cret", s.Inputs[0].Headers["Authorization"], "the receiver keeps the real values")

	b, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "s3cret")

	// Redacted copies deeply: writing through the result reaches nothing.
	r.Inputs[0].PIDs[0] = 1
	r.Inputs[0].Headers["Accept"] = "changed"
	assert.Equal(t, []int{256, 257}, s.Inputs[0].PIDs)
	assert.Equal(t, "*/*", s.Inputs[0].Headers["Accept"])
}

func TestKeepHeaders(t *testing.T) {
	const (
		u1, u2, u3 = "http://one/a.ts", "http://two/a.ts", "http://three/a.ts"
		s1, s2, s9 = "Bearer one", "Bearer two", "Bearer nine"
		m          = redact.Mask
	)
	in := func(u string, h map[string]string) Input { return Input{URL: u, Headers: h} }
	stored := []Input{in(u1, map[string]string{"A": s1}), in(u2, map[string]string{"A": s2})}
	twice := []Input{in(u1, map[string]string{"A": s1}), in(u1, map[string]string{"A": s9})}

	for _, c := range []struct {
		name    string
		sent    []Input
		stored  []Input
		want    []Input
		wantBad []HeaderRef
	}{
		{
			"same URL, same index",
			[]Input{in(u1, map[string]string{"A": m})},
			stored,
			[]Input{in(u1, map[string]string{"A": s1})},
			nil,
		},
		{
			"reordered: by URL, not by index",
			[]Input{in(u2, map[string]string{"A": m}), in(u1, map[string]string{"A": m})},
			stored,
			[]Input{in(u2, map[string]string{"A": s2}), in(u1, map[string]string{"A": s1})},
			nil,
		},
		{
			"the name's case is ignored, the sent spelling kept",
			[]Input{in(u1, map[string]string{"a": m})},
			stored,
			[]Input{in(u1, map[string]string{"a": s1})},
			nil,
		},
		{
			"another URL",
			[]Input{in(u3, map[string]string{"A": m})},
			stored,
			[]Input{in(u3, map[string]string{"A": m})},
			[]HeaderRef{{0, "A"}},
		},
		{
			"the URL's path changed",
			[]Input{in(u1+"?x", map[string]string{"A": m})},
			stored,
			[]Input{in(u1+"?x", map[string]string{"A": m})},
			[]HeaderRef{{0, "A"}},
		},
		{
			"a name the stored input lacks",
			[]Input{in(u1, map[string]string{"B": m})},
			stored,
			[]Input{in(u1, map[string]string{"B": m})},
			[]HeaderRef{{0, "B"}},
		},
		{
			"a new value",
			[]Input{in(u1, map[string]string{"A": "new"})},
			stored,
			[]Input{in(u1, map[string]string{"A": "new"})},
			nil,
		},
		{
			"one URL twice: by index",
			[]Input{in(u1, map[string]string{"A": m}), in(u1, map[string]string{"A": m})},
			twice,
			[]Input{in(u1, map[string]string{"A": s1}), in(u1, map[string]string{"A": s9})},
			nil,
		},
		{
			"one URL twice: index 0",
			[]Input{in(u1, map[string]string{"A": m})},
			twice,
			[]Input{in(u1, map[string]string{"A": s1})},
			nil,
		},
		{
			"one URL twice: index 1",
			[]Input{in(u3, nil), in(u1, map[string]string{"A": m})},
			twice,
			[]Input{in(u3, nil), in(u1, map[string]string{"A": s9})},
			nil,
		},
		{
			"one URL twice: no candidate at the index, two values",
			[]Input{in("http://x/", map[string]string{}), in("http://x/", map[string]string{}), in(u1, map[string]string{"A": m})},
			twice,
			[]Input{in("http://x/", map[string]string{}), in("http://x/", map[string]string{}), in(u1, map[string]string{"A": m})},
			[]HeaderRef{{2, "A"}},
		},
		{
			"one URL twice, one value: no candidate at the index",
			[]Input{in(u3, nil), in(u3, nil), in(u1, map[string]string{"A": m})},
			[]Input{in(u1, map[string]string{"A": s1}), in(u1, map[string]string{"a": s1})},
			[]Input{in(u3, nil), in(u3, nil), in(u1, map[string]string{"A": s1})},
			nil,
		},
		{
			"stored nil",
			[]Input{in(u1, map[string]string{"A": m})},
			nil,
			[]Input{in(u1, map[string]string{"A": m})},
			[]HeaderRef{{0, "A"}},
		},
		{
			"bad by input, then by name",
			[]Input{in(u3, map[string]string{"Z": m, "B": m}), in(u1, map[string]string{"C": m, "A": m})},
			stored,
			[]Input{in(u3, map[string]string{"Z": m, "B": m}), in(u1, map[string]string{"C": m, "A": s1})},
			[]HeaderRef{{0, "B"}, {0, "Z"}, {1, "C"}},
		},
	} {
		out, bad := KeepHeaders(c.sent, c.stored)
		assert.Equal(t, c.want, out, c.name)
		assert.Equal(t, c.wantBad, bad, c.name)
	}

	// out is a deep copy: writing through it reaches neither list.
	sent := []Input{{URL: u1, PIDs: []int{256}, Headers: map[string]string{"A": m}}}
	out, bad := KeepHeaders(sent, stored)
	require.Empty(t, bad)
	out[0].Headers["A"] = "x"
	out[0].PIDs[0] = 1
	assert.Equal(t, m, sent[0].Headers["A"])
	assert.Equal(t, []int{256}, sent[0].PIDs)
	assert.Equal(t, s1, stored[0].Headers["A"])
}

func TestUnmaskHeaders(t *testing.T) {
	const (
		cam     = "http://u:pw@cam/a.ts"
		camMask = "http://u:xxxxx@cam/a.ts"
	)
	stored := withInput(Input{URL: cam, Headers: map[string]string{"A": "Bearer s1"}})

	// The URL's own mask resolves first; the header resolves against the
	// resolved URL.
	sent := withInput(Input{URL: camMask, Headers: map[string]string{"A": redact.Mask}})
	got, err := sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, stored, got)

	// Another URL: refused, after the URL refusals of the inputs and before
	// the pushes'.
	moved := withInput(Input{URL: "http://u:xxxxx@other/a.ts", Headers: map[string]string{"A": redact.Mask}})
	moved.Outputs.Push = []Push{{URL: keyMask}}
	_, err = moved.Unmask(&stored)
	var refused UnmaskError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, UnmaskError{
		MaskRefusal("inputs[0].url"),
		`inputs[0].headers["A"]: holds the redaction mask and the stored stream has no one secret it stands for; send the real value`,
		MaskRefusal("outputs.push[0].url"),
	}, refused)

	// A refused mask under a name that is not a token does not echo the
	// name: Unmask runs before Validate.
	_, err = withInput(Input{URL: cam, Headers: map[string]string{"Bearer SECRETVALUE": redact.Mask}}).Unmask(&stored)
	require.Error(t, err)
	assert.Equal(t, MaskRefusal("inputs[0].headers"), err.Error())
	assert.NotContains(t, err.Error(), "SECRETVALUE")

	assert.NotContains(t, refused.Error(), "s1")

	_, err = withInput(Input{URL: cam, Headers: map[string]string{"A": redact.Mask}}).Unmask(nil)
	require.Error(t, err)
	assert.Equal(t, `inputs[0].headers["A"]: holds the redaction mask and the stored stream has no one secret it stands for; send the real value`, err.Error())

	// An input over the cap is refused once, whatever the number of masks
	// in it: the error does not grow with the headers sent.
	many := make(map[string]string, 3000)
	for n := range 3000 {
		many["X-H"+strconv.Itoa(n)] = redact.Mask
	}
	flood := withInput(Input{URL: cam, Headers: map[string]string{"A": redact.Mask}})
	flood.Inputs = append(flood.Inputs, Input{URL: cam, Headers: many}, Input{URL: "http://other/", Headers: map[string]string{"B": redact.Mask}})
	_, err = flood.Unmask(&stored)
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, UnmaskError{
		"inputs[1].headers: 3000 headers, want at most 16",
		`inputs[2].headers["B"]: holds the redaction mask and the stored stream has no one secret it stands for; send the real value`,
	}, refused, "input 0 resolves; input 1 once; input 2 by name")
	// An input over the cap whose masks all resolve is left to Validate.
	over := map[string]string{"A": redact.Mask}
	for n := range MaxHeaders {
		over["X-H"+strconv.Itoa(n)] = "v"
	}
	_, err = withInput(Input{URL: cam, Headers: over}).Unmask(&stored)
	require.NoError(t, err)

	// The round trip of a stream with masked URLs and headers is the stored
	// stream.
	doc := full()
	doc.Inputs = append(doc.Inputs,
		Input{URL: "https://u:pw2@cdn/live.m3u8", Headers: map[string]string{"Authorization": "Bearer t", "Cookie": "c=1"}, TimeoutSec: 5},
		Input{URL: "http://plain/a.ts", Program: 3, PIDs: []int{256}, Headers: map[string]string{"X-Key": "k"}},
	)
	back, err := doc.Redacted().Unmask(&doc)
	require.NoError(t, err)
	assert.Equal(t, ChangeNone, Diff(doc, back))
	assert.Equal(t, doc, back)
}

func TestDiffInputOptions(t *testing.T) {
	base := func() Stream {
		return withInput(Input{URL: "http://h/a.ts", Program: 1, PIDs: []int{256}, Headers: map[string]string{"A": "v"}, TimeoutSec: 5})
	}
	for name, edit := range map[string]func(*Input){
		"program":      func(in *Input) { in.Program = 2 },
		"pids":         func(in *Input) { in.PIDs = []int{257} },
		"pids cleared": func(in *Input) { in.PIDs = nil },
		"headers":      func(in *Input) { in.Headers = map[string]string{"A": "w"} },
		"header name":  func(in *Input) { in.Headers = map[string]string{"B": "v"} },
		"timeout_sec":  func(in *Input) { in.TimeoutSec = 6 },
	} {
		b := base()
		edit(&b.Inputs[0])
		assert.Equal(t, ChangeLive, Diff(base(), b), name)
		assert.Equal(t, ChangeLive, Diff(b, base()), name)
		assert.NotEqual(t, base().ETag(), b.ETag(), name)
	}

	none := withInput(Input{URL: "udp://:5000"})
	empty := withInput(Input{URL: "udp://:5000", PIDs: []int{}, Headers: map[string]string{}})
	assert.Equal(t, ChangeNone, Diff(none, empty))
	assert.Equal(t, ChangeNone, Diff(empty, none))
	assert.Equal(t, none.ETag(), empty.ETag())
}

func TestInputYAMLAndJSON(t *testing.T) {
	in := Input{
		URL: "http://h/a.ts", Program: 2, PIDs: []int{256, 257},
		Headers: map[string]string{"Authorization": "Bearer x"}, TimeoutSec: 30,
	}
	b, err := json.Marshal(in)
	require.NoError(t, err)
	assert.JSONEq(t, `{"url":"http://h/a.ts","program":2,"pids":[256,257],"headers":{"Authorization":"Bearer x"},"timeout_sec":30}`, string(b))
	var j Input
	require.NoError(t, json.Unmarshal(b, &j))
	assert.Equal(t, in, j)

	y, err := yaml.Marshal(in)
	require.NoError(t, err)
	var yb Input
	require.NoError(t, yaml.Unmarshal(y, &yb))
	assert.Equal(t, in, yb)

	b, err = json.Marshal(Input{URL: "udp://:5000"})
	require.NoError(t, err)
	assert.Equal(t, `{"url":"udp://:5000"}`, string(b))
	b, err = json.Marshal(Input{URL: "udp://:5000", PIDs: []int{}, Headers: map[string]string{}})
	require.NoError(t, err)
	assert.Equal(t, `{"url":"udp://:5000"}`, string(b), "empty is left out too")
	y, err = yaml.Marshal(Input{URL: "udp://:5000"})
	require.NoError(t, err)
	assert.Equal(t, "url: udp://:5000\n", string(y))

	s, err := Decode(strings.NewReader(`{"name":"cam","inputs":[` + string(mustJSON(t, in)) + `],"outputs":{"hls":true}}`))
	require.NoError(t, err)
	assert.Equal(t, in, s.Inputs[0])
}

// A type error under headers names no header: from Go 1.27 encoding/json
// writes the map key into the field path, and a name may be a pasted secret.
func TestDecodeHeadersTypeError(t *testing.T) {
	for _, body := range []string{
		`{"name":"cam","inputs":[{"url":"http://h/","headers":{"Bearer SECRETVALUE":5}}],"outputs":{}}`,
		`{"name":"cam","inputs":[{"url":"http://h/","headers":{"A":"v","SECRETVALUE":["x"]}}],"outputs":{}}`,
		`{"name":"cam","inputs":[{"url":"http://h/","headers":{"SECRETVALUE":{"a":"b"}}}],"outputs":{}}`,
		`{"name":"cam","inputs":[{"url":"http://h/"},{"url":"http://h/","headers":{"SECRETVALUE":true}}],"outputs":{}}`,
		`{"name":"cam","inputs":[{"url":"http://h/","headers":"SECRETVALUE"}],"outputs":{}}`,
		`{"name":"cam","inputs":[{"url":"http://h/","headers":["SECRETVALUE"]}],"outputs":{}}`,
	} {
		_, err := Decode(strings.NewReader(body))
		if assert.Error(t, err, body) {
			assert.Equal(t, "spec: decode: inputs: headers must map names to strings", err.Error(), body)
			assert.NotContains(t, err.Error(), "SECRETVALUE", body)
		}
	}
	// Other type errors keep encoding/json's text.
	_, err := Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"http://h/","program":"x"}],"outputs":{}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "program")
	// A null value is no error, as encoding/json has it.
	_, err = Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"http://h/","headers":{"A":null}}],"outputs":{}}`))
	require.NoError(t, err)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
