---
title: Write the docs
description: Add or change a page of this site, and check it with the docs tests.
type: how-to
audience: [developers]
---

The site is written in Markdown under `docs/`, and the `docs` package embeds it.
This guide adds or changes a page and runs the tests that check it.

## Before you begin

- A checkout of the repository, and the Go version that `go.mod` names.
- The [style guide](style-guide.md), which sets the rules these steps follow.

## Steps

### Choose the section and the type

The site's sources are the home page, `docs/index.md`, and seven sections, each a directory of `docs/`:

| Section | What it holds | Page types |
|---|---|---|
| `getting-started/` | The path from an install to a stream that plays. | `tutorial` |
| `tutorials/` | Lessons that build one feature at a time. | `tutorial` |
| `how-to/` | One task per page. | `how-to` |
| `concepts/` | How the server works, and why. | `concept` |
| `reference/` | Every key, route, metric, input, output and flag. | `reference` |
| `contribute/` | Building, testing and changing the code and the docs. | `how-to`, `concept` or `reference` |
| `releases/` | One page per release, and the unreleased changes. | `release` |

Each section has an `_index.md` landing page.
`Roots` in `docs/docs.go` lists the home page and the sections, and its `go:embed` line embeds the same entries.
Nothing else under `docs/` is part of the site: the design plan, the bug review and the agents' plans stay outside it.

### Name the file

Write the page in its section's directory, in a file named after the page's slug: lower-case words joined by single hyphens, such as `enable-tls.md`.
A release page is named after its tag instead, such as `v2.1.0.md`.
Put an image beside the pages that use it, as an `.svg` or a `.png` file. The site holds no other kind of file.

Three directories beside the site hold images with one file for each theme. Change both files of a pair:

- `docs/readme/` holds the architecture diagram of `README.md`, `architecture-light.svg` and `architecture-dark.svg`.
- `docs/logo/` holds the logo, which the head of `README.md` shows.
- `docs/screenshots/` holds the console's pages on a demo server, as `.webp` files, and their gallery.

### Write the front matter

Start the page with its front matter between two `---` lines. For a how-to:

```yaml other
title: Enable TLS
description: Serve HTTPS, RTMPS and RTSPS with one certificate pair.
type: how-to
audience: [operators]
```

The [style guide](style-guide.md#front-matter) lists every key. A page that is not written yet sets `stub: true` and holds one sentence.

### Write the body

Give the page the `##` headings its type needs, then write it to the style guide.
Link other pages by their relative `.md` paths, and use the example values and placeholders from the style guide's tables.
A page whose front matter sets `edit` is generated: change the file it is generated from instead.

### Run the tests

Run the docs tests from the repository's root:

```sh
go test -race -count=1 ./docs/
```

To run one check, name its test:

```sh
go test -count=1 -run TestExampleValues ./docs/
```

## Check it worked

The tests pass. Each one names the page and the line of every problem it finds. These are the checks:

| Test | What it checks |
|---|---|
| `TestSourceHasIndexPages` | Every section's `_index.md` is embedded. |
| `TestRootsMatchEmbed` | The embedded entries are `Roots`, and the filter used to read `docs/` shows only them. |
| `TestSourceFileKinds` | Every embedded file is a `.md`, `.svg` or `.png` file, and none is a dot file. |
| `TestFrontMatter` | The keys, the type for the section, the audience, and a release page's version and date. |
| `TestSlugs` | Every file and directory name. |
| `TestFencesHaveLanguage` | Every fence names a language from the list, and every fence is closed. |
| `TestNoRawHTML` | No HTML tag outside code. |
| `TestExampleValues` | IP addresses, hosts, paths, secrets and placeholders. |
| `TestSecretPlaceholdersRefused` | The server refuses each secret placeholder written where its secret belongs. |
| `TestPlaceholdersMatchStyleGuide` | The style guide's two tables match the lists the tests use. |
| `TestStyleWords` | The banned words. |
| `TestSentenceLength` | No sentence over 40 words. |
| `TestPageStructure` | The headings each page type needs, and a shell block in tutorials and how-tos. |
| `TestConfigExamplesValid` | Every `yaml config` and `yaml fragment` block parses as a config file. |
| `TestStreamExamplesValid` | Every `yaml stream` and `json stream` block is a valid stream. |

The fixture pages under `docs/testdata/lint/` show, for each rule, text it refuses and text it accepts.

## See also

- [Style guide](style-guide.md)
