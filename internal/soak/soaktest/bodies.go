package soaktest

import (
	"embed"
	"strconv"
)

//go:embed testdata/api
var bodies embed.FS

// Body returns a copy of a fixture body, what a clean server of the soak
// answers with every secret masked: "sessions.json", "streams.json",
// "status.json" and "policies.json" are the documents of
// /api/v1/sessions, /streams, /status and /policies, and "config.yaml" is
// the text of GET /api/v1/config. The five show one server. The config's
// paths are none of the soak's own layout, so a guard finds nothing in any
// body, whatever layout it was given. Any other name panics.
func Body(name string) []byte {
	b, err := bodies.ReadFile("testdata/api/" + name)
	if err != nil {
		panic("soaktest: no fixture body " + strconv.Quote(name))
	}
	return b
}
