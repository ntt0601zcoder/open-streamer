package server

import (
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip/geoiptest"
)

// geoText is a whole config whose sessions.geoip_db is path.
func geoText(path string) string {
	return strings.Replace(baseText(), "users:\n", "sessions:\n  geoip_db: "+path+"\n"+"users:\n", 1)
}

// geoDir is a new directory named secret-dir-123, which no error, log or
// response may name.
func geoDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secret-dir-123")
	require.NoError(t, os.Mkdir(dir, 0o700))
	return dir
}

// writeGeo writes a DB of nets at path, its mtime at moved past the one it
// had, so that an apply sees it changed whatever its size.
func writeGeo(t *testing.T, path string, nets map[string]string, mtime time.Time) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, geoiptest.Build(t, nets), 0o600))
	require.NoError(t, os.Chtimes(path, time.Time{}, mtime))
}

// countryOf is the answer of the DB in force for addr.
func (s *testServer) countryOf(addr string) (string, bool) {
	return s.geo.Load().Country(netip.MustParseAddr(addr))
}

func TestApplyGeoIPUnreadable(t *testing.T) {
	s := testConfig(t, nil)
	dir := geoDir(t)
	garbage := filepath.Join(dir, "garbage.mmdb")
	require.NoError(t, os.WriteFile(garbage, []byte("no MaxMind DB here"), 0o600))
	huge := filepath.Join(dir, "huge.mmdb")
	require.NoError(t, os.WriteFile(huge, nil, 0o600))
	require.NoError(t, os.Truncate(huge, geoip.MaxBytes+1)) // sparse: no disk used
	before := s.fileText()
	_, etag := s.ConfigText()

	for _, row := range []struct{ path, want string }{
		{filepath.Join(dir, "missing.mmdb"), "sessions.geoip_db: the file cannot be read"},
		{dir, "sessions.geoip_db: the file cannot be read"},
		{garbage, "sessions.geoip_db: not a MaxMind DB with country data"},
		{huge, "sessions.geoip_db: the file is larger than 268435456 bytes"},
	} {
		// The apply's own error: exactly the one entry.
		_, err := s.PutConfig(bg, []byte(geoText(row.path)), etag)
		var errs config.Errors
		require.ErrorAs(t, err, &errs, row.path)
		require.Len(t, errs, 1)
		assert.Equal(t, row.want, errs[0].Error())

		// Over the API: 422, and the body names no path.
		res := s.putConfig(geoText(row.path))
		require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		code, texts := apiError(t, res)
		assert.Equal(t, "invalid_config", code)
		assert.Equal(t, []string{row.want}, texts)
		assert.NotContains(t, res.body, "secret-dir-123")

		// Nothing is applied.
		_, now := s.ConfigText()
		assert.Equal(t, etag, now)
		assert.Equal(t, before, s.fileText())
		assert.Nil(t, s.geo.Load())
	}
	assert.NotContains(t, s.logs.String(), "secret-dir-123")
}

func TestApplyGeoIPLoadsAndSwaps(t *testing.T) {
	s := testConfig(t, nil)
	path := filepath.Join(geoDir(t), "geo.mmdb")
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeGeo(t, path, map[string]string{"10.0.0.0/8": "VN"}, base)

	res := s.putConfig(geoText(path))
	require.Equal(t, http.StatusOK, res.code, res.body)
	require.NotNil(t, s.geo.Load())
	got, ok := s.countryOf("10.1.2.3")
	assert.True(t, ok)
	assert.Equal(t, "VN", got)

	// The same size, another country: a reload reads the file again.
	writeGeo(t, path, map[string]string{"10.0.0.0/8": "DE"}, base.Add(time.Second))
	_, err := s.Reload(bg)
	require.NoError(t, err)
	got, _ = s.countryOf("10.1.2.3")
	assert.Equal(t, "DE", got)

	// An unchanged file is not read again: the same DB stays.
	cur := s.geo.Load()
	_, err = s.Reload(bg)
	require.NoError(t, err)
	assert.Same(t, cur, s.geo.Load())
	// Nor by an apply that changes something else.
	res = s.putConfig(strings.Replace(geoText(path), "streams: []\n", "streams:\n"+streamYAML("cam", "{hls: true}"), 1))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Same(t, cur, s.geo.Load())

	// A file that turned bad fails the reload, and the DB in force stays.
	require.NoError(t, os.WriteFile(path, []byte("garbage"), 0o600))
	_, err = s.Reload(bg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sessions.geoip_db: not a MaxMind DB with country data")
	assert.Same(t, cur, s.geo.Load())
	assert.NotContains(t, s.status().LastReloadError, "secret-dir-123")

	// No geoip_db: no DB.
	writeGeo(t, path, map[string]string{"10.0.0.0/8": "DE"}, base.Add(2*time.Second))
	_, err = s.Reload(bg)
	require.NoError(t, err)
	res = s.putConfig(baseText(streamYAML("cam", "{hls: true}")))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Nil(t, s.geo.Load())
	assert.NotContains(t, s.logs.String(), "secret-dir-123")
}

// A DB is in force only once the whole edit is: one that the streams
// refuse keeps the old DB.
func TestApplyGeoIPRefusedKeepsTheOldDB(t *testing.T) {
	dir := geoDir(t)
	a, b := filepath.Join(dir, "a.mmdb"), filepath.Join(dir, "b.mmdb")
	writeGeo(t, a, map[string]string{"10.0.0.0/8": "VN"}, time.Now())
	writeGeo(t, b, map[string]string{"10.0.0.0/8": "DE"}, time.Now())
	s := testConfig(t, func(su *setup) { su.Text = geoText(a) })
	old := s.geo.Load()
	require.NotNil(t, old)

	// A stream whose input names a mount that the config has not.
	bad := strings.Replace(geoText(b), "streams: []\n", "streams:\n  - {name: cam, inputs: [{url: 'movies://a.mp4'}], outputs: {hls: true}}\n", 1)
	res := s.putConfig(bad)
	require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
	assert.Contains(t, res.body, "no VOD mount")
	assert.Same(t, old, s.geo.Load())
	assert.Equal(t, a, s.geoPath)
}

// Two files of one size and one mtime are two DBs: the path is part of what
// an apply compares.
func TestApplyGeoIPAnotherPath(t *testing.T) {
	dir := geoDir(t)
	a, b := filepath.Join(dir, "a.mmdb"), filepath.Join(dir, "b.mmdb")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeGeo(t, a, map[string]string{"10.0.0.0/8": "VN"}, at)
	writeGeo(t, b, map[string]string{"10.0.0.0/8": "DE"}, at)
	s := testConfig(t, func(su *setup) { su.Text = geoText(a) })
	require.True(t, s.geo.Load().Unchanged(b), "the files differ in size or mtime: the test proves nothing")

	res := s.putConfig(geoText(b))
	require.Equal(t, http.StatusOK, res.code, res.body)
	got, _ := s.countryOf("10.1.2.3")
	assert.Equal(t, "DE", got)
}

func TestStartGeoIPUnreadable(t *testing.T) {
	path := filepath.Join(geoDir(t), "missing.mmdb")
	s := testConfig(t, func(su *setup) { su.Text = geoText(path) })
	st := s.ConfigStatus()
	assert.Contains(t, st.LoadErrors, "sessions.geoip_db: the file cannot be read")
	assert.Nil(t, s.geo.Load())
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams", "ops", "").code, "the server runs")
	assert.Contains(t, s.logs.String(), "sessions.geoip_db: the file cannot be read")
	assert.NotContains(t, s.logs.String(), "secret-dir-123")

	// A reload once the file is there reads it, and clears the entry.
	writeGeo(t, path, map[string]string{"10.0.0.0/8": "VN"}, time.Now())
	_, err := s.Reload(bg)
	require.NoError(t, err)
	got, ok := s.countryOf("10.9.9.9")
	assert.True(t, ok)
	assert.Equal(t, "VN", got)
	assert.NotContains(t, s.ConfigStatus().LoadErrors, "sessions.geoip_db: the file cannot be read")
}

func TestStartGeoIPLoads(t *testing.T) {
	path := filepath.Join(geoDir(t), "geo.mmdb")
	writeGeo(t, path, map[string]string{"10.0.0.0/8": "VN"}, time.Now())
	s := testConfig(t, func(su *setup) { su.Text = geoText(path) })
	assert.Empty(t, s.ConfigStatus().LoadErrors)
	got, ok := s.countryOf("10.9.9.9")
	assert.True(t, ok)
	assert.Equal(t, "VN", got)
	// The first apply of the same file keeps the DB the start read.
	cur := s.geo.Load()
	_, err := s.Reload(bg)
	require.NoError(t, err)
	assert.Same(t, cur, s.geo.Load())
}

// TestGeoSwapUnderLookups is Review Focus 6 (run it with -race): lookups
// that race reloads swapping the DB never panic or race, a DB that was
// replaced keeps answering, and every answer comes from the old or the new
// file.
func TestGeoSwapUnderLookups(t *testing.T) {
	dir := geoDir(t)
	a := geoiptest.Build(t, map[string]string{"10.0.0.0/8": "VN"})
	b := geoiptest.Build(t, map[string]string{"10.0.0.0/8": "DE"})
	path := filepath.Join(dir, "geo.mmdb")
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.WriteFile(path, a, 0o600))
	require.NoError(t, os.Chtimes(path, time.Time{}, base))
	s := testConfig(t, func(su *setup) { su.Text = geoText(path) })
	require.NotNil(t, s.geo.Load())

	addr := netip.MustParseAddr("10.1.2.3")
	var stop atomic.Bool
	var wrong atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			kept := s.geo.Load()
			for !stop.Load() {
				for _, db := range []*geoip.DB{s.geo.Load(), kept} {
					if c, ok := db.Country(addr); !ok || c != "VN" && c != "DE" {
						wrong.Add(1)
					}
				}
			}
		})
	}
	for i := range 50 {
		next := a
		if i%2 == 0 {
			next = b
		}
		require.NoError(t, os.WriteFile(path, next, 0o600))
		require.NoError(t, os.Chtimes(path, time.Time{}, base.Add(time.Duration(i+1)*time.Second)))
		_, err := s.Reload(bg)
		require.NoError(t, err)
	}
	stop.Store(true)
	wg.Wait()
	assert.Zero(t, wrong.Load())
	got, ok := s.countryOf("10.1.2.3")
	assert.True(t, ok)
	assert.Equal(t, "VN", got, "the last file written, a, maps to VN")
}

// TestGeoErrorTexts maps every error of geoip.Open, and one it never
// returns, to its config text.
func TestGeoErrorTexts(t *testing.T) {
	for err, want := range map[error]string{
		geoip.ErrRead:                    "sessions.geoip_db: the file cannot be read",
		geoip.ErrTooLarge:                "sessions.geoip_db: the file is larger than 268435456 bytes",
		geoip.ErrFormat:                  "sessions.geoip_db: not a MaxMind DB with country data",
		errors.New("anything else /x/y"): "sessions.geoip_db: the file cannot be read",
	} {
		assert.Equal(t, want, geoErr(err).Error())
	}
}

// The sessions service's country lookup reads the DB in force: none knows
// no country, and a swap is seen by the next session.
func TestSessionCountryLookup(t *testing.T) {
	path := filepath.Join(geoDir(t), "country.mmdb")
	addr := netip.MustParseAddr("192.0.2.7")
	s := testConfig(t, nil)
	assert.Empty(t, s.country(addr))
	writeGeo(t, path, map[string]string{"192.0.2.0/24": "VN"}, time.Now())
	res := s.putConfig(geoText(path))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, "VN", s.country(addr))
	assert.Empty(t, s.country(netip.MustParseAddr("203.0.113.1")))
	assert.Empty(t, s.country(netip.Addr{}))
}
