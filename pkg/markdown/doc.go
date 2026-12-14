// Package markdown renders a documented subset of Markdown to HTML with the
// standard library only. It is safe by construction: the output holds no
// markup the source did not ask for through the subset, and it renders in
// linear time.
//
// # Supported
//
// Blocks are read line by line, then each leaf block's inlines:
//
//   - ATX headings of levels 1 to 4 ("# Title", an optional closing "#"
//     run), each with an id: an explicit trailing {#id} matching
//     ^[a-z0-9._+-]+$, else Slug of its text; a duplicate gets -2, -3, …
//   - Paragraphs; lazy continuation lines in quotes and list items.
//   - Fenced code opened by three or more backticks and closed by a run at
//     least as long. The info string is kept; its first word, when it matches
//     ^[a-z0-9._+-]+$, becomes class="language-<word>". An unclosed fence runs
//     to the end of its container.
//   - Bullet lists (-, + or *) and ordered lists (1. or 1)), nested, tight or
//     loose, with start="N" when an ordered list does not start at 1.
//   - GFM tables (a header row, a delimiter row of :?-+:? cells, body rows),
//     at most 64 columns; \| is a pipe inside a cell; alignment is
//     class="left|center|right".
//   - Block quotes. A quote whose first paragraph opens with **Note:**,
//     **Warning:** or **Caution:** gets class="note|warning|caution".
//   - Thematic breaks (---, *** or ___).
//   - Inlines: *em* and _em_, **strong** and __strong__, `code spans` of any
//     backtick run length, [links](dest) and ![images](dest) with an optional
//     <dest>, backslash escapes of ASCII punctuation, and <scheme:…> autolinks.
//
// Quotes and list items nest at most 32 deep, as do link brackets and
// parentheses in a destination; deeper input is text.
//
// # Not supported
//
// Each of these renders as escaped text, as typed:
//
//   - setext headings (a line of === or --- under text: a --- line is a
//     thematic break);
//   - indented code blocks;
//   - ~~~ fences;
//   - headings of levels 5 and 6;
//   - reference links and link definitions ([a][b], [b]: url);
//   - HTML blocks and inline HTML;
//   - strikethrough, task lists and footnotes;
//   - entity and numeric character references (&amp;, &#60;);
//   - e-mail autolinks (<a@example.net>).
//
// A link inside an image's description is alt text: it is not resolved,
// recorded or passed to Options.Link, and stays text even when the image does
// not close.
//
// A link or image title ([a](u "t")) is dropped. A hard line break (two
// trailing spaces or a trailing backslash) is a plain line ending, which
// reads as a space.
//
// # Output
//
// The only tags are p, h1–h4, a, em, strong, code, pre, ul, ol, li,
// blockquote, table, thead, tbody, tr, th, td, hr and img, and the only
// attributes are id, class, href, src, alt and start. Every text and attribute
// value is escaped (& < > " ').
//
// A link or image destination has ASCII whitespace and control characters
// removed, then is kept only when it is relative (no scheme, not starting
// with //, no backslash) or its scheme is http, https or mailto. Otherwise
// the link renders as its text and the image as its alt text. Options.Link
// sees only kept destinations, and what it returns is checked by the same
// rule; an unsafe result is an error.
//
// Input over MaxInput bytes is refused.
package markdown
