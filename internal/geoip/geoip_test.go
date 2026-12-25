package geoip

import (
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip/geoiptest"
)

// openNets writes a DB of nets and opens it.
func openNets(t *testing.T, nets map[string]string) *DB {
	t.Helper()
	db, err := Open(geoiptest.Write(t, t.TempDir(), nets))
	require.NoError(t, err)
	return db
}

func TestCountry(t *testing.T) {
	db := openNets(t, map[string]string{"10.0.0.0/8": "VN", "2001:db8::/32": "de"})
	for addr, want := range map[string]string{"10.9.9.9": "VN", "2001:db8::1": "DE"} {
		got, ok := db.Country(netip.MustParseAddr(addr))
		assert.True(t, ok, addr)
		assert.Equal(t, want, got, addr, "upper-cased")
	}
	for _, addr := range []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("2001:db9::1"), {}} {
		got, ok := db.Country(addr)
		assert.False(t, ok, addr)
		assert.Empty(t, got)
	}
}

// TestCountryUnmapsIPv4 is Review Focus 3: a client of a dual-stack
// listener arrives as ::ffff:a.b.c.d.
func TestCountryUnmapsIPv4(t *testing.T) {
	db := openNets(t, map[string]string{"10.0.0.0/8": "VN"})
	got, ok := db.Country(netip.MustParseAddr("::ffff:10.9.9.9"))
	assert.True(t, ok)
	assert.Equal(t, "VN", got)
}

// TestCountryRegistered falls back to registered_country.
func TestCountryRegistered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.mmdb")
	require.NoError(t, os.WriteFile(path, geoiptest.BuildRaw(t, map[string]string{"10.0.0.0/8": "vn"}, geoiptest.Options{Field: "registered_country"}), 0o600))
	db, err := Open(path)
	require.NoError(t, err)
	got, ok := db.Country(netip.MustParseAddr("10.1.1.1"))
	assert.True(t, ok)
	assert.Equal(t, "VN", got)
}

func TestOpenErrorsHoldNoPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secret-dir-123")
	require.NoError(t, os.Mkdir(dir, 0o700))
	garbage := filepath.Join(dir, "garbage.mmdb")
	require.NoError(t, os.WriteFile(garbage, []byte("not a MaxMind DB at all, only some words"), 0o600))
	big := geoiptest.Write(t, dir, map[string]string{"10.0.0.0/8": "VN"})
	info, err := os.Stat(big)
	require.NoError(t, err)
	old := maxBytes
	maxBytes = info.Size() - 1
	t.Cleanup(func() { maxBytes = old })

	for _, c := range []struct {
		name, path string
		want       error
	}{
		{"missing", filepath.Join(dir, "missing.mmdb"), ErrRead},
		{"a directory", dir, ErrRead},
		{"garbage", garbage, ErrFormat},
		{"too large", big, ErrTooLarge},
	} {
		db, err := Open(c.path)
		assert.Nil(t, db, c.name)
		require.Error(t, err, c.name)
		assert.ErrorIs(t, err, c.want, c.name)
		assert.NotContains(t, err.Error(), "secret-dir-123", c.name)
		assert.NotContains(t, err.Error(), dir, c.name)
	}
}

func TestOpenUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	dir := filepath.Join(t.TempDir(), "secret-dir-123")
	require.NoError(t, os.Mkdir(dir, 0o700))
	path := geoiptest.Write(t, dir, map[string]string{"10.0.0.0/8": "VN"})
	require.NoError(t, os.Chmod(path, 0))
	_, err := Open(path)
	require.ErrorIs(t, err, ErrRead)
	assert.ErrorIs(t, err, os.ErrPermission)
	assert.NotContains(t, err.Error(), "secret-dir-123")
}

func TestOpenDBWithoutCountry(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		"records of another field":       geoiptest.BuildRaw(t, map[string]string{"10.0.0.0/8": "VN"}, geoiptest.Options{Field: "city"}),
		"an empty DB of no country type": geoiptest.BuildRaw(t, nil, geoiptest.Options{DatabaseType: "OS-Test-ASN"}),
	} {
		path := filepath.Join(dir, "x.mmdb")
		require.NoError(t, os.WriteFile(path, b, 0o600))
		_, err := Open(path)
		assert.ErrorIs(t, err, ErrFormat, name)
	}
	// An empty DB of a country or city type has nothing to probe, and is
	// taken.
	for _, typ := range []string{"OS-Test-Country", "OS-Test-City"} {
		path := filepath.Join(dir, "e.mmdb")
		require.NoError(t, os.WriteFile(path, geoiptest.BuildRaw(t, nil, geoiptest.Options{DatabaseType: typ}), 0o600))
		db, err := Open(path)
		require.NoError(t, err, typ)
		_, ok := db.Country(netip.MustParseAddr("10.1.1.1"))
		assert.False(t, ok)
	}
}

// TestOpenRefusesBrokenTree checks that Verify runs: a node record that
// points past the data section is refused, though the metadata reads.
func TestOpenRefusesBrokenTree(t *testing.T) {
	b := geoiptest.Build(t, map[string]string{"10.0.0.0/8": "VN"})
	b[0], b[1], b[2] = 0xff, 0xff, 0xf0
	path := filepath.Join(t.TempDir(), "b.mmdb")
	require.NoError(t, os.WriteFile(path, b, 0o600))
	_, err := Open(path)
	assert.ErrorIs(t, err, ErrFormat)
}

func TestUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := geoiptest.Write(t, dir, map[string]string{"10.0.0.0/8": "VN"})
	db, err := Open(path)
	require.NoError(t, err)
	assert.True(t, db.Unchanged(path))

	// Another size.
	require.NoError(t, os.WriteFile(path, geoiptest.Build(t, map[string]string{"10.0.0.0/8": "VN", "11.0.0.0/8": "DE"}), 0o600))
	assert.False(t, db.Unchanged(path))

	// The same size, another mtime.
	db, err = Open(path)
	require.NoError(t, err)
	assert.True(t, db.Unchanged(path))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Chtimes(path, time.Time{}, info.ModTime().Add(time.Second)))
	assert.False(t, db.Unchanged(path))

	// Gone.
	require.NoError(t, os.Remove(path))
	assert.False(t, db.Unchanged(path))
	assert.False(t, (*DB)(nil).Unchanged(path))
}

func TestNilDB(t *testing.T) {
	got, ok := (*DB)(nil).Country(netip.MustParseAddr("10.1.2.3"))
	assert.False(t, ok)
	assert.Empty(t, got)
}

// TestNoClose: a DB is never closed (the package doc says why). A Close
// added later fails this test, and needs a review of every holder of a DB.
func TestNoClose(t *testing.T) {
	_, ok := any(&DB{}).(io.Closer)
	assert.False(t, ok)
}

func TestErrorTexts(t *testing.T) {
	for _, err := range []error{ErrRead, ErrTooLarge, ErrFormat} {
		assert.Contains(t, err.Error(), "geoip: ")
	}
	assert.False(t, errors.Is(ErrRead, ErrFormat))
}
