// Package static serves the files of an immutable fs.FS over HTTP. It holds what the embedded
// console (M6b, R-CN3, R-CN19) and the documentation site (M6c) serve alike.
//
// Path maps the part of a URL path after the caller's prefix to a file name. It refuses an empty,
// "." or ".." segment, any segment beginning with "." (".vite/", ".gitkeep"), a trailing slash (a
// directory) and a path that is not clean, so no name leaves the FS and no directory is listed.
//
// Files serves the regular files of one FS. Each file is read, hashed and, when its extension is
// text (.html, .js, .css, .json, .svg, .txt), gzipped at best compression once, on first use, and
// kept: the FS must not change. The Content-Type comes from the package's own table, so a host's
// MIME database never changes what is served; an unknown extension is application/octet-stream.
// The ETag is the quoted hex of the first 8 bytes of the SHA-256 of the file, with "-gz" before the
// closing quote for the gzip form. A text file carries "Vary: Accept-Encoding" and is sent gzipped
// when Accept-Encoding lists gzip with a non-zero q. Conditional requests and HEAD are
// http.ServeContent's. A missing file, a directory or a read error writes nothing and reports
// false, so the caller answers it; nothing here logs.
//
// SetSecurityHeaders sets R-CN19's response headers around the caller's Content-Security-Policy.
package static
