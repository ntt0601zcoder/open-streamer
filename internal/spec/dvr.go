package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"go.yaml.in/yaml/v3"
)

// The words dvr.renditions takes instead of a list of labels.
const (
	RecordAll   = "all"   // every rendition of the ladder, as without the key
	RecordFirst = "first" // the first of the list, which the outputs of one quality send
)

// wantRenditions is what dvr.renditions may be, in its errors.
const wantRenditions = "want all, first or a list of labels"

// DVRRenditions is dvr.renditions: one of the words RecordAll and
// RecordFirst, or a list of labels of the ladder. It is written as the one
// or the other, so a rendition labelled "first" is recorded by the list
// [first].
type DVRRenditions struct {
	Mode   string   // the word; "" when Labels is the list
	Labels []string // never nil when it is the list; nil beside a word
}

// value is what r is written as.
func (r DVRRenditions) value() any {
	if r.Labels != nil {
		return r.Labels
	}
	return r.Mode
}

// MarshalJSON encodes r as its word or its list.
func (r DVRRenditions) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(r.value())
	if err != nil {
		return nil, fmt.Errorf("spec: encode dvr.renditions: %w", err)
	}
	return b, nil
}

// MarshalYAML encodes r as MarshalJSON does.
func (r DVRRenditions) MarshalYAML() (any, error) { return r.value(), nil }

// UnmarshalJSON decodes a string or a list of strings. Which strings are
// good is Validate's to say. Its error quotes nothing.
func (r *DVRRenditions) UnmarshalJSON(b []byte) error {
	var labels []string
	if json.Unmarshal(b, &labels) == nil && labels != nil {
		*r = DVRRenditions{Labels: labels}
		return nil
	}
	var word string
	if json.Unmarshal(b, &word) == nil {
		*r = DVRRenditions{Mode: word}
		return nil
	}
	return errors.New("dvr.renditions: " + wantRenditions)
}

// UnmarshalYAML is UnmarshalJSON for a YAML node. As in every string of the
// config, a plain number is text here: [720, 480] are two labels.
func (r *DVRRenditions) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		var word string
		if n.Decode(&word) == nil {
			*r = DVRRenditions{Mode: word}
			return nil
		}
	case yaml.SequenceNode:
		labels := []string{}
		if n.Decode(&labels) == nil {
			*r = DVRRenditions{Labels: labels}
			return nil
		}
	case yaml.DocumentNode, yaml.MappingNode, yaml.AliasNode:
	}
	return &yaml.TypeError{Errors: []string{fmt.Sprintf("line %d: dvr.renditions: %s", n.Line, wantRenditions)}}
}

// clone returns a deep copy; nil stays nil.
func (r *DVRRenditions) clone() *DVRRenditions {
	if r == nil {
		return nil
	}
	return &DVRRenditions{Mode: r.Mode, Labels: slices.Clone(r.Labels)}
}

// validate checks r alone. Its error's text starts with the field after
// "dvr.".
func (r *DVRRenditions) validate() error {
	if r.Labels == nil {
		if r.Mode != RecordAll && r.Mode != RecordFirst {
			return fmt.Errorf("renditions: %s, %s", Quote(r.Mode), wantRenditions)
		}
		return nil
	}
	if n := len(r.Labels); n < 1 || n > MaxRenditions {
		return fmt.Errorf("renditions: %d labels, want 1 to %d", n, MaxRenditions)
	}
	for i, l := range r.Labels {
		if !ValidName(l) {
			return fmt.Errorf("renditions[%d]: %s is not a valid label", i, Quote(l))
		}
		if slices.Contains(r.Labels[:i], l) {
			return fmt.Errorf("renditions[%d]: %s is repeated", i, Quote(l))
		}
	}
	return nil
}

// checkLadder checks the labels of r, which may be nil, against the ladder
// of the resolved stream; without a ladder r does nothing, and neither does
// this. Its error's text starts as validate's.
func (r *DVRRenditions) checkLadder(ladder []Rendition) error {
	if r == nil || len(ladder) == 0 {
		return nil
	}
	for i, l := range r.Labels {
		if !slices.ContainsFunc(ladder, func(rung Rendition) bool { return rung.Label == l }) {
			return fmt.Errorf("renditions[%d]: %s is not a label of transcode.renditions", i, Quote(l))
		}
	}
	return nil
}

// RecordedRenditions returns the labels of the renditions the stream's DVR
// records, in the ladder's order; nil when that is every one, which it also
// is without a ladder. It is meant for a resolved stream that Validate
// accepts.
func (s Stream) RecordedRenditions() []string {
	ladder := s.Ladder()
	if s.DVR == nil || s.DVR.Renditions == nil || len(ladder) == 0 {
		return nil
	}
	r := s.DVR.Renditions
	var labels []string
	for i, rung := range ladder {
		if r.Mode == RecordAll || (r.Mode == RecordFirst && i == 0) || slices.Contains(r.Labels, rung.Label) {
			labels = append(labels, rung.Label)
		}
	}
	if len(labels) == len(ladder) {
		return nil
	}
	return labels
}
