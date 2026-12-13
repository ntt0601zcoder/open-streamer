package docs_test

// The end of the stubs (M6c Task 22): Task 3 committed a stub for every page
// of the site, and the later tasks wrote them. Once M6c is done, no page of
// the site is a stub.

import "testing"

// stubProblems names each of pages whose front matter sets stub: true.
func stubProblems(pages []page) []string {
	var out []string
	for _, p := range pages {
		if isStub(p) {
			out = append(out, p.path+": the page is still a stub (stub: true)")
		}
	}
	return out
}

// TestNoStubs: no page of the site has stub: true.
func TestNoStubs(t *testing.T) {
	for _, msg := range stubProblems(loadPages(t)) {
		t.Error(msg)
	}

	// The check, on pages built for the purpose.
	written := page{path: "how-to/written.md", front: map[string]any{"title": "Written"}}
	off := page{path: "how-to/off.md", front: map[string]any{"stub": false}}
	stub := page{path: "how-to/stub.md", front: map[string]any{"stub": true}}
	if got := stubProblems([]page{written, off}); len(got) != 0 {
		t.Errorf("pages with no stub: got %q, want none", got)
	}
	if got := stubProblems([]page{written, stub, off}); len(got) != 1 || got[0] != "how-to/stub.md: the page is still a stub (stub: true)" {
		t.Errorf("one stub: got %q, want the one problem of how-to/stub.md", got)
	}
}
