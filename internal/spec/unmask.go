package spec

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/internal/redact"
)

// maskNotSecret is what Validate says of a field that holds the mask.
const maskNotSecret = "holds the redaction mask, not the secret; send the real value"

// maskWordNotSecret is what Validate says of a header value one of whose
// space- or tab-separated words is the mask.
const maskWordNotSecret = "holds the redaction mask as a word, not the secret; send the real value"

// isMask reports whether u is a URL as a response shows it with a secret
// hidden: one that redact.Masked reports; the bare mask, which Redacted
// shows for a URL that does not parse; or a value that holds a URL-shaped
// token redact.Masked reports, after other text or white space of any
// kind (redact.HoldsMask), as Redacted and config.Mask show a value that
// holds more than one URL. Whatever either view shows with something
// hidden is a mask here, so it is resolved or refused and never stored.
func isMask(u string) bool {
	return u == redact.Mask || redact.Masked(u) || redact.HoldsMask(u)
}

// KeepSecrets resolves one list of URLs by R-T4: sent is a stream's input
// URLs or its push URLs as written, stored the same list of the stored
// stream (nil when there is none). out is sent with every element that is
// a mask (isMask: one redact.Masked reports, one that holds such a token,
// or the bare mask) replaced by the stored URL that Redacted shows as it;
// bad holds the indexes of the elements that could not be replaced,
// ascending, and out[i] is sent[i] for them. For each redacted form among
// sent's masks:
//   - one distinct stored value of the form: every mask of the form takes
//     it;
//   - n > 1 distinct stored values and exactly n masks of the form: the
//     i-th mask takes the i-th distinct stored value, both in order of
//     occurrence;
//   - otherwise every mask of the form is bad. The bare mask is always
//     bad.
//
// An element that is not masked is taken as sent, also when its shown
// form is a sent mask's (R-T4).
func KeepSecrets(sent, stored []string) (out []string, bad []int) {
	out = slices.Clone(sent)
	// masks holds, for each redacted form, the indexes of sent's masks of
	// it, ascending.
	masks := make(map[string][]int)
	for i, u := range sent {
		if isMask(u) {
			masks[u] = append(masks[u], i)
		}
	}
	for form, at := range masks {
		var values []string // the distinct stored values of the form, in order
		if form != redact.Mask {
			for _, v := range stored {
				if redactedURL(v) == form && !slices.Contains(values, v) {
					values = append(values, v)
				}
			}
		}
		switch {
		case len(values) == 1:
			for _, i := range at {
				out[i] = values[0]
			}
		case len(values) > 1 && len(values) == len(at):
			for n, i := range at {
				out[i] = values[n]
			}
		default:
			bad = append(bad, at...)
		}
	}
	slices.Sort(bad)
	return out, bad
}

// KeepPassphrase resolves an srt_passphrase by R-T4: sent is returned as
// it is unless it is the mask; the mask is replaced by stored, and ok is
// false when stored is empty. Unmask and config.Unmask both use it.
func KeepPassphrase(sent, stored string) (out string, ok bool) {
	if sent != redact.Mask {
		return sent, true
	}
	if stored == "" {
		return sent, false
	}
	return stored, true
}

// HeaderRef names one header of one input of a list.
type HeaderRef struct {
	Input int
	Name  string
}

// KeepHeaders resolves the masked header values of an inputs list by R-D10.
// sent are the inputs as written, their URLs already resolved by
// KeepSecrets; stored are the stored stream's (nil when none). out is a
// deep copy of sent with every value equal to the mask replaced by the
// stored value it stands for; bad names the masks that stand for none, by
// input, then by name; out keeps the mask for them.
//
// The mask of sent input i under name N stands only for a header of a
// stored input with the same URL, compared as text: the candidates are the
// stored inputs with that URL that hold N, its ASCII case ignored. Stored
// input i gives the value when it is a candidate; otherwise the candidates'
// one distinct value does; otherwise the mask stands for nothing. A mask
// never survives a change of URL: an editor, who is never shown a header,
// could otherwise point the input at a host of their own and be sent the
// stored secret.
func KeepHeaders(sent, stored []Input) (out []Input, bad []HeaderRef) {
	out = cloneInputs(sent)
	for i, in := range out {
		for _, name := range slices.Sorted(maps.Keys(in.Headers)) {
			if in.Headers[name] != redact.Mask {
				continue
			}
			v, ok := storedHeader(i, in.URL, name, stored)
			if !ok {
				bad = append(bad, HeaderRef{Input: i, Name: name})
				continue
			}
			in.Headers[name] = v
		}
	}
	return out, bad
}

// storedHeader is the value the mask of sent input i, of URL u, under name
// stands for among stored, by KeepHeaders' rule; ok is false when it stands
// for none.
func storedHeader(i int, u, name string, stored []Input) (v string, ok bool) {
	var values []string // the candidates' distinct values, in order
	for j, in := range stored {
		if in.URL != u {
			continue
		}
		c, ok := lookupHeader(in.Headers, name)
		if !ok {
			continue
		}
		if j == i {
			return c, true
		}
		if !slices.Contains(values, c) {
			values = append(values, c)
		}
	}
	if len(values) != 1 {
		return "", false
	}
	return values[0], true
}

// lookupHeader returns the value of the header of h whose name is name, its
// ASCII case ignored. Names are tried in byte order, so the result is the
// same every time even in a map that Validate would refuse.
func lookupHeader(h map[string]string, name string) (string, bool) {
	if v, ok := h[name]; ok {
		return v, true
	}
	want := asciiLower(name)
	for _, n := range slices.Sorted(maps.Keys(h)) {
		if asciiLower(n) == want {
			return h[n], true
		}
	}
	return "", false
}

// MaskRefusal is the text of one refused mask of a stream, for the field
// named field ("inputs[0].url"): field + ": holds the redaction mask and
// the stored stream has no one secret it stands for; send the real value".
// Unmask and config.Unmask both take their texts from it.
func MaskRefusal(field string) string { return MaskRefusalOf("stream", field) }

// MaskRefusalOf is MaskRefusal for an entry of kind ("stream" or
// "template"): "… and the stored template has no one secret it stands
// for; …" for a template's field, which config.Unmask refuses in the same
// words.
func MaskRefusalOf(kind, field string) string {
	return field + ": holds the redaction mask and the stored " + kind + " has no one secret it stands for; send the real value"
}

// UnmaskError lists the fields a mask could not be replaced in, each as
// "inputs[0].url: holds the redaction mask and the stored stream has no
// one secret it stands for; send the real value".
type UnmaskError []string

// Error returns the texts joined with "; ".
func (e UnmaskError) Error() string {
	return strings.Join(e, "; ")
}

// Unmask returns s with its input URLs and its push URLs resolved by
// KeepSecrets, its input headers then resolved by KeepHeaders against the
// resolved URLs (R-D10), and an SRTPassphrase equal to the mask replaced by
// stored's (R-T4); a title, a description and tags are resolved by
// KeepTexts; stored is nil when no stream of s's name is stored.
// Fields that hold no mask are taken as sent. The error is an UnmaskError
// naming every field that could not be replaced; s is returned unchanged
// with it. An input with more than MaxHeaders headers and a mask that
// stands for nothing is named once, by Validate's text for it, so the error
// does not grow with the headers sent.
func (s Stream) Unmask(stored *Stream) (Stream, error) {
	var old Stream
	if stored != nil {
		old = *stored
	}
	var refused UnmaskError

	texts, lost := s.keepMetadata(old)
	for _, field := range lost {
		refused = append(refused, MaskRefusal(field))
	}
	urls, bad := KeepSecrets(inputURLs(s.Inputs), inputURLs(old.Inputs))
	for _, i := range bad {
		refused = append(refused, MaskRefusal("inputs["+strconv.Itoa(i)+"].url"))
	}
	resolved := slices.Clone(s.Inputs) // shallow: KeepHeaders copies deeply
	for i := range resolved {
		resolved[i].URL = urls[i]
	}
	inputs, badHeaders := KeepHeaders(resolved, old.Inputs)
	for n, h := range badHeaders {
		// Unmask runs before Validate: an input over the cap is refused
		// once, as Validate would, not once per name.
		if c := len(s.Inputs[h.Input].Headers); c > MaxHeaders {
			if n == 0 || badHeaders[n-1].Input != h.Input {
				refused = append(refused, tooManyHeaders(h.Input, c).Error())
			}
			continue
		}
		refused = append(refused, MaskRefusal(HeaderField(h.Input, h.Name)))
	}
	sent, kept := s.Out(), old.Out()
	pushes, bad := KeepSecrets(pushURLs(sent.Push), pushURLs(kept.Push))
	for _, i := range bad {
		refused = append(refused, MaskRefusal("outputs.push["+strconv.Itoa(i)+"].url"))
	}
	passphrase, ok := KeepPassphrase(sent.SRTPassphrase, kept.SRTPassphrase)
	if !ok {
		refused = append(refused, MaskRefusal("outputs.srt_passphrase"))
	}
	if len(refused) > 0 {
		return s, refused
	}

	out := texts.clone()
	out.Inputs = inputs
	if out.Outputs != nil {
		for i := range out.Outputs.Push {
			out.Outputs.Push[i].URL = pushes[i]
		}
		out.Outputs.SRTPassphrase = passphrase
	}
	return out, nil
}

func inputURLs(in []Input) []string {
	urls := make([]string, len(in))
	for i, v := range in {
		urls[i] = v.URL
	}
	return urls
}

func pushURLs(p []Push) []string {
	urls := make([]string, len(p))
	for i, v := range p {
		urls[i] = v.URL
	}
	return urls
}
