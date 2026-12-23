package soak

import (
	"encoding/base64"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuardKnownSecrets(t *testing.T) {
	const secret = "k3y+secret/value 0001"
	basic := base64.StdEncoding.EncodeToString([]byte("u:" + secret))
	g := NewGuard(InstallLayout().Paths(), secret, basic, "")
	for _, text := range []string{
		"x" + secret + "x", "?token=" + url.QueryEscape(secret) + "&a=b", "/live/" + url.PathEscape(secret) + "/x", "Authorization: Basic " + basic,
	} {
		require.Contains(t, g.Find([]byte(text)), "secret", text)
		require.Contains(t, g.FindBody([]byte(text)), "secret", text)
		require.Equal(t, ErrGuard, g.Check([]byte(text)))
	}
	clean := []byte(`{"k":"progress","Progress":{"Row":"play-token"}}`)
	require.Empty(t, g.Find(clean))
	require.NoError(t, g.Check(clean))
	require.Empty(t, g.FindBody([]byte(secret), "secret"), "an allowed kind is left out")
	require.Empty(t, NewGuard(nil).Find([]byte(secret)))
	require.Empty(t, NewGuard([]string{""}, "").layout, "an empty path would be in every text")
}

func TestGuardForgetsTokens(t *testing.T) {
	now := t0
	g := NewGuard(nil)
	g.now = func() time.Time { return now }
	g.Add("tok3n", t0.Add(2*time.Hour))
	g.Add("", t0.Add(2*time.Hour))
	require.Equal(t, []string{"secret"}, g.Find([]byte("a tok3n")))
	require.Empty(t, g.Find([]byte("a t0ken")))
	now = t0.Add(4 * time.Hour)
	require.Equal(t, []string{"secret"}, g.Find([]byte("a tok3n")))
	now = now.Add(time.Second)
	require.Empty(t, g.Find([]byte("a tok3n")))
	require.Empty(t, g.tokens)
}

// TestGuardConcurrent: the scheduler adds tokens while the ledger, the feed
// and the receiver look for them.
func TestGuardConcurrent(t *testing.T) {
	g := NewGuard(nil, "fixed")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			tok := "token-" + strings.Repeat("x", i)
			g.Add(tok, time.Now().Add(time.Hour))
			assert.NotEmpty(t, g.Find([]byte(tok))) // not require: FailNow is for the test's own goroutine
		})
	}
	wg.Wait()
}
