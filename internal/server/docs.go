package server

import (
	"fmt"
	"io/fs"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite"
)

// docsOpenAPI is where the built site holds the API's OpenAPI document: the
// API reference page links it, and /docs/reference/openapi.json serves it.
const docsOpenAPI = "reference/openapi.json"

// isDocsPath reports whether the API listener's request path p is the
// documentation's (R-DC8): "/docs" (a redirect) and "/docs/…". Every other
// path, "/docsx" and "/Docs/" included, is not. p is the request's path as
// received, never cleaned: a "/docs/../api/…" stays the docs', which
// refuse it (a ".." segment is a 404 there).
func isDocsPath(p string) bool {
	return p == strings.TrimSuffix(docsite.EmbeddedRoot, "/") || strings.HasPrefix(p, docsite.EmbeddedRoot)
}

// buildDocs is the site /docs serves when Options.DocsSite is nil: the
// embedded sources of package docs, built for the server. docsite.Handler
// calls it at most once, on the first request that needs the site, so a
// server whose /docs nobody opens never builds it.
func buildDocs() (fs.FS, error) { return buildDocsFrom(docs.Source()) }

// buildDocsFrom builds the sources src as the server serves them: in
// embedded mode, with the API's OpenAPI document beside the API reference.
// It passes no version: the embedded pages never say one (R-DC8), since
// /docs asks for no login and the version is the viewer role's to read.
func buildDocsFrom(src fs.FS) (fs.FS, error) {
	site, err := docsite.Build(src, docsite.Options{
		Mode:  docsite.ModeEmbedded,
		Extra: map[string][]byte{docsOpenAPI: api.OpenAPIDocument()},
	})
	if err != nil {
		return nil, fmt.Errorf("server: docs: %w", err)
	}
	return site, nil
}
