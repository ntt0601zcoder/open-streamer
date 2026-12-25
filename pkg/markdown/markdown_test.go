package markdown_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/markdown"
)

// render renders src with no callback and checks the output's shape.
func render(t *testing.T, src string) *markdown.Doc {
	t.Helper()
	d, err := markdown.Render([]byte(src), markdown.Options{})
	if err != nil {
		t.Fatalf("Render(%q): %v", src, err)
	}
	if err := scanHTML(d.HTML); err != nil {
		t.Fatalf("Render(%q) = %q: %v", src, d.HTML, err)
	}
	return d
}

type row struct{ name, src, want string }

func runRows(t *testing.T, rows []row) {
	t.Helper()
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := string(render(t, r.src).HTML); got != r.want {
				t.Errorf("Render(%q)\n got %q\nwant %q", r.src, got, r.want)
			}
		})
	}
}

func TestHeadings(t *testing.T) {
	runRows(t, []row{
		{"h1", "# Before you begin", "<h1 id=\"before-you-begin\">Before you begin</h1>\n"},
		{"h4", "#### Four", "<h4 id=\"four\">Four</h4>\n"},
		{"explicit id", "## Title {#x}", "<h2 id=\"x\">Title</h2>\n"},
		{"invalid id is text", "## Title {#Bad}", "<h2 id=\"title-bad\">Title {#Bad}</h2>\n"},
		{"closing sequence", "## Closed ##", "<h2 id=\"closed\">Closed</h2>\n"},
		{"hash run kept", "## C#", "<h2 id=\"c\">C#</h2>\n"},
		{"only hashes", "## ##", "<h2 id=\"section\"></h2>\n"},
		{"no space is text", "#tag", "<p>#tag</p>\n"},
		{"empty slug", "## ¿?", "<h2 id=\"section\">¿?</h2>\n"},
		{"inline", "## *a* `b`", "<h2 id=\"a-b\"><em>a</em> <code>b</code></h2>\n"},
		{"in a quote", "> ## Q", "<blockquote>\n<h2 id=\"q\">Q</h2>\n</blockquote>\n"},
		{"interrupts a paragraph", "a\n# B", "<p>a</p>\n<h1 id=\"b\">B</h1>\n"},
	})

	d := render(t, "## A\n## A\n## a-2\n## A {#a}\n### `a.b_c`\n#### `rtmps+insecure://`")
	want := []markdown.Heading{
		{Level: 2, Text: "A", ID: "a", Line: 1},
		{Level: 2, Text: "A", ID: "a-2", Line: 2},
		{Level: 2, Text: "a-2", ID: "a-2-2", Line: 3},
		{Level: 2, Text: "A", ID: "a-3", Line: 4},
		{Level: 3, Text: "a.b_c", Code: "a.b_c", ID: "a.b_c", Line: 5},
		{Level: 4, Text: "rtmps+insecure://", Code: "rtmps+insecure://", ID: "rtmps-insecure", Line: 6},
	}
	if !reflect.DeepEqual(d.Headings, want) {
		t.Errorf("Headings\n got %+v\nwant %+v", d.Headings, want)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Before you begin":        "before-you-begin",
		"server.api.cors.origins": "server.api.cors.origins",
		"GET /api/v1/x/{n}":       "get-api-v1-x-n",
		"a.b_c":                   "a.b_c",
		"rtmps+insecure://":       "rtmps-insecure",
		"  --Hello,   World!--  ": "hello-world",
		".hidden.":                "hidden",
		"-.-a.-.":                 "a",
		"Đây là":                  "y-l",
		"":                        "",
		"!!!":                     "",
	} {
		if got := markdown.Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInline(t *testing.T) {
	p := func(s string) string { return "<p>" + s + "</p>\n" }
	runRows(t, []row{
		{"em", "*em* _em_", p("<em>em</em> <em>em</em>")},
		{"strong", "**strong** __strong__", p("<strong>strong</strong> <strong>strong</strong>")},
		{"strong em", "***both***", p("<em><strong>both</strong></em>")},
		{"nested", "*a **b** c*", p("<em>a <strong>b</strong> c</em>")},
		{"intraword underscore", "snake_case_name", p("snake_case_name")},
		{"intraword star", "a*b*c", p("a<em>b</em>c")},
		{"unmatched", "*a **b", p("*a **b")},
		{"rule of three", "*a**b*", p("<em>a**b</em>")},
		{"left over", "**a*", p("*<em>a</em>")},
		{"punctuation flanking", "*\"a\"*", p("<em>&#34;a&#34;</em>")},
		{"code", "`code`", p("<code>code</code>")},
		{"code with tick", "`code with `` tick`", p("<code>code with `` tick</code>")},
		{"double ticks", "``a ` b``", p("<code>a ` b</code>")},
		{"code strips one space", "`` `x` ``", p("<code>`x`</code>")},
		{"code all spaces", "`  `", p("<code>  </code>")},
		{"code across lines", "`a\nb`", p("<code>a b</code>")},
		{"code is literal", "`*a* [b](c) \\*`", p("<code>*a* [b](c) \\*</code>")},
		{"unclosed code", "``a`", p("``a`")},
		{"escaped tick", "\\`a`", p("`a`")},
		{"escapes", "\\* \\_ \\[ \\\\ \\a", p("* _ [ \\ \\a")},
		{"autolink", "<https://example.net/a?b=c&d>", p(`<a href="https://example.net/a?b=c&amp;d">https://example.net/a?b=c&amp;d</a>`)},
		{"autolink mailto", "<mailto:ops@example.net>", p(`<a href="mailto:ops@example.net">mailto:ops@example.net</a>`)},
		{"not an autolink", "<a b> <x:y z> <1a:b> <ab:c", p("&lt;a b&gt; &lt;x:y z&gt; &lt;1a:b&gt; &lt;ab:c")},
		{"email autolink is text", "<ops@example.net>", p("&lt;ops@example.net&gt;")},
		{"link", "[a *b*](../x.md#c)", p(`<a href="../x.md#c">a <em>b</em></a>`)},
		{"link pointy", "[a](<x y.md>)", p(`<a href="xy.md">a</a>`)},
		{"link empty", "[a]()", p(`<a href="">a</a>`)},
		{"link parens", "[a](x(1)y)", p(`<a href="x(1)y">a</a>`)},
		{"link escaped paren", "[a](x\\)y)", p(`<a href="x)y">a</a>`)},
		{"link unbalanced", "[a](x(y)", p("[a](x(y)")},
		{
			"link too deep", "[a](" + strings.Repeat("(", 33) + strings.Repeat(")", 33) + ")",
			p("[a](" + strings.Repeat("(", 33) + strings.Repeat(")", 33) + ")"),
		},
		{"link in link", "[a [b](c) d](e)", p(`[a <a href="c">b</a> d](e)`)},
		{"link no dest", "[a] b", p("[a] b")},
		{"stray brackets", "] [", p("] [")},
		{"emphasis stays in link", "*a [b*](c)", p(`*a <a href="c">b*</a>`)},
		{"image", "![a *b*](i.png)", p(`<img src="i.png" alt="a b">`)},
		{"image in link", "[![a](i.png)](x.md)", p(`<a href="x.md"><img src="i.png" alt="a"></a>`)},
		{"image in image", "![a ![b](c)](d)", p(`<img src="d" alt="a b">`)},
		{"link in image", "![a [b](c)](d)", p(`<img src="d" alt="a b">`)},
		{"bang", "a! b", p("a! b")},
		{"pointy newline", "[a](<x\ny>)", p("[a](&lt;x\ny&gt;)")},
		{"title on the next line", "[a](u\n\"t\")", p(`<a href="u">a</a>`)},
		{"title paren", "[a](u (t))", p(`<a href="u">a</a>`)},
		{"title bad", "[a](u (t(x)))", p("[a](u (t(x)))")},
		{"title unclosed", "[a](u \"t)", p("[a](u &#34;t)")},
		{"title escaped quote", "[a](u \"t\\\"x\")", p(`<a href="u">a</a>`)},
		{"no space before title", "[a](<u>\"t\")", p("[a](&lt;u&gt;&#34;t&#34;)")},
		{"bracket cap", strings.Repeat("[", 40) + "a](u)", p(strings.Repeat("[", 31) + `<a href="u">` + strings.Repeat("[", 8) + "a</a>")},
		{"nul", "a\x00b", p("a\uFFFDb")},
	})
}

func TestFences(t *testing.T) {
	runRows(t, []row{
		{"info kept", "```yaml config\nk: v\n```", "<pre><code class=\"language-yaml\">k: v\n</code></pre>\n"},
		{"body escaped", "```\n<b>&\"'\n```", "<pre><code>&lt;b&gt;&amp;&#34;&#39;\n</code></pre>\n"},
		{"unclosed runs to the end", "```sh\na\n\nb", "<pre><code class=\"language-sh\">a\n\nb\n</code></pre>\n"},
		{"longer closer", "```\na\n`````\nb", "<pre><code>a\n</code></pre>\n<p>b</p>\n"},
		{"shorter closer is body", "````\n```\n````", "<pre><code>```\n</code></pre>\n"},
		{"closer with text is body", "```\n``` x\n```", "<pre><code>``` x\n</code></pre>\n"},
		{"upper-case word", "```Go\nx\n```", "<pre><code>x\n</code></pre>\n"},
		{"word with symbols", "```c++ x\ny\n```", "<pre><code class=\"language-c++\">y\n</code></pre>\n"},
		{"backtick in info", "```a`b\nc", "<p>```a`b\nc</p>\n"},
		{"indent removed", "  ```\n  a\n    b\n c\n  ```", "<pre><code>a\n  b\nc\n</code></pre>\n"},
		{"tabs kept", "```go\n\tx := 1\n```", "<pre><code class=\"language-go\">\tx := 1\n</code></pre>\n"},
		{"interrupts a paragraph", "a\n```\nb\n```", "<p>a</p>\n<pre><code>b\n</code></pre>\n"},
		{"in a quote", "> ```\n> a\n>\n> ```", "<blockquote>\n<pre><code>a\n\n</code></pre>\n</blockquote>\n"},
		{"closed by its quote", "> ```\n> a\nb", "<blockquote>\n<pre><code>a\n</code></pre>\n</blockquote>\n<p>b</p>\n"},
		{"crlf", "```\r\na\r\n```\r\n", "<pre><code>a\n</code></pre>\n"},
	})
}

func TestLists(t *testing.T) {
	runRows(t, []row{
		{"tight", "- a\n- b", "<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n"},
		{
			"nested", "- a\n  - b\n  - c\n- d",
			"<ul>\n<li>a\n<ul>\n<li>b</li>\n<li>c</li>\n</ul>\n</li>\n<li>d</li>\n</ul>\n",
		},
		{"start 3", "3. a\n4. b", "<ol start=\"3\">\n<li>a</li>\n<li>b</li>\n</ol>\n"},
		{"start 1", "1) a\n2) b", "<ol>\n<li>a</li>\n<li>b</li>\n</ol>\n"},
		{"loose", "- a\n\n- b", "<ul>\n<li>\n<p>a</p>\n</li>\n<li>\n<p>b</p>\n</li>\n</ul>\n"},
		{"loose by two blocks", "- a\n\n  b", "<ul>\n<li>\n<p>a</p>\n<p>b</p>\n</li>\n</ul>\n"},
		{
			"inner blank keeps outer tight", "- a\n  - b\n\n  - c",
			"<ul>\n<li>a\n<ul>\n<li>\n<p>b</p>\n</li>\n<li>\n<p>c</p>\n</li>\n</ul>\n</li>\n</ul>\n",
		},
		{
			"fence in an item", "- a\n\n  ```go\n  x\n\n  y\n  ```\n- b",
			"<ul>\n<li>\n<p>a</p>\n<pre><code class=\"language-go\">x\n\ny\n</code></pre>\n</li>\n<li>\n<p>b</p>\n</li>\n</ul>\n",
		},
		{"fence first in an item", "- ```\n  x\n  ```", "<ul>\n<li>\n<pre><code>x\n</code></pre>\n</li>\n</ul>\n"},
		{"lazy line", "- a\nb", "<ul>\n<li>a\nb</li>\n</ul>\n"},
		{"new marker, new list", "- a\n* b", "<ul>\n<li>a</li>\n</ul>\n<ul>\n<li>b</li>\n</ul>\n"},
		{"ordered after bullet", "- a\n1. b", "<ul>\n<li>a</li>\n</ul>\n<ol>\n<li>b</li>\n</ol>\n"},
		{"2. cannot interrupt", "a\n2. b", "<p>a\n2. b</p>\n"},
		{"1. interrupts", "a\n1. b", "<p>a</p>\n<ol>\n<li>b</li>\n</ol>\n"},
		{"empty item cannot interrupt", "a\n-\nb", "<p>a\n-\nb</p>\n"},
		{"empty item", "-\n  a\n- b", "<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n"},
		{"wide marker gap", "-      a", "<ul>\n<li>a</li>\n</ul>\n"},
		{"ten digits is text", "1234567890. a", "<p>1234567890. a</p>\n"},
		{"needs a space", "-a", "<p>-a</p>\n"},
		{"tab after marker", "-\ta\n\tb", "<ul>\n<li>a\nb</li>\n</ul>\n"},
		{"rule not item", "- - -", "<hr>\n"},
		{"rule ends list", "- a\n***", "<ul>\n<li>a</li>\n</ul>\n<hr>\n"},
		{"quote in item", "- > a\n  > b", "<ul>\n<li>\n<blockquote>\n<p>a\nb</p>\n</blockquote>\n</li>\n</ul>\n"},
		{"heading in item", "- # a", "<ul>\n<li>\n<h1 id=\"a\">a</h1>\n</li>\n</ul>\n"},
		{"paragraph after list", "- a\n\nb", "<ul>\n<li>a</li>\n</ul>\n<p>b</p>\n"},
	})
}

func TestTables(t *testing.T) {
	runRows(t, []row{
		{
			"alignment", "| a | b | c | d |\n|:--|:-:|--:|---|\n| 1 | 2 | 3 | 4 |",
			"<table>\n<thead>\n<tr>\n<th class=\"left\">a</th>\n<th class=\"center\">b</th>\n<th class=\"right\">c</th>\n<th>d</th>\n</tr>\n</thead>\n" +
				"<tbody>\n<tr>\n<td class=\"left\">1</td>\n<td class=\"center\">2</td>\n<td class=\"right\">3</td>\n<td>4</td>\n</tr>\n</tbody>\n</table>\n",
		},
		{
			"pipe and code", "a | b\n--|--\n`x\\|y` | \\| *z*",
			"<table>\n<thead>\n<tr>\n<th>a</th>\n<th>b</th>\n</tr>\n</thead>\n" +
				"<tbody>\n<tr>\n<td><code>x|y</code></td>\n<td>| <em>z</em></td>\n</tr>\n</tbody>\n</table>\n",
		},
		{
			"short and long rows", "|a|b|\n|-|-|\n|1|\n|1|2|3|",
			"<table>\n<thead>\n<tr>\n<th>a</th>\n<th>b</th>\n</tr>\n</thead>\n" +
				"<tbody>\n<tr>\n<td>1</td>\n<td></td>\n</tr>\n<tr>\n<td>1</td>\n<td>2</td>\n</tr>\n</tbody>\n</table>\n",
		},
		{"no body", "|a|\n|-|", "<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>\n"},
		{
			"ends at a blank line", "|a|\n|-|\n|1|\n\nb",
			"<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td>1</td>\n</tr>\n</tbody>\n</table>\n<p>b</p>\n",
		},
		{
			"ends at a block", "|a|\n|-|\n> q",
			"<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>\n<blockquote>\n<p>q</p>\n</blockquote>\n",
		},
		{"after paragraph lines", "x\n|a|\n|-|", "<p>x</p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>\n"},
		{"cell count differs", "|a|b|\n|-|", "<p>|a|b|\n|-|</p>\n"},
		{"bad delimiter", "|a|\n|x|", "<p>|a|\n|x|</p>\n"},
		{"header needs a pipe", "a\n|-|", "<p>a\n|-|</p>\n"},
		{"delimiter needs a pipe", "|a\n:-", "<p>|a\n:-</p>\n"},
		{
			"too many columns", strings.Repeat("|a", 65) + "|\n" + strings.Repeat("|-", 65) + "|",
			"<p>" + strings.Repeat("|a", 65) + "|\n" + strings.Repeat("|-", 65) + "|</p>\n",
		},
		{
			"in a quote", "> |a|\n> |-|\n> |1|\nx",
			"<blockquote>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td>1</td>\n</tr>\n</tbody>\n</table>\n</blockquote>\n<p>x</p>\n",
		},
	})
}

func TestCallouts(t *testing.T) {
	runRows(t, []row{
		{"note", "> **Note:** x", "<blockquote class=\"note\">\n<p><strong>Note:</strong> x</p>\n</blockquote>\n"},
		{"warning", "> **Warning:** x", "<blockquote class=\"warning\">\n<p><strong>Warning:</strong> x</p>\n</blockquote>\n"},
		{"caution", "> **Caution:** x\n> y", "<blockquote class=\"caution\">\n<p><strong>Caution:</strong> x\ny</p>\n</blockquote>\n"},
		{"plain", "> x", "<blockquote>\n<p>x</p>\n</blockquote>\n"},
		{"lower case", "> **note:** x", "<blockquote>\n<p><strong>note:</strong> x</p>\n</blockquote>\n"},
		{"not first", "> x\n>\n> **Note:** y", "<blockquote>\n<p>x</p>\n<p><strong>Note:</strong> y</p>\n</blockquote>\n"},
		{"empty", ">", "<blockquote>\n</blockquote>\n"},
		{"nested", "> > a\n> b", "<blockquote>\n<blockquote>\n<p>a\nb</p>\n</blockquote>\n</blockquote>\n"},
		{"blank ends it", "> a\n\n> b", "<blockquote>\n<p>a</p>\n</blockquote>\n<blockquote>\n<p>b</p>\n</blockquote>\n"},
		{
			"too deep is text", strings.Repeat("> ", 33) + "x",
			strings.Repeat("<blockquote>\n", 32) + "<p>&gt; x</p>\n" + strings.Repeat("</blockquote>\n", 32),
		},
	})
}

func TestUnsupported(t *testing.T) {
	runRows(t, []row{
		{"setext heading", "Title\n===", "<p>Title\n===</p>\n"},
		{"setext dash is a rule", "Title\n---", "<p>Title</p>\n<hr>\n"},
		{"indented code", "    code <b>", "<p>code &lt;b&gt;</p>\n"},
		{"tilde fence", "~~~\nx\n~~~", "<p>~~~\nx\n~~~</p>\n"},
		{"heading level 5", "##### five", "<p>##### five</p>\n"},
		{"heading level 6", "###### six", "<p>###### six</p>\n"},
		{"reference link", "[a][b]\n\n[b]: https://example.net", "<p>[a][b]</p>\n<p>[b]: https://example.net</p>\n"},
		{"link title dropped", "[a](u \"t\") ![i](s 't')", "<p><a href=\"u\">a</a> <img src=\"s\" alt=\"i\"></p>\n"},
		{"html block", "<div>\nx\n</div>", "<p>&lt;div&gt;\nx\n&lt;/div&gt;</p>\n"},
		{"inline html", "a <b>c</b>", "<p>a &lt;b&gt;c&lt;/b&gt;</p>\n"},
		{"hard break spaces", "a  \nb", "<p>a\nb</p>\n"},
		{"hard break backslash", "a\\\nb", "<p>a\\\nb</p>\n"},
		{"strikethrough", "~~x~~", "<p>~~x~~</p>\n"},
		{"task list", "- [ ] x\n\n- [x] y", "<ul>\n<li>\n<p>[ ] x</p>\n</li>\n<li>\n<p>[x] y</p>\n</li>\n</ul>\n"},
		{"footnote", "a[^1]\n\n[^1]: n", "<p>a[^1]</p>\n<p>[^1]: n</p>\n"},
		{"entities", "&amp; &#60; &copy;", "<p>&amp;amp; &amp;#60; &amp;copy;</p>\n"},
	})
}

func TestAttributesEscaped(t *testing.T) {
	runRows(t, []row{
		{"heading id", "## {#a\"b}", "<h2 id=\"a-b\">{#a&#34;b}</h2>\n"},
		{"fence word", "```x\"onload=y\nz\n```", "<pre><code>z\n</code></pre>\n"},
		{"fence word quote", "```x'y\nz\n```", "<pre><code>z\n</code></pre>\n"},
		{"href", "[a](u\"x)", "<p><a href=\"u&#34;x\">a</a></p>\n"},
		{"href angle", "[a](<u'x>)", "<p><a href=\"u&#39;x\">a</a></p>\n"},
		{"alt", "![a\"b](c)", "<p><img src=\"c\" alt=\"a&#34;b\"></p>\n"},
		{"alt markup", "![<b>&](c)", "<p><img src=\"c\" alt=\"&lt;b&gt;&amp;\"></p>\n"},
		{"src", "![a](c\"onerror=x)", "<p><img src=\"c&#34;onerror=x\" alt=\"a\"></p>\n"},
	})
}

func TestRawHTMLEscaped(t *testing.T) {
	runRows(t, []row{
		{"script", "<script>alert(1)</script>", "<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>\n"},
		{"img", "<img onerror=x>", "<p>&lt;img onerror=x&gt;</p>\n"},
		{"entity", "&lt;", "<p>&amp;lt;</p>\n"},
		{"in a heading", "# <script>", "<h1 id=\"script\">&lt;script&gt;</h1>\n"},
		{"in a cell", "|<s>|\n|-|", "<table>\n<thead>\n<tr>\n<th>&lt;s&gt;</th>\n</tr>\n</thead>\n</table>\n"},
		{"in an item", "- <i>", "<ul>\n<li>&lt;i&gt;</li>\n</ul>\n"},
		{"in code", "`<i>`", "<p><code>&lt;i&gt;</code></p>\n"},
		{"in link text", "[<i>](u)", "<p><a href=\"u\">&lt;i&gt;</a></p>\n"},
	})
}

func TestUnsafeLinks(t *testing.T) {
	var seen []string
	opt := markdown.Options{Link: func(dest string, _ int) (string, error) {
		seen = append(seen, dest)
		return dest, nil
	}}
	for _, src := range []string{
		"[a](javascript:alert(1))", "[a](JAVASCRIPT:alert(1))", "[a](<java\tscript:alert(1)>)",
		"[a](< javascript:alert(1)>)", "[a](<\x01javascript:alert(1)>)", "[a](data:text/html,x)",
		"[a](vbscript:x)", "[a](//example.net)", "[a](\\\\example.net)", "[a](/\\example.net)",
		"[a](ftp://example.net)", "[a](a:b/c)", "[a](<java\nscript:x>)",
		"<javascript:alert(1)>", "<JaVaScRiPt:x>", "<data:x>",
		"![a](javascript:alert(1))", "![a](//example.net/i.png)",
	} {
		t.Run(src, func(t *testing.T) {
			seen = nil
			d, err := markdown.Render([]byte(src), opt)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			out := string(d.HTML)
			if strings.Contains(out, "href") || strings.Contains(out, "src=") {
				t.Errorf("Render(%q) = %q, has a destination", src, out)
			}
			if err := scanHTML(d.HTML); err != nil {
				t.Error(err)
			}
			if len(seen) > 0 || len(d.Links) > 0 {
				t.Errorf("callback saw %q, Links %v", seen, d.Links)
			}
		})
	}
	// The link renders as its text, the image as its alt text.
	if got := string(render(t, "[a *b*](javascript:x) ![c](javascript:x)").HTML); got != "<p>a <em>b</em> c</p>\n" {
		t.Errorf("unsafe link text = %q", got)
	}
	for _, safe := range []string{
		"[a](https://example.net)", "[a](HTTP://example.net)", "[a](mailto:x@example.net)",
		"[a](x.md)", "[a](/x)", "[a](#b)", "[a](?q=a:b)", "[a](x/y:z)",
	} {
		if !strings.Contains(string(render(t, safe).HTML), "href") {
			t.Errorf("Render(%q) dropped a safe destination", safe)
		}
	}

	for _, bad := range []string{"javascript:x", " javascript:x", "//example.net", "a\\b"} {
		_, err := markdown.Render([]byte("x\n[a](b)"), markdown.Options{Link: func(string, int) (string, error) {
			return bad, nil
		}})
		if err == nil || !strings.HasPrefix(err.Error(), "markdown: line 2: ") {
			t.Errorf("callback returning %q: err = %v", bad, err)
		}
	}
}

func TestLinkCallback(t *testing.T) {
	opt := markdown.Options{Link: func(dest string, _ int) (string, error) {
		if after, ok := strings.CutSuffix(dest, ".md"); ok {
			return after + "/", nil
		}
		return dest, nil
	}}
	d, err := markdown.Render([]byte("[a](x.md) ![i](i.png) <https://example.net>"), opt)
	if err != nil {
		t.Fatal(err)
	}
	want := `<p><a href="x/">a</a> <img src="i.png" alt="i"> <a href="https://example.net">https://example.net</a></p>` + "\n"
	if string(d.HTML) != want {
		t.Errorf("HTML = %q, want %q", d.HTML, want)
	}
	cleaned := markdown.Options{Link: func(string, int) (string, error) { return "a b\t.md", nil }}
	if d := mustRender(t, "[a](x)", cleaned); !strings.Contains(string(d.HTML), `href="ab.md"`) {
		t.Errorf("callback result not cleaned: %q", d.HTML)
	}

	boom := errors.New("boom")
	for _, src := range []string{"a\n\nb\n[a](x.md)", "a\n\nb\n![a](x.md)", "a\n\n\n<https://example.net>", "# a\n\n\n## [a](x)", "|a|\n|-|\n[x](y)"} {
		_, err := markdown.Render([]byte(src), markdown.Options{Link: func(string, int) (string, error) { return "", boom }})
		if !errors.Is(err, boom) {
			t.Errorf("Render(%q) err = %v, want boom", src, err)
			continue
		}
		if got := err.Error(); !strings.HasPrefix(got, "markdown: line ") || !strings.HasSuffix(got, ": boom") {
			t.Errorf("err = %q", got)
		}
	}
	_, err = markdown.Render([]byte("a\n\nb\n[a](x.md)"), markdown.Options{Link: func(string, int) (string, error) { return "", boom }})
	if err == nil || err.Error() != "markdown: line 4: boom" {
		t.Errorf("err = %v, want line 4", err)
	}
}

func TestLinksInAltTextNotRecorded(t *testing.T) {
	var seen []string
	opt := markdown.Options{Link: func(dest string, _ int) (string, error) {
		seen = append(seen, dest)
		return dest, nil
	}}
	for src, want := range map[string]string{
		"![a [b](missing.md)](i.png)":             `<p><img src="i.png" alt="a b"></p>` + "\n",
		"![a <https://example.net>](i.png)":       `<p><img src="i.png" alt="a https://example.net"></p>` + "\n",
		"![a ![b [c](missing.md)](j.png)](i.png)": `<p><img src="i.png" alt="a b c"></p>` + "\n",
	} {
		seen = nil
		d := mustRender(t, src, opt)
		if string(d.HTML) != want {
			t.Errorf("Render(%q) = %q, want %q", src, d.HTML, want)
		}
		for _, l := range d.Links {
			if l.Dest != "i.png" && l.Dest != "j.png" {
				t.Errorf("Render(%q) recorded %q", src, l.Dest)
			}
		}
		for _, s := range seen {
			if s != "i.png" && s != "j.png" {
				t.Errorf("Render(%q): the callback saw %q", src, s)
			}
		}
	}
	// A link after the image is resolved again.
	if d := mustRender(t, "![a](i.png) [b](x.md)", opt); len(d.Links) != 2 {
		t.Errorf("Links = %+v", d.Links)
	}
	// When the image does not close, its inner link stays text.
	if got := string(mustRender(t, "![a [b](c.md)] x", opt).HTML); got != "<p>![a b] x</p>\n" {
		t.Errorf("unclosed image = %q", got)
	}
}

func mustRender(t *testing.T, src string, opt markdown.Options) *markdown.Doc {
	t.Helper()
	d, err := markdown.Render([]byte(src), opt)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCollects(t *testing.T) {
	src := "# Title\n\nSome *text* with\na [link](a.md) and ![img](i.png).\n\n```yaml config\nk: v\n```\n\n" +
		"- item <https://example.net>\n\n|h|\n|-|\n|`c`|\n\n## `key.name`\n"
	d := render(t, src)
	wantH := []markdown.Heading{
		{Level: 1, Text: "Title", ID: "title", Line: 1},
		{Level: 2, Text: "key.name", Code: "key.name", ID: "key.name", Line: 16},
	}
	if !reflect.DeepEqual(d.Headings, wantH) {
		t.Errorf("Headings = %+v", d.Headings)
	}
	wantL := []markdown.Link{{Dest: "a.md", Line: 4}, {Dest: "i.png", Line: 4}, {Dest: "https://example.net", Line: 10}}
	if !reflect.DeepEqual(d.Links, wantL) {
		t.Errorf("Links = %+v", d.Links)
	}
	wantC := []markdown.CodeBlock{{Info: "yaml config", Body: "k: v\n", Line: 6}}
	if !reflect.DeepEqual(d.Code, wantC) {
		t.Errorf("Code = %+v", d.Code)
	}
	wantT := "Title\nSome text with a link and img.\nk: v\nitem https://example.net\nh\nc\nkey.name\n"
	if d.Text != wantT {
		t.Errorf("Text = %q, want %q", d.Text, wantT)
	}
	if e := render(t, ""); len(e.HTML) != 0 || e.Text != "" || e.Headings != nil {
		t.Errorf("empty input = %+v", e)
	}
}

func TestMaxInput(t *testing.T) {
	if _, err := markdown.Render(make([]byte, markdown.MaxInput+1), markdown.Options{}); err == nil {
		t.Error("MaxInput+1 bytes rendered")
	}
	if _, err := markdown.RenderSteps(make([]byte, markdown.MaxInput+1)); err == nil {
		t.Error("RenderSteps: MaxInput+1 bytes rendered")
	}
	src := []byte(strings.Repeat("a", markdown.MaxInput))
	if _, err := markdown.Render(src, markdown.Options{}); err != nil {
		t.Errorf("MaxInput bytes: %v", err)
	}
}

func TestRenderLinear(t *testing.T) {
	const small, large = 64 << 10, 1 << 20
	for _, pat := range []string{
		"*", "**a", "[", "[a](", "`", "``a", "> ", "- ", "|", "\\", "<",
		"[a](b)\n", "![a](b)\n", "<a:b>\n",
	} {
		t.Run(fmt.Sprintf("%q", pat), func(t *testing.T) {
			steps := func(size int) int {
				src := strings.Repeat(pat, size/len(pat))
				n, err := markdown.RenderSteps([]byte(src))
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			s, l := steps(small), steps(large)
			t.Logf("steps %d → %d (%.1f×)", s, l, float64(l)/float64(s))
			if l > 20*s {
				t.Errorf("steps grew %d → %d (%.1f×) for 16× the input", s, l, float64(l)/float64(s))
			}
		})
	}
}

func TestRenderConcurrent(t *testing.T) {
	src := []byte("# A\n\n- [a](b.md) *c*\n\n```go\nx\n```\n")
	want := render(t, string(src))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			d, err := markdown.Render(src, markdown.Options{})
			if err != nil || string(d.HTML) != string(want.HTML) || !reflect.DeepEqual(d.Headings, want.Headings) {
				t.Errorf("concurrent render differs: %v", err)
			}
		})
	}
	wg.Wait()
}
