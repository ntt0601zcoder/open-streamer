package control

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

const (
	setupMount = "soak"     // the VOD mount of the soak's files
	setupAsset = "mark.png" // the watermark of abr-nv
)

// Setup gives the server the files that the streams need, as the editor c,
// from the data directory dir: loop.mp4 and short.mp4 for the VOD mount,
// and the watermark image. It then reloads the config, so that a stream the
// start left stopped for want of a file is tried again.
//
// A file that the server holds stays as it is, so Setup can run at every
// start: a VOD file of the same size, and an image of either colour, since
// asset-refresh may have changed it.
func Setup(ctx context.Context, c *Client, dir string) error {
	var files struct {
		Entries []struct {
			Name string `json:"name"`
			Dir  bool   `json:"dir"`
			Size int64  `json:"size"`
		} `json:"entries"`
	}
	list := clientRequest{op: "list the VOD files", method: http.MethodGet, path: "/api/v1/vod/" + setupMount + "/files"}
	if _, err := c.ask(ctx, list, &files); err != nil {
		return err
	}
	held := map[string]int64{}
	for _, e := range files.Entries {
		if !e.Dir {
			held[e.Name] = e.Size
		}
	}
	for _, name := range []string{"loop.mp4", "short.mp4"} {
		size, ok := held[name]
		if !ok {
			size = -1
		}
		if err := setupVOD(ctx, c, filepath.Join(dir, "vod", name), name, size); err != nil {
			return err
		}
	}
	if err := setupMark(ctx, c, filepath.Join(dir, "assets", "mark-a.png")); err != nil {
		return err
	}
	return c.Reload(ctx)
}

// setupVOD uploads a file as name unless the server holds one of its size;
// held is that size, -1 for none.
func setupVOD(ctx context.Context, c *Client, file, name string, held int64) error {
	f, err := os.Open(file)
	if err != nil {
		return setupErr(name, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return setupErr(name, err)
	}
	if info.Size() == held {
		return nil
	}
	return c.PutVOD(ctx, setupMount, name, f)
}

// setupMark uploads the watermark's first image unless the server holds one.
func setupMark(ctx context.Context, c *Client, file string) error {
	var held struct {
		Assets []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if _, err := c.ask(ctx, clientRequest{op: "list the assets", method: http.MethodGet, path: "/api/v1/assets"}, &held); err != nil {
		return err
	}
	for _, a := range held.Assets {
		if a.Name == setupAsset {
			return nil
		}
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return setupErr(setupAsset, err)
	}
	return c.PutAsset(ctx, setupAsset, b)
}

// setupErr is a file error that names the file and not its path.
func setupErr(name string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return fmt.Errorf("control: setup: read %s: %w", name, err)
}
