package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The names and the values of what the schedule toggles.
const (
	schedOutputStream  = "s-srtl"     // edit-outputs toggles its httpts output
	schedPolicy        = "soak-rules" // and the user agent that this policy denies
	schedPolicyStream  = "s-rtmp"     // a stream of that policy, which the denied agent is tried on
	schedAgentA        = "soak-denied-a"
	schedAgentB        = "soak-denied-b"
	schedLangStream    = "s-vod"  // edit-live toggles its audio language
	schedMarkStream    = "abr-sw" // and this stream's watermark text, which follows the language
	schedMarkPrefix    = "soak-"  // the watermark text is this and the language
	schedTimeoutStream = "s-udp"  // edit-timeout toggles the timeout of its input
	schedLayoutStream  = "s-httpts"
	schedLadderStream  = "abr-churn" // edit-rebuild toggles its rendition's bitrate
	schedTemplate      = "soak-edit" // template-rebuild toggles its thumbnail interval
	schedTemplateOf    = "s-tpl"     // the stream of that template
	schedAsset         = "mark.png"  // asset-refresh alternates its two images
	schedChurnStream   = "s-churn"
	schedMetaStream    = "s-rtmp"           // edit-meta toggles its title, its description and its tags
	schedMetaB         = "soak-meta-b"      // the title in the second state; in the first, all three are the document's
	schedShortInput    = "soak://short.mp4" // the file that stream-churn puts above s-churn's input
)

// schedState is what the server holds of everything the schedule toggles.
type schedState struct {
	httpts   bool   // s-srtl's httpts output is on
	agentB   bool   // soak-rules denies soak-denied-b
	lang     string // s-vod's audio language, "en" or "vi"
	markLang string // the language in abr-sw's watermark text
	timeout  int    // of s-udp's input: 10 or 12
	video    bool   // s-httpts's layout is video alone
	bitrate  int    // of abr-churn's rendition: 300 or 320
	thumb    int    // soak-edit's thumbnail interval: 10 or 20
	markB    bool   // mark.png is the second image
	churn    bool   // s-churn is there
	metaB    bool   // s-rtmp has the title, the description and the tags of the second state
}

// schedConfig is what LoadState reads of the config's text. The text is
// masked, which no key here is.
type schedConfig struct {
	Policies []struct {
		Code           string   `yaml:"code"`
		DenyUserAgents []string `yaml:"deny_user_agents"`
	} `yaml:"policies"`
	Templates []struct {
		Name      string `yaml:"name"`
		Thumbnail *struct {
			IntervalSec int `yaml:"interval_sec"`
		} `yaml:"thumbnail"`
	} `yaml:"templates"`
}

// LoadState reads from the server what every toggle stands at, so that a
// scheduler that starts over a running soak expects what the server will
// answer: the streams as the viewer, the config's text as the editor, and
// the watermark image. Run calls it first.
func (s *Scheduler) LoadState(ctx context.Context) error {
	st := s.written()
	status, body, err := s.o.Viewer.Get(ctx, "/api/v1/streams")
	if err == nil && status != http.StatusOK {
		err = &APIError{Op: "read the streams", Kind: clientStatusKind(status), Status: status}
	}
	if err != nil {
		return fmt.Errorf("control: load the schedule's state: %w", err)
	}
	var list struct {
		Streams []spec.Stream `json:"streams"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return fmt.Errorf("control: load the schedule's state: %w", &APIError{Op: "read the streams", Kind: "parse", Status: status, cause: err})
	}
	st.churn = false
	for _, d := range list.Streams {
		st.read(d)
	}

	text, _, err := s.o.Editor.Config(ctx)
	if err != nil {
		return fmt.Errorf("control: load the schedule's state: %w", err)
	}
	var cfg schedConfig
	if err := yaml.Unmarshal(text, &cfg); err != nil {
		// The cause may quote the text: it is kept out of the error's own.
		return fmt.Errorf("control: load the schedule's state: %w", &APIError{Op: "read the config", Kind: "parse", cause: err})
	}
	for _, p := range cfg.Policies {
		if p.Code == schedPolicy {
			st.agentB = slices.Contains(p.DenyUserAgents, schedAgentB)
		}
	}
	for _, t := range cfg.Templates {
		if t.Name == schedTemplate && t.Thumbnail != nil {
			st.thumb = schedEither(t.Thumbnail.IntervalSec, 20, 10)
		}
	}

	// An asset that is not there yet is the first image's turn too.
	status, body, err = s.o.Viewer.Get(ctx, "/api/v1/assets/"+schedAsset)
	if err != nil {
		return fmt.Errorf("control: load the schedule's state: %w", err)
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return fmt.Errorf("control: load the schedule's state: %w", &APIError{Op: "read the asset", Kind: clientStatusKind(status), Status: status})
	}
	st.markB = status == http.StatusOK && len(s.o.Marks[1]) > 0 && bytes.Equal(body, s.o.Marks[1])

	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = st
	return nil
}

// AudioLanguage is the audio language that a stream has now: of s-vod the
// one in force, of any other stream the one of its document.
func (s *Scheduler) AudioLanguage(stream string) string {
	if stream == schedLangStream {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.state.lang
	}
	if d, ok := s.base(stream); ok && d.AudioLanguage != nil {
		return *d.AudioLanguage
	}
	return ""
}

// DeniedAgent is the user agent that the policy soak-rules denies now.
func (s *Scheduler) DeniedAgent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return schedAgent(s.state.agentB)
}

// written is the state that the documents of the options hold.
func (s *Scheduler) written() schedState {
	st := schedState{lang: "en", markLang: "en", timeout: 10, bitrate: 300, thumb: 10}
	for _, d := range s.o.Streams {
		st.read(d)
	}
	for _, p := range s.o.Policies {
		if p.Code == schedPolicy {
			st.agentB = slices.Contains(p.DenyUserAgents, schedAgentB)
		}
	}
	for _, t := range s.o.Templates {
		if t.Name == schedTemplate && t.Thumbnail != nil {
			st.thumb = schedEither(t.Thumbnail.IntervalSec, 20, 10)
		}
	}
	return st
}

// read takes from a stream's document what the schedule toggles in it. A
// value that is neither of a toggle's two is its first.
func (st *schedState) read(d spec.Stream) {
	switch d.Name {
	case schedOutputStream:
		st.httpts = d.Outputs != nil && d.Outputs.HTTPTS
	case schedLangStream:
		st.lang = schedLang(d.AudioLanguage != nil && *d.AudioLanguage == "vi")
	case schedMarkStream:
		st.markLang = schedLang(d.Transcode != nil && d.Transcode.Watermark != nil && d.Transcode.Watermark.Text == schedMarkPrefix+"vi")
	case schedTimeoutStream:
		st.timeout = 10
		if len(d.Inputs) > 0 {
			st.timeout = schedEither(d.Inputs[0].TimeoutSec, 12, 10)
		}
	case schedLayoutStream:
		st.video = len(d.Layout) == 1 && d.Layout[0] == "video"
	case schedLadderStream:
		st.bitrate = 300
		if d.Transcode != nil && len(d.Transcode.Renditions) > 0 {
			st.bitrate = schedEither(d.Transcode.Renditions[0].BitrateKbps, 320, 300)
		}
	case schedChurnStream:
		st.churn = true
	case schedMetaStream:
		st.metaB = d.Title == schedMetaB
	}
}

// word is the state of a toggle row, as the fixed word of its op events.
func (s *Scheduler) word(row string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	switch row {
	case "edit-outputs":
		if st.httpts {
			return "on/" + schedAB(st.agentB)
		}
		return "off/" + schedAB(st.agentB)
	case "edit-live":
		return st.lang
	case "edit-timeout":
		return strconv.Itoa(st.timeout)
	case "edit-rebuild":
		if st.video {
			return "video/" + strconv.Itoa(st.bitrate)
		}
		return "both/" + strconv.Itoa(st.bitrate)
	case "template-rebuild":
		return strconv.Itoa(st.thumb)
	case "asset-refresh":
		return schedAB(st.markB)
	case "edit-meta":
		return schedAB(st.metaB)
	}
	return ""
}

// schedAB is the word of one of two states.
func schedAB(b bool) string {
	if b {
		return "b"
	}
	return "a"
}

// now is the state in force.
func (s *Scheduler) now() schedState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// set changes the state in force.
func (s *Scheduler) set(change func(*schedState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.state)
}

// base is a copy of a stream's document as the options have it.
func (s *Scheduler) base(name string) (spec.Stream, bool) {
	for _, d := range s.o.Streams {
		if d.Name == name {
			return d.Clone(), true
		}
	}
	return spec.Stream{}, false
}

// doc is a stream's document with what the schedule toggles in it as st has
// it; false when the options have no such stream.
func (s *Scheduler) doc(name string, st schedState) (spec.Stream, bool) {
	d, ok := s.base(name)
	if !ok {
		return d, false
	}
	switch name {
	case schedOutputStream:
		if d.Outputs == nil {
			d.Outputs = &spec.Outputs{}
		}
		d.Outputs.HTTPTS = st.httpts
	case schedLangStream:
		d.AudioLanguage = &st.lang
	case schedMarkStream:
		if d.Transcode != nil && d.Transcode.Watermark != nil {
			d.Transcode.Watermark.Text = schedMarkPrefix + st.markLang
		}
	case schedTimeoutStream:
		if len(d.Inputs) > 0 {
			d.Inputs[0].TimeoutSec = st.timeout
		}
	case schedLayoutStream:
		d.Layout = nil
		if st.video {
			d.Layout = []string{"video"}
		}
	case schedLadderStream:
		if d.Transcode != nil && len(d.Transcode.Renditions) > 0 {
			d.Transcode.Renditions[0].BitrateKbps = st.bitrate
		}
	case schedMetaStream:
		if st.metaB {
			d.Title, d.Description, d.Tags = schedMetaB, "The second of the two sets of edit-meta.", []string{"soak", "set-b"}
		}
	}
	return d, true
}

// policy is the document of soak-rules with the user agent that it denies
// as st has it, and every other rule as the options wrote it.
func (s *Scheduler) policy(st schedState) (spec.Policy, bool) {
	for _, p := range s.o.Policies {
		if p.Code == schedPolicy {
			p = p.Clone()
			p.DenyUserAgents = []string{schedAgent(st.agentB)}
			return p, true
		}
	}
	return spec.Policy{}, false
}

// schedAgent is one of the two user agents that soak-rules denies in turn.
func schedAgent(b bool) string {
	if b {
		return schedAgentB
	}
	return schedAgentA
}

// schedLang is one of the two languages of edit-live.
func schedLang(vi bool) string {
	if vi {
		return "vi"
	}
	return "en"
}

// schedEither is second when v is second, and first for any other value.
func schedEither(v, second, first int) int {
	if v == second {
		return second
	}
	return first
}

// schedSetThumbnail returns the config's text with the thumbnail interval
// of the template soak-edit set to sec.
func schedSetThumbnail(text []byte, sec int) ([]byte, error) {
	return schedEdit(text, func(top *yaml.Node) bool {
		entry := schedEntry(schedValue(top, "templates"), schedTemplate)
		if entry == nil {
			return false
		}
		value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(sec)}
		switch thumb := schedValue(entry, "thumbnail"); {
		case thumb == nil || thumb.Kind != yaml.MappingNode:
			unit := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{schedKey("interval_sec"), value}}
			if thumb != nil {
				*thumb = *unit
			} else {
				entry.Content = append(entry.Content, schedKey("thumbnail"), unit)
			}
		case schedValue(thumb, "interval_sec") == nil:
			thumb.Content = append(thumb.Content, schedKey("interval_sec"), value)
		default:
			at := schedValue(thumb, "interval_sec")
			at.Kind, at.Tag, at.Value, at.Style, at.Content = yaml.ScalarNode, "!!int", value.Value, 0, nil
		}
		return true
	})
}

// schedEdit returns the config's text as change leaves its mapping. The text
// goes through its node tree, as an edit of the server's own does, so its
// masks and its comments stay. change returns false when the text lacks what
// it changes, which is an error.
func schedEdit(text []byte, change func(top *yaml.Node) bool) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(text, &root); err != nil {
		return nil, &APIError{Op: "edit the config", Kind: "parse", cause: err}
	}
	if !change(schedTop(&root)) {
		return nil, &APIError{Op: "edit the config", Kind: "parse"}
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return nil, &APIError{Op: "edit the config", Kind: "other", cause: err}
	}
	if err := enc.Close(); err != nil {
		return nil, &APIError{Op: "edit the config", Kind: "other", cause: err}
	}
	return b.Bytes(), nil
}

// schedSet gives a key of the mapping m a text; false without a mapping.
func schedSet(m *yaml.Node, key, text string) bool {
	if m == nil || m.Kind != yaml.MappingNode {
		return false
	}
	if at := schedValue(m, key); at != nil {
		at.Kind, at.Tag, at.Value, at.Style, at.Content = yaml.ScalarNode, "!!str", text, 0, nil
		return true
	}
	m.Content = append(m.Content, schedKey(key), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text})
	return true
}

// schedUnset takes a key out of the mapping m; false without a mapping.
func schedUnset(m *yaml.Node, key string) bool {
	if m == nil || m.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = slices.Delete(m.Content, i, i+2)
			break
		}
	}
	return true
}

// schedKey is a key of a mapping.
func schedKey(name string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
}

// schedTop is the mapping of a document; nil when it has none.
func schedTop(root *yaml.Node) *yaml.Node {
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil
	}
	return root
}

// schedValue is the value of a key of a mapping; nil without one.
func schedValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// schedEntry is the entry of a list whose name is name; nil without one.
func schedEntry(seq *yaml.Node, name string) *yaml.Node {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	for _, e := range seq.Content {
		if v := schedValue(e, "name"); v != nil && v.Value == name {
			return e
		}
	}
	return nil
}
