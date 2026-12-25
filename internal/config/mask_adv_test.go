package config

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// advSecret is the secret of the adversarial rows; advURL holds it as a
// password.
const (
	advSecret = "S3CR3Tzz"
	advURL    = "rtsp://admin:" + advSecret + "@192.0.2.1/s"
)

// u16 is s in UTF-16, big or little endian, with a byte order mark or
// without.
func u16(s string, be, bom bool) []byte {
	var b []byte
	put := func(v uint16) {
		if be {
			b = append(b, byte(v>>8), byte(v))
		} else {
			b = append(b, byte(v), byte(v>>8))
		}
	}
	if bom {
		put(0xFEFF)
	}
	for _, v := range utf16.Encode([]rune(s)) {
		put(v)
	}
	return b
}

// cfg is a config with the stream entries given.
func cfg(streams string) string { return head() + "\nstreams:\n" + streams }

// advVisible are the rows whose secret Mask shows, by the rules: it is no
// credential R-T2 knows, where it stands.
var advVisible = map[string]string{
	"pass elsewhere":             "a passphrase under a key that is not srt_passphrase is not known to be one",
	"comment rtmp glued":         "old.rtmp:// is no RTMP scheme, as in a log line",
	"comment rtmp dropped glued": "old.rtmp:// is no RTMP scheme, as in a log line",
	"pass old after flow":        "an old passphrase in a comment that does not repeat the key, after a flow mapping: nothing says what it is",
	"pass old dropped in list":   "the same after the bracket of a list under the key, in a comment the parser drops",
}

// advRows are the review's adversarial texts: a secret URL or passphrase
// in every place and shape of YAML the reviewer tried.
func advRows() map[string]string {
	const (
		SEC = advSecret
		U   = advURL
	)
	return map[string]string{
		"block plain":                     cfg("  - name: cam\n    inputs:\n      - url: " + U + "\n"),
		"single":                          cfg("  - name: cam\n    inputs:\n      - url: '" + U + "'\n"),
		"double":                          cfg("  - name: cam\n    inputs:\n      - url: \"" + U + "\"\n"),
		"double esc x":                    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp://admin:\\x53" + SEC[1:] + "@h/s\"\n"),
		"double esc u":                    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp://admin:\\u0053" + SEC[1:] + "@h/s\"\n"),
		"double esc U":                    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp://admin:\\U00000053" + SEC[1:] + "@h/s\"\n"),
		"double esc tab":                  cfg("  - name: cam\n    inputs:\n      - url: \"" + U + "\\t\"\n"),
		"double esc ://":                  cfg("  - name: cam\n    inputs:\n      - url: \"rtsp:\\x2f/admin:" + SEC + "@h/s\"\n"),
		"double esc :":                    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp\\x3a//admin:" + SEC + "@h/s\"\n"),
		"double esc /":                    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp:\\/\\/admin:" + SEC + "@h/s\"\n"),
		"double cont":                     cfg("  - name: cam\n    inputs:\n      - url: \"rtsp://admin:S3C\\\n          R3Tzz@h/s\"\n"),
		"double cont2":                    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp:\\\n          //admin:" + SEC + "@h/s\"\n"),
		"double fold":                     cfg("  - name: cam\n    inputs:\n      - url: \"x\n          " + U + "\n          y\"\n"),
		"single fold":                     cfg("  - name: cam\n    inputs:\n      - url: 'x\n          " + U + "\n          y'\n"),
		"plain multi":                     cfg("  - name: cam\n    inputs:\n      - url: x\n          " + U + "\n          y\n"),
		"literal":                         cfg("  - name: cam\n    inputs:\n      - url: |\n          " + U + "\n"),
		"literal keep":                    cfg("  - name: cam\n    inputs:\n      - url: |+\n          a " + U + " b\n\n"),
		"folded":                          cfg("  - name: cam\n    inputs:\n      - url: >-\n          " + U + "\n"),
		"folded2":                         cfg("  - name: cam\n    inputs:\n      - url: >\n          see\n          " + U + "\n          now\n"),
		"flow":                            cfg("  - {name: cam, inputs: [{url: " + U + "}]}\n"),
		"flow glued":                      cfg("  - {name: cam, inputs: [{url: " + U + "},{url: " + U + "x}]}\n"),
		"flow seq scalars":                cfg("  - {name: cam, x: [" + U + "," + U + "]}\n"),
		"json":                            `{"version": 1, "server": {"http": {"listen": "127.0.0.1:8080"}}, "streams": [{"name": "cam", "inputs": [{"url": "` + U + `"}]}]}`,
		"json nospace":                    `{"version":1,"streams":[{"name":"cam","inputs":[{"url":"` + U + `"}]}]}`,
		"key url":                         cfg("  - name: cam\n    " + U + ": x\n"),
		"key url quoted":                  cfg("  - name: cam\n    \"" + U + "\": x\n"),
		"key url flow":                    cfg("  - {name: cam, " + U + ": x}\n"),
		"complex key":                     cfg("  - name: cam\n    ? " + U + "\n    : x\n"),
		"complex key map":                 cfg("  - name: cam\n    ? {a: " + U + "}\n    : x\n"),
		"complex key lit":                 cfg("  - name: cam\n    ? |\n      " + U + "\n    : x\n"),
		"anchor scalar":                   cfg("  - name: cam\n    inputs:\n      - url: &u " + U + "\n      - url: *u\n"),
		"anchor dq":                       cfg("  - name: cam\n    inputs:\n      - url: &u \"" + U + "\"\n      - url: *u\n"),
		"anchor map":                      cfg("  - name: cam\n    inputs:\n      - &i {url: " + U + "}\n      - *i\n"),
		"merge":                           cfg("  - &b\n    name: cam\n    inputs: [{url: " + U + "}]\n  - <<: *b\n    name: cam2\n"),
		"merge inline":                    cfg("  - name: cam\n    inputs:\n      - <<: {url: " + U + "}\n"),
		"tag str":                         cfg("  - name: cam\n    inputs:\n      - url: !!str " + U + "\n"),
		"tag custom":                      cfg("  - name: cam\n    inputs:\n      - url: !foo " + U + "\n"),
		"tag custom dq":                   cfg("  - name: cam\n    inputs:\n      - url: !foo \"" + U + "\"\n"),
		"tag binary":                      cfg("  - name: cam\n    inputs:\n      - url: !!binary cnRzcDovL2FkbWluOlMzQ1IzVHp6QDE5Mi4wLjIuMS9z\n"),
		"tag is url":                      cfg("  - name: cam\n    x: !" + U + " v\n"),
		"tag verbatim":                    cfg("  - name: cam\n    x: !<" + U + "> v\n"),
		"tag pct":                         cfg("  - name: cam\n    x: !rtsp://admin:%53" + SEC[1:] + "@h/s v\n"),
		"tag on map":                      cfg("  - name: cam\n    x: !" + U + "\n      a: b\n"),
		"tag on seq":                      cfg("  - name: cam\n    x: !" + U + " [a]\n"),
		"tag on key":                      cfg("  - name: cam\n    !" + U + " x: v\n"),
		"tag directive":                   "%TAG !e! rtsp://admin:" + SEC + "@h/\n---\n" + cfg("  - name: cam\n    x: !e!s v\n"),
		"tag directive unused":            "%TAG !e! rtsp://admin:" + SEC + "@h/\n---\n" + cfg("  - name: cam\n"),
		"tag directive glued":             "%TAG !e! tag:x,2000:" + U + "\n---\n" + cfg("  - name: cam\n    x: !e!s v\n"),
		"comment head":                    cfg("  # old " + U + "\n  - name: cam\n"),
		"comment line":                    cfg("  - name: cam # " + U + "\n"),
		"comment foot":                    cfg("  - name: cam\n# " + U + "\n"),
		"comment nospace":                 cfg("  - name: cam #" + U + "\n"),
		"comment glued q":                 cfg("  - name: 'cam'#" + U + "\n"),
		"comment glued dq":                cfg("  - name: \"cam\"#" + U + "\n"),
		"comment after [":                 cfg("  - name: cam\n    inputs: [ # " + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment after [ glued":           cfg("  - name: cam\n    inputs: [#" + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment after {":                 cfg("  - { # " + U + "\n    name: cam}\n"),
		"comment after ,":                 cfg("  - {name: cam, # " + U + "\n    inputs: [{url: udp://239.0.0.1:1234}]}\n"),
		"comment after ,glued":            cfg("  - {name: cam,#" + U + "\n    inputs: [{url: udp://239.0.0.1:1234}]}\n"),
		"comment after ]":                 cfg("  - {name: cam, inputs: [{url: udp://239.0.0.1:1234}]#" + U + "\n  }\n"),
		"comment after }":                 cfg("  - {name: cam}#" + U + "\n"),
		"comment after :":                 cfg("  - name: # " + U + "\n      cam\n"),
		"comment after -":                 cfg("  - # " + U + "\n    name: cam\n"),
		"comment in flow between":         cfg("  - {name: cam,\n    # " + U + "\n    inputs: [{url: udp://239.0.0.1:1234}]}\n"),
		"comment after ?":                 cfg("  - name: cam\n    ? # " + U + "\n      a\n    : b\n"),
		"comment after anchor":            cfg("  - name: &a # " + U + "\n      cam\n"),
		"comment after tag":               cfg("  - name: !!str # " + U + "\n      cam\n"),
		"comment after |":                 cfg("  - name: cam\n    x: | # " + U + "\n      text\n"),
		"comment after >":                 cfg("  - name: cam\n    x: >- # " + U + "\n      text\n"),
		"comment eof no nl":               cfg("  - name: cam\n") + "# " + U,
		"comment before doc":              "# " + U + "\n---\n" + cfg("  - name: cam\n"),
		"comment after ---":               "--- # " + U + "\n" + cfg("  - name: cam\n"),
		"comment after ...":               cfg("  - name: cam\n") + "... # " + U + "\n",
		"comment after ... nl":            cfg("  - name: cam\n") + "...\n# " + U + "\n",
		"comment after directive":         "%YAML 1.1 # " + U + "\n---\n" + cfg("  - name: cam\n"),
		"comment glued url":               cfg("  - name: cam # see:" + U + "\n"),
		"comment glued paren":             cfg("  - name: cam # (" + U + ")\n"),
		"comment glued quotes":            cfg("  - name: cam # \"" + U + "\",\n"),
		"comment rtmp glued":              cfg("  - name: cam # old.rtmp://h/live/" + SEC + "\n"),
		"comment rtmp dropped glued":      cfg("  - name: cam\n    inputs: [ # old.rtmp://h/live/" + SEC + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment tab":                     cfg("  - name: cam\t#\t" + U + "\n"),
		"comment NEL":                     cfg("  - name: cam\n    inputs: [ # x\u0085#" + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment NEL2":                    cfg("  - name: cam\n    inputs: [ # x\u0085 # " + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment LS":                      cfg("  - name: cam\n    inputs: [ # a://b/\u2028# " + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment LS glued":                cfg("  - name: cam\n    inputs: [ # a://b/\u2028#" + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment CR":                      cfg("  - name: cam\n    inputs: [ # a://b/\r# " + U + "\r      {url: udp://239.0.0.1:1234}]\n"),
		"comment nbsp":                    cfg("  - name: cam\n    inputs: [ # a://b/\u00a0" + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment vt":                      cfg("  - name: cam\n    inputs: [ # a://b/\v" + U + "\n      {url: udp://239.0.0.1:1234}]\n"),
		"comment dq then drop":            cfg("  - {name: \"k://h\", inputs: [#" + U + "\n  {url: udp://239.0.0.1:1234}]}\n"),
		"dq key then drop":                "{\"k://h\":[#" + U + "\n]}",
		"sq key then drop":                "{'k://h/':[#" + U + "\n]}",
		"plain url then drop":             "{k: [a://h/ #" + U + "\n]}",
		"plain url glued hash":            "{k: [a://h/#" + U + "\n]}",
		"crlf":                            strings.ReplaceAll(cfg("  # c "+U+"\n  - name: cam\n    inputs:\n      - url: "+U+" # "+U+"\n"), "\n", "\r\n"),
		"cr only":                         strings.ReplaceAll(cfg("  # c "+U+"\n  - name: cam\n    inputs:\n      - url: "+U+" # "+U+"\n"), "\n", "\r"),
		"bom":                             "\ufeff" + cfg("  # c "+U+"\n  - name: cam\n    inputs:\n      - url: \""+U+"\" # "+U+"\n"),
		"tabs":                            cfg("  - name: cam\n    inputs:\n      - url:\t" + U + "\t#\t" + U + "\n"),
		"docstart":                        "---\n" + cfg("  - name: cam\n    inputs:\n      - url: "+U+"\n") + "...\n",
		"docend trailing comment dropped": "---\n" + cfg("  - name: cam\n") + "...\n# " + U + "\n",
		"nonascii before":                 cfg("  - name: cam\n    x: \"ĐÀI 📺\"\n    inputs:\n      - {x: \"é📺\", url: \"" + U + "\"}\n"),
		"nonascii same line dq":           cfg("  - name: cam\n    inputs:\n      - {x: 📺é, url: \"" + U + "\\t\", y: [ #" + U + "\n ]}\n"),
		"pass plain":                      cfg("  - name: cam\n    outputs:\n      srt_passphrase: " + SEC + "0123\n"),
		"pass single":                     cfg("  - name: cam\n    outputs:\n      srt_passphrase: '" + SEC + "0123'\n"),
		"pass double":                     cfg("  - name: cam\n    outputs:\n      srt_passphrase: \"" + SEC + "0123\"\n"),
		"pass double esc":                 cfg("  - name: cam\n    outputs:\n      srt_passphrase: \"\\x53" + SEC[1:] + "0123\"\n"),
		"pass literal":                    cfg("  - name: cam\n    outputs:\n      srt_passphrase: |\n        " + SEC + "0123\n"),
		"pass folded":                     cfg("  - name: cam\n    outputs:\n      srt_passphrase: >-\n        " + SEC + "0123\n"),
		"pass multiline":                  cfg("  - name: cam\n    outputs:\n      srt_passphrase:\n        " + SEC + "0123\n"),
		"pass flow":                       cfg("  - {name: cam, outputs: {srt_passphrase: " + SEC + "0123}}\n"),
		"pass json":                       cfg("  - {\"name\": \"cam\", \"outputs\": {\"srt_passphrase\":\"" + SEC + "0123\"}}\n"),
		"pass quoted key":                 cfg("  - name: cam\n    outputs:\n      \"srt_passphrase\": " + SEC + "0123\n"),
		"pass esc key":                    cfg("  - name: cam\n    outputs:\n      \"srt\\x5fpassphrase\": " + SEC + "0123\n"),
		"pass complex key":                cfg("  - name: cam\n    outputs:\n      ? srt_passphrase\n      : " + SEC + "0123\n"),
		"pass anchor":                     cfg("  - name: cam\n    outputs:\n      srt_passphrase: &p " + SEC + "0123\n      x: *p\n"),
		"pass alias":                      cfg("  - name: cam\n    x: &p " + SEC + "0123\n    outputs:\n      srt_passphrase: *p\n"),
		"pass alias key":                  cfg("  - name: cam\n    x: &k srt_passphrase\n    outputs:\n      *k : " + SEC + "0123\n"),
		"pass merge":                      cfg("  - name: cam\n    x: &o {srt_passphrase: " + SEC + "0123}\n    outputs:\n      <<: *o\n"),
		"pass tagged":                     cfg("  - name: cam\n    outputs:\n      srt_passphrase: !!str " + SEC + "0123\n"),
		"pass tagged key":                 cfg("  - name: cam\n    outputs:\n      !!str srt_passphrase: " + SEC + "0123\n"),
		"pass null tag":                   cfg("  - name: cam\n    outputs:\n      srt_passphrase: !!null " + SEC + "0123\n"),
		"pass custom tag":                 cfg("  - name: cam\n    outputs:\n      srt_passphrase: !x " + SEC + "0123\n"),
		"pass seq":                        cfg("  - name: cam\n    outputs:\n      srt_passphrase: [" + SEC + "0123]\n"),
		"pass map":                        cfg("  - name: cam\n    outputs:\n      srt_passphrase: {a: " + SEC + "0123}\n"),
		"pass alias seq":                  cfg("  - name: cam\n    x: &p [" + SEC + "0123]\n    outputs:\n      srt_passphrase: *p\n"),
		"pass commented":                  cfg("  - name: cam\n    outputs:\n      # srt_passphrase: " + SEC + "0123\n      hls: true\n"),
		"pass line comment":               cfg("  - name: cam\n    outputs:\n      srt_passphrase: " + SEC + "0123 # was " + SEC + "0123\n"),
		"pass elsewhere":                  cfg("  - name: cam\n    note: " + SEC + "0123\n    outputs:\n      srt_passphrase: " + SEC + "0123\n"),
		"pass top level":                  head() + "\nsrt_passphrase: " + SEC + "0123\n",
		"pass in users":                   strings.Replace(head(), "users:", "users:\n  - srt_passphrase: "+SEC+"0123", 1),
		"pass case":                       cfg("  - name: cam\n    outputs:\n      SRT_Passphrase: " + SEC + "0123\n"),
		"pass dup":                        cfg("  - name: cam\n    outputs:\n      srt_passphrase: " + SEC + "0123\n      srt_passphrase: " + SEC + "4567\n"),
		"pass old after flow":             cfg("  - {name: cam, outputs: {srt: true, srt_passphrase: new-0123456789}} # was " + SEC + "0123\n"),
		"pass old dropped in list":        cfg("  - name: cam\n    outputs:\n      srt_passphrase: [ # " + SEC + "0123\n        new-0123456789]\n"),
		"pass number":                     cfg("  - name: cam\n    outputs:\n      srt_passphrase: 1234567890\n"),
		"unknown key url":                 cfg("  - name: cam\n    whatever: " + U + "\n"),
		"users url":                       strings.Replace(head(), "users:", "users:\n  - name: "+U, 1),
		"server url":                      strings.Replace(head(), "server:", "server:\n  x: "+U, 1),
		"seq scalar":                      cfg("  - " + U + "\n"),
		"top scalar":                      U + "\n",
		"top seq":                         "- " + U + "\n- [" + U + "]\n",
		"streams scalar":                  head() + "\nstreams: " + U + "\n",
		"empty":                           "",
		"glue outer":                      cfg("  - name: cam\n    inputs:\n      - url: http://p/x?u=" + U + "\n"),
		"rtmp key":                        cfg("  - name: cam\n    outputs:\n      push:\n        - url: rtmp://h/live/" + SEC + "\n"),
		"rtmp key }}":                     cfg("  - {name: cam, outputs: {push: [{url: rtmp://h/live/" + SEC + "}]}}\n"),
		"query end":                       cfg("  - {name: cam, inputs: [{url: \"https://cdn/x.m3u8?token=" + SEC + "\"}]}\n"),
		"upper scheme":                    cfg("  - name: cam\n    inputs:\n      - url: RTSP://admin:" + SEC + "@h/s\n"),
		"no slash":                        cfg("  - name: cam\n    inputs:\n      - url: rtsp:admin:" + SEC + "@h/s\n"),
		"one slash":                       cfg("  - name: cam\n    inputs:\n      - url: \"rtsp:/admin:" + SEC + "@h/s?y=://\"\n"),
		"empty authority":                 cfg("  - name: cam\n    inputs:\n      - url: \"rtsp:///admin:" + SEC + "@h/s\"\n"),
		"query only":                      cfg("  - name: cam\n    inputs:\n      - url: \"srt:?mode=caller&passphrase=" + SEC + "\"\n"),
		"space one slash":                 cfg("  - name: cam\n    inputs:\n      - url: \" rtsp:/admin:" + SEC + "@h/s\"\n"),
		"nested one slash":                cfg("  - name: cam\n    inputs:\n      - url: \"http://h/x.m3u8?u=rtsp:/admin:" + SEC + "@h/s\"\n"),
		"nested one slash after space":    cfg("  - name: cam\n    inputs:\n      - url: \"rtsp://a/b rtsp:/admin:" + SEC + "@h/s\"\n"),
	}
}

// advCheck is what holds of every adversarial text that decodes: Mask
// does not fail, the secret is not in its output in UTF-8 or UTF-16, Mask
// of the output is the output itself, and Unmask of it is the text.
func advCheck(t *testing.T, name string, in []byte) {
	t.Helper()
	if _, err := decodeNode(in); err != nil {
		_, err := Mask(in)
		require.Error(t, err)
		return
	}
	out, err := Mask(in)
	require.NoError(t, err)
	leaked := bytes.Contains(out, []byte(advSecret)) || bytes.Contains(out, u16(advSecret, false, false)) || bytes.Contains(out, u16(advSecret, true, false))
	if _, visible := advVisible[name]; visible {
		assert.True(t, leaked, "the row is listed as visible by the rules and is not: take it off the list")
	} else if leaked {
		t.Errorf("the secret is in the output\n--- text\n%s\n--- output\n%s", in, out)
	}
	again, err := Mask(out)
	require.NoError(t, err)
	assert.True(t, sameSlice(again, out), "Mask of the output is not the output")
	back, err := Unmask(out, in)
	require.NoError(t, err)
	assert.Equal(t, string(in), string(back), "Unmask(Mask(t), t)")
}

func TestMaskAdversarial(t *testing.T) {
	for name, text := range advRows() {
		t.Run(name, func(t *testing.T) { advCheck(t, name, []byte(text)) })
	}
	base := cfg("  # c " + advURL + "\n  - name: cam\n    inputs:\n      - url: " + advURL + "\n    outputs:\n      srt_passphrase: " + advSecret + "0123\n")
	for name, in := range map[string][]byte{
		"utf16le bom":          u16(base, false, true),
		"utf16be bom":          u16(base, true, true),
		"utf16le no bom":       u16(base, false, false),
		"utf16le bom, dropped": u16(cfg("  - name: cam\n    inputs: [ # "+advURL+"\n ]\n"), false, true),
	} {
		t.Run(name, func(t *testing.T) { advCheck(t, name, in) })
	}
}

// C1: a scalar tagged !!binary is base64 of what the decoder reads, so its
// text says nothing of what it holds.
func TestBinary(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	rows := map[string]string{
		"a url":              cfg("  - name: cam\n    inputs:\n      - url: !!binary " + b64(advURL) + "\n"),
		"the passphrase key": cfg("  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n    outputs:\n      srt: true\n      !!binary " + b64("srt_passphrase") + ": " + advSecret + "0123\n"),
		"a passphrase":       cfg("  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n    outputs:\n      srt: true\n      srt_passphrase: !!binary " + b64(advSecret+"0123") + "\n"),
		"a push":             cfg("  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n    outputs:\n      push:\n        - url: !!binary " + b64("rtmp://h/live/"+advSecret+"0123") + "\n"),
		"a url in JSON":      cfg("  - {\"name\": \"cam\", \"inputs\": [{\"url\": !!binary \"" + b64(advURL) + "\"}]}\n"),
		"a name":             cfg("  - name: !!binary " + b64("cam") + "\n    inputs:\n      - url: " + advURL + "\n"),
		"the name key":       cfg("  - !!binary " + b64("name") + ": cam\n    inputs:\n      - url: " + advURL + "\n"),
		"a verbatim tag":     cfg("  - name: cam\n    inputs:\n      - url: !<tag:yaml.org,2002:binary> " + b64(advURL) + "\n"),
	}
	for name, text := range rows {
		t.Run(name, func(t *testing.T) {
			hidden := []string{advSecret, b64(advURL), b64(advSecret + "0123"), b64("rtmp://h/live/" + advSecret + "0123")}
			// (a) The strict parse refuses it, and the start skips the entry.
			_, err := Parse([]byte(text), testOpt)
			var es Errors
			require.ErrorAs(t, err, &es)
			require.Len(t, es, 1)
			assert.Regexp(t, `^streams\[0\]( \(cam\))?: line \d+: !!binary is not supported$`, es[0].Error())
			p, skipped, err := ParseLenient([]byte(text), testOpt)
			require.NoError(t, err)
			assert.Empty(t, p.Doc.Streams)
			require.Len(t, skipped, 1)
			assert.Contains(t, skipped[0].Error(), msgBinary)
			// (b) Mask hides it whole.
			out := checkMask(t, text, hidden...)
			assert.Contains(t, string(out), "xxxxx")
			assert.NotContains(t, string(out), "!!binary")
		})
	}

	t.Run("outside streams", func(t *testing.T) {
		text := strings.Replace(head(), "name: ops", "name: !!binary "+b64("ops"), 1)
		_, err := Parse([]byte(text), testOpt)
		var es Errors
		require.ErrorAs(t, err, &es)
		assert.Equal(t, "line 3: !!binary is not supported", es[0].Error())
		_, _, err = ParseLenient([]byte(text), testOpt)
		require.ErrorContains(t, err, "line 3: !!binary is not supported")
	})

	// (c) A name in base64 is no name: a mask is not resolved through it
	// against another stream, whatever its text or its decoded value is.
	t.Run("a mask under a binary name", func(t *testing.T) {
		stored := cfg("  - name: ai0w\n    inputs:\n      - url: " + advURL + "\n    outputs:\n      srt: true\n      srt_passphrase: PASS" + advSecret + "01\n" +
			"  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n")
		masked := "    inputs:\n      - url: rtsp://admin:xxxxx@192.0.2.1/s\n    outputs:\n      srt: true\n      srt_passphrase: xxxxx\n"
		for _, second := range []string{
			"  - name: !!binary ai0w\n",                // the text is the other stream's name
			"  - name: !!binary " + b64("ai0w") + "\n", // the decoded value is
			"  - !!binary " + b64("name") + ": ai0w\n", // the key is written in base64
			"  - !!binary name: ai0w\n",                // a key that reads name and decodes to something else
			"  - name: &n ai0w\n",                      // not binary, and still resolved: it is a name
		} {
			sent := cfg("  - name: ai0w\n" + masked + second + masked)
			out, err := Unmask([]byte(sent), []byte(stored))
			if strings.Contains(second, "&n") {
				require.NoError(t, err)
				continue
			}
			assert.Nil(t, out)
			var es Errors
			require.ErrorAs(t, err, &es, second)
			texts := make([]string, len(es))
			for i, e := range es {
				texts[i] = e.Error()
			}
			assert.Equal(t, []string{refusal("streams[1]", "inputs[0].url"), refusal("streams[1]", "outputs.srt_passphrase")}, texts, second)
		}
		// A url or a passphrase tagged !!binary is not resolved either.
		for _, sent := range []string{
			cfg("  - name: ai0w\n    inputs:\n      - url: !!binary rtsp://admin:xxxxx@192.0.2.1/s\n"),
			cfg("  - name: ai0w\n    inputs:\n      - !!binary " + b64("url") + ": rtsp://admin:xxxxx@192.0.2.1/s\n"),
			cfg("  - name: ai0w\n    inputs:\n      - !!binary url: rtsp://admin:xxxxx@192.0.2.1/s\n"),
		} {
			assert.Equal(t, []string{refusal("streams[0] (ai0w)", "inputs[0]")}, unmaskErrors(t, sent, stored))
		}
		sent := cfg("  - name: ai0w\n    inputs:\n      - url: udp://239.0.0.1:1\n    outputs:\n      srt: true\n      srt_passphrase: !!binary xxxxx\n")
		out, err := Unmask([]byte(sent), []byte(stored))
		require.NoError(t, err)
		assert.Equal(t, sent, string(out), "left as sent: the strict parse refuses the tag")
		_, err = Parse(out, testOpt)
		require.ErrorContains(t, err, msgBinary)
	})
}

// A mask behind any tag: whatever Unmask does with it, neither it nor the
// parse after it says the secret.
func TestUnmaskTags(t *testing.T) {
	stored := cfg("  - name: ai0w\n    inputs:\n      - url: " + advURL + "\n    outputs:\n      srt: true\n      srt_passphrase: PASS" + advSecret + "01\n")
	for _, tag := range []string{"!!bool", "!!timestamp", "!!null", "!!map", "!!seq", "!!merge", "!!float", "!!int", "!x", "!!set", "!!binary", "!!str"} {
		sent := cfg("  - name: ai0w\n    inputs:\n      - url: " + tag + " rtsp://admin:xxxxx@192.0.2.1/s\n    outputs:\n      srt: true\n      srt_passphrase: " + tag + " xxxxx\n")
		out, err := Unmask([]byte(sent), []byte(stored))
		if err != nil {
			assert.NotContains(t, err.Error(), advSecret, tag)
			continue
		}
		if _, err := Parse(out, testOpt); err != nil {
			assert.NotContains(t, err.Error(), advSecret, tag)
		}
		if _, skipped, err := ParseLenient(out, testOpt); err != nil {
			assert.NotContains(t, err.Error(), advSecret, tag)
		} else {
			assert.NotContains(t, fmt.Sprint(skipped), advSecret, tag)
		}
	}
}

// linearRatio bounds how much longer the work on a text 8 times as long
// may take: 8 times, were it linear; 64 were it quadratic (before the fix
// for I1, 40 KiB took half a minute).
const linearRatio = 32.0

// grows checks that the work timed by large, on a text 8 times as long as
// small's, takes less than linearRatio times as long, as TestURLIsLinear
// checks: the race detector, coverage or a busy machine slow both alike.
// The large one must also take less than ceiling, a generous bound that
// catches a large constant factor, which the ratio does not. The small one
// is timed twice and the best counts; the check is tried again before it
// fails.
func grows(t *testing.T, ceiling time.Duration, small, large func() time.Duration) {
	t.Helper()
	ratio, b := 0.0, time.Duration(0)
	for range 3 {
		a := min(small(), small())
		b = large()
		ratio = float64(b) / float64(max(a, time.Millisecond))
		t.Logf("8 times the text: %s, then %s: %.1f times", a, b, ratio)
		if ratio < linearRatio && b < ceiling {
			return
		}
	}
	assert.Less(t, ratio, linearRatio, "the work grows faster than the text")
	assert.Less(t, b, ceiling, "the largest text")
}

// timed returns how long f took.
func timed(f func()) time.Duration {
	start := time.Now()
	f()
	return time.Since(start)
}

// I1: the work on one token is bounded, so Mask is linear in the text: a
// config 8 times as large, made of the worst tokens, takes about 8 times
// as long (grows), up to the largest size, which is masked in a time a
// request can wait for (bound; before the fix 40 KiB took half a minute).
func TestMaskIsLinear(t *testing.T) {
	// The race detector makes everything some ten times slower, and it
	// is not the timing it is there for: a quarter of the size.
	size, bound := MaxBytes, 8*time.Second
	if raceEnabled {
		size, bound = MaxBytes/4, 30*time.Second
	}
	fillTo := func(size int, line string) string {
		text := head() + "streams:\n" + streamYAML("cam")
		return text + strings.Repeat(line, (size-len(text))/len(line))
	}
	for name, line := range map[string]string{
		"URLs after '#', a token just under the limit": "# " + strings.Repeat("a://b#", (maxToken-8)/6) + "\n",
		"URLs after '#', a token over the limit":       "# " + strings.Repeat("a://b#", 40<<10/6) + "\n",
		"URLs after '#', eight deep":                   "# " + strings.Repeat("a://b#", maxNested) + "x " + strings.Repeat("a://b#", maxNested+1) + "x\n",
		"closing bytes":                                "# a://h:1" + strings.Repeat(`"`, maxTail) + " a://h:1" + strings.Repeat(`"`, maxTail+1) + "\n",
		"a long tail of closing bytes":                 "# a://h:1" + strings.Repeat(`"]`, (maxToken-16)/2) + "\n",
		"passphrases in comments":                      "# srt_passphrase: " + advSecret + " # srt_passphrase= x\n",
		"secrets in comments":                          "# was " + advURL + "\n",
		"a scalar of URLs":                             "note: " + strings.Repeat("a://b#", (maxToken-8)/6) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if strings.HasPrefix(line, "note:") {
				// One key, once: the token is the bound, not the text.
				text := head() + line
				out, err := Mask([]byte(text))
				require.NoError(t, err)
				again, err := Mask(out)
				require.NoError(t, err)
				assert.True(t, sameSlice(again, out))
				return
			}
			small, large := fillTo(size/8, line), fillTo(size, line)
			grows(t, bound, func() time.Duration {
				return timed(func() { _, _ = Mask([]byte(small)) })
			}, func() time.Duration {
				var out []byte
				var err error
				took := timed(func() { out, err = Mask([]byte(large)) })
				require.NoError(t, err)
				assert.NotContains(t, string(out), advSecret)
				again, err := Mask(out)
				require.NoError(t, err)
				assert.True(t, sameSlice(again, out))
				return took
			})
		})
	}

	// A whole config on one line, at the spec's limits: 1000 streams of 8
	// inputs and 8 pushes, a secret in every URL. Every scalar's position
	// is a column on that one line.
	full := spec.MaxStreams
	if raceEnabled {
		full /= 10
	}
	filler := strings.Repeat("y", 100)
	oneLine := func(streams int, q, before, between string) string {
		var b strings.Builder
		b.WriteString("{" + q + "version" + q + ": 1, " + before + q + "streams" + q + ": [" + between)
		for i := range streams {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "{%[1]sname%[1]s: %[1]ss%[2]d%[1]s, %[1]sinputs%[1]s: [", q, i)
			for j := range 8 {
				if j > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "{%[1]surl%[1]s: %[1]srtsp://admin:%[4]s-%[2]d-%[3]d@192.0.2.%[3]d:554/user=admin_password=%[4]s%[2]d_channel=%[3]d/a/rather/long/path/to/the/stream/of/camera/number/%[2]d/input/%[3]d/%[5]s%[1]s}", q, i, j, advSecret, filler)
			}
			b.WriteString("], " + q + "outputs" + q + ": {" + q + "srt" + q + ": true, " + q + "srt_passphrase" + q + ": " + q + advSecret + "-0123456789" + q + ", " + q + "push" + q + ": [")
			for j := range 8 {
				if j > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "{%[1]surl%[1]s: %[1]srtmp://platform-%[3]d.example/live/%[4]s-%[2]d-%[3]d?token=%[4]s%[2]d&a=rather&long=query&to=make&the=line&as=long&as=it&can=be&%[5]s=1%[1]s}", q, i, j, advSecret, filler)
			}
			b.WriteString("]}}")
		}
		b.WriteString("]}\n")
		return b.String()
	}
	for name, c := range map[string]struct {
		streams int
		text    func(streams int) string
	}{
		"one line of JSON":                       {full, func(n int) string { return oneLine(n, `"`, "", "") }},
		"one line of JSON and a dropped comment": {full, func(n int) string { return oneLine(n, `"`, "", " # was "+advURL+"\n") }},
		"one line of JSON, text that is not ASCII before": {full / 4, func(n int) string {
			return oneLine(n, `"`, `"note": "`+strings.Repeat("Trực tiếp 📺 ", 500)+`", `, "")
		}},
		"one line in single quotes": {full / 4, func(n int) string { return oneLine(n, "'", "", "") }},
	} {
		streams := c.streams
		small, large := c.text(streams/8), c.text(streams)
		t.Run(name, func(t *testing.T) {
			_, err := decodeNode([]byte(large))
			require.NoError(t, err)
			smallOut, err := Mask([]byte(small))
			require.NoError(t, err)
			var out []byte
			grows(t, bound, func() time.Duration {
				return timed(func() { _, _ = Mask([]byte(small)) })
			}, func() time.Duration {
				took := timed(func() { out, err = Mask([]byte(large)) })
				require.NoError(t, err)
				return took
			})
			assert.NotContains(t, string(out), advSecret)
			assert.Equal(t, streams*33, strings.Count(string(out), "xxxxx"), "8 inputs with two masks each, 8 pushes with two, a passphrase")
			// An edited text back: every mask is resolved, in a time that
			// grows as the text does.
			edit := func(out []byte) []byte { return []byte(strings.Replace(string(out), "{", "{ ", 1)) }
			var back []byte
			grows(t, bound, func() time.Duration {
				return timed(func() { _, _ = Unmask(edit(smallOut), []byte(small)) })
			}, func() time.Duration {
				took := timed(func() { back, err = Unmask(edit(out), []byte(large)) })
				require.NoError(t, err)
				return took
			})
			assert.Equal(t, streams*33, strings.Count(string(back), advSecret))
		})
	}

	// Unmask reads the stored entries once, however many there are and
	// whatever their names, and resolves no list longer than a stream has.
	t.Run("Unmask, entries of one name", func(t *testing.T) {
		n := 40000
		if raceEnabled {
			n /= 10
		}
		entries := func(n int) (stored string, shown []byte) {
			var b strings.Builder
			b.WriteString(head() + "streams:\n")
			for i := range n {
				fmt.Fprintf(&b, "  - {name: a, inputs: [{url: 'rtsp://u:%s%d@h/s'}], outputs: {srt_passphrase: p-%d}}\n", advSecret, i, i)
			}
			shown, err := Mask([]byte(b.String()))
			require.NoError(t, err)
			return b.String(), append(shown, "# edited\n"...)
		}
		smallStored, smallShown := entries(n / 8)
		stored, shown := entries(n)
		var err error
		grows(t, bound, func() time.Duration {
			return timed(func() { _, _ = Unmask(smallShown, []byte(smallStored)) })
		}, func() time.Duration {
			return timed(func() { _, err = Unmask(shown, []byte(stored)) })
		})
		var es Errors
		require.ErrorAs(t, err, &es)
		require.Len(t, es, MaxErrors+1)
		assert.Equal(t, refusal("streams[0] (a)", "inputs[0].url"), es[0].Error())
		assert.Equal(t, refusal("streams[0] (a)", "outputs.srt_passphrase"), es[1].Error())
		assert.Equal(t, fmt.Sprintf("and %d more", 2*n-MaxErrors), es[MaxErrors].Error())
	})
	t.Run("Unmask, a list longer than a stream has", func(t *testing.T) {
		list := func(n int, password string) string {
			var b strings.Builder
			b.WriteString(head() + "streams:\n  - name: cam\n    inputs:\n")
			for i := range n {
				fmt.Fprintf(&b, "      - url: rtsp://u:%s@h/%d\n", password, i)
			}
			return b.String()
		}
		got, err := Unmask([]byte(list(maxList, "xxxxx")+"# edited\n"), []byte(list(maxList, advSecret)))
		require.NoError(t, err)
		assert.Equal(t, list(maxList, advSecret)+"# edited\n", string(got))
		texts := unmaskErrors(t, list(maxList+1, "xxxxx")+"# edited\n", list(maxList+1, advSecret))
		require.Len(t, texts, maxList+1)
		assert.Equal(t, refusal("streams[0] (cam)", "inputs[0].url"), texts[0])
		assert.Equal(t, refusal("streams[0] (cam)", fmt.Sprintf("inputs[%d].url", maxList)), texts[maxList])
		// The stored list is the long one.
		texts = unmaskErrors(t, list(1, "xxxxx")+"# edited\n", list(maxList+1, advSecret))
		assert.Equal(t, []string{refusal("streams[0] (cam)", "inputs[0].url")}, texts)
	})

	// Nothing is remembered between these tokens: every one is different.
	t.Run("different tokens", func(t *testing.T) {
		tokens := func(size int) string {
			var b strings.Builder
			b.WriteString(head())
			for i := 0; b.Len() < size-200; i++ {
				fmt.Fprintf(&b, "# a%d://h:1%s b%d://u:pw@h:1\"}] c%d://x#d://y#e://u:pw@h/%d\n", i, strings.Repeat("}", maxTail+1), i, i, i)
			}
			return b.String()
		}
		small, large := tokens(size/8), tokens(size)
		var out []byte
		var err error
		grows(t, bound, func() time.Duration {
			return timed(func() { _, _ = Mask([]byte(small)) })
		}, func() time.Duration {
			return timed(func() { out, err = Mask([]byte(large)) })
		})
		require.NoError(t, err)
		assert.NotContains(t, string(out), ":pw@")
	})

	// What the bounds do to a token.
	long := "a://h/" + strings.Repeat("x", maxToken)
	assert.False(t, cleanToken(long))
	assert.False(t, cleanRaw(long))
	assert.Equal(t, "<invalid url>", maskCommentToken(long))
	assert.Equal(t, "xxxxx", maskValue("see "+long))
	assert.True(t, cleanToken("a://h/"+strings.Repeat("x", maxToken-6)))
	assert.True(t, cleanToken("udp://h:1"+strings.Repeat("}", maxTail)))
	assert.False(t, cleanToken("udp://h:1"+strings.Repeat("}", maxTail+1)))
	assert.True(t, cleanRaw(strings.Repeat("a://b#", maxNested)))
	assert.False(t, cleanRaw(strings.Repeat("a://b#", maxNested+1)))
	assert.Equal(t, "<invalid url>", maskCommentToken(strings.Repeat("a://b#", maxNested)+"rtsp://u:pw@h/s"))
	assert.Equal(t, "a://b#rtsp://u:xxxxx@h/s", maskCommentToken("a://b#rtsp://u:pw@h/s"))
	assert.NotContains(t, maskCommentToken(strings.Repeat("a://b#", maxNested-1)+"rtsp://u:pw@h/s"), ":pw@")
	// The prefixes that are tried: the whole, the shortest, and three more.
	assert.True(t, cleanToken(`http://[::1]"}]`))
	out := checkMask(t, head()+"# "+long+"\nnote: "+long+" rtsp://u:pw@h/s\n", ":pw@")
	assert.Equal(t, shownUsers(head())+"# <invalid url>\nnote: xxxxx\n", string(out))
}

// I2 and the review's minor 1: a passphrase in a comment, and everything
// under an srt_passphrase key.
func TestMaskPassphraseText(t *testing.T) {
	const pass = advSecret + "0123"
	entry := func(lines ...string) string {
		return cfg("  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n    outputs:\n      srt: true\n" + strings.Join(lines, "\n") + "\n")
	}
	for _, c := range []struct{ name, text, want string }{
		{"commented out", entry("      # srt_passphrase: "+pass, "      hls: true"), entry("      # srt_passphrase: xxxxx", "      hls: true")},
		{"beside its replacement", entry("      srt_passphrase: new-0123456789 # was " + pass), entry("      srt_passphrase: xxxxx # xxxxx")},
		{"beside its replacement, quoted", entry(`      srt_passphrase: "new-0123456789"   # was ` + pass), entry(`      srt_passphrase: "xxxxx"   # xxxxx`)},
		{"with '=', in upper case", entry("      # SRT_PASSPHRASE = " + pass + " (old)"), entry("      # SRT_PASSPHRASE = xxxxx")},
		{"quoted, as JSON has it", entry(`      # "srt_passphrase": "` + pass + `",`), entry(`      # "srt_passphrase": xxxxx`)},
		{"twice on a line", entry("      hls: true # srt_passphrase: " + pass + " srt_passphrase: " + pass), entry("      hls: true # srt_passphrase: xxxxx")},
		{"after a URL", entry("      # rtsp://u:" + pass + "@h/s srt_passphrase=" + pass), entry("      # rtsp://u:xxxxx@h/s%20srt_passphrase=xxxxx")},
		{"nothing after it", entry("      # set srt_passphrase: ", "      # srt_passphrase= xxxxx"), entry("      # set srt_passphrase: ", "      # srt_passphrase= xxxxx")},
		{"a foot comment", entry("      hls: true") + "# srt_passphrase: " + pass + "\n", entry("      hls: true") + "# srt_passphrase: xxxxx\n"},
		{"a list", entry("      srt_passphrase: [" + pass + ", '" + pass + "']"), entry("      srt_passphrase: [xxxxx, 'xxxxx']")},
		{"a mapping", entry("      srt_passphrase: {" + pass + ": " + pass + "}"), entry("      srt_passphrase: {xxxxx: xxxxx}")},
		{"a block list", entry("      srt_passphrase:", "        - "+pass+" # "+pass, "        - ~"), entry("      srt_passphrase:", "        - xxxxx # xxxxx", "        - ~")},
		{"another case", entry("      SRT_Passphrase: " + pass), entry("      SRT_Passphrase: xxxxx")},
		{"a quoted key with an escape", entry(`      "srt\x5fpassphrase": ` + pass), entry(`      "srt\x5fpassphrase": xxxxx`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := checkMask(t, c.text, advSecret)
			assert.Equal(t, shownUsers(c.want), string(out))
		})
	}
	// CRLF line ends are kept.
	crlf := strings.ReplaceAll(entry("      # srt_passphrase: "+pass, "      srt_passphrase: "+pass+" # was "+pass), "\n", "\r\n")
	out := checkMask(t, crlf, advSecret)
	assert.Equal(t, strings.ReplaceAll(shownUsers(entry("      # srt_passphrase: xxxxx", "      srt_passphrase: xxxxx # xxxxx")), "\n", "\r\n"), string(out))

	// Shapes that cannot be written in place: hidden all the same.
	for name, text := range map[string]string{
		"a null tag":                 entry("      srt_passphrase: !!null " + pass),
		"a custom tag":               entry("      srt_passphrase: !x " + pass),
		"an aliased key":             cfg("  - name: cam\n    x: &k srt_passphrase\n    outputs:\n      *k : " + pass + "\n"),
		"an alias of a list":         cfg("  - name: cam\n    x: &p [" + pass + "]\n    outputs:\n      srt_passphrase: *p\n"),
		"an alias of a mapping":      cfg("  - name: cam\n    x: &p {a: {b: " + pass + "}}\n    outputs:\n      srt_passphrase: *p # " + pass + "\n"),
		"an alias of itself":         cfg("  - name: cam\n    outputs:\n      srt_passphrase: &p [" + pass + ", *p, [[[[" + pass + "]]]]]\n"),
		"a merge key":                cfg("  - name: cam\n    x: &o {srt_passphrase: " + pass + "}\n    outputs:\n      <<: *o\n"),
		"a literal":                  entry("      srt_passphrase: |", "        "+pass),
		"a comment the parser drops": entry("      push: [ # srt_passphrase: "+pass, "        {url: udp://239.0.0.9:1}]"),
		"a dropped comment, glued":   entry("      push: [ #SRT_PASSPHRASE="+pass, "        {url: udp://239.0.0.9:1}]"),
	} {
		t.Run(name, func(t *testing.T) { checkMask(t, text, advSecret) })
	}

	// A scalar that reads like such a comment is kept, and Mask does not
	// fail on it: its bytes go into double quotes, out of the scan's way.
	for name, text := range map[string]string{
		"single quotes": head() + "note: 'see # srt_passphrase: hello'\n",
		"a literal":     head() + "note: |\n  see # srt_passphrase: hello\n",
		"a plain '#'":   head() + "x: {note: a#b, srt_passphrase: [x, y]}\n",
		"a key":         head() + "'a # srt_passphrase= hello': 1\n",
	} {
		t.Run("in a scalar: "+name, func(t *testing.T) {
			out := checkMask(t, text)
			if name != "a plain '#'" {
				assert.Contains(t, string(out), "hello")
			}
		})
	}
	out = checkMask(t, head()+"note: \"see # srt_passphrase: hello\"\n")
	assert.Equal(t, shownUsers(head())+"note: \"see # srt_passphrase: hello\"\n", string(out), "in double quotes it is left where it is")
}

// The review's minor 2: a token ends at white space that is not ASCII.
func TestMaskUnicodeSpace(t *testing.T) {
	spaces := []string{"\u00a0", "\u3000", "\u2003", "\u202f"}
	// Two URLs glued by such white space: redact.URL reads one URL with
	// nothing to hide, a reader sees two. The second is hidden, and the
	// white space comes back escaped, as redact.URL writes a URL it
	// changed.
	for _, sp := range spaces {
		out := checkMask(t, head()+"# a://b/"+sp+"rtsp://u:pw@h/s\nnote: \"a://b/"+sp+"rtsp://u:pw@h/s\"\n", ":pw@")
		esc := url.PathEscape(sp)
		assert.Equal(t, shownUsers(head())+"# a://b/"+esc+"rtsp://u:xxxxx@h/s\nnote: \"a://b/"+esc+"rtsp://u:xxxxx@h/s\"\n", string(out))
		// Dropped by the parser, found by the scan.
		checkMask(t, head()+"x: [ # a://b/"+sp+"rtsp://u:pw@h/s\n  1]\n", ":pw@")
		assert.False(t, cleanRaw("a://b/"+sp+"rtsp://u:pw@h/s"))
		assert.True(t, cleanRaw("a://b/"+sp+"rtsp://h/s"))
		assert.True(t, cleanRaw("a://b/"+esc+"rtsp://u:xxxxx@h/s"))
	}

	// A secret that holds such white space is one secret: the token is
	// first redacted whole, as redact.URL and the stream API show it, so
	// the part after the white space is not left over. Each is a live
	// stream that passes Parse, and each mask comes back on an edit.
	for _, sp := range spaces {
		for _, c := range []struct{ line, want string }{
			{"      - url: rtsp://h/user=a_password=AA" + sp + advSecret, "      - url: rtsp://h/user=a_password=xxxxx"},
			{"      - url: \"https://c/x.m3u8?token=AA" + sp + advSecret + "\"", "      - url: \"https://c/x.m3u8?token=xxxxx\""},
			{"      - url: rtsp://h/user=a_password=AA" + sp + advSecret + "_channel=1", "      - url: rtsp://h/user=a_password=xxxxx_channel=1"},
			{"      - url: 'srt://h:9000?streamid=publish:cam:u:AA" + sp + advSecret + "'", "      - url: 'srt://h:9000?streamid=publish:caxxxxx:u:xxxxx'"},
		} {
			text := camDoc("    inputs:", c.line)
			parseOK(t, text)
			out := checkMask(t, text, advSecret, "AA")
			assert.Equal(t, strings.Replace(shownUsers(camDoc("    inputs:", c.want)), "/live/other", "/live/otxxxxx", 1), string(out))
			got, err := Unmask([]byte(oddEdit(string(out), "\n")), []byte(text))
			require.NoError(t, err)
			assert.Equal(t, oddEdit(text, "\n"), string(got))

			// The same line in a comment.
			comment := head() + "# was" + strings.TrimPrefix(c.line, "      - url:") + "\n"
			out = checkMask(t, comment, advSecret)
			assert.NotContains(t, string(out), sp, "nothing of the secret is left after the white space")
		}
		// The whole and the pieces: both are redacted.
		for _, line := range []string{"# %s\n", "note: %s\n", "note: \"%s\"\n"} {
			both := "rtsp://h/password=AA" + sp + advSecret + "/a" + sp + "rtsp://u2:" + advSecret + "@h/b"
			out := checkMask(t, head()+fmt.Sprintf(line, both), advSecret)
			assert.Equal(t, shownUsers(head())+fmt.Sprintf(line, "rtsp://h/password=xxxxx/a"+url.PathEscape(sp)+"rtsp://u2:xxxxx@h/b"), string(out))
		}
	}

	// NEL, LS and PS end a line for the parser, and a piece here.
	for _, br := range []string{"\u0085", "\u2028", "\u2029"} {
		checkMask(t, head()+"x: [ # a://b/"+br+"# rtsp://u:pw@h/s\n  1]\nnote: \"a://b/"+br+"rtsp://u:pw@h/s\"\n", ":pw@")
		checkMask(t, head()+"x: [ # a://b/"+br+"rtsp://u:pw@h/s: 1\n  ]\n", ":pw@")
	}

	// More pieces than are judged: hidden whole.
	many := strings.Repeat("a://b/\u00a0", maxPieces) + "rtsp://u:pw@h/s"
	assert.False(t, cleanRaw(many))
	assert.Equal(t, "<invalid url>", maskCommentToken(many))
	assert.Equal(t, "xxxxx", maskValue(many))
	assert.True(t, cleanRaw(strings.Repeat("a://b/\u00a0", maxPieces-1)+"c://d"))
}

// Review round 3: a secret that holds an ASCII space. The server and the
// stream API read the whole scalar as one URL; so does Mask, after it has
// read its tokens.
func TestMaskWholeValue(t *testing.T) {
	for _, c := range []struct{ name, stored, shown string }{
		{"a query secret", "https://c/x.m3u8?token=AA " + advSecret, "https://c/x.m3u8?token=xxxxx"},
		{"a pair in the path", "rtsp://h/user=a_password=AA " + advSecret + "_channel=1", "rtsp://h/user=a_password=xxxxx_channel=1"},
		{"an RTMP key", "rtmp://h/live/AAAA " + advSecret, "rtmp://h/live/AAxxxxx"},
		{"an SRT passphrase", "srt://h:9000?passphrase=AA " + advSecret + "0123", "srt://h:9000?passphrase=xxxxx"},
		{"two spaces and a second token", "https://c/x.m3u8?token=AA  " + advSecret + " b://c", "https://c/x.m3u8?token=xxxxx"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// What the stream API shows of it.
			require.Equal(t, c.shown, redact.URL(c.stored))
			for _, q := range []string{`"`, `'`, ``} {
				if q != `"` && strings.Contains(c.stored, "\t") {
					continue
				}
				value := strings.ReplaceAll(c.stored, "\t", `\t`)
				text := camDoc("    inputs:", "      - url: udp://239.0.0.1:1234", "    outputs:", "      push:", "        - url: "+q+value+q)
				want := stream(t, []byte(text), "cam")
				require.Equal(t, c.stored, want.Outputs.Push[0].URL, "the row is a live stream")
				assert.Equal(t, c.shown, want.Redacted().Outputs.Push[0].URL)

				out := checkMask(t, text, advSecret, "AA ")
				assert.Contains(t, string(out), "        - url: "+q+c.shown+q+"\n")

				// An edit elsewhere: the mask takes the stored value back,
				// through spec.KeepSecrets.
				got, err := Unmask([]byte(oddEdit(string(out), "\n")), []byte(text))
				require.NoError(t, err)
				assert.Equal(t, spec.ChangeNone, spec.Diff(want, stream(t, got, "cam")))
				if !strings.Contains(c.stored, "\t") {
					assert.Equal(t, oddEdit(text, "\n"), string(got), "byte for byte")
				}
			}

			// The line commented out, and the URL in a comment's prose.
			if strings.Contains(c.stored, "\t") {
				return
			}
			for _, line := range []string{"#       - url: \"%s\"", "      # - url: %s", "# was %s"} {
				text := head() + fmt.Sprintf(line, c.stored) + "\nstreams: []\n"
				out := checkMask(t, text, advSecret)
				assert.Contains(t, string(out), c.shown)
				assert.NotContains(t, string(out), "AA ")
			}
			// Where the parser drops the comment, the scan finds it.
			checkMask(t, head()+"x: [ # was "+c.stored+"\n  1]\n", advSecret)
		})
	}

	// Both ways: a second URL after the space is hidden by the tokens,
	// the first one's secret by the whole.
	both := "rtsp://h/password=AA " + advSecret + "/x rtsp://u:" + advSecret + "@h/b"
	out := checkMask(t, head()+"note: "+both+"\n# "+both+"\n", advSecret)
	assert.Equal(t, shownUsers(head())+"note: rtsp://h/password=xxxxx/x%20rtsp://u:xxxxx@h/b\n# rtsp://h/password=xxxxx/x%20rtsp://u:xxxxx@h/b\n", string(out))

	// A value with nothing to hide keeps its bytes, spaces and all, and
	// so does a comment.
	for _, v := range []string{"udp://239.0.0.1:1234 and more", "http://example.com/live now", "HTTP://h/a b", "see rtsp://h/s now"} {
		in := []byte(shownUsers(head()) + "note: " + v + "\n# " + v + "\n")
		out, err := Mask(in)
		require.NoError(t, err)
		assert.True(t, sameSlice(in, out), v)
	}
	// A value that starts with a URL and does not parse as one whole is
	// the bare mask, as the stream API shows it.
	assert.Equal(t, "xxxxx", maskScalar("udp://h:1 udp://h:2", true))
	assert.Equal(t, "xxxxx", maskScalar("https://c/x?token=AA\tBB", true), "a tab is no part of a URL")
	out = checkMask(t, camDoc("    inputs:", "      - url: udp://h:1 udp://h:2", "    note: udp://h:1 udp://h:2"))
	assert.Contains(t, string(out), "      - url: xxxxx\n    note: udp://h:1 udp://h:2\n", "under another key it is text")
	assert.Equal(t, "xxxxx", spec.Stream{Inputs: []spec.Input{{URL: "udp://h:1 udp://h:2"}}}.Redacted().Inputs[0].URL)
	// White space around one URL is not more than the URL.
	assert.Equal(t, "udp://h:1234\t", maskValue("udp://h:1234\t"))
	assert.Equal(t, " rtsp://u:xxxxx@h/s \n", maskValue(" rtsp://u:pw@h/s \n"))
	// A value that does not start with a URL is judged by its tokens.
	assert.Equal(t, "see https://c/x?token=xxxxx BB now", maskValue("see https://c/x?token=AA BB now"))

	// hidesNew: an escaped space is not a secret.
	for v, want := range map[string]bool{
		"http://h/a b":               false,
		"rtsp://u:xxxxx@h/a b":       false,
		"https://c/x?token=xxxxx":    false,
		"https://c/x?token=xxxxx BB": true,
		"rtmp://h/live/abxxxxx":      false,
		"rtmp://h/live/abxxxxx tail": true,
		"rtsp://u:pw@h/s":            true,
		"udp://h:1 udp://h:2":        false,
	} {
		_, hid, _ := hidesNew(v)
		assert.Equal(t, want, hid, v)
	}
	// More tokens on a comment's line than are judged with its rest, or a
	// longer line: token by token.
	assert.Equal(t, "# a://b c://d e://f g://h https://c/x?token=xxxxx BB", restOfLine("# a://b c://d e://f g://h https://c/x?token=xxxxx BB"))
	assert.Equal(t, "# a://b c://d e://f https://c/x?token=xxxxx", restOfLine("# a://b c://d e://f https://c/x?token=xxxxx BB"))
}

// Review round 4: a comment's token that cannot be read takes the rest of
// its line with it, and a url value that is no URL as a whole is the bare
// mask whatever it starts with.
func TestMaskUnreadable(t *testing.T) {
	const tail = "R3Tzz"
	for _, c := range []struct{ name, line, want string }{
		{"a space in the password", "# - url: rtsp://admin:my " + tail + "@cam/s", "# - url: <invalid url>"},
		{"a space in the password, words after", "# - url: rtsp://admin:my " + tail + "@cam/s # the door", "# - url: <invalid url>"},
		{"a tab in the password", "# - url: rtsp://admin:my\t" + tail + "@cam/s", "# - url: <invalid url>"},
		{"a tab in a query secret", "# - url: https://c/x.m3u8?token=AA\t" + tail, "# - url: https://c/x.m3u8?token=xxxxx"},
		{"a tab in a streamid secret", "# - url: srt://h:9000?streamid=publish:cam:u:AA\t" + tail, "# - url: srt://h:9000?streamid=publish:caxxxxx:u:xxxxx"},
		{"a tab in a path secret", "# - url: rtsp://h/user=a_password=AA\t" + tail + "_channel=1", "# - url: rtsp://h/user=a_password=xxxxx_channel=1"},
		{"a bad escape, then words", "# was rtsp://admin:p%ss@cam/s and " + tail, "# was <invalid url>"},
		{"a bad port, then the path", "# rtsp://u:pw@h:port /" + tail, "# <invalid url>"},
		{"a token too long", "# a://h/" + strings.Repeat("y", maxToken) + " " + tail, "# <invalid url>"},
		{"a second token that cannot be read", "# see http://h/x and rtsp://admin:my " + tail + "@cam/s", "# see http://h/x and <invalid url>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// As a head comment, a line comment, a foot comment, and in a
			// comment the parser drops.
			out := checkMask(t, head()+c.line+"\nstreams: []\n", tail)
			assert.Equal(t, shownUsers(head())+c.want+"\nstreams: []\n", string(out))
			out = checkMask(t, head()+"streams: [] "+c.line+"\n", tail)
			assert.Equal(t, shownUsers(head())+"streams: [] "+c.want+"\n", string(out))
			checkMask(t, head()+"streams: []\n"+c.line+"\n", tail)
			checkMask(t, head()+"x: [ "+c.line+"\n  1]\n", tail)
			assert.Equal(t, c.want, (*scan)(nil).commentLine(c.line))
		})
	}
	// The line before and after it are kept.
	out := checkMask(t, head()+"# one\n# rtsp://admin:my "+tail+"@cam/s\n# three http://h/x\nstreams: []\n", tail)
	assert.Equal(t, shownUsers(head())+"# one\n# <invalid url>\n# three http://h/x\nstreams: []\n", string(out))

	// A url value that is no URL as a whole.
	for _, c := range []struct{ value, other string }{
		{"see https://c/x.m3u8?token=AA " + advSecret, "see https://c/x.m3u8?token=xxxxx " + advSecret},
		{"see rtsp://u:pw@h/s now", "see rtsp://u:xxxxx@h/s now"},
		{"udp://h:1 udp://h:2", "udp://h:1 udp://h:2"},
		{"https://c/x?token=AA\\t" + advSecret, ""},
	} {
		for _, q := range []string{`"`, ``} {
			if q == "" && strings.Contains(c.value, `\`) {
				continue
			}
			text := camDoc("    inputs:", "      - url: "+q+c.value+q, "    note: "+q+c.value+q)
			// The stream is stored and left stopped; the stream API shows
			// the bare mask for it.
			_, skipped, err := ParseLenient([]byte(text), testOpt)
			require.NoError(t, err)
			require.Len(t, skipped, 1, "note is no key of a stream: the row need not run")
			out, err := Mask([]byte(text))
			require.NoError(t, err)
			assert.Contains(t, string(out), "      - url: "+q+"xxxxx"+q+"\n")
			if c.other != "" {
				assert.Contains(t, string(out), "    note: "+q+c.other+q+"\n", "under another key it is text, judged by its tokens")
			}
			// The write-back of a bare mask is refused.
			assert.Equal(t, []string{refusal("streams[0] (cam)", "inputs[0].url")}, unmaskErrors(t, oddEdit(string(out), "\n"), text))
		}
	}
	assert.Equal(t, "xxxxx", maskScalar("see https://c/x.m3u8?token=AA BB", true))
	assert.Equal(t, "xxxxx", spec.Stream{Inputs: []spec.Input{{URL: "see https://c/x.m3u8?token=AA BB"}}}.Redacted().Inputs[0].URL)
	assert.Equal(t, "udp://h:1234\t", maskScalar("udp://h:1234\t", true), "white space around a URL is not in it")
	assert.Equal(t, "plain text", maskScalar("plain text", true))
}

// The token finder is written out by hand: it finds what the pattern it
// stands for finds. On ASCII white space that is the log scrub's pattern.
func TestTokens(t *testing.T) {
	narrow := regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s\x{85}\p{Z}]+`)
	check := func(s string) {
		t.Helper()
		// As a log line's: logging.URLPattern.
		got, want := tokens(s), logging.URLPattern.FindAllStringIndex(s, -1)
		require.Len(t, got, len(want), "%q", s)
		for i, m := range want {
			require.Equal(t, span{m[0], m[1]}, got[i], "%q", s)
		}
		// Cut at white space that is not ASCII too.
		want = narrow.FindAllStringIndex(s, -1)
		for i, at := 0, 0; ; i++ {
			p, ok := nextToken(s, at, true)
			if !ok {
				require.Len(t, want, i, "%q", s)
				break
			}
			require.Greater(t, len(want), i, "%q", s)
			require.Equal(t, span{want[i][0], want[i][1]}, p, "%q", s)
			at = p.end
		}
	}
	for _, s := range []string{
		"see rtsp://u:pw@h/s now", "a://b\tc://d\ne://f\rg://h\fi://j", "x a+b.c-1://h:1\"}], y", "no url", "", "://", "a://", "a:// b", "://x",
		"1a://x", "-a://x", "a1+.-://x", "9://x", "a://b://c", "a:b://c", "a://b a://b", "x://\u00a0y", "é://x", "aé://x b\xff://\xffz", "a://\vb",
		"a:://b", "a://://b", "+://a://b", "a:// a://b", "a://:// ", "ab://c\u3000de://f\u2028g://h\u0085i://j\u2003",
	} {
		check(s)
	}
	for _, text := range tableTexts() {
		check(text)
	}
	for _, text := range advRows() {
		check(text)
	}
	// Random strings over the bytes that matter.
	r := rand.New(rand.NewPCG(7, 11))
	const alphabet = "a:/ \n\t#b1+.-\"'\u00a0\u2028\xff"
	for range 20000 {
		b := make([]byte, r.IntN(24))
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		check(string(b))
	}

	// The pieces of a token.
	for _, c := range []struct {
		tok  string
		want []string
		cut  bool
	}{
		{"a://b/c", nil, false},
		{"a://b/é", nil, false},
		{"a://b/\u00a0c://d\u3000x\u2028e://f", []string{"a://b/", "c://d", "e://f"}, true},
		{"a://b/\u00a0", []string{"a://b/"}, true},
	} {
		ps, cut, ok := pieces(c.tok)
		require.True(t, ok)
		assert.Equal(t, c.cut, cut, "%q", c.tok)
		var got []string
		for _, p := range ps {
			got = append(got, c.tok[p.at:p.end])
		}
		assert.Equal(t, c.want, got, "%q", c.tok)
	}
}

// passRests is written out by hand too: it finds what these patterns
// find, in ASCII case.
func TestPassRests(t *testing.T) {
	for _, c := range []struct {
		s    string
		want []string
	}{
		{"srt_passphrase: a", []string{" a"}},
		{"x # y SRT_Passphrase = a b # c", []string{" a b # c"}},
		{"#\nsrt_passphrase: a\n# \"srt_passphrase\":\"b\",\r\n#srt_passphrase='c'", []string{" a", "\"b\",", "'c'"}},
		{"# srt_passphrase a, srt_passphras: b, rt_passphrase: c, srt-passphrase: d, srt_passphrase", nil},
		{"# srt_passphrase:", []string{""}},
		{"# x\u2028srt_passphrase: a\u0085# srt_passphrase= b\u2029c", []string{" a", " b"}},
		{"# \u017frt_passphrase: a", nil},
		{"_passphrase: a # srt_", nil},
	} {
		var got []string
		for _, r := range passRests(c.s) {
			got = append(got, c.s[r.at:r.end])
		}
		assert.Equal(t, c.want, got, "%q", c.s)
	}
}

// The review's minor 4: what Unmask checks of a text it encoded.
func TestUnresolved(t *testing.T) {
	stored := tree([]byte(secretText()))
	require.NotNil(t, stored)
	kept := stored
	// The stored document resolves every mask of the shown one, and
	// refuses none.
	c, r := resolveAll(tree([]byte(maskedText())), stored)
	assert.NotEmpty(t, c)
	assert.Empty(t, r)
	assert.False(t, unresolved([]byte(secretText()), kept))
	assert.True(t, unresolved([]byte(maskedText()), kept), "masks that would be resolved")
	assert.True(t, unresolved([]byte(cfg("  - name: new\n    inputs:\n      - url: rtsp://u:xxxxx@h/s\n")), kept), "a mask that would be refused")
	assert.True(t, unresolved([]byte("a: [\n"), kept), "not YAML")
	assert.False(t, unresolved([]byte(head()+"# rtsp://u:xxxxx@h/s\n"), kept), "a mask where Unmask does not look")
}

// Review round 5: a comment's token that reads, followed by text that does
// not read as the URL's rest. When what follows holds an '@' the token may
// be the start of a password (rtsp://admin:1234 reads as a host and a
// port): the line ends with redact.Invalid in its place (final review,
// finding 2). When the token had something hidden in it the line ends with
// the token; otherwise the words stay.
func TestMaskUnreadableRest(t *testing.T) {
	for _, c := range []struct {
		name, line, want string
		secrets          []string
	}{
		{
			"a space in a numeric password", "# - url: rtsp://admin:1234 5678@cam/s",
			"# - url: <invalid url>",
			[]string{"1234", "5678"},
		},
		{
			"a space in a password that starts as a port", "# - url: rtsp://admin:8554 R3Tzz@192.0.2.1:554/s",
			"# - url: <invalid url>",
			[]string{"8554", "R3Tzz"},
		},
		{
			"a space after a colon in the password", "# rtsp://u:S3C: R3Tzz@h/s",
			"# <invalid url>",
			[]string{"S3C", "R3Tzz"},
		},
		{
			"a path secret with a space, then words", "# rtsp://h/user=a_password=AA R3Tzz_channel=1 at 50% zoom",
			"# rtsp://h/user=a_password=xxxxx",
			[]string{"R3Tzz"},
		},
		{
			"an RTMP key with a space, then words", "# rtmp://h/live/AAAA R3Tzz 100%",
			"# rtmp://h/live/AAxxxxx",
			[]string{"R3Tzz"},
		},
		{
			"a tab in a numeric password", "# - url: rtsp://admin:1234\t5678@cam/s",
			"# - url: <invalid url>",
			[]string{"1234", "5678"},
		},
		{
			// The first token's rest reads as one URL that holds the
			// second (redact.URL's nested rule).
			"a second token, its rest with an '@'", "# see http://h/x or rtsp://admin:1234 5678@cam/s",
			"# see http://h/x%20or%20rtsp://admin:xxxxx@cam/s",
			[]string{"1234", "5678"},
		},
		{
			"a second token after an unreadable first rest", "# see http://h:1/x%zz or rtsp://admin:1234 5678@cam/s",
			"# see <invalid url>",
			[]string{"1234", "5678"},
		},
		{
			"an already masked token, then words", "# rtmp://h/live/AAxxxxx R3Tzz 100%",
			"# rtmp://h/live/AAxxxxx",
			[]string{"R3Tzz"},
		},
		// A URL inside another whose secret holds a space (M5c2a's parked
		// N1): the rest of the line is redact.URL's form of it where that
		// only hides more than the tokens do, and the bare mask where it
		// would show what the first token hid (redact.WholeHidesMore).
		{
			"a nested URL in a query, a space in its password", "# - url: http://gw/f?u=rtsp://admin:p wSECRET@cam/s",
			"# - url: http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a path, a space in its password", "# - url: http://gw/relay/rtsp://admin:p wSECRET@cam/s",
			"# - url: xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a fragment, a space in its password", "# - url: http://gw/f#rtsp://admin:p wSECRET@cam/s",
			"# - url: xxxxx",
			[]string{"wSECRET"},
		},
		{
			"an escaped nested URL in a query, a space in its password", "# - url: http://gw/f?u=rtsp%3A%2F%2Fadmin%3Ap wSECRET%40cam%2Fs",
			"# - url: http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL with a space in its password, then a note", "# - url: http://gw/f?u=rtsp://admin:p wSECRET@cam/s   # note http://x/y",
			"# - url: http://gw/f?u=xxxxx#%20note%20http://x/y",
			[]string{"wSECRET"},
		},
		{
			"a nested URL with a space in its password, after another URL", "# see http://a/b then http://gw/f?u=rtsp://admin:p wSECRET@cam/s",
			"# see http://a/b%20then%20http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL, a tab in its password", "# - url: http://gw/f?u=rtsp://admin:p\twSECRET@cam/s",
			"# - url: http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		// The same with white space that is not ASCII in the secret.
		{
			"a nested URL in a query, a no-break space in its password", "# - url: http://gw/f?u=rtsp://admin:p\u00a0wSECRET@cam/s",
			"# - url: http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a path, a no-break space in its password", "# - url: http://gw/relay/rtsp://admin:p\u00a0wSECRET@cam/s",
			"# - url: xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a fragment, a no-break space in its password", "# - url: http://gw/f#rtsp://admin:p\u00a0wSECRET@cam/s",
			"# - url: xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a query, an em space in its password", "# - url: http://gw/f?u=rtsp://admin:p\u2003wSECRET@cam/s",
			"# - url: http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a path, an em space in its password", "# - url: http://gw/relay/rtsp://admin:p\u2003wSECRET@cam/s",
			"# - url: xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL in a fragment, an em space in its password", "# - url: http://gw/f#rtsp://admin:p\u2003wSECRET@cam/s",
			"# - url: xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL with a no-break space in its password, then words", "# - url: http://gw/f?u=rtsp://admin:p\u00a0wSECRET@cam/s and words",
			"# - url: http://gw/f?u=xxxxx",
			[]string{"wSECRET"},
		},
		{
			"a nested URL with a no-break space in its password, after another URL", "# see http://a/b then http://gw/relay/rtsp://admin:p\u00a0wSECRET@cam/s",
			"# see http://a/b then xxxxx",
			[]string{"wSECRET"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			// As a head comment, a line comment, a foot comment, and in a
			// comment the parser drops.
			out := checkMask(t, head()+c.line+"\nstreams: []\n", c.secrets...)
			assert.Equal(t, shownUsers(head())+c.want+"\nstreams: []\n", string(out))
			out = checkMask(t, head()+"streams: [] "+c.line+"\n", c.secrets...)
			assert.Equal(t, shownUsers(head())+"streams: [] "+c.want+"\n", string(out))
			checkMask(t, head()+"streams: []\n"+c.line+"\n", c.secrets...)
			checkMask(t, head()+"x: [ "+c.line+"\n  1]\n", c.secrets...)
			assert.Equal(t, c.want, (*scan)(nil).commentLine(c.line))
			assert.Equal(t, c.want, (*scan)(nil).commentLine(c.want))
		})
	}

	// Nothing hidden and no '@': the words stay, and the text is the same slice.
	for _, line := range []string{
		"# see http://h/x for 100% details",
		"# udp://239.0.0.1:1234 at 50% load",
		"# mail ops@example.org about http://h/x at 100% load",
	} {
		assert.Equal(t, line, restOfLine(line))
		assert.Equal(t, line, (*scan)(nil).commentLine(line))
		text := []byte(shownUsers(head()) + line + "\nstreams: []\n")
		out, err := Mask(text)
		require.NoError(t, err)
		assert.Same(t, &text[0], &out[0], line)
		assert.Equal(t, string(text), string(out))
	}

	// The bounds hold: more tokens than maxRests, or a longer line, is
	// judged token by token.
	many := "# a://b c://d e://f g://h rtmp://h/live/AAxxxxx tail 100%"
	assert.Equal(t, many, restOfLine(many))
	long := "# rtmp://h/live/AAxxxxx tail 100% " + strings.Repeat("y", maxToken)
	assert.Equal(t, long, restOfLine(long))
}

// viewRows are url values that hold a URL inside another (final review,
// finding 1) or a second URL after white space (finding 9), and what both
// views show of each.
var viewRows = []struct{ stored, shown string }{
	{"http://gw/fetch?url=rtsp://admin:" + advSecret + "@cam/s", "http://gw/fetch?url=rtsp://admin:xxxxx@cam/s"},
	{"http://gw/fetch?url=rtsp%3A%2F%2Fadmin%3A" + advSecret + "%40cam%2Fs", "http://gw/fetch?url=xxxxx"},
	{"http://gw/proxy/rtsp://admin:" + advSecret + "@cam/s", "http://gw/proxy/rtsp://admin:xxxxx@cam/s"},
	{"http://gw/proxy/rtsp%3A%2F%2Fadmin%3A" + advSecret + "%40cam%2Fs", "http://gw/proxy/xxxxx"},
	{"rtsp://a/b rtsp://u:" + advSecret + "@h/s", "rtsp://a/b rtsp://u:xxxxx@h/s"},
	{"rtsp://a/b?x=1 rtsp://u:" + advSecret + "@h/s", "rtsp://a/b?x=1 rtsp://u:xxxxx@h/s"},
	{"a://b/\u00a0rtsp://u:" + advSecret + "@h/s", "a://b/%C2%A0rtsp://u:xxxxx@h/s"},
	{"rtsp://a/b rtmp://h/live/" + advSecret, "rtsp://a/b rtmp://h/live/S3xxxxx"},
	{"rtsp://h/password=AA " + advSecret + "/x rtsp://u:" + advSecret + "@h/b", "rtsp://h/password=xxxxx/x%20rtsp://u:xxxxx@h/b"},
	// A URL inside another whose secret holds a space (M5c2a's parked N1):
	// both views show redact.URL's form of the whole value.
	{"http://gw/f?u=rtsp://admin:p w" + advSecret + "@cam/s", "http://gw/f?u=xxxxx"},
	{"http://gw/relay/rtsp://admin:p w" + advSecret + "@cam/s", "http://gw/relay/rtsp://admin:xxxxx@cam/s"},
	{"http://gw/f#rtsp://admin:p w" + advSecret + "@cam/s", "http://gw/f#rtsp://admin:xxxxx@cam/s"},
	{"http://gw/f?u=rtsp%3A%2F%2Fadmin%3Ap w" + advSecret + "%40cam%2Fs", "http://gw/f?u=xxxxx"},
	// The same with a no-break space and with an em space in the secret.
	{"http://gw/f?u=rtsp://admin:p\u00a0w" + advSecret + "@cam/s", "http://gw/f?u=xxxxx"},
	{"http://gw/relay/rtsp://admin:p\u00a0w" + advSecret + "@cam/s", "http://gw/relay/rtsp://admin:xxxxx@cam/s"},
	{"http://gw/f#rtsp://admin:p\u00a0w" + advSecret + "@cam/s", "http://gw/f#rtsp://admin:xxxxx@cam/s"},
	{"http://gw/f?u=rtsp://admin:p\u2003w" + advSecret + "@cam/s", "http://gw/f?u=xxxxx"},
	{"http://gw/relay/rtsp://admin:p\u2003w" + advSecret + "@cam/s", "http://gw/relay/rtsp://admin:xxxxx@cam/s"},
	{"http://gw/f#rtsp://admin:p\u2003w" + advSecret + "@cam/s", "http://gw/f#rtsp://admin:xxxxx@cam/s"},
}

// The stream API and the config view show such a value as the same text,
// and that text, written back through either, keeps the stored value; in
// a stream that does not hold it, it is refused.
func TestViewsAgree(t *testing.T) {
	for _, c := range viewRows {
		for _, q := range []string{`"`, `'`} {
			text := camDoc("    inputs:", "      - url: "+q+c.stored+q, "    outputs:", "      push:", "        - url: "+q+c.stored+q)
			want := stream(t, []byte(text), "cam")
			require.Equal(t, c.stored, want.Inputs[0].URL, "the row is a live stream")

			// The stream view.
			red := want.Redacted()
			assert.Equal(t, c.shown, red.Inputs[0].URL)
			assert.Equal(t, c.shown, red.Outputs.Push[0].URL)

			// The config view.
			out := checkMask(t, text, advSecret, "AA ")
			assert.Contains(t, string(out), "      - url: "+q+c.shown+q+"\n")
			assert.Contains(t, string(out), "        - url: "+q+c.shown+q+"\n")
			shown := stream0(t, out, "cam")
			assert.Equal(t, red.Inputs, shown.Inputs, "config view == stream view")
			assert.Equal(t, red.Outputs.Push, shown.Outputs.Push, "config view == stream view")

			// Written back through the stream API (spec.Stream.Unmask).
			got, err := red.Unmask(&want)
			require.NoError(t, err)
			assert.Equal(t, spec.ChangeNone, spec.Diff(want, got))
			// Written back through the config, with an edit elsewhere.
			back, err := Unmask([]byte(oddEdit(string(out), "\n")), []byte(text))
			require.NoError(t, err)
			assert.Equal(t, spec.ChangeNone, spec.Diff(want, stream(t, back, "cam")))
			assert.Equal(t, oddEdit(text, "\n"), string(back), "byte for byte")

			// Moved to another stream: refused, by both.
			_, err = red.Unmask(nil)
			require.ErrorAs(t, err, new(spec.UnmaskError))
			moved := strings.Replace(string(out), "  - name: cam\n", "  - name: cam2\n", 1)
			_, err = Unmask([]byte(moved), []byte(text))
			var errs Errors
			require.ErrorAs(t, err, &errs)
			require.Len(t, errs, 2)
			assert.Equal(t, "streams[0] (cam2): "+spec.MaskRefusal("inputs[0].url"), errs[0].Error())
			assert.Equal(t, "streams[0] (cam2): "+spec.MaskRefusal("outputs.push[0].url"), errs[1].Error())
			assert.NotContains(t, err.Error(), advSecret)
			// And the shown form is never valid as a stored value.
			require.Error(t, red.Validate())
		}
	}
}

// stream0 is the stream named name of a masked text, which Parse refuses
// for its masks: decoded only.
func stream0(t *testing.T, text []byte, name string) spec.Stream {
	t.Helper()
	var doc Document
	require.NoError(t, yaml.Unmarshal(text, &doc))
	for _, s := range doc.Streams {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no stream %q", name)
	return spec.Stream{}
}

// schemePrefix matches a text that starts with a scheme and its ':'.
var schemePrefix = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// FuzzViewsAgree compares what the config view (a url key's scalar) and
// the stream API show of one value. They are the same text, but for a
// value that is one URL from its start with white space in or after it,
// which the stream API shows as redact.URL reads it (frozen exception 14),
// a value without a URL-shaped token, and a token longer than is read. Either way, a view that holds the mask more often than the value
// does is a mask to spec.KeepSecrets: it is resolved or refused, never
// stored.
func FuzzViewsAgree(f *testing.F) {
	for _, c := range viewRows {
		f.Add(c.stored)
	}
	for _, u := range fuzzURLs {
		f.Add(u)
		f.Add("udp://h:1 " + u)
		f.Add(u + " tail")
		f.Add("a://b/\u00a0" + u)
		f.Add("http://gw/x?u=" + u)
		f.Add("http://gw/x#" + u)
	}
	// A URL inside another whose secret holds white space, of every kind,
	// at each place a URL nests, alone and with something after it.
	for _, sp := range []string{" ", "\t", "\u00a0", "\u2003", "\u3000", "\u0085", "\u2028"} {
		for _, prefix := range []string{"http://gw/f?u=", "http://gw/relay/", "http://gw/x#", "rtmp://h/app/"} {
			for _, suffix := range []string{"", " ", "?token=T0K"} {
				f.Add(prefix + "rtsp://admin:p" + sp + "w" + fuzzSecret + "@cam/s" + suffix)
			}
		}
	}
	// Values with no "://" token: escaped nested URLs, URLs without "//",
	// and the review's nested RTMP keys.
	for _, v := range []string{
		"rtsp:#rtmp%3A//h/live/" + fuzzSecret + " 000000000/0",
		"rtsp:#rtmp%3A%2F%2Fh/live/" + fuzzSecret,
		"srt:?passphrase=" + fuzzSecret,
		"rtsp:/u:" + fuzzSecret + "@h/x",
		"http%3A%2F%2Fu:" + fuzzSecret + "@h",
		"rtsp://h/x?u=rtmp://h/live/" + fuzzSecret + " 0/0",
		"http://g/r/rtmp://h/live/" + fuzzSecret + " 0/0",
	} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if len(v) > maxToken {
			return
		}
		cfgView := maskScalar(v, true)
		apiView := spec.Stream{Inputs: []spec.Input{{URL: v}}}.Redacted().Inputs[0].URL
		first, ok := redact.NextToken(v, 0, true)
		_, more := redact.NextToken(v, first.End, true)
		space := strings.ContainsFunc(v, func(r rune) bool { return r == 0x85 || unicode.IsSpace(r) || unicode.Is(unicode.Z, r) })
		masks := func(s string) int { return strings.Count(strings.ToLower(s), redact.Mask) }
		// A value that holds the mask's letters of its own is shown as
		// redact.URL normalises it, token by token here and whole there:
		// nothing is hidden in it, and the case of a scheme may differ.
		// A value with no "://" at all that starts with a scheme and is a
		// network URL without "//" or holds an escaped ':' or '/' (an
		// escaped nested URL) is judged as one URL by both views, which
		// must agree. Left out, as older than this check (the report's
		// backlog): white space around it, which the config view sets
		// aside and the stream API does not (" A::// %"), and a value
		// whose "://" starts no token, which the stream API judges as one
		// URL and the config view does not ("0/:// 0?token=s").
		lower := strings.ToLower(v)
		noToken := !ok && strings.TrimSpace(v) == v && !strings.Contains(v, "://") &&
			(redact.BareURL(v) || schemePrefix.MatchString(v) && (strings.Contains(lower, "%3a") || strings.Contains(lower, "%2f")))
		if cfgView != apiView && (noToken || ok && (more || first.At != 0 || !space)) && len(apiView) <= maxToken && masks(v) == 0 {
			t.Errorf("%q: the config shows %q, the stream API %q", v, cfgView, apiView)
		}
		// A value that starts with its one token and holds white space is
		// text to the config view where the whole hides no more than the
		// token (the space unescaped, white space around it kept, the
		// token as redact.URL writes it alone) and one URL to the stream
		// API, so the two texts may differ. What must not differ is what
		// is hidden: the config view never shows, after one of its masks,
		// text that the stream API has under that mask (the tail of a
		// secret that holds a space, M5c2a's N1).
		// A value that holds a control character is judged by its tokens
		// (redact.WholeHidesMore's rule 4: net/url reads no such rest),
		// and the tail of a secret that holds a space can show after it,
		// as it did before that rule: an accepted cost.
		control := strings.ContainsFunc(v, func(r rune) bool { return r != '\t' && (r < 0x20 || r == 0x7f) })
		if ok && !more && first.At == 0 && space && !control && masks(v) == 0 && shownTail(cfgView, apiView) {
			t.Errorf("%q: the config shows %q, the tail of what the stream API hides in %q", v, cfgView, apiView)
		}
		for _, view := range []string{cfgView, apiView} {
			if masks(view) <= masks(v) {
				continue
			}
			if _, bad := spec.KeepSecrets([]string{view}, nil); len(bad) != 1 {
				t.Errorf("%q is shown as %q, which is no mask", v, view)
			}
		}
	})
}

// shownTail reports whether the config view cfg shows the tail of what the
// stream API's view api hides: cut at their masks, cfg as net/url writes
// it and api have such a tail (tailIn). Where a letter of the mask stands
// beside a mask, where that mask starts cannot be told: the views are then
// cut from the right as well, and both cuts must have the tail.
func shownTail(cfg, api string) bool {
	if cfg == redact.Mask || api == redact.Mask {
		return false
	}
	if u, err := url.Parse(strings.TrimSpace(cfg)); err == nil {
		cfg = u.String()
	}
	if !tailIn(strings.Split(cfg, redact.Mask), strings.Split(api, redact.Mask)) {
		return false
	}
	if strings.Contains(cfg, redact.Mask+"x") || strings.Contains(api, redact.Mask+"x") {
		return tailIn(splitRight(cfg), splitRight(api))
	}
	return true
}

// tailIn reports whether cs, a config view's pieces between its masks,
// show a tail that as, the stream form's pieces, have under a mask. Both
// hold as many masks, and at one of them cs has a piece before the mask
// that the piece before as's mask starts with, and after it more than as
// shows there: as's piece after the mask, with text before it.
func tailIn(cs, as []string) bool {
	if len(cs) < 2 || len(cs) != len(as) {
		return false
	}
	for i := range len(cs) - 1 {
		if strings.HasPrefix(as[i], cs[i]) && strings.HasSuffix(cs[i+1], as[i+1]) && len(cs[i+1]) > len(as[i+1]) {
			return true
		}
	}
	return false
}

// splitRight is strings.Split of s at the mask, with the masks found from
// the end: in a run of the mask's letter the mask is the last of it.
func splitRight(s string) []string {
	var out []string
	for {
		i := strings.LastIndex(s, redact.Mask)
		if i < 0 {
			slices.Reverse(out)
			return append([]string{s}, out...)
		}
		out = append(out, s[i+len(redact.Mask):])
		s = s[:i]
	}
}

// FuzzViewsAgree's oracle by itself: a tail shown after any mask is found,
// and texts that differ without one are not.
func TestShownTail(t *testing.T) {
	api := "http://gw/relay/rtsp://admin:xxxxx@cam/s"
	assert.True(t, shownTail("http://gw/relay/xxxxx%C2%A0wSECRET@cam/s", api))
	assert.True(t, shownTail("http://gw/relay/xxxxx wSECRET@cam/s", api), "as net/url writes it")
	assert.True(t, shownTail("http://gw/relay/xxxxx%C2%A0wSECRET@cam/s?token=xxxxx", api+"?token=xxxxx"), "a mask follows")
	assert.True(t, shownTail("http://gw/f?u=xxxxx%20wSECRET@cam/s", "http://gw/f?u=xxxxx"), "the stream form ends at its mask")
	assert.False(t, shownTail(api, api))
	assert.False(t, shownTail("rtsp://u:xxxxx@h/s tail", "rtsp://u:xxxxx@h/s%20tail"), "the space unescaped")
	assert.False(t, shownTail("a://xxxxx@/ 0", "a://xxxxx@/#%200"), "a token normalised alone")
	assert.False(t, shownTail("a://xxxxx@#A://", "a://xxxxx@#xxxxx"), "another count of masks")
	assert.False(t, shownTail("xxxxx", api), "the bare mask")
	assert.False(t, shownTail(api, "xxxxx"), "the bare mask")
	assert.False(t, shownTail("http://h/a b", "http://h/a%20b"), "no mask")
	// A letter of the mask beside a mask: cut from either end, there is no
	// tail in the first pair and there is one in the second.
	assert.False(t, shownTail("rtmp:///xxxxxxx", "rtmp:///%E2%80%80xxxxxx"), "a letter of the mask beside it")
	assert.True(t, shownTail("rtmp://h/app/xxxxx%C2%A0wSECRET@cam/0xxxxxx", "rtmp://h/app/rtsp://admin:xxxxx@cam/0xxxxxx"), "a tail before a key that starts with the mask's letter")
	assert.Equal(t, []string{"a/", "/xx", ""}, splitRight("a/xxxxx/xxxxxxx"))
	assert.Equal(t, []string{"a"}, splitRight("a"))
}

// Final review, finding 3: UnmaskWith is Unmask with the masked form of
// the stored text handed in, which the server keeps: the same answers, and
// no second Mask of the stored text.
func TestUnmaskWith(t *testing.T) {
	stored := []byte(camDoc("    inputs:", "      - url: "+advURL, "    outputs:", "      srt: true", "      srt_passphrase: "+advSecret+"0123"))
	shown, err := Mask(stored)
	require.NoError(t, err)
	for name, sent := range map[string][]byte{
		"the masked text":        shown,
		"an edit elsewhere":      []byte(oddEdit(string(shown), "\n")),
		"no mask":                []byte(camDoc("    inputs:", "      - url: udp://239.0.0.1:1234")),
		"a mask it cannot place": []byte(strings.Replace(string(shown), "192.0.2.1", "192.0.2.9", 1)),
		"not YAML":               []byte("a: [\n"),
		"empty":                  {},
	} {
		want, wantErr := Unmask(sent, stored)
		got, gotErr := UnmaskWith(sent, stored, shown)
		assert.Equal(t, string(want), string(got), name)
		assert.Equal(t, wantErr, gotErr, name)
		if wantErr != nil {
			assert.NotContains(t, gotErr.Error(), advSecret, name)
		}
		// Without the masked form (the stored text cannot be masked)
		// nothing is taken for the stored text, and masks still resolve.
		got, gotErr = UnmaskWith(sent, stored, nil)
		if name == "the masked text" {
			require.NoError(t, gotErr)
			assert.Equal(t, string(stored), string(got), "resolved mask by mask")
			continue
		}
		assert.Equal(t, string(want), string(got), name)
		assert.Equal(t, wantErr, gotErr, name)
	}
	back, err := UnmaskWith(shown, stored, shown)
	require.NoError(t, err)
	assert.True(t, sameSlice(back, stored), "the stored text itself")
}
