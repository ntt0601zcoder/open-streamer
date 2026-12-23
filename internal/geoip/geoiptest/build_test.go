package geoiptest

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/oschwald/maxminddb-golang/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// record is the shape of one country record.
type record struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	RegisteredCountry struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"registered_country"`
}

// open opens b and verifies it.
func open(t *testing.T, b []byte) *maxminddb.Reader {
	t.Helper()
	r, err := maxminddb.OpenBytes(b)
	require.NoError(t, err)
	require.NoError(t, r.Verify())
	return r
}

// country looks addr up in r: its country code and whether it was found.
func country(t *testing.T, r *maxminddb.Reader, addr string) (string, bool) {
	t.Helper()
	res := r.Lookup(netip.MustParseAddr(addr))
	require.NoError(t, res.Err())
	if !res.Found() {
		return "", false
	}
	var rec record
	require.NoError(t, res.Decode(&rec))
	return rec.Country.ISOCode, true
}

func TestBuildVerifies(t *testing.T) {
	r := open(t, Build(t, map[string]string{"10.0.0.0/8": "VN", "2001:db8::/32": "DE", "127.0.0.0/8": "ZZ"}))
	assert.Equal(t, uint(6), r.Metadata.IPVersion)
	assert.Equal(t, uint(24), r.Metadata.RecordSize)
	assert.Equal(t, "OS-Test-Country", r.Metadata.DatabaseType)
	assert.Equal(t, map[string]string{"en": "test"}, r.Metadata.Description)
	assert.Equal(t, []string{"en"}, r.Metadata.Languages)
	assert.Equal(t, uint(2), r.Metadata.BinaryFormatMajorVersion)
	assert.Positive(t, r.Metadata.BuildEpoch)
	for addr, want := range map[string]string{
		"10.1.2.3":        "VN",
		"10.0.0.0":        "VN",
		"10.255.255.255":  "VN",
		"2001:db8::1":     "DE",
		"2001:db8:ffff::": "DE",
		"127.0.0.1":       "ZZ",
	} {
		got, ok := country(t, r, addr)
		assert.True(t, ok, addr)
		assert.Equal(t, want, got, addr)
	}
	for _, addr := range []string{"11.0.0.1", "9.255.255.255", "2001:db9::1", "::1", "128.0.0.1"} {
		_, ok := country(t, r, addr)
		assert.False(t, ok, addr)
	}
}

func TestBuildEmpty(t *testing.T) {
	r := open(t, Build(t, nil))
	assert.Equal(t, uint(1), r.Metadata.NodeCount)
	for _, addr := range []string{"10.1.2.3", "0.0.0.0", "255.255.255.255", "2001:db8::1", "::"} {
		_, ok := country(t, r, addr)
		assert.False(t, ok, addr)
	}
}

// TestBuildNested checks that a net inside another one wins over it, in
// whichever order the map gives them, and that the outer one keeps the
// rest of its range.
func TestBuildNested(t *testing.T) {
	r := open(t, Build(t, map[string]string{"10.0.0.0/8": "VN", "10.1.0.0/16": "DE", "10.1.2.3/32": "FR", "0.0.0.0/0": "US"}))
	for addr, want := range map[string]string{
		"10.0.0.1": "VN",
		"10.1.0.1": "DE",
		"10.1.2.3": "FR",
		"10.1.2.4": "DE",
		"11.0.0.1": "US",
		"1.2.3.4":  "US",
	} {
		got, ok := country(t, r, addr)
		assert.True(t, ok, addr)
		assert.Equal(t, want, got, addr)
	}
	// The IPv4 nets live under ::/96 only.
	_, ok := country(t, r, "2001:db8::1")
	assert.False(t, ok)
}

// TestBuildManyNets builds a DB with enough nets that the tree and the
// data section are of some size, and looks every one up.
func TestBuildManyNets(t *testing.T) {
	nets := map[string]string{}
	for i := range 200 {
		nets[fmt.Sprintf("10.%d.0.0/16", i)] = string(rune('A'+i%26)) + string(rune('A'+i/26))
	}
	r := open(t, Build(t, nets))
	for i := range 200 {
		got, ok := country(t, r, fmt.Sprintf("10.%d.7.9", i))
		assert.True(t, ok)
		assert.Equal(t, string(rune('A'+i%26))+string(rune('A'+i/26)), got)
	}
}

func TestBuildRawOptions(t *testing.T) {
	r := open(t, BuildRaw(t, map[string]string{"10.0.0.0/8": "VN"}, Options{Field: "registered_country", DatabaseType: "OS-Test-City"}))
	assert.Equal(t, "OS-Test-City", r.Metadata.DatabaseType)
	res := r.Lookup(netip.MustParseAddr("10.1.2.3"))
	require.True(t, res.Found())
	var rec record
	require.NoError(t, res.Decode(&rec))
	assert.Empty(t, rec.Country.ISOCode)
	assert.Equal(t, "VN", rec.RegisteredCountry.ISOCode)
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	path := Write(t, dir, map[string]string{"10.0.0.0/8": "VN"})
	assert.Equal(t, filepath.Join(dir, "test.mmdb"), path)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	got, ok := country(t, open(t, b), "10.9.9.9")
	assert.True(t, ok)
	assert.Equal(t, "VN", got)
}

// fakeTB records a fatal error instead of ending the test.
type fakeTB struct {
	testing.TB
	failed bool
}

func (f *fakeTB) Helper()               {}
func (f *fakeTB) Fatalf(string, ...any) { f.failed = true }

func TestBuildRefuses(t *testing.T) {
	for name, nets := range map[string]map[string]string{
		"not a CIDR":    {"10.0.0.1": "VN"},
		"a mapped net":  {"::ffff:10.0.0.0/104": "VN"},
		"a long code":   {"10.0.0.0/8": "VNM"},
		"an empty code": {"10.0.0.0/8": ""},
		"bits past":     {"10.0.0.1/8": "VN"},
	} {
		f := &fakeTB{TB: t}
		assert.Nil(t, Build(f, nets), name)
		assert.True(t, f.failed, name)
	}
	f := &fakeTB{TB: t}
	assert.Empty(t, Write(f, filepath.Join(t.TempDir(), "missing"), nil))
	assert.True(t, f.failed)
}

func TestBuildRawRefusesLongNames(t *testing.T) {
	long := "a-field-name-of-twenty-nine-b"
	for _, opt := range []Options{{Field: long}, {DatabaseType: long}} {
		f := &fakeTB{TB: t}
		assert.Nil(t, BuildRaw(f, nil, opt))
		assert.True(t, f.failed)
	}
}
