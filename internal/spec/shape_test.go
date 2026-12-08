package spec

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// headStream is spec.Stream as it was before absent units and off values
// were told apart: AudioLanguage, Transcode.Audio and Outputs values, and
// inputs and renditions without omitempty. TestShapeUnchanged decodes the
// same texts into it.
type headStream struct {
	Name          string         `json:"name" yaml:"name"`
	Disabled      bool           `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	Inputs        []Input        `json:"inputs" yaml:"inputs"`
	Layout        []string       `json:"layout,omitempty" yaml:"layout,omitempty"`
	AudioLanguage string         `json:"audio_language,omitempty" yaml:"audio_language,omitempty"`
	Transcode     *headTranscode `json:"transcode,omitempty" yaml:"transcode,omitempty"`
	Thumbnail     *Thumbnail     `json:"thumbnail,omitempty" yaml:"thumbnail,omitempty"`
	DVR           *DVR           `json:"dvr,omitempty" yaml:"dvr,omitempty"`
	Outputs       Outputs        `json:"outputs" yaml:"outputs"`
}

type headTranscode struct {
	Renditions []Rendition `json:"renditions" yaml:"renditions"`
	Audio      Audio       `json:"audio" yaml:"audio"`
	Watermark  *Watermark  `json:"watermark,omitempty" yaml:"watermark,omitempty"`
}

// toHead is s as headStream holds it: a unit left out is its zero value.
func toHead(s Stream) headStream {
	h := headStream{
		Name: s.Name, Disabled: s.Disabled, Inputs: s.Inputs, Layout: s.Layout,
		AudioLanguage: s.Language(), Thumbnail: s.Thumbnail, DVR: s.DVR, Outputs: s.Out(),
	}
	if s.Transcode != nil {
		h.Transcode = &headTranscode{Renditions: s.Transcode.Renditions, Audio: s.AudioOf(), Watermark: s.Transcode.Watermark}
	}
	return h
}

// shapeTexts are stream documents of the repo's tests and example config,
// as they were written before the change.
var shapeTexts = []struct {
	name, yaml, json string
}{
	{name: "config: the full stream", yaml: `name: cam
disabled: true
inputs:
  - url: rtmp://user:pw@src.example/live/cam
  - url: srt://backup.example:9000?streamid=cam
layout: [video, audio]
transcode:
  renditions:
    - label: src
      copy: true
    - label: hd
      height: 720
      bitrate_kbps: 2500
      max_bitrate_kbps: 3000
      b_frames: 2
      preset: veryfast
      encoder: x264
  audio:
    bitrate_kbps: 128
    sample_rate: 48000
    channels: 2
  watermark:
    text: "On air %H:%M"
    position: br
    opacity_pct: 80
    size_pct: 5
    time_zone: Asia/Ho_Chi_Minh
thumbnail:
  interval_sec: 10
  height: 180
  quality: 5
outputs:
  hls: true
  dash: true
  httpts: true
  rtmp: true
  rtsp: true
  srt: true
  push:
    - url: rtmp://cdn.example/live/key1
    - url: rtmp://cdn2.example/live/key2
`},
	{name: "config: the full stream's JSON", json: `{"name":"cam","disabled":true,
"inputs":[{"url":"rtmp://user:pw@src.example/live/cam"},{"url":"srt://backup.example:9000?streamid=cam"}],
"layout":["video","audio"],
"transcode":{"renditions":[{"label":"src","copy":true},
 {"label":"hd","height":720,"bitrate_kbps":2500,"max_bitrate_kbps":3000,"b_frames":2,"preset":"veryfast","encoder":"x264"}],
 "audio":{"bitrate_kbps":128,"sample_rate":48000,"channels":2},
 "watermark":{"text":"On air %H:%M","position":"br","opacity_pct":80,"size_pct":5,"time_zone":"Asia/Ho_Chi_Minh"}},
"thumbnail":{"interval_sec":10,"height":180,"quality":5},
"outputs":{"hls":true,"dash":true,"httpts":true,"rtmp":true,"rtsp":true,"srt":true,
 "push":[{"url":"rtmp://cdn.example/live/key1"},{"url":"rtmp://cdn2.example/live/key2"}]}}`},
	{name: "spec: the minimal document", json: `{"name":"cam","inputs":[{"url":"udp://:5000"}],"outputs":{"hls":true}}`},
	{name: "spec: a dvr", json: `{"name":"cam","inputs":[{"url":"udp://:5000"}],"dvr":{"retention_hours":24},"outputs":{"hls":true}}`},
	{name: "server: a dvr with a cap", json: `{"name":"cam","inputs":[{"url":"rtmp://src.example/live/cam"}],"outputs":{"hls":true},"dvr":{"retention_hours":48,"max_size_mb":300}}`},
	{name: "server: a disabled VOD stream", json: `{"name":"cam","disabled":true,"inputs":[{"url":"movies://a.mp4"}],"outputs":{"hls":true}}`},
	{name: "api: headers and no output", json: `{"name":"cam","inputs":[{"url":"http://h/","headers":{"Authorization":"Bearer x"}}],"outputs":{}}`},
	{name: "spec: input options", json: `{"name":"cam","inputs":[{"url":"udp://:5000","program":101,"pids":[256,257],"timeout_sec":5}],"outputs":{"httpts":true}}`},
	{name: "server: an entry", yaml: "name: good\ninputs:\n  - url: rtmp://src.example/live/good\noutputs: {hls: true}\n"},
	{name: "server: a thumbnail", yaml: "name: thumb\ninputs:\n  - url: rtmp://src.example/live/thumb\nthumbnail: {interval_sec: 5}\noutputs: {hls: true}\n"},
	{name: "config: the edit tests' b", yaml: "name: b\ninputs:\n  - url: rtmp://src.example/live/b2\noutputs:\n  hls: true\n  dash: true\n"},
	{name: "config: an entry without outputs", yaml: "name: b\ninputs:\n  - url: rtmp://src.example/live/b\n"},
	{name: "the example config's cam2", yaml: `name: cam2
inputs:
  - url: rtsp://camera.example/stream2
transcode:
  renditions:
    - label: "1080"
      height: 1080
      bitrate_kbps: 5000
      encoder: nvenc
      no_fallback: true
    - label: "720"
      height: 720
      bitrate_kbps: 2500
  watermark:
    text: LIVE
    position: br
    font: brand.ttf
outputs:
  hls: true
  dash: true
`},
	{name: "a copy ladder with a copy audio", json: `{"name":"cam","inputs":[{"url":"udp://:5000"}],"transcode":{"renditions":[{"label":"src","copy":true}],"audio":{"copy":true}},"outputs":{"hls":true}}`},
	{name: "an image watermark", json: `{"name":"cam","inputs":[{"url":"udp://:5000"}],"transcode":{"renditions":[{"label":"360","height":360,"bitrate_kbps":800}],"audio":{},"watermark":{"image":"logo.png","position":"c"}},"outputs":{"dash":true}}`},
	{name: "a language", yaml: "name: cam\ninputs:\n  - url: udp://:5000\nlayout: [audio, video]\naudio_language: vi\noutputs: {hls: true}\n"},
	{name: "secrets and pushes", yaml: `name: cam
inputs:
  - url: rtsp://u:pw@h/a
outputs:
  srt: true
  srt_passphrase: replace-with-a-long-passphrase
  play_auth: true
  push:
    - url: rtmp://a/live/k1
`},
	{name: "a video-only layout", json: `{"name":"cam","inputs":[{"url":"udp://:5000"}],"layout":["video"],"outputs":{"rtmp":true,"rtsp":true}}`},
	{name: "a ladder without audio, in YAML", yaml: "name: cam\ninputs:\n  - url: udp://:5000\ntranscode:\n  renditions:\n    - label: src\n      copy: true\noutputs: {hls: true}\n"},
}

// TestShapeUnchanged: every text written before absent units and off values
// were told apart decodes to the same document as then, and is encoded back
// as then, but for D2: a unit left out (inputs, transcode.audio, outputs) is
// not written back.
func TestShapeUnchanged(t *testing.T) {
	texts := shapeTexts
	example := exampleStreams(t)
	require.NotEmpty(t, example)
	for _, y := range example {
		texts = append(texts, struct{ name, yaml, json string }{name: "the example config", yaml: y})
	}
	require.GreaterOrEqual(t, len(texts), 20)
	for _, c := range texts {
		var s Stream
		var h headStream
		if c.json != "" {
			var err error
			s, err = Decode(strings.NewReader(c.json))
			require.NoError(t, err, c.name)
			dec := json.NewDecoder(strings.NewReader(c.json))
			dec.DisallowUnknownFields()
			require.NoError(t, dec.Decode(&h), c.name)
		} else {
			require.NoError(t, strictYAML(c.yaml, &s), c.name)
			require.NoError(t, strictYAML(c.yaml, &h), c.name)
		}
		assert.Equal(t, h, toHead(s), "%s: decoded as before", c.name)

		hj, err := json.Marshal(h)
		require.NoError(t, err)
		nj, err := json.Marshal(s)
		require.NoError(t, err)
		assert.Equal(t, string(headJSONWithout(hj, s)), string(nj), "%s: JSON", c.name)

		hy, err := yaml.Marshal(h)
		require.NoError(t, err)
		ny, err := yaml.Marshal(s)
		require.NoError(t, err)
		assert.Equal(t, string(headYAMLWithout(hy, s)), string(ny), "%s: YAML", c.name)

		var back Stream
		require.NoError(t, json.Unmarshal(nj, &back))
		assert.Equal(t, s, back, "%s: through JSON", c.name)
		back = Stream{}
		require.NoError(t, strictYAML(string(ny), &back))
		assert.Equal(t, s, back, "%s: through YAML", c.name)
	}
}

// TestShapeOffValues: the off values a stream writes are kept, apart from
// the units left out, through JSON and YAML.
func TestShapeOffValues(t *testing.T) {
	const j = `{"name":"cam","inputs":[{"url":"udp://:5000"}],"audio_language":"",` +
		`"transcode":{"renditions":[],"audio":{"copy":true},"watermark":{}},"thumbnail":{},"dvr":{},"outputs":{}}`
	const y = "name: cam\ninputs:\n  - url: udp://:5000\naudio_language: \"\"\ntranscode:\n  renditions: []\n" +
		"  audio:\n    copy: true\n  watermark: {}\nthumbnail: {}\ndvr: {}\noutputs: {}\n"
	want := Stream{
		Name: "cam", Inputs: []Input{{URL: "udp://:5000"}}, AudioLanguage: Lang(""),
		Transcode: &Transcode{Renditions: []Rendition{}, Audio: &Audio{Copy: true}, Watermark: &Watermark{}},
		Thumbnail: &Thumbnail{}, DVR: &DVR{}, Outputs: &Outputs{},
	}

	s, err := Decode(strings.NewReader(j))
	require.NoError(t, err)
	assert.Equal(t, want, s)
	require.NoError(t, s.Validate())
	b, err := json.Marshal(s)
	require.NoError(t, err)
	assert.JSONEq(t, j, string(b))
	assert.Equal(t, j, string(b), "in the field order")

	var fromYAML Stream
	require.NoError(t, strictYAML(y, &fromYAML))
	assert.Equal(t, want, fromYAML)
	assert.Equal(t, y, yamlText(t, fromYAML), "as the config writes it")

	// Without them, nothing is written.
	bare := Stream{Name: "cam", Transcode: &Transcode{}}
	b, err = json.Marshal(bare)
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"cam","transcode":{}}`, string(b))
	assert.Equal(t, "name: cam\ntranscode: {}\n", yamlText(t, bare))
}

// yamlText is v encoded as the config writes a document, indented by 2.
func yamlText(t *testing.T, v any) string {
	t.Helper()
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	require.NoError(t, e.Encode(v))
	require.NoError(t, e.Close())
	return b.String()
}

// strictYAML decodes text into v as the config does, unknown keys refused.
func strictYAML(text string, v any) error {
	dec := yaml.NewDecoder(strings.NewReader(text))
	dec.KnownFields(true)
	return dec.Decode(v) //nolint:wrapcheck // a test helper
}

// exampleStreams returns each stream entry of the example config, as YAML.
func exampleStreams(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile("../../cmd/openstreamer/openstreamer.example.yaml")
	require.NoError(t, err)
	var doc struct {
		Streams []yaml.Node `yaml:"streams"`
	}
	require.NoError(t, yaml.Unmarshal(b, &doc))
	out := make([]string, 0, len(doc.Streams))
	for i := range doc.Streams {
		n := doc.Streams[i]
		y, err := yaml.Marshal(&n)
		require.NoError(t, err)
		out = append(out, string(y))
	}
	return out
}

// headJSONWithout is the encoding hj of the head form of s without what D2
// leaves out: inputs, transcode.renditions, transcode.audio and outputs
// that s does not have.
func headJSONWithout(hj []byte, s Stream) []byte {
	if s.Inputs == nil {
		hj = bytes.Replace(hj, []byte(`"inputs":null,`), nil, 1)
	}
	if s.Transcode != nil {
		if s.Transcode.Renditions == nil {
			hj = bytes.Replace(hj, []byte(`"renditions":null,`), nil, 1)
		}
		if s.Transcode.Audio == nil {
			if b := bytes.Replace(hj, []byte(`,"audio":{}`), nil, 1); len(b) < len(hj) {
				hj = b
			} else {
				hj = bytes.Replace(hj, []byte(`"audio":{},`), nil, 1)
			}
		}
	}
	if s.Outputs == nil {
		hj = bytes.Replace(hj, []byte(`,"outputs":{}`), nil, 1)
	}
	return hj
}

// headYAMLWithout is headJSONWithout for the YAML encoding.
func headYAMLWithout(hy []byte, s Stream) []byte {
	drop := func(re string) {
		hy = regexp.MustCompile(`(?m)^`+re+`\n`).ReplaceAll(hy, nil)
	}
	if s.Inputs == nil {
		drop(`inputs: \[\]`)
	}
	if s.Transcode != nil {
		if s.Transcode.Renditions == nil {
			drop(`    renditions: \[\]`)
		}
		if s.Transcode.Audio == nil {
			drop(`    audio: \{\}`)
		}
	}
	if s.Outputs == nil {
		drop(`outputs: \{\}`)
	}
	return hy
}
