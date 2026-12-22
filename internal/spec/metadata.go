package spec

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ntt0601zcoder/open-streamer/internal/redact"
)

// Limits on a stream's title, description and tags. The lengths are in
// characters (Unicode code points), of any script.
const (
	MaxTitleChars       = 128
	MaxDescriptionChars = 1024
	MaxTags             = 16
	MaxTagChars         = 32
)

// SameMetadata reports whether s and o have the same title, description
// and tags, in the same order: the fields for people, which Diff does not
// compare because nothing that runs reads them. Nil and empty tags are
// equal.
func (s Stream) SameMetadata(o Stream) bool {
	return s.Title == o.Title && s.Description == o.Description && slices.Equal(s.Tags, o.Tags)
}

// Labels returns the title and the tags as a response shows them (Redacted);
// the tags are a copy.
func (s Stream) Labels() (title string, tags []string) {
	return redact.Text(s.Title), shownTexts(s.Tags)
}

// shownTexts is a copy of the texts, each as a response shows it: one that
// holds a URL has the URL's secrets hidden, and one the server cannot read
// hidden whole, as config.Mask hides them (redact.Text).
func shownTexts(texts []string) []string {
	out := slices.Clone(texts)
	for i, v := range out {
		out[i] = redact.Text(v)
	}
	return out
}

// KeepTexts resolves texts for people that a response showed with a URL's
// secret hidden: sent is a stream's title, its description or its tags as
// written, stored the same of the stored stream. out is sent with every
// text that a stored one with something to hide is shown as replaced by
// that stored one, each used once; bad holds the indexes of the texts that
// hold a mask no such stored text is shown as, whose secret would be lost:
// the mask's five letters anywhere, since a URL that cannot be read leaves
// no more than those.
// Unlike in a URL, a mask is only text where the stored texts hide nothing:
// it is taken as sent. So is everything when either list is longer than
// MaxTags, which Validate refuses.
func KeepTexts(sent, stored []string) (out []string, bad []int) {
	out = slices.Clone(sent)
	if len(sent) > MaxTags || len(stored) > MaxTags {
		return out, nil
	}
	shown := shownTexts(stored)
	if slices.Equal(shown, stored) {
		return out, nil
	}
	taken := make([]bool, len(stored))
	for i, v := range sent {
		if !strings.Contains(v, redact.Mask) || slices.Contains(stored, v) {
			continue
		}
		found := false
		for j := range stored {
			if !taken[j] && shown[j] == v {
				out[i], taken[j], found = stored[j], true, true
				break
			}
		}
		if !found {
			bad = append(bad, i)
		}
	}
	return out, bad
}

// keepMetadata is s with its title, description and tags resolved against
// old's by KeepTexts, and the fields that could not be.
func (s Stream) keepMetadata(old Stream) (out Stream, refused []string) {
	one := func(field, sent, stored string) string {
		v, bad := KeepTexts([]string{sent}, []string{stored})
		if len(bad) > 0 {
			refused = append(refused, field)
		}
		return v[0]
	}
	s.Title = one("title", s.Title, old.Title)
	s.Description = one("description", s.Description, old.Description)
	tags, bad := KeepTexts(s.Tags, old.Tags)
	for _, i := range bad {
		refused = append(refused, TagField(i))
	}
	s.Tags = tags
	return s, refused
}

// TagField is the path of tag i, as errors name it.
func TagField(i int) string { return "tags[" + strconv.Itoa(i) + "]" }

// checkMetadata checks the title, the description and the tags. Its error
// names the field and quotes nothing: the texts are free, so one may hold
// what no log may.
func (s Stream) checkMetadata() error {
	if err := checkText(s.Title, 0, MaxTitleChars); err != nil {
		return fmt.Errorf("title: %w", err)
	}
	breaks := strings.NewReplacer("\n", " ", "\r", " ")
	switch err := checkText(breaks.Replace(s.Description), 0, MaxDescriptionChars); {
	case errors.Is(err, errControl):
		return errors.New("description: holds a control character that is no line break")
	case err != nil:
		return fmt.Errorf("description: %w", err)
	}
	if n := len(s.Tags); n > MaxTags {
		return fmt.Errorf("tags: %d tags, want at most %d", n, MaxTags)
	}
	for i, tag := range s.Tags {
		if err := checkText(tag, 1, MaxTagChars); err != nil {
			return fmt.Errorf("%s: %w", TagField(i), err)
		}
		if strings.Contains(tag, ",") {
			return errors.New(TagField(i) + ": holds a comma")
		}
		if j := slices.Index(s.Tags[:i], tag); j >= 0 {
			return fmt.Errorf("%s: repeats %s", TagField(i), TagField(j))
		}
	}
	return nil
}

// errControl is checkText's error for a control character.
var errControl = errors.New("holds a control character")

// checkText checks a text for people: UTF-8, from least to most characters,
// none of them a control character.
func checkText(s string, least, most int) error {
	n := utf8.RuneCountInString(s)
	switch {
	case !utf8.ValidString(s):
		return errors.New("is not UTF-8")
	case n > most && least == 0:
		return fmt.Errorf("%d characters, want at most %d", n, most)
	case n < least || n > most:
		return fmt.Errorf("%d characters, want %d to %d", n, least, most)
	case strings.ContainsFunc(s, unicode.IsControl):
		return errControl
	}
	return nil
}
