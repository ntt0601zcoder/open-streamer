package server

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
)

// geoFor returns the GeoIP DB of sessions.geoip_db path: nil for "", the
// DB in force when path is the one it was read from and the file's size
// and mtime are unchanged, or else the file read again. Its error is
// config.Errors with the one text of the API contract's F, which never
// holds the path. The caller holds s.cfg (or is New).
func (s *Server) geoFor(path string) (*geoip.DB, error) {
	if path == "" {
		return nil, nil
	}
	if cur := s.geo.Load(); cur != nil && path == s.geoPath && cur.Unchanged(path) {
		return cur, nil
	}
	db, err := geoip.Open(path)
	if err != nil {
		return nil, config.Errors{geoErr(err)}
	}
	return db, nil
}

// setGeo makes db, read from path, the DB in force. A DB it replaces is
// never closed: a lookup that loaded it goes on with it, and the garbage
// collector frees it after (internal/geoip). The caller holds s.cfg (or
// is New).
func (s *Server) setGeo(path string, db *geoip.DB) {
	s.geoPath = path
	s.geo.Store(db)
}

// country is the sessions service's country lookup: the country of addr by
// the GeoIP DB in force, or "" when it is not known or there is no DB.
func (s *Server) country(addr netip.Addr) string {
	c, _ := s.geo.Load().Country(addr) // a nil DB knows nothing
	return c
}

// geoErr is the config text of an error of geoip.Open: the key and the
// reason, never the path.
func geoErr(err error) error {
	switch {
	case errors.Is(err, geoip.ErrTooLarge):
		return fmt.Errorf("%s: the file is larger than %d bytes", config.GeoIPDBKey, geoip.MaxBytes)
	case errors.Is(err, geoip.ErrFormat):
		return fmt.Errorf("%s: not a MaxMind DB with country data", config.GeoIPDBKey)
	default:
		return fmt.Errorf("%s: the file cannot be read", config.GeoIPDBKey)
	}
}
