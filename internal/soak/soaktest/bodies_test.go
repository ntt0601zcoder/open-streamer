package soaktest_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// The documents of the four routes, as internal/api writes them.
type (
	sessionList struct {
		Sessions []sessions.Record `json:"sessions"`
		Total    int               `json:"total"`
	}
	streamList struct {
		Streams []spec.Stream        `json:"streams"`
		Runtime []stream.RuntimeInfo `json:"runtime"`
	}
	statusDoc struct {
		stream.Status
		Since *time.Time `json:"since"`
	}
	statusList struct {
		Streams []statusDoc `json:"streams"`
	}
	policyList struct {
		Policies []spec.Policy `json:"policies"`
	}
)

// decode reads the fixture strictly into the server's own types and checks
// that the server would write it with exactly these bytes.
func decode[T any](t *testing.T, name string) T {
	t.Helper()
	body := soaktest.Body(name)
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var doc T
	require.NoError(t, dec.Decode(&doc))
	again, err := json.Marshal(doc)
	require.NoError(t, err)
	assert.Equal(t, string(again)+"\n", string(body))
	return doc
}

func TestBodies(t *testing.T) {
	t.Run("sessions", func(t *testing.T) {
		doc := decode[sessionList](t, "sessions.json")
		assert.Len(t, doc.Sessions, doc.Total)
		kinds, ids := map[string]bool{}, 0
		for _, s := range doc.Sessions {
			assert.Len(t, s.ID, 32)
			if s.TokenKind == "" {
				assert.Nil(t, s.TokenExpiresAt)
				continue
			}
			kinds[s.TokenKind] = true
			assert.NotNil(t, s.TokenExpiresAt, "a verified token's session has its expiry")
			if s.TokenID != "" {
				ids++
				assert.Equal(t, "server", s.TokenKind)
			}
		}
		assert.Equal(t, map[string]bool{"server": true, "policy": true}, kinds)
		assert.Positive(t, ids)
	})
	t.Run("streams", func(t *testing.T) {
		doc := decode[streamList](t, "streams.json")
		for _, s := range doc.Streams {
			assert.Equal(t, s, s.Redacted(), "%s is masked", s.Name)
		}
		assert.NotEmpty(t, doc.Runtime)
		body := string(soaktest.Body("streams.json"))
		assert.Contains(t, body, `passphrase=xxxxx"`)
		assert.Contains(t, body, `"headers":{"Authorization":"xxxxx"}`)
	})
	t.Run("status", func(t *testing.T) {
		doc := decode[statusList](t, "status.json")
		list := decode[streamList](t, "streams.json")
		configured := map[string]spec.Stream{}
		for _, s := range list.Streams {
			configured[s.Name] = s
		}
		assert.Len(t, doc.Streams, len(list.Streams)+len(list.Runtime), "the two fixtures show one server")
		var targets []string
		messages, pinned, renditions := 0, 0, 0
		for _, s := range doc.Streams {
			for i, u := range s.Inputs {
				shown := spec.Stream{Inputs: []spec.Input{{URL: u}}}.Redacted().Inputs[0].URL
				assert.Equal(t, shown, u, "%s is masked", s.Name)
				if c := configured[s.Name]; len(c.Inputs) > 0 { // else its template's
					assert.Equal(t, c.Inputs[i].URL, u, s.Name)
				}
			}
			require.Len(t, s.InputStats, len(s.Inputs), s.Name)
			for _, in := range s.InputStats {
				messages += len(in.Errors)
			}
			if s.PinnedInput >= 0 {
				pinned++
			}
			renditions += len(s.Renditions)
			for _, p := range s.Pushes {
				assert.Equal(t, p.Target, redact.URL(p.Target))
				targets = append(targets, p.Target)
			}
		}
		require.Len(t, targets, 1)
		assert.True(t, strings.HasSuffix(targets[0], "?user=soak-pub&pass=xxxxx"), targets[0])
		assert.Equal(t, 1, messages)
		assert.Positive(t, pinned)
		assert.Positive(t, renditions)
	})
	// A status counts the play sessions of each output that is on.
	t.Run("session counts", func(t *testing.T) {
		live := map[string]int{}
		for _, s := range decode[sessionList](t, "sessions.json").Sessions {
			if s.Direction == sessions.DirPlay {
				live[s.Stream+" "+string(s.Output)]++
			}
		}
		shown := map[string]int{}
		for _, s := range decode[statusList](t, "status.json").Streams {
			for output, n := range s.Sessions {
				if n > 0 {
					shown[s.Name+" "+output] = n
				}
			}
		}
		assert.NotEmpty(t, live)
		assert.Equal(t, live, shown, "the two fixtures show one server")
	})
	t.Run("policies", func(t *testing.T) {
		for _, p := range decode[policyList](t, "policies.json").Policies {
			assert.Equal(t, p, p.Redacted(), p.Code)
		}
		assert.Contains(t, string(soaktest.Body("policies.json")), `"token_secret":"xxxxx"`)
	})
	// The config is what config.Mask makes of a config the server takes:
	// with a value put back under each mask it parses, and Mask of that is
	// the fixture again.
	t.Run("config", func(t *testing.T) {
		body := soaktest.Body("config.yaml")
		masked, err := config.Mask(body)
		require.NoError(t, err)
		assert.Equal(t, string(body), string(masked))
		assert.NotContains(t, string(body), "pbkdf2")

		hash := auth.Hash{Iterations: auth.Iterations, Salt: make([]byte, auth.SaltBytes), Key: make([]byte, auth.KeyBytes)}.String()
		stored := strings.ReplaceAll(string(body), "password: "+redact.Mask, "password: "+hash)
		assert.Equal(t, 2, strings.Count(stored, hash))
		stored = strings.ReplaceAll(stored, redact.Mask, "fixture-secret-0001")
		doc, err := config.Parse([]byte(stored), config.Options{})
		require.NoError(t, err)
		for _, s := range decode[streamList](t, "streams.json").Streams {
			i := slices.IndexFunc(doc.Doc.Streams, func(c spec.Stream) bool { return c.Name == s.Name })
			require.GreaterOrEqual(t, i, 0, "%s is in the config", s.Name)
			assert.Equal(t, s, doc.Doc.Streams[i].Redacted(), "the two fixtures show one server")
		}
		masked, err = config.Mask([]byte(stored))
		require.NoError(t, err)
		assert.Equal(t, string(body), string(masked))
	})
	t.Run("copies", func(t *testing.T) {
		soaktest.Body("config.yaml")[0] = '#'
		assert.NotEqual(t, byte('#'), soaktest.Body("config.yaml")[0])
		assert.Panics(t, func() { soaktest.Body("none.json") })
	})
}
