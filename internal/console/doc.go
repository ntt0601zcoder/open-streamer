// Package console serves the web console that is embedded in the server (M6b, R-CN2, R-CN3).
//
// The console is built in its own repository. A release build is committed here under site/ and
// pinned by console.lock, four "key value" lines in this order:
//
//	version v2.0.0          ("dev" for a site installed by osconsolesync -from-dir)
//	url     <the release tarball's URL>   ("-" for dev)
//	sha256  <hex of the tarball>          ("-" for dev)
//	tree    <TreeHash of site/>
//
// The tree hash is the SHA-256 of one line "<hex sha256 of file>  <path>\n" per regular file,
// with paths relative to site/, no "./" prefix, sorted bytewise. Inside site/ it is
//
//	LC_ALL=C find . -type f -printf '%P\0' | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum
//
// TestSiteMatchesLock proves the committed tree is the locked one. The committed site is console
// v2.0.0; a dev lock is never committed, and CI's console-embed job refuses any lock that is not a
// release (osconsolesync -check -require-release).
//
// Handler serves the site on the API listener: "/" redirects to "/console/", "/console" to
// "/console/", "/console/" is index.html, "/console/config.json" is generated, and every other
// "/console/<file>" is a file of the site. It answers GET and HEAD only, logs nothing, lists no
// directory and never serves a dot path (".vite/", ".gitkeep") or index.html for a missing file.
// Every response carries the security headers of R-CN19.
package console
