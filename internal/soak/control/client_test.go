package control

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

func TestClientPending(t *testing.T) {
	ctx, c := context.Background(), &Client{}
	for name, call := range map[string]func(){
		"NewClient":     func() { NewClient("http://127.0.0.1:1", soak.User{}) },
		"Warm":          func() { _ = c.Warm(ctx) },
		"Get":           func() { _, _, _ = c.Get(ctx, "/healthz") },
		"PutStream":     func() { _, _ = c.PutStream(ctx, spec.Stream{}) },
		"DeleteStream":  func() { _ = c.DeleteStream(ctx, "s-churn") },
		"Config":        func() { _, _, _ = c.Config(ctx) },
		"PutConfig":     func() { _, _ = c.PutConfig(ctx, nil, "") },
		"Reload":        func() { _ = c.Reload(ctx) },
		"StreamStatus":  func() { _, _ = c.StreamStatus(ctx, "s-fo") },
		"Mint":          func() { _, _, _ = c.Mint(ctx, "abr-sw", "soak-kick-1", time.Hour) },
		"PutVOD":        func() { _ = c.PutVOD(ctx, "soak", "loop.mp4", strings.NewReader("")) },
		"PutAsset":      func() { _ = c.PutAsset(ctx, "mark.png", nil) },
		"Sessions":      func() { _, _ = c.Sessions(ctx) },
		"Kick":          func() { _ = c.Kick(ctx, "1") },
		"PutPolicy":     func() { _, _ = c.PutPolicy(ctx, spec.Policy{}) },
		"PolicyRefused": func() { _, _ = c.PolicyRefused(ctx, "soak-rules") },
		"Activate":      func() { _, _ = c.Activate(ctx, "s-fo", 1) },
	} {
		require.PanicsWithValue(t, errPending, call, name)
	}
}
