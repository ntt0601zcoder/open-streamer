package control

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// caDataDir is a data directory with what Setup uploads.
func caDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"vod/loop.mp4": "the loop", "vod/short.mp4": "short", "assets/mark-a.png": "image a", "assets/mark-b.png": "image b",
	} {
		name = filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o700))
		require.NoError(t, os.WriteFile(name, []byte(text), 0o600))
	}
	return dir
}

// caWrites are the writes that an API got, each "METHOD path", sorted.
func caWrites(api *soaktest.API) []string {
	var out []string
	for _, r := range api.Requests() {
		if r.Method != http.MethodGet {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return slices.Sorted(slices.Values(out))
}

func TestSetupIdempotentAndReloads(t *testing.T) {
	api, dir, ctx := caNewServer(t), caDataDir(t), context.Background()
	require.NoError(t, Setup(ctx, api.editor(), dir))
	require.Equal(t, "the loop", string(api.file("vod/loop.mp4")))
	require.Equal(t, "short", string(api.file("vod/short.mp4")))
	require.Equal(t, "image a", string(api.file("asset/mark.png")))
	last := api.Requests()[len(api.Requests())-1]
	require.Equal(t, "/api/v1/reload", last.Path, "the streams that miss a file are tried again once it is there")

	require.NoError(t, Setup(ctx, api.editor(), dir))
	require.Equal(t, []string{
		"POST /api/v1/reload", "POST /api/v1/reload",
		"PUT /api/v1/assets/mark.png",
		"PUT /api/v1/vod/soak/files/loop.mp4", "PUT /api/v1/vod/soak/files/short.mp4",
	}, caWrites(api.API))
}

func TestSetupKeepsAndReplaces(t *testing.T) {
	api, dir, ctx := caNewServer(t), caDataDir(t), context.Background()
	api.mu.Lock()
	api.files["asset/mark.png"] = []byte("image b") // asset-refresh left it there
	api.files["vod/loop.mp4"] = []byte("of another length")
	api.files["vod/short.mp4"] = []byte("short")
	api.mu.Unlock()
	require.NoError(t, Setup(ctx, api.editor(), dir))
	require.Equal(t, "image b", string(api.file("asset/mark.png")))
	require.Equal(t, "the loop", string(api.file("vod/loop.mp4")))
	require.Equal(t, []string{"POST /api/v1/reload", "PUT /api/v1/vod/soak/files/loop.mp4"}, caWrites(api.API))
}

func TestSetupFails(t *testing.T) {
	ctx := context.Background()
	for _, missing := range []string{"vod/loop.mp4", "vod/short.mp4", "assets/mark-a.png"} {
		api, dir := caNewServer(t), caDataDir(t)
		require.NoError(t, os.Remove(filepath.Join(dir, missing)))
		err := Setup(ctx, api.editor(), dir)
		require.ErrorIs(t, err, os.ErrNotExist, missing)
		require.NotContains(t, err.Error(), dir)
		require.NotContains(t, caWrites(api.API), "POST /api/v1/reload")
	}
	api, dir := caNewServer(t), caDataDir(t)
	var ae *APIError
	require.ErrorAs(t, Setup(ctx, NewClient(api.URL, soak.User(soaktest.Viewer)), dir), &ae)
	require.Equal(t, http.StatusForbidden, ae.Status)
	for _, route := range []string{"GET /api/v1/assets", "GET /api/v1/vod/{mount}/files"} {
		h := map[string]http.HandlerFunc{
			"GET /api/v1/assets":            func(w http.ResponseWriter, _ *http.Request) { caJSON(w, 200, map[string]any{}) },
			"GET /api/v1/vod/{mount}/files": func(w http.ResponseWriter, _ *http.Request) { caJSON(w, 200, map[string]any{}) },
		}
		delete(h, route)
		api := soaktest.NewAPI(t, h)
		require.ErrorAs(t, Setup(ctx, NewClient(api.URL, soak.User(soaktest.Editor)), dir), &ae, route)
	}
}
