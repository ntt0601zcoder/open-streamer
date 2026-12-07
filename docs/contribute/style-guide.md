---
title: Style guide
description: How the pages of this site are written, and the rules the docs tests enforce.
type: reference
audience: [developers]
---

This guide sets how every page of the site is written.
The tests in `docs/lint_test.go` enforce its mechanical rules, and review enforces the rest.
Each rule below names the test that checks it, when one does.
[Write the docs](write-docs.md) shows how to add a page and run those tests.

## Voice

- Write in the second person, the present tense and the active voice: "The server refuses the file", not "The file is refused".
- Put one idea in each sentence. A sentence has at most 40 words, and `TestSentenceLength` counts them. A table cell and a list item are judged on their own.
- State only what the code does today. Take facts from the code and from this repository, never from another project's documentation.
- Write in English.

## Page types

Each page has one type, set in its front matter. `TestPageStructure` checks that a page has the `##` headings its type needs, with the exact text below.

| Type | What the page does | Required `##` headings |
|---|---|---|
| `tutorial` | Teaches by building something on a running server, start to finish. | Objectives, Before you begin, Clean up, What's next |
| `how-to` | Does one task for a reader who knows what they want. | Before you begin, Steps, Check it worked; Troubleshooting and See also are optional |
| `concept` | Explains how something works and why. | None, but no Steps heading, and at least one link to a reference page |
| `reference` | Lists facts, one entry per item, with no steps. | None |
| `release` | Says what a release changed. | Highlights, Changes, Upgrade guide |
| `landing` | Opens the site or a section. | None |

A tutorial or a how-to holds at least one `sh` block.
A page whose front matter sets `stub: true` is a placeholder for a page not written yet, and the structure rules skip it.

## Front matter

A page starts with a front matter block: YAML between two `---` lines. `TestFrontMatter` refuses any key outside this table.

| Key | Meaning |
|---|---|
| `title` | The page title, in sentence case. Required. |
| `description` | One sentence that says what the page is for. Required. |
| `type` | The page type, from the table above. Required. |
| `weight` | An integer that orders the page within its section, lowest first. |
| `audience` | A list of the readers the page is for: `users`, `operators` or `developers`. The home page has one path for each. |
| `stub` | `true` while the page is a placeholder. |
| `edit` | The `https` address of the file the page is generated from. Only a generated page sets it. |
| `version` | A release page's version: its release tag, or `unreleased`. |
| `date` | A release page's date, as `YYYY-MM-DD`. The `unreleased` page has none. |

### Types by section

The section a page is in decides which types it may have. `TestFrontMatter` checks it.

| Section | Types |
|---|---|
| The home page and every `_index.md` | `landing` |
| `getting-started/` and `tutorials/` | `tutorial` |
| `how-to/` | `how-to` |
| `concepts/` | `concept` |
| `reference/` | `reference` |
| `contribute/` | `how-to`, `concept` or `reference` |
| `releases/` | `release` |

### File names

A page's file name is its slug: lower-case letters and digits in words joined by single hyphens, such as `enable-tls.md`. `TestSlugs` checks every file and directory name. The exceptions are `index.md`, every `_index.md`, and a release page, which is named after its release tag, such as `v2.1.0.md`.

## Headings

- Write headings in sentence case.
- Use `##` to `####`. The page title comes from the front matter. `TestPageStructure` refuses a deeper heading, and a heading closed by `#` signs.
- Start every row of a table, the delimiter row included, with `|`. `TestPageStructure` refuses a row that does not.
- A reference entry is a `###` heading whose whole text is one code span, such as the entry for `server.api.cors.origins`. Its anchor keeps the dots.

## Code blocks

Every fence opens with three backticks and names its language. `TestFencesHaveLanguage` allows only these:

| Info string | What the block holds |
|---|---|
| `sh` | Shell commands. |
| `yaml config` | A whole config file. |
| `yaml fragment` | Top-level config keys, laid over the base file. |
| `yaml stream` | One stream, as written under `streams`. It names no template, and it is laid into the base file's streams. |
| `yaml other` | YAML that is not Open Streamer's, such as a Prometheus scrape config. |
| `json` | JSON. |
| `json stream` | One stream as an API body, laid into the base file's streams. |
| `text` | Plain output or text. |
| `http` | An HTTP request or response. |
| `go` | Go code. |
| `ini` | An INI file, such as a systemd unit. |
| `console` | A terminal session with prompts and output. |

A stream that names a template is shown as a `yaml fragment` that holds the template and the stream, so that the two are checked together.
A fence opened with tildes is not supported, and neither is a fence indented by 4 or more spaces. A fence that is never closed fails the test too. A fence inside a call-out is checked like any other.

### Every example runnable

Every example runs as written, once its placeholders are filled in. Two tests check the examples the server reads:

- `TestConfigExamplesValid` parses each `yaml config` block, and each `yaml fragment` block laid over the base file, as the server parses its config file, path checks included.
- `TestStreamExamplesValid` lays each `yaml stream` and `json stream` block into the base file's streams and parses the result the same way, as a stream sent to the API is checked.

The base file, `docs/testdata/base.yaml`, holds the RTMP, RTSP and SRT listeners, one editor, a token secret, the VOD mount that `<mount>` stands for, and no streams. A stream that needs more is shown as a `yaml fragment` with the keys it needs.

A `json stream` block holds the stream's `name`, so that it is checked as a whole stream. A `PUT /api/v1/streams/<name>` takes the name from its path instead.

Both fill in each placeholder with the value in the third column of the placeholder table first.
No test runs the `sh` blocks: the author of a page runs its commands by hand before the page changes.

## Example values

Examples use only the values below, so that no example points at a real machine, a real person or a real secret. `TestExampleValues` reads this table, and `TestPlaceholdersMatchStyleGuide` checks that it matches the test's own lists.

| Kind | Values | Notes |
|---|---|---|
| Networks | `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `233.252.0.0/24`, `2001:db8::/32` | The documentation ranges for IPv4 and IPv6, and the multicast one. |
| Addresses | `127.0.0.1`, `::1`, `0.0.0.0`, `::` | Loopback, and the listen-all addresses. |
| Hosts | `localhost`, `example.net`, `example.com`, `example.org` | Their subdomains too. |
| Project URLs | `https://github.com/ntt0601zcoder/open-streamer`, `https://ntt0601zcoder.github.io/open-streamer/` | Allowed in code, as prefixes. The first one covers the console repository and a clone URL ending in `.git`. |
| File paths | `/etc/openstreamer/`, `/var/lib/openstreamer/`, `/srv/media/`, `/usr/local/bin/`, `/usr/local/lib/openstreamer/`, `/etc/systemd/system/openstreamer.service`, `/dev/null` | The install layout: the only absolute file paths an example may use. A directory may be written without its trailing slash. |
| URL paths | `/api/v1/`, `/live/`, `/dvr/`, `/console/`, `/docs/`, `/metrics`, `/healthz`, `/debug/pprof/` | The server's own paths, each with or without its trailing slash, and the root path alone. |
| System directories | `/etc`, `/sys`, `/proc`, `/boot`, `/dev`, `/run`, `/root` | The roots that `vod.path` refuses. Each is allowed bare only, with nothing after its name, not even a slash. A path below one is judged like any other. |
| Refused paths | `/home/`, `/Users/`, `/root/`, `~/`, `C:\` | Never allowed, and any drive letter is refused, not only C. |

### Values that look real

A value that must look real, such as a password hash, a token or a secret, is written as a placeholder from the next table.
The lint refuses what looks like a real secret anywhere on a page:

- the BEGIN line of a PEM block;
- a password hash with a salt that is not a placeholder;
- a `name=value` pair, such as a query's `token=` or `passphrase=`, whose name the server treats as secret and whose value is not a placeholder, a shell variable such as `$TOKEN`, or a command's output such as `$(openstreamer sign-token …)` (but not one of `echo` or `printf`). A flag's value, exactly `0`, `1`, `true` or `false`, is no secret either, as in the query `?secrets=1`. The value may be in quotes; in a code block it may be in backticks, read as a command's output. A value that is no secret must end where it is read: with more text glued to it, after a comma, a bracket or the quote that closes it, it is refused. After that quote only closing punctuation and the quote of an enclosing text may follow. After a value other than a flag's, the next key of a JSON object may follow it too. The name is read behind the dashes of a command's option too, as in `--token=`, and inside another pair's value. A substitution names its command first, or a variable or a redirect: one that opens with any other mark is refused;
- the same pair in four more forms, none of which holds a secret. Behind an option's dashes a `-` in the name is read as `_`, so `--token-ttl=60` names a duration. An option's digest may carry its algorithm, as in `--hash=sha256:<sha256>`. After a shell variable a `;` ends the command, as in `TOKEN=$T;export TOKEN`. A shell's `'` that closes the text before the value may be followed by a variable in double quotes, as in `'…?token='"$TOKEN"`. In prose the value may also end the text of a link;
- a command's option with a secret name and its value as the next word, as in `--password` and a literal password, wherever the option stands in the command. `--api-key` and `--stream-key` are read this way too. An option that ends in `stdin` is not read, and neither is another one whose name is secret only because it ends in `key`, such as `-newkey` or a bare `--key`: its next word is no secret;
- that option in three forms that hold no secret. A number of at most three digits after `-pass` or `--key` is a count or a field, as in `-pass 2` and `--key=2`. After openssl's `-passin` and `-passout` the word after `pass:` is the value, as in `-passin pass:<password>`. In prose only, a word of the sentence may follow the option, such as `to` or `and`;
- a YAML or JSON key that the server treats as secret, such as `secret`, `token_secret`, `srt_passphrase` or `password`, with a value of its own, on its line or on the next one. A placeholder, a shell variable, the mask `xxxxx`, `true`, `false`, `null`, a list, a mapping and an install-layout path are no secret. Such a value must be the whole value: a second word, or text glued to it or to its closing quote, makes it a secret. After a comma only the next key of a mapping may follow. A quoted value is read to its closing quote, and is never a list or a mapping. A key is read at every level of a flow mapping or list, the first key after a `{` or `[` included, as in `{"outputs":{"srt_passphrase":"<srt-passphrase>"}}`. After a closing bracket and a comma the next item of a list may follow with no space. Names ending in `_id`, `_at`, `_sec`, `_ttl` or `_file`, such as `token_id`, are not secret either;
- `Basic` followed by base64 that decodes to text holding a colon;
- an `Authorization` header value that is not a placeholder or a shell variable;
- `curl -u` with a user and password that are not placeholders or shell variables;
- a URL whose user information is not placeholders or shell variables, such as `<user>:<password>`. The password, never the user, may also be the mask `xxxxx`, as a response shows it: `rtsp://<user>:xxxxx@camera.example.net/stream1`. A password may hold `/`, `?` or `#`, so the user information always runs to the URL's last `@`: an `@` in a URL's path or query is written `%40`;
- a run of 32 or more letters, digits and the characters `+`, `/`, `_`, `=` and `-` that holds a digit, an upper-case letter and a lower-case letter;
- a run of 32 or more lower-case hexadecimal digits.

## Placeholders

A placeholder is a word in angle brackets that the reader replaces. Every placeholder a page uses is in this table, and no other angle-bracket word may appear on a page. The third column is the value the docs tests fill in.

| Placeholder | Meaning | Substituted by |
|---|---|---|
| `<password-hash>` | The output of `openstreamer hash-password`. | `auth.NewHash("docs-example-pw", salt, n).String()`, where `n` is the `config.Options.RequiredIterations` the test parses with. |
| `<password>` | A user's password, typed by the reader. | `docs-example-pw` |
| `<user>` | A user name. | `ops` |
| `<token>` | A minted play or publish token. | `docs-example-token` |
| `<token-secret>` | The value of `sessions.token_secret`. | 32 times `k` |
| `<srt-passphrase>` | A stream's `outputs.srt_passphrase`. | `docs-example-passphrase` |
| `<hook-secret>` | A webhook target's `secret`. | 32 times `w` |
| `<header-value>` | The value of an input's or a webhook's header. | `Bearer docs-example` |
| `<version>` | A release tag, `vMAJOR.MINOR.PATCH`. | `v2.0.0` |
| `<sha256>` | A hexadecimal SHA-256 digest. | 64 times `0` |
| `<arch>` | `amd64` or `arm64`. | `amd64` |
| `<stream>`, `<name>` | A stream name. | `demo`, `demo` |
| `<mount>` | A VOD mount name. | `movies` |
| `<path>` | A path inside a mount. | `clips/a.mp4` |
| `<label>` | A rendition label. | `720p` |
| `<app>` | An RTMP or RTSP app. | `live` |
| `<prefix>`, `<seg>` | A template prefix and a path segment. | `cams`, `cam1` |
| `<id>` | A session or token ID. | `s1` |
| `<file>` | A file of an output. | `index.m3u8` |
| `<scheme>` | An input scheme. | `rtmp` |

The server refuses each secret placeholder where its secret belongs, so a config copied without filling them in does not start with a secret anyone can read here. `TestSecretPlaceholdersRefused` checks it. The one exception is `<header-value>`: a header value may be any visible text, so the server accepts it.

## Call-outs

A call-out is a block quote whose first words are `**Note:**`, `**Warning:**` or `**Caution:**`.

- A note adds something useful that the reader may skip.
- A warning names a step that can lose data or break a running stream.
- A caution names a risk to security.

## Terms

- Open Streamer is the product. `openstreamer`, `ostranscoder` and `osconsole` are its binaries, written as code.
- A stream has inputs and outputs. The transcoder makes renditions of it, and a ladder is the list of renditions.
- A template holds settings that streams share. A runtime stream is one that a publisher creates through a template's prefix; it lives in memory only.
- The roles are viewer, editor and token.
- A key that takes effect only at the next start is restart-required.

## Banned words

`TestStyleWords` refuses these words outside code, in any case, as whole words: `we`, `our`, `will`, `simply`, `just`, `easy`, `easily`, `obviously`, `of course` and `please`.

## Links

- Link another page of the site by its relative `.md` path, such as `../reference/config.md#server.api.cors.origins`.
- Link outside the site over `https` only.
- Never link a page under `docs/superpowers/`. Link the file on GitHub instead.

## Generated pages

A page whose front matter sets `edit` is generated from another file, and nobody edits it by hand.
Its text comes from that file, which may write grammar such as an angle-bracket word, or a path fragment.
So the prose rules skip it: banned words, sentence length and page structure.
The placeholder and path rules skip it too.
It keeps the IP, host and secret rules.

## What the value rules read

- IP addresses, file paths, secrets and placeholders are read in all of a page's text: prose, code spans and code blocks.
- Hosts, and YAML and JSON keys, are read in code spans and code blocks only. A host is read in a URL or a host and port. A prose link may point at any `https` host.
- A host is a name with a dot in it, an IP address, or `localhost`. So the image tag `golang:1.26.11-bookworm` is no host.
- The authority of a URL of any scheme is read as its host, except under `copy`, `publish` and `file`. So a VOD URL is written as `<mount>://<path>`, or with the mount `movies` that `<mount>` stands for.
- A URL with an empty authority, such as a `file` URL, is read as the path that follows. Two or more slashes that open a path are read as one.
- A `/` directly after a placeholder starts no file path when only placeholders follow it: `<prefix>/<seg>` and `<app>/<name>` are route shapes. A query or a fragment that holds no `/` may follow the route. With anything else after it, it starts a path, which is judged like any other. So does the `/` after a placeholder that is glued to a word, or escaped on one side only.
- A `/` starts a file path wherever it is not part of a longer path or word: anywhere but after a letter, a digit, another `/`, one or two dots, a word in braces such as `${DIR}` or `{name}`, or a script's `#!`. Dots glued to a placeholder hide no path. A path is read inside another path too, after its `:` or `=`, and glued to a command's one-letter option.
- A `/` that joins two pieces of text starts no path: an option and its other spelling, as in `-h/--help`; two texts in parentheses or two links, as in `(HLS)/(DASH)`; and two percentages, as in `50%/50%`. So does one word after bold or italic text, as in `**HLS**/DASH`, and marks alone glued to a mark, as in `*/*` and `+/-`. One file name below a command's output is no path either, as in `$(pwd)/openstreamer.yaml`. Neither is a schema pointer under a `$ref` key, as in `$ref: '#/components/schemas/Stream'`. A path with a second `/` after such a join is judged like any other.
- A path in bold or italics is judged without the markers that close it, as in `**/etc**`.
- In prose outside code, `home`, `Users` or `root` and one word after a `/` are two words of a sentence, as in the home/landing page. In code they are a home directory.
- An absolute path with a `.` or `..` segment is refused, also when the dot is written `%2e`. A relative path is not judged, except for a home directory: it is refused after a `.` or `..` segment too, and without its leading `/` where a word starts.
- The secret rule on long runs skips the target of a prose link. The `token=` and user information rules read every URL.
- An autolink, such as `<https://example.org/x>`, is neither raw HTML nor a placeholder.
- `TestNoRawHTML` refuses an HTML tag outside code. A placeholder, an autolink, and an angle bracket escaped with a backslash are not tags.

## What the lint does not catch

The lint is a net under the review, not the review.
A reviewer reads every page for secrets, real hosts and host paths before it merges.
These gaps remain by design:

- **Composition.** A path or a secret put together from pieces that each pass, as in `filepath.Join("/root", ".ssh")`. A bare system directory and a relative name after it is one such path, and two quoted pieces glued in a shell make one such secret.
- **Across lines.** A secret or a path assembled across lines, such as a value after a line's `\`. Only the key rule reads a next line.
- **Spaced assignments.** A name and its value with spaces around the `=`, as in `password = …` in an INI file or in Go code. A word after `name=` and a space is not read either, and neither is `+=`.
- **Options with no name to judge.** A one-letter option such as `-p`, an option glued to its value, and an option and its value as two strings of a list.
- **Words after a value that ended.** A word after a flag's value, after the `;` that follows a shell variable, or after a word of the sentence that follows an option in prose.
- **Command substitutions.** A substitution that prints a literal through another command than `echo` or `printf`, and text glued after a substitution.
- **Hosts.** A second host and port after another on one line, and a second URL glued to the first by a comma. A host in prose outside code is not read.
- **URLs.** A password that holds a space or a quote, and a credential inside an SRT `streamid`.
- **Relative paths.** A relative path, a path after a variable such as `$DIR`, and in prose a home directory of one name without its leading `/`.
- **Other shapes.** A flow list under a secret key, a value in backticks inside a `text`, `yaml` or `json` block, and the destination of a link after a value.

The lint also refuses some text that holds nothing real, such as a flag's value with a full stop glued to it.
Put such a value in a code span, or reword the sentence.
