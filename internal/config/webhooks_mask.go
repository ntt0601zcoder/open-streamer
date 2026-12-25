package config

import (
	"errors"
	"net/url"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// secretKey is a webhook target's HMAC secret, write-only (R-W8): one of
// secretKeys.
const secretKey = "secret"

// webhookRefusal is the text of one mask of a webhook target that cannot
// be replaced, for the field named field
// ("webhooks.targets[0] (ops).secret").
func webhookRefusal(field string) string {
	return field + ": holds the redaction mask and the stored target has no one secret it stands for; send the real value"
}

// targetsNode returns the webhooks.targets sequence of the document root,
// or nil when root is nil or holds none.
func targetsNode(root *yaml.Node) *yaml.Node {
	if root == nil {
		return nil
	}
	t := child(child(topMapping(root), "webhooks"), "targets")
	if t == nil || t.Kind != yaml.SequenceNode {
		return nil
	}
	return t
}

// scalarChild is child(m, key) when that is a scalar not written in
// base64, or nil.
func scalarChild(m *yaml.Node, key string) *yaml.Node {
	if c := child(m, key); c != nil && c.Kind == yaml.ScalarNode && c.ShortTag() != binaryTag {
		return c
	}
	return nil
}

// resolveWebhooks is R-W8's rule over webhooks.targets: each target entry
// of sent that holds a mask is resolved against the entries of the same
// name in stored (entryName), one target at a time (resolveTarget). The
// refusals are in the order of the entries.
func resolveWebhooks(sent, stored *yaml.Node) (changes []change, refused []error) {
	seq := targetsNode(sent)
	if seq == nil {
		return nil, nil
	}
	// The stored entries' places by name, read once: a text may hold any
	// number of entries, of one name too.
	kept := make(map[string][]storedTarget)
	if old := targetsNode(stored); old != nil {
		for _, e := range old.Content {
			if name, ok := entryName(e); ok {
				kept[name] = append(kept[name], readStored(e))
			}
		}
	}
	for i, e := range seq.Content {
		var olds []storedTarget
		if name, ok := entryName(e); ok {
			olds = kept[name]
		}
		if len(olds) > maxList {
			// No valid config has so many targets of one name: nothing
			// stands for a mask, and the work stays linear in the text.
			olds = nil
		}
		c, r := resolveTarget(i, e, olds)
		changes, refused = append(changes, c...), append(refused, r...)
	}
	return changes, refused
}

// resolveTarget resolves the masks of target entry i, e, against olds, the
// stored entries of its name:
//   - its url by spec.KeepSecrets against the stored URLs;
//   - its secret by spec.KeepPassphrase against the one distinct non-empty
//     secret of the stored entries whose URL has the resolved URL's origin
//     (sameOrigin), else against none;
//   - its header values that are the bare mask by spec.KeepHeaders, so
//     that one resolves only when the resolved URL is a stored one's text.
//
// The refusals come in that order: url, secret, then each header in the
// order written. A mask anywhere else, in a key, in name, file, events,
// streams or except_streams, as a header's name, a masked token in a header's value, or a
// headers value that is no mapping, refuses the entry whole: nothing else
// of it is resolved.
func resolveTarget(i int, e *yaml.Node, olds []storedTarget) (changes []change, refused []error) {
	ref := targetRef(i, e)
	refuse := func(field string) {
		refused = append(refused, errors.New(webhookRefusal(field)))
	}
	set := func(n *yaml.Node, v string) {
		if v != n.Value {
			changes = append(changes, change{n, n.Value})
			setText(n, v)
		}
	}
	if e.Kind != yaml.MappingNode {
		if strayMask(e, nil, nil) {
			refuse(ref)
		}
		return nil, refused
	}
	u, secret, headers := scalarChild(e, "url"), scalarChild(e, secretKey), child(e, headersKey)
	if strayTarget(e, u, secret, headers) {
		refuse(ref)
		return nil, refused
	}

	resolved := ""
	if u != nil {
		var urls []string
		for _, o := range olds {
			if o.url != nil {
				urls = append(urls, o.url.Value)
			}
		}
		out, bad := spec.KeepSecrets([]string{u.Value}, urls)
		if len(bad) > 0 {
			refuse(ref + ".url")
		} else {
			set(u, out[0])
		}
		resolved = out[0]
	}

	if secret != nil {
		one := ""
		if u != nil {
			var values []string // the distinct secrets of the same origin, none empty
			for _, o := range olds {
				if o.url == nil || o.secret == nil || !sameOrigin(o.url.Value, resolved) {
					continue
				}
				if v := scalarText(o.secret); v != "" && !slices.Contains(values, v) {
					values = append(values, v)
				}
			}
			if len(values) == 1 {
				one = values[0]
			}
		}
		out, ok := spec.KeepPassphrase(scalarText(secret), one)
		if !ok {
			refuse(ref + "." + secretKey)
		} else {
			set(secret, out)
		}
	}

	sent := targetHeaders(headers)
	masked := slices.ContainsFunc(sent, func(h headerValue) bool { return h.n.Value == redact.Mask })
	if !masked {
		return changes, refused
	}
	field := ref + "." + headersKey
	if u == nil {
		// No URL to be the same as a stored one's.
		for _, h := range sent {
			if h.n.Value == redact.Mask {
				refuse(spec.HeaderFieldIn(field, h.name))
			}
		}
		return changes, refused
	}
	in := spec.Input{URL: resolved, Headers: headerMap(sent)}
	stored := make([]spec.Input, 0, len(olds))
	for _, o := range olds {
		if o.url != nil && o.headers != nil {
			stored = append(stored, spec.Input{URL: o.url.Value, Headers: o.headers})
		}
	}
	// What KeepHeaders could not resolve it leaves as the mask.
	out, _ := spec.KeepHeaders([]spec.Input{in}, stored)
	for _, h := range sent {
		if h.n.Value != redact.Mask {
			continue
		}
		if v := out[0].Headers[h.name]; v != redact.Mask {
			set(h.n, v)
		} else {
			refuse(spec.HeaderFieldIn(field, h.name))
		}
	}
	return changes, refused
}

// storedTarget is what resolveTarget reads of a stored target entry: its
// url and secret scalars (scalarChild, nil when it has none) and its
// headers by name (nil when it has none).
type storedTarget struct {
	url, secret *yaml.Node
	headers     map[string]string
}

// readStored reads the stored target entry e.
func readStored(e *yaml.Node) storedTarget {
	return storedTarget{
		url:     scalarChild(e, "url"),
		secret:  scalarChild(e, secretKey),
		headers: headerMap(targetHeaders(child(e, headersKey))),
	}
}

// headerMap is the headers hs by name, their values as a string field
// takes them; nil when there are none.
func headerMap(hs []headerValue) map[string]string {
	if len(hs) == 0 {
		return nil
	}
	m := make(map[string]string, len(hs))
	for _, h := range hs {
		m[h.name] = scalarText(h.n)
	}
	return m
}

// targetHeaders returns the scalar values, not !!binary, of a target's
// headers mapping h whose names are such scalars too, in order; nil when h
// is nil or no mapping.
func targetHeaders(h *yaml.Node) []headerValue {
	if h == nil || h.Kind != yaml.MappingNode {
		return nil
	}
	var out []headerValue
	for j := 0; j+1 < len(h.Content); j += 2 {
		k, v := h.Content[j], h.Content[j+1]
		if k.Kind == yaml.ScalarNode && k.ShortTag() != binaryTag && v.Kind == yaml.ScalarNode && v.ShortTag() != binaryTag {
			out = append(out, headerValue{name: k.Value, n: v})
		}
	}
	return out
}

// strayTarget reports whether the target entry e, a mapping, holds a mask
// that resolveTarget does not resolve: any key, any value but its url and
// secret scalars (u, secret), and in its headers value what strayMask
// reports there (a header's name, a masked token in a value, a headers
// value that is no mapping), the bare mask as a value excepted.
func strayTarget(e, u, secret, headers *yaml.Node) bool {
	for i, c := range e.Content {
		if i%2 == 1 && (c == u || c == secret) {
			continue
		}
		if strayMask(c, nil, headers) {
			return true
		}
	}
	return false
}

// sameOrigin reports whether two URLs have the same origin: the same
// scheme, the same host, ASCII case ignored, and the same port, a missing
// one taken as the scheme's (80 for http, 443 for https). User info, path,
// query and fragment are not compared. A URL that does not parse or has
// no host has no origin, the same as none.
func sameOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	ha, hb := ua.Hostname(), ub.Hostname()
	return ha != "" && hb != "" && ua.Scheme == ub.Scheme && asciiEqualFold(ha, hb) && originPort(ua) == originPort(ub)
}

// originPort is u's port, or the default port of its scheme when it has
// none.
func originPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// asciiEqualFold reports whether a and b are equal with ASCII letters
// folded, byte by byte; no other byte is folded.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	lower := func(c byte) byte {
		if c >= 'A' && c <= 'Z' {
			return c + 'a' - 'A'
		}
		return c
	}
	for i := range len(a) {
		if lower(a[i]) != lower(b[i]) {
			return false
		}
	}
	return true
}
