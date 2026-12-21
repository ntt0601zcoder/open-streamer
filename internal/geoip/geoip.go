// Package geoip looks up the country of a client address in a MaxMind DB
// (a .mmdb file of country data), for the country rules of playback
// policies (sessions.geoip_db).
//
// A DB is read whole into memory and opened from those bytes
// (maxminddb.OpenBytes), never memory-mapped (maxminddb.Open), and it is
// never closed: DB has no Close, and nothing calls the reader's. A DB that
// a reload replaced is left to the garbage collector, so a lookup that
// loaded it a moment before goes on reading valid memory. v1 crashed doing
// the opposite: it unmapped a reader that live lookups were still using.
//
// A DB is immutable once Open returns, and safe for concurrent lookups.
// No error of this package holds the file's path.
package geoip

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// MaxBytes is the largest file Open reads: 256 MiB.
const MaxBytes = 256 << 20

// maxBytes is MaxBytes, lowered by tests.
var maxBytes int64 = MaxBytes

// The errors of Open. ErrRead wraps the system's reason, never a path.
var (
	ErrRead     = errors.New("geoip: the file cannot be read")
	ErrTooLarge = errors.New("geoip: the file is too large")
	ErrFormat   = errors.New("geoip: not a MaxMind DB with country data")
)

// Lookup answers the country of an address: an upper-case ISO 3166-1
// alpha-2 code, and whether one is known.
type Lookup interface {
	Country(addr netip.Addr) (code string, ok bool)
}

// DB is one MaxMind DB, read from a file. A nil *DB knows nothing.
type DB struct {
	r       *maxminddb.Reader
	size    int64
	modTime time.Time
}

var _ Lookup = (*DB)(nil)

// record is the part of a record that Country reads.
type record struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	RegisteredCountry struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"registered_country"`
}

// code returns the record's country code, upper-cased, or "" when it has
// none that is two ASCII letters.
func (r record) code() string {
	c := r.Country.ISOCode
	if c == "" {
		c = r.RegisteredCountry.ISOCode
	}
	if !twoLetters(c) {
		return ""
	}
	return strings.ToUpper(c)
}

// twoLetters reports whether s is two ASCII letters.
func twoLetters(s string) bool {
	if len(s) != 2 {
		return false
	}
	for i := range 2 {
		if c := s[i] | 0x20; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// Open reads the DB at path: a regular file of at most MaxBytes, read
// whole, that verifies as a MaxMind DB and holds country data (its first
// record has a country or registered_country code; a DB with no record
// must be of a Country or City type). Its errors are ErrRead (wrapping only
// the system's reason), ErrTooLarge and ErrFormat; none holds the path.
func Open(path string) (*DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, readErr(err)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrRead
	}
	if info.Size() > maxBytes {
		return nil, ErrTooLarge
	}
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	r, err := maxminddb.OpenBytes(b)
	if err != nil {
		return nil, ErrFormat
	}
	if err := r.Verify(); err != nil {
		return nil, ErrFormat
	}
	if v := r.Metadata.IPVersion; v != 4 && v != 6 {
		return nil, ErrFormat
	}
	if !hasCountries(r) {
		return nil, ErrFormat
	}
	// The size and mtime of the Stat before the read: a file replaced
	// while it was read differs from them, so Unchanged makes the next
	// apply read it again.
	return &DB{r: r, size: info.Size(), modTime: info.ModTime()}, nil
}

// readFile reads the file at path, at most maxBytes of it: a file that grew
// past the limit since its Stat is ErrTooLarge.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, readErr(err)
	}
	defer func() { _ = f.Close() }() // read only: a close error loses nothing
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, readErr(err)
	}
	if int64(len(b)) > maxBytes {
		return nil, ErrTooLarge
	}
	return b, nil
}

// readErr is ErrRead wrapping the system's reason of err: a path error's
// Err only, never its path.
func readErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%w: %w", ErrRead, pe.Err)
	}
	return ErrRead
}

// hasCountries reports whether r holds country data: its first record
// decodes with a country code, or it has no record and its type names
// countries or cities.
func hasCountries(r *maxminddb.Reader) bool {
	for res := range r.Networks() {
		if !res.Found() {
			continue
		}
		var rec record
		return res.Decode(&rec) == nil && rec.code() != ""
	}
	t := r.Metadata.DatabaseType
	return strings.Contains(t, "Country") || strings.Contains(t, "City")
}

// Country returns the country code of addr, upper-case, and whether it is
// known. An IPv4-mapped IPv6 address is looked up as IPv4.
func (d *DB) Country(addr netip.Addr) (string, bool) {
	if d == nil || !addr.IsValid() {
		return "", false
	}
	res := d.r.Lookup(addr.Unmap())
	if !res.Found() {
		return "", false
	}
	var rec record
	if res.Decode(&rec) != nil {
		return "", false
	}
	c := rec.code()
	return c, c != ""
}

// Unchanged reports whether the file at path has the size and mtime that
// the file d was read from had. A nil d, or a file that cannot be
// stat'ed, is changed.
func (d *DB) Unchanged(path string) bool {
	if d == nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Size() == d.size && info.ModTime().Equal(d.modTime)
}
