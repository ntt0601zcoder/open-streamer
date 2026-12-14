package docsite

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// maxIndexText is the most characters of a page's text the search index keeps (R-DC10).
const maxIndexText = 20000

// searchEntry is one page of search-index.json. The script in assets/site.js reads these names.
type searchEntry struct {
	Title    string   `json:"title"`
	URL      string   `json:"url"`     // relative to the site's root; "" is the home page
	Section  string   `json:"section"` // the section's title; "" for the home page
	Headings []string `json:"headings"`
	Text     string   `json:"text"` // the body as plain text, cut at maxIndexText characters
}

// searchIndex writes search-index.json: one entry per page, in the navigation's order.
func (r *renderer) searchIndex() ([]byte, error) {
	titles := map[string]string{}
	for _, sec := range r.sections {
		titles[sec.index.section] = sec.index.front.title
	}
	entries := make([]searchEntry, 0, len(r.flat))
	for _, p := range r.flat {
		e := searchEntry{
			Title:    p.front.title,
			URL:      p.url,
			Section:  titles[p.section],
			Headings: make([]string, 0, len(p.headings)),
			Text:     firstRunes(p.text, maxIndexText),
		}
		for _, h := range p.headings {
			e.Headings = append(e.Headings, h.Text)
		}
		entries = append(entries, e)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return nil, fmt.Errorf("docsite: search index: %w", err)
	}
	return append(data, '\n'), nil
}

// firstRunes is s cut after its first n characters, never inside one.
func firstRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for ; n > 0 && i < len(s); n-- {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}
