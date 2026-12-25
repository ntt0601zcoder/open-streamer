package config

import (
	"bytes"
	"errors"
	"fmt"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// ErrNoStream is DeleteStream's error for a name no entry has.
var ErrNoStream = errors.New("config: no such stream")

// ErrNoPolicy is DeletePolicy's error for a code no entry has.
var ErrNoPolicy = errors.New("config: no such policy")

// SetStream returns text with the stream of sp's name replaced, or sp
// appended to streams (the key is added when it is missing). It edits the
// YAML node tree, so the comments above keys and entries and the order of
// everything else stay; see the package documentation for what the round
// trip loses. The entry is found by its name scalar alone, so an entry the
// lenient start skipped can be repaired; when several entries have the
// name, the first is replaced and the others removed. A text that holds
// any anchor, alias or merge key is refused with Errors, one per place,
// and is not edited: the edit could leave an alias with nothing to point
// at. SetStream does not validate sp or the result; Parse does. sp is
// written as the raw record: its template key and the units it writes,
// off values included (dvr: {}, layout: [video, audio]), and nothing of
// its template (R-TP4).
func SetStream(text []byte, sp spec.Stream) ([]byte, error) {
	root, err := editable(text)
	if err != nil {
		return nil, err
	}
	m := topMapping(root)
	if m == nil {
		return nil, errors.New("config: set stream: the document is not a mapping")
	}
	seq, err := findSection(m, "streams", true)
	if err != nil {
		return nil, fmt.Errorf("config: set stream: %w", err)
	}
	if err := setEntry(seq, "name", sp.Name, sp); err != nil {
		return nil, fmt.Errorf("config: set stream: %w", err)
	}
	return encode(root, "set stream")
}

// setEntry replaces the first entry of seq whose key is value by v,
// encoded, keeping the entry's comments, removes the other entries of that
// value, or appends v when none has it.
func setEntry(seq *yaml.Node, key, value string, v any) error {
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		return err //nolint:wrapcheck // the callers wrap it
	}
	kept := make([]*yaml.Node, 0, len(seq.Content)+1)
	replaced := false
	for _, e := range seq.Content {
		if k, ok := entryKey(e, key); ok && k == value {
			if replaced {
				continue
			}
			n.HeadComment, n.FootComment = e.HeadComment, e.FootComment
			*e = n
			replaced = true
		}
		kept = append(kept, e)
	}
	if !replaced {
		kept = append(kept, &n)
	}
	seq.Content = kept
	seq.Style &^= yaml.FlowStyle
	return nil
}

// SetPolicy returns text with the policy of p's code replaced, or p
// appended to policies (the key is added when it is missing), as SetStream
// does for a stream: the entry is found by its code scalar alone, the
// first of several is replaced and the others removed, comments are kept,
// and a text that holds an anchor, an alias or a merge key is refused with
// Errors. It does not validate p or the result; Parse does.
func SetPolicy(text []byte, p spec.Policy) ([]byte, error) {
	root, err := editable(text)
	if err != nil {
		return nil, err
	}
	m := topMapping(root)
	if m == nil {
		return nil, errors.New("config: set policy: the document is not a mapping")
	}
	seq, err := findSection(m, "policies", true)
	if err != nil {
		return nil, fmt.Errorf("config: set policy: %w", err)
	}
	if err := setEntry(seq, "code", p.Code, p); err != nil {
		return nil, fmt.Errorf("config: set policy: %w", err)
	}
	return encode(root, "set policy")
}

// DeletePolicy returns text without the entries of the policy code, and
// their comments; ErrNoPolicy when there is none. It edits the node tree
// as SetPolicy does. Removing the last policy leaves "policies: []". It
// does not look at what names the policy; the caller does.
func DeletePolicy(text []byte, code string) ([]byte, error) {
	root, err := editable(text)
	if err != nil {
		return nil, err
	}
	m := topMapping(root)
	if m == nil {
		return nil, ErrNoPolicy
	}
	seq, err := findSection(m, "policies", false)
	if err != nil {
		return nil, fmt.Errorf("config: delete policy: %w", err)
	}
	if seq == nil || !deleteEntries(seq, "code", code) {
		return nil, ErrNoPolicy
	}
	return encode(root, "delete policy")
}

// deleteEntries removes the entries of seq whose key is value, and reports
// whether there was one. A list left empty is written [].
func deleteEntries(seq *yaml.Node, key, value string) bool {
	kept := make([]*yaml.Node, 0, len(seq.Content))
	for _, e := range seq.Content {
		if k, ok := entryKey(e, key); !ok || k != value {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(seq.Content) {
		return false
	}
	seq.Content = kept
	if len(kept) == 0 {
		seq.Style = yaml.FlowStyle
	}
	return true
}

// DeleteStream returns text without the entries of the stream name, and
// their comments; ErrNoStream when there is none. It edits the node tree
// as SetStream does, with the same refusal of anchors, aliases and merge
// keys. Removing the last stream leaves "streams: []".
func DeleteStream(text []byte, name string) ([]byte, error) {
	root, err := editable(text)
	if err != nil {
		return nil, err
	}
	m := topMapping(root)
	if m == nil {
		return nil, ErrNoStream
	}
	seq, err := findSection(m, "streams", false)
	if err != nil {
		return nil, fmt.Errorf("config: delete stream: %w", err)
	}
	if seq == nil || !deleteEntries(seq, "name", name) {
		return nil, ErrNoStream
	}
	return encode(root, "delete stream")
}

// editable decodes text for an edit, refusing a *SyntaxError and any
// anchor, alias or merge key.
func editable(text []byte) (*yaml.Node, error) {
	if len(text) > MaxBytes {
		return nil, &SyntaxError{Err: fmt.Errorf("the text is larger than %d bytes", MaxBytes)}
	}
	root, err := decodeNode(text)
	if err != nil {
		return nil, &SyntaxError{Err: err}
	}
	if vs := walk(root, false); len(vs) > 0 {
		errs := make(Errors, len(vs))
		for i, v := range vs {
			errs[i] = errors.New(v.String())
		}
		return nil, Errors(cappedErrors(errs))
	}
	return root, nil
}

// findSection returns the top-level sequence of the mapping m under key
// (streams, policies). With create, a missing key is added and a null
// value made a sequence; without, either is nil. Any other value is an
// error.
func findSection(m *yaml.Node, key string, create bool) (*yaml.Node, error) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Value != key {
			continue
		}
		switch {
		case v.Kind == yaml.SequenceNode:
			return v, nil
		case v.Kind == yaml.ScalarNode && v.ShortTag() == "!!null":
			if !create {
				return nil, nil
			}
			*v = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", HeadComment: v.HeadComment, LineComment: v.LineComment, FootComment: v.FootComment}
			return v, nil
		default:
			return nil, errors.New(key + " is not a list")
		}
	}
	if !create {
		return nil, nil
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, seq)
	return seq, nil
}

// encode writes the node tree back to text, indented by 2.
func encode(root *yaml.Node, op string) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(root); err != nil {
		return nil, fmt.Errorf("config: %s: %w", op, err)
	}
	if err := e.Close(); err != nil {
		return nil, fmt.Errorf("config: %s: %w", op, err)
	}
	return b.Bytes(), nil
}
