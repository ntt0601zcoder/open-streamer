package soak

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Layout is where the soaked server is installed.
type Layout struct{ ConfigFile, TLSDir, StateDir, MediaDir string }

// bundleDir is where the docs install the transcoder's bundle.
const bundleDir = "/usr/local/lib/openstreamer"

// InstallLayout is the layout of the install guide.
func InstallLayout() Layout {
	return Layout{
		ConfigFile: "/etc/openstreamer/openstreamer.yaml",
		TLSDir:     "/etc/openstreamer/tls",
		StateDir:   "/var/lib/openstreamer",
		MediaDir:   "/srv/media",
	}
}

// Under is the same layout below root, which the rehearsal runs from.
func (l Layout) Under(root string) Layout {
	return Layout{
		ConfigFile: filepath.Join(root, l.ConfigFile),
		TLSDir:     filepath.Join(root, l.TLSDir),
		StateDir:   filepath.Join(root, l.StateDir),
		MediaDir:   filepath.Join(root, l.MediaDir),
	}
}

// Paths are the layout's paths that no record may hold: its four, the
// config file's directory, and the directory of the transcoder's bundle. An
// empty field gives none.
func (l Layout) Paths() []string {
	var out []string
	for _, p := range []string{l.ConfigFile, l.TLSDir, l.StateDir, l.MediaDir} {
		if p != "" {
			out = append(out, p)
		}
	}
	if l.ConfigFile != "" {
		out = append(out, filepath.Dir(l.ConfigFile))
	}
	return append(out, bundleDir)
}

// Images are the container images of the soak, each repo:tag@sha256:digest.
type Images struct{ FFmpeg, MediaMTX, Playwright string }

// PinnedImages are the images the soak runs. They are pinned here and
// nowhere else.
func PinnedImages() Images {
	return Images{
		FFmpeg:     "linuxserver/ffmpeg:8.0.1@sha256:c72eaf699cb104e84c5292ee9b2a65bf3110738dec113d7cfcef02d7bc21b056",
		MediaMTX:   "bluenviron/mediamtx:1.21.3@sha256:59e43552f3be43695b70c19424dc2a42fcec18075f88d91561a24ac5d70a586c",
		Playwright: "mcr.microsoft.com/playwright:v1.65.1-noble@sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579",
	}
}

// User is a user of the server's API.
type User struct{ Name, Password string }

// Plan is what one soak runs. It holds no secret.
type Plan struct {
	Version      string // the soaked server's
	APIHost      string // an IP address, never with a port
	Ports        Ports
	Layout       Layout
	Images       Images
	NVENC        bool
	SourceHeight int
	Streams      []string // the configured streams that run
	VODSeconds   int      // the length of loop.mp4; short.mp4 is always ShortVODSeconds

	// Set when a release archive is unpacked. ReleaseDir is its top
	// directory.
	Archive, ArchiveSHA256, ReleaseDir string
}

// GuardPaths are the paths that no record of a run of p may hold: the
// layout's, and the release's directory when there is one.
func (p Plan) GuardPaths() []string {
	out := p.Layout.Paths()
	if p.ReleaseDir != "" {
		out = append(out, p.ReleaseDir)
	}
	return out
}

// The two files that Save writes.
const (
	planFile = "plan.json"
	planEnv  = "plan.env"
)

// LoadPlan reads the plan.json of a data directory. It refuses a key that
// Plan does not have, since the file is edited by hand.
func LoadPlan(dir string) (Plan, error) {
	b, err := os.ReadFile(filepath.Join(dir, planFile))
	if err != nil {
		return Plan{}, fmt.Errorf("soak: read %s: %w", planFile, pathless(err))
	}
	var p Plan
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Plan{}, fmt.Errorf("soak: decode %s: %w", planFile, err)
	}
	if dec.More() {
		return Plan{}, fmt.Errorf("soak: decode %s: more than one value", planFile)
	}
	return p, nil
}

// Save writes plan.json and plan.env into a data directory, both with mode
// 0600. plan.env holds what the root scripts read, one key=value a line.
func (p Plan) Save(dir string) error {
	env, err := p.env()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("soak: encode %s: %w", planFile, err)
	}
	if err := writePrivate(filepath.Join(dir, planFile), append(b, '\n')); err != nil {
		return fmt.Errorf("soak: write %s: %w", planFile, err)
	}
	if err := writePrivate(filepath.Join(dir, planEnv), env); err != nil {
		return fmt.Errorf("soak: write %s: %w", planEnv, err)
	}
	return nil
}

// env is the text of plan.env.
func (p Plan) env() ([]byte, error) {
	nvenc := "0"
	if p.NVENC {
		nvenc = "1"
	}
	var b strings.Builder
	for _, kv := range [][2]string{
		{"version", p.Version},
		{"nvenc", nvenc},
		{"archive", p.Archive},
		{"archive_sha256", p.ArchiveSHA256},
		{"api", net.JoinHostPort(p.APIHost, strconv.Itoa(p.Ports.API))},
	} {
		if strings.ContainsAny(kv[1], "\r\n") {
			return nil, fmt.Errorf("soak: write %s: the value of %s holds a line break", planEnv, kv[0])
		}
		b.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	return []byte(b.String()), nil
}

// writePrivate replaces a file, whose mode is then 0600, in one rename. Its
// errors name no path.
func writePrivate(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".tmp-*") // mode 0600
	if err != nil {
		return pathless(err)
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return pathless(err)
	}
	return nil
}

// pathless is the cause of a file error, without the path it names.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}
