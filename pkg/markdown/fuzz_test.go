package markdown_test

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"strings"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/markdown"
)

// The test's own reading of the output contract, independent of the
// renderer's code.
var (
	scanTags = map[string]bool{
		"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "a": true, "em": true, "strong": true,
		"code": true, "pre": true, "ul": true, "ol": true, "li": true, "blockquote": true, "table": true,
		"thead": true, "tbody": true, "tr": true, "th": true, "td": true, "hr": true, "img": true,
	}
	scanVoid  = map[string]bool{"hr": true, "img": true}
	scanAttrs = map[string]bool{"id": true, "class": true, "href": true, "src": true, "alt": true, "start": true}
	scanEnts  = []string{"&amp;", "&lt;", "&gt;", "&#34;", "&#39;"}
)

// scanHTML checks out: every tag and attribute in the allowlist, tags
// balanced, attribute values double-quoted with no raw quote, < or > inside,
// every & an escape the renderer writes, no raw quote or > in text, and
// every href and src a safe destination.
func scanHTML(out []byte) error {
	s := string(out)
	var stack []string
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			end, name, closing, err := scanTag(s, i)
			if err != nil {
				return err
			}
			switch {
			case closing:
				if len(stack) == 0 || stack[len(stack)-1] != name {
					return fmt.Errorf("offset %d: </%s> does not close the open tag (%v)", i, name, stack)
				}
				stack = stack[:len(stack)-1]
			case !scanVoid[name]:
				stack = append(stack, name)
			}
			i = end
		case '>', '"', '\'':
			return fmt.Errorf("offset %d: raw %q in text", i, s[i])
		case '&':
			if err := scanEntity(s, i); err != nil {
				return err
			}
			i++
		default:
			i++
		}
	}
	if len(stack) > 0 {
		return fmt.Errorf("unclosed tags %v", stack)
	}
	return nil
}

func scanEntity(s string, i int) error {
	for _, e := range scanEnts {
		if strings.HasPrefix(s[i:], e) {
			return nil
		}
	}
	return fmt.Errorf("offset %d: bare &", i)
}

func scanName(s string, i int) (string, int) {
	j := i
	for j < len(s) && ((s[j] >= 'a' && s[j] <= 'z') || (s[j] >= '0' && s[j] <= '9')) {
		j++
	}
	return s[i:j], j
}

// scanTag reads the tag at s[i] == '<' and returns the offset after it.
func scanTag(s string, i int) (int, string, bool, error) {
	j := i + 1
	closing := j < len(s) && s[j] == '/'
	if closing {
		j++
	}
	name, j := scanName(s, j)
	if !scanTags[name] {
		return 0, "", false, fmt.Errorf("offset %d: tag %q not allowed", i, name)
	}
	if closing {
		if j >= len(s) || s[j] != '>' {
			return 0, "", false, fmt.Errorf("offset %d: malformed </%s", i, name)
		}
		return j + 1, name, true, nil
	}
	for {
		if j >= len(s) {
			return 0, "", false, fmt.Errorf("offset %d: <%s not closed", i, name)
		}
		if s[j] == '>' {
			return j + 1, name, false, nil
		}
		if s[j] != ' ' {
			return 0, "", false, fmt.Errorf("offset %d: <%s: %q where an attribute should start", i, name, s[j])
		}
		attr, k := scanName(s, j+1)
		if !scanAttrs[attr] {
			return 0, "", false, fmt.Errorf("offset %d: attribute %q not allowed", i, attr)
		}
		if !strings.HasPrefix(s[k:], `="`) {
			return 0, "", false, fmt.Errorf("offset %d: attribute %s not double-quoted", i, attr)
		}
		k += 2
		end := strings.IndexByte(s[k:], '"')
		if end < 0 {
			return 0, "", false, fmt.Errorf("offset %d: attribute %s not closed", i, attr)
		}
		val := s[k : k+end]
		if err := scanValue(val, k); err != nil {
			return 0, "", false, err
		}
		if attr == "href" || attr == "src" {
			if err := scanDest(html.UnescapeString(val)); err != nil {
				return 0, "", false, fmt.Errorf("offset %d: %s: %w", i, attr, err)
			}
		}
		j = k + end + 1
		if j < len(s) && s[j] != ' ' && s[j] != '>' {
			return 0, "", false, fmt.Errorf("offset %d: a quote ended attribute %s early", i, attr)
		}
	}
}

func scanValue(v string, at int) error {
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '<', '>', '\'':
			return fmt.Errorf("offset %d: raw %q in an attribute value", at+i, v[i])
		case '&':
			if err := scanEntity(v, i); err != nil {
				return err
			}
		}
	}
	return nil
}

// scanDest is the safe-destination rule, restated.
func scanDest(d string) error {
	for _, r := range d {
		if r <= ' ' || r == 0x7f {
			return errors.New("whitespace or control character in a destination")
		}
	}
	if strings.HasPrefix(d, "//") || strings.Contains(d, `\`) {
		return fmt.Errorf("%q is not relative", d)
	}
	cut := strings.IndexAny(d, "/?#")
	if cut < 0 {
		cut = len(d)
	}
	if colon := strings.IndexByte(d[:cut], ':'); colon >= 0 {
		switch strings.ToLower(d[:colon]) {
		case "http", "https", "mailto":
		default:
			return fmt.Errorf("%q has an unsafe scheme", d)
		}
	}
	return nil
}

func TestScanHTMLRejects(t *testing.T) {
	for _, bad := range []string{
		"<script>", "<p onclick=\"x\">", "<p>", "</p>", "<a href=\"javascript:x\"></a>", "<p>a\"b</p>",
		"<p id=\"a\"b\"></p>", "<p>&x</p>", "<p id='a'></p>", "<a href=\"//x\"></a>", "<em></strong>",
		"<p id=\"<\"></p>", "<p x></p>", "<p", "</p", "<p id=\"a></p>", "<p id=\"&q\"></p>", "<p>></p>",
		"<a href=\"a b\"></a>", "<a href=\"\\x\"></a>",
	} {
		if scanHTML([]byte(bad)) == nil {
			t.Errorf("scanHTML(%q) passed", bad)
		}
	}
	if err := scanHTML([]byte(`<p id="a">x &amp; <img src="a.png" alt="&#34;"><a href="https://example.net">y</a></p><hr>`)); err != nil {
		t.Errorf("scanHTML refused good output: %v", err)
	}
}

func FuzzRender(f *testing.F) {
	for _, seed := range []string{
		"# T {#x}\n\ntext *em* **strong** `code` [l](u) ![i](s) <https://example.net>",
		"- a\n  - b\n\n1. c\n\n> **Note:** d\n\n| a | b |\n|:-|-:|\n| `x\\|y` | z |",
		"```go\ncode <b>\n```\n~~~\nx\n",
		"<script>alert(1)</script> <img onerror=x> &lt; [a](javascript:x) [a](<java\tscript:x>)",
		"## {#a\"b}\n```x\"onload=y\n[a](u\"x) ![a\"b](c)",
		"***a**b*c_d__e__ [a [b](c) d](e) ![a ![b](c)](d)",
		strings.Repeat("> ", 40) + "x\n" + strings.Repeat("- ", 40) + "y",
		strings.Repeat("[", 40) + strings.Repeat("](u)", 40),
		"[a](" + strings.Repeat("(", 40) + strings.Repeat(")", 40) + ")",
		"\x00\r\n\t- \t x\n\t\t```\n\ty\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		d1, err1 := markdown.Render(src, markdown.Options{})
		d2, err2 := markdown.Render(src, markdown.Options{})
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("errors differ: %v, %v", err1, err2)
		}
		if err1 != nil {
			return
		}
		if !bytes.Equal(d1.HTML, d2.HTML) || d1.Text != d2.Text {
			t.Fatalf("not deterministic")
		}
		if err := scanHTML(d1.HTML); err != nil {
			t.Fatalf("%v\nsource %q\nhtml %q", err, src, d1.HTML)
		}
		// An identity callback sees every recorded destination and changes nothing.
		var seen []markdown.Link
		d3, err := markdown.Render(src, markdown.Options{Link: func(dest string, line int) (string, error) {
			seen = append(seen, markdown.Link{Dest: dest, Line: line})
			return dest, nil
		}})
		if err != nil || !bytes.Equal(d3.HTML, d1.HTML) || len(seen) != len(d1.Links) {
			t.Fatalf("identity callback changed the output: %v", err)
		}
		for i, l := range seen {
			if l != d1.Links[i] || scanDest(l.Dest) != nil {
				t.Fatalf("callback saw %+v, Links has %+v", l, d1.Links[i])
			}
		}
	})
}
