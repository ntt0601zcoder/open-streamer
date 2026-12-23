// Package config is the server's one configuration file: a YAML document
// with a version and eight sections, server (listen addresses and TLS
// listen addresses, apps, the TLS certificate pair, the transcoder binary,
// the assets directory, logging), users (names, roles viewer, editor or
// token, PBKDF2 password hashes, and optionally the streams a user may mint
// tokens for), sessions (play and publish sessions and tokens,
// optional), vod (the VOD library's mounts, optional), webhooks (where
// events are sent, optional), dvr (where recordings are kept, optional),
// templates (what the streams that name one inherit, and the auto-publish
// prefixes, optional) and streams (stream documents, as in internal/spec).
//
// # Parsing
//
// Parse is strict: one document of at most MaxBytes, known keys only, no
// duplicate keys, then every check, collecting every error. It returns a
// *SyntaxError when the text is not one YAML document of the expected
// shape, and Errors, each naming its place ("server.srt.latency_ms: …",
// "users[1].role: …", "streams[3] (cam): line 41: …"), when it is but the
// values are wrong. Neither ever quotes a password field or a value the
// YAML library quoted: a secret typed on the wrong line stays out of logs.
//
// ParseLenient is Parse for the start of the server: a stream entry that
// does not decode, fails spec.Stream.Validate or repeats a name is left
// out and reported, so one bad stream cannot keep every other one offline;
// so is a template entry that fails its checks, with every stream that
// names it. An error anywhere else stops the start.
//
// Three rules are checked on the YAML node tree before anything is decoded:
//
//   - Anchors, aliases and merge keys (&a, *a, <<:) are refused. They make
//     one entry's text depend on another place in the file, which neither
//     the per-entry lenient decoding nor the node edits can keep whole.
//   - The !!binary tag is refused. Its scalar is base64 of what the
//     decoder hands on, so a URL or a passphrase written that way could
//     not be told from its text, in a key, a value or a stream's name.
//   - Every scalar the library resolves as a number must be a plain
//     decimal integer. YAML converts silently (0720 is 464, 1.5 is 1,
//     1_000 is 1000), so 0720, 0x2d0, 1_080 and 720.0 are refused. The
//     rule is on the scalar, not on the field, so unquoted text that looks
//     like a number (a stream named 007, a watermark text 24.7) is refused
//     as well and must be quoted. Only the value of one of fractionKeys
//     (gain_db and the watermark's margins) may have a fraction, such as
//     -2.5.
//
// Parse never touches the file system. Server.CheckFiles asks whether the
// transcoder binary, the assets directory and the TLS certificate and key
// files exist; the server asks it once, at start, so a file that
// disappears later fails no edit.
//
// # CORS
//
// server.api.cors (R-CN5) names the origins whose pages may call the API.
// Without origins, or with an empty list, CORS is off, the default, and the
// API sends no CORS header at all. Each origin is * or
// scheme://host[:port] exactly as a browser sends it in an Origin header:
// http or https, a lower-case host, an IPv4 address as a dotted quad, an
// IPv6 address in brackets in its RFC 5952 text (no zone, not
// IPv4-mapped), a port from 1 to 65535 and not the scheme's default, and
// no userinfo, path (not even "/"), query, fragment or percent-escape; a
// checked origin is canonical, so the API compares origins as strings.
// Another spelling of an origin, an IPv4 address written as a browser
// reads it (127.1, 0x7f.0.0.1, 2130706433) included, is refused with the
// one to write by its parts ("server.api.cors.origins[0]: write it as
// scheme http, host 127.0.0.1, port 8090"); a host that ends in a number
// but is no IPv4 address is refused, as a browser refuses it. At most 16,
// none repeated ("origins[2]: repeats origins[0]"); * goes alone and not
// with credentials: true. methods lists only the API's methods (GET, HEAD,
// PUT, DELETE, POST), as written, none repeated. headers, the names a
// request may send, and expose_headers, the names a page may read, are RFC
// 7230 tokens, none repeated ignoring case; Authorization and
// X-Requested-By are allowed whatever headers holds. An empty or absent
// methods, headers or expose_headers is its default (the five methods;
// Authorization, If-Match, If-None-Match, Content-Type; ETag), and an
// absent max_age_sec is 600 (0 to 86400; 0 means a preflight is not
// cached); Server.Resolved fills them in, with lists of its own.
//
// The API and the start pass every error through logging.Scrub, and these
// read the same after it: none holds "://". A per-entry error quotes the
// value as written (spec.Quote), but for a value that may hold a secret or
// a URL, which it names "the value": a method or a header name with a ':',
// a '=' or white space after its first word (a pasted "Authorization:
// Bearer …"), and an origin with an '@' or "://". No other error quotes
// anything. The block holds no secret: Mask shows server.api.cors.headers
// as written, a list of names that the headers rule (Secrets) would
// otherwise hide, and that a write of the config editor's view would then
// store as the mask; the comments beside it go whole, as beside any
// headers key. Like every server key, a change needs a restart, and
// Server.Diff names the key ("server.api.cors.origins"), a reorder
// included.
//
// # The console
//
// server.api.console turns the embedded console on or off on both API
// listeners: a YAML bool, absent meaning true, the default. With false,
// "/", "/console" and "/console/…" are the API's, answered as any path no
// route has (a ".." path resolves as the API resolves any).
// Server.Resolved fills in the absent key, so absent and true are one
// value to Server.Diff; ConsoleOn reads it either way. A value that is no
// bool is refused as every bool key's is, a *SyntaxError that names its
// line. Like every server key, a change needs a restart, and Server.Diff
// names it ("server.api.console").
//
// # The docs
//
// server.api.docs turns /docs on or off on both API listeners. It is true
// by default. With false, /docs and every path under it answer as any
// unknown path of the API does, none of the docs' headers is sent, and
// the site is never built. A change takes effect at a restart
// (restart_required). The key is read as server.api.console is (R-DC12):
// a YAML bool, absent meaning true, which Server.Resolved fills in, so
// absent and true are one value to Server.Diff; DocsOn reads it either
// way; a value that is no bool is a *SyntaxError that names its line; and
// Server.Diff names a change ("server.api.docs"). The two switches are
// independent.
//
// # The vod section
//
// The vod section is a list of mounts, each a name and the absolute path of
// a directory: "vod: [{name: movies, path: /srv/media/movies}]" makes the
// files under /srv/media/movies stream inputs written movies://<path>. It
// is live, never restart_required. Parse checks it with vod.New and keeps
// the result in Parsed.Mounts (the zero Mounts without a section): at most
// vod.MaxMounts mounts; a name that matches ^[a-z][a-z0-9-]{0,31}$, is
// unique and is neither an input scheme nor reserved for one (vod.Reserved);
// a path that is absolute, clean, at most vod.MaxRootBytes long and, on
// Unix, neither is, contains nor lies inside /etc, /sys, /proc, /boot,
// /root, /dev or /run. That list is lexical, a guard against a typo and not
// a boundary: the boundary is that only an editor writes the config. It
// refuses /run/media/<user>/<disk>, where desktop Linux mounts removable
// disks, which must be bound elsewhere. Two mounts may share or nest
// directories. A bad entry is a top-level error ("vod[1].name: ...",
// "vod[0].path: ..."), which fails the parse, at start too, as a bad user
// does; no error quotes a path. Parse does not look at the directories: a
// missing one is a mount that is not available. The section holds no
// secret, and Mask leaves it as written.
//
// # The webhooks section
//
// The webhooks section (R-W7) is file_root and at most MaxWebhookTargets
// targets, each named by the users' name rule, unique, and either an http
// target (url: http or https, a host, no fragment; secret, headers,
// timeout_sec, batch_max, batch_wait_ms) or a file target (file: absolute,
// clean and strictly inside file_root; max_bytes, keep), never both: a
// field of the other kind is refused. Both kinds take events (declared
// types, <family>.* or *; absent, or *, is every event but the opt-in
// families, session.*), streams or except_streams (stream names, not both:
// the only streams whose events it gets, or the ones it does not), queue and
// max_attempts (1 to 1000, default 20: a batch that failed that many attempts
// is dropped). Zero means the default for every number, which
// Webhooks.Resolved fills in; there is no unlimited max_attempts. Headers are
// checked by spec.CheckHeaderMap, which also refuses Content-Type,
// User-Agent, X-Requested-By and every X-OpenStreamer- name. A mask left in
// a url, a secret or a header value is refused, and no error quotes a
// secret, a header value, a URL or a path. Two file targets may not name
// one file, nor one the other's rotation name (RotationNames). file_root
// is one of CheckPaths' directories, judged with the others at start and
// before every apply; it takes effect only at a restart, while the targets
// are applied live. Parse never looks at the file system for it.
//
// # The sessions section
//
// The sessions section (R-SE3) has these keys, each optional:
// token_secret, the HMAC key play tokens are signed with ("" or 16 to 256
// bytes of 0x21 to 0x7E, never the mask); idle_timeout_sec, after which a
// viewer that asked for nothing is gone (5 to 3600, 0 is 30);
// trusted_proxies, the CIDRs whose X-Forwarded-For is read for a client's
// address on the HTTP outputs (R-SE19: at most MaxTrustedProxies, each an
// address and a length with no bit set past it, not IPv4-mapped, no
// repeat); and max_token_ttl_sec, the longest token the API mints (1 to
// 86400, 0 is 86400). Sessions.Resolved fills in the defaults. Its player
// limits, max_players_per_stream, max_players_per_address and max_players,
// are each at least 1 or -1 for none, and 0 is refused; an absent one stays
// nil, since the default of internal/sessions leaves HTTP-TS without a
// limit, and a value holds it too. The section is applied without a
// restart, and Server.Diff never names it. A stream
// with outputs.play_auth in a config without a token_secret is an error of
// that stream's entry ("streams[0] (cam): line 7: outputs.play_auth: needs
// sessions.token_secret"), skipped at the start as an entry that fails
// Validate is. No error quotes the secret.
//
// # The dvr section
//
// The dvr section has one key, dir: the directory the recordings are kept
// in. Absent or "", DVR is off and a stream's dvr key records nothing. When
// set it must hold no control character (Unicode Cc, a line or paragraph
// separator or a bidirectional control: "dvr.dir: the directory holds a
// control byte") and be absolute, clean and not the root ("dvr.dir: the
// directory must be an absolute path", "... must be clean", "... must not
// be /"), errors that never quote the path and that fail the parse, at
// start too. It is one of CheckPaths' directories, judged with the others
// at start and before every apply, and it takes effect only at a restart:
// DVR.Diff names the key, and the server reports it in restart_required.
// Retention is a stream's, not the section's: any other key under dvr is
// a SyntaxError. Parse never looks at the file system for it. The section
// holds no secret, and Mask leaves it as written.
//
// # The templates section
//
// The templates section (M6.5's R-TP5) is at most spec.MaxTemplates
// entries, each a spec.Template: a name (spec.ValidName, unique among the
// templates; it may equal a stream's), the units a stream has (inputs,
// layout, audio_language, transcode, thumbnail, dvr, live, outputs,
// playback_policy), and, for
// auto-publish, prefixes, publish_auth and max_streams. A stream names one
// with its template key, and runs resolved: spec.Resolve fills each unit
// the stream leaves out from the template's (X13). Parsed.Resolved does
// it; Doc.Streams and Doc.Templates stay as written, and nothing here
// stores the resolved form.
//
// checkTemplates checks the entries before the streams, in the order of
// R-TP5: the entry's strict decode and spec.Template.ValidateWith (each
// unit by its own rules; with prefixes, exactly one publish:// input, no
// listen input, as Options.Listens tells, and no push); publish_auth and
// max_streams need prefixes; an open template (prefixes without
// publish_auth) needs max_streams from 1 to spec.MaxStreams; a repeated
// name; a prefix that overlaps another kept template's or a protocol's
// app (server.rtmp.app, server.rtsp.app, server.srt.app, as resolved);
// publish_auth, and a prefix template's outputs.play_auth, need
// sessions.token_secret; and a runtime stream of the template alone
// (probe-x) must pass spec.Stream.Validate. Each error names its entry
// ("templates[0] (cams).max_streams: an open template needs a cap (1 to
// 1000)"), and an entry with any is left out. Then each stream is checked
// resolved against the template it names: an unknown name is refused
// (streams[3] (cam): line 41: template: no template named "camz", the
// entry's line before the text), so a config that removes a template some
// stream names fails, and a stream naming an entry that was left out is
// told so (streams[3] (cam): line 41: template: cams was left out). The
// cross-unit rules (1 to 8 inputs, a watermark or encoded audio needing
// renditions, play_auth and a publish:// input needing the token secret)
// are checked on the resolved stream, and so is an RTMP listen input whose
// app (Options.ListenApp) overlaps a kept template's prefix: while its
// reader is not registered a publish to its path would reach the prefix
// route, its key a runtime stream's name. A template's secrets are masked by
// Mask's rules like a stream's, and resolved by Unmask against the stored
// template of the same name. The section holds no path, is applied without
// a restart, and has no route of its own: it is edited with the whole
// config.
//
// # The policies section
//
// The policies section (v2.0.1) is at most spec.MaxPolicies entries, each
// a spec.Policy: a code (spec.ValidPolicyCode, unique among the policies),
// a name and a description for people, require_token and the write-only
// token_secret, and the allow and deny lists of addresses, countries and
// user agents, and allowed_domains. checkPolicies checks the entries
// before the templates: the entry's strict decode and
// spec.Policy.Validate (each field by its own rules, and the compact JSON
// encoding at most spec.MaxPolicyBytes); a repeated code; a country rule
// needs sessions.geoip_db, and require_token the policy's token_secret or
// sessions.token_secret. Each error names its entry ("policies[0]
// (geo).allow_countries: needs sessions.geoip_db"), and an entry with any
// is left out, as are the entries past spec.MaxPolicies (one error). A
// template's and a stream's own playback_policy must name a kept policy
// ("streams[3] (cam): line 41: playback_policy: no policy named "geo"",
// or "… geo was left out"); a stream that inherits its template's needs
// no check of its own. Parse does no I/O for the GeoIP DB: the server
// reads it. A policy's token_secret is masked by Mask and resolved by
// Unmask against the stored policy of the same code (resolvePolicies).
// SetPolicy and DeletePolicy edit the section's node tree as SetStream and
// DeleteStream do the streams'. The section holds no path and is applied
// without a restart.
//
// # No path inside another
//
// CheckPaths, which the server runs at start (a failure fails the start)
// and before every apply (nothing is applied), refuses a config in which
// one of its paths lies in another: each vod mount, server.assets_dir,
// webhooks.file_root and dvr.dir (directories), server.tls.cert_file,
// server.tls.key_file and the config file itself (files). Each path is
// made absolute and cleaned, lexically,
// and every pair in which a directory equals or contains the other path is
// an error that names the two keys and what to move, never a path, since
// the errors are shown to every viewer: "vod[0].path and server.assets_dir:
// one contains the other (move one directory out of the other)", or "(move
// one of them)" for two equal paths. The check is lexical and of bytes: a
// symlink or a bind mount that reaches one path from another is not seen,
// and on a case-insensitive file system two spellings of one directory
// that differ in case are taken for two. Two vod
// mounts are exempt; two files never fail. The check applies without a
// vod section too: a server whose assets_dir holds the config file or a
// TLS file does not start until the file or the assets are moved. The
// paths it compares come from one function, pathsOf, which a later
// section that names a path extends with one entry.
//
// # Editing
//
// SetStream and DeleteStream edit one stream through the YAML node tree
// and re-encode the whole document. That round trip keeps the order of
// keys and entries and the head comments (the lines above a key or an
// entry), but loses the rest of the layout: blank lines are dropped,
// sequences and mappings are re-indented to 2 spaces, the spacing before a
// line comment is normalised, and the comments inside the replaced entry,
// including a line comment on its name, are lost. Only a text already in
// the library's own formatting comes back byte for byte outside the edited
// entry. A whole-config write never goes through a node: File.Write writes
// the exact bytes it is given.
//
// # Secrets
//
// The file holds every secret in clear; no API response does. Mask is the
// text as a response shows it: in every scalar, keys and values, each
// URL-shaped token is shown as redact.URL shows it, a scalar holding a
// token that does not parse is shown as the bare mask ("xxxxx"; in a
// stream's title, description and tags the token alone is), every
// scalar under an srt_passphrase or a token_secret key (in any case,
// whatever its value's shape) is the mask unless it is empty, a !!binary
// scalar is the mask, and in comments the URLs are redacted as a log line
// is and whatever follows "srt_passphrase:", "token_secret:" or either with
// '=' on a line is the mask, as is a line comment beside either; a key
// after a '.', as in "# sessions.token_secret: ...", is one too, and a key
// glued to a word by a letter, a digit or a '_' ("my_token_secret") is
// none. Under a headers key (in any case) every value is the mask and the
// names of its mapping are shown (server.api.cors.headers, a list of
// names, excepted: CORS), and a comment on the key's line, beside
// it, after a flow mapping or after its opening brace, is the mask whole;
// in a comment, what follows "headers:" or "headers=" on a line is the
// mask, and so is the value of a line that is one "name: value" or "name =
// value" pair, commented out once or more, whose name, without a '_', holds
// a '-', is Cookie, or reads as a credential's (redact.SecretName, the bare
// "key" excepted): a commented-out header, and "# password: ..." or
// "# token = ..." with it. A '#' that starts no comment, as in a URL's
// fragment, starts no such pair. A commented-out header whose name is one
// plain word ("# Accept: ..."), one in a commented-out flow mapping
// ("# {X-Key: ...}") and a value on a comment line of its own are shown. A
// token runs to the next ASCII white space, as in a log line, and is judged
// both as that and cut at white space that is not ASCII: a secret that
// holds such white space is hidden whole, and so is a URL glued to another
// by it. A token longer than 4 KiB is not read and is hidden whole. A value
// that starts with a URL is then judged whole as well, spaces and all, as
// the server and the stream API read it: a secret that holds a space is
// hidden to its end, and the value shown is what the stream API shows, so
// its mask comes back on a write. Under a url key a value that is no URL as
// a whole is the bare mask, as the stream API shows it. A comment's line is
// judged the same way from each URL to its end, which takes the words after
// an RTMP URL or a query secret with it, and a line ends at a token that
// cannot be read. A user's password, which holds a hash, is masked as every
// key of secretKeys is, and a hash in a comment (redact.Hashes) wherever it
// stands.
// Unmask is the way back for a write: in each stream entry, an
// inputs[i].url, an outputs.push[j].url or an outputs.srt_passphrase that
// holds the mask takes the value the stored entry of the same name holds
// for it (spec.KeepSecrets, and spec.KeepPushes, which goes by a target's
// name first), and a mask that stands for no one stored
// secret is refused, naming the field and never a value. A template entry
// is resolved the same way against the stored template of its name, and
// refused as "templates[0] (cams).outputs.srt_passphrase: …". A value of an
// inputs[i].headers mapping that is the mask takes the stored header of
// that name, which only a stored input of the same stream name and the
// same URL holds (spec.KeepHeaders): the mask does not survive a change of
// the URL. A sessions.token_secret that is the mask takes the stored
// one, and is refused as "sessions.token_secret: holds the redaction mask
// and no secret is stored; send the real value" when none is stored. A
// user's password that is the mask takes the hash stored under the user's
// name, wherever either stands in its list; a name that holds none, or two
// different ones, is refused as `users[1].password: user "eve": holds the
// redaction mask and no password hash is stored for that name; send the
// real value`. A mask anywhere else is not resolved: a comment, or a URL
// under another key, is stored as it was sent.
//
// Both work on the bytes. A scalar is replaced where it is written and
// everything else is copied, so a text with nothing to hide is returned
// as it is, and Unmask(Mask(t), t) is t. Each decodes its result and
// compares it with the node tree it wanted; a scalar that cannot be
// replaced in place (one with an escape, an anchor or a tag, a folded or
// multi-line one) sends the whole document through the node tree instead,
// with the loss of layout described under Editing. Mask also searches the
// bytes of what it returns, because the parser drops some comments: a
// URL-shaped token there that still has something to hide re-encodes the
// document, which drops those comments, and Mask returns an error rather
// than a text that holds one. In the bytes a token is judged without the
// quotes, commas and brackets that close it, a double-quoted scalar by its
// value, and what follows a '#' inside a token by itself, since a comment
// may start there. A text whose bytes still fail after one re-encoding (a
// URL as a mapping key, read together with the colon after it) is encoded
// once more with its URLs in double quotes. A text in UTF-16 is always
// re-encoded, also when it holds no secret: its bytes cannot be searched,
// and what comes back is UTF-8. Mask does not depend on the
// text passing Parse: anchors, aliases, merge keys and entries the lenient
// start skipped are masked like everything else.
//
// ETag is the config's entity tag: a tag keyed per process (redact.Tag),
// not a hash of the text, which beside a masked text would let a guess of
// a secret be tested offline. It changes when the server restarts.
//
// # The file
//
// File reads the file, refuses it on Unix when its mode has any group or
// other bit, writes it atomically (a temp file in the same directory,
// fsync, rename, fsync of the directory) and remembers the SHA-256 of the
// text it last loaded, wrote or adopted. A write finds the file changed on
// disk by that hash and is refused with ErrStale until a reload adopts the
// text, so neither the API nor a hand edit silently overwrites the other.
package config
