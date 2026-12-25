package config

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Sessions is the sessions section. It is applied without a restart.
type Sessions struct {
	TokenSecret    string   `yaml:"token_secret"`      // write-only (R-SE3)
	IdleTimeoutSec int      `yaml:"idle_timeout_sec"`  // 0 means 30
	TrustedProxies []string `yaml:"trusted_proxies"`   // CIDRs (R-SE19)
	MaxTokenTTLSec int      `yaml:"max_token_ttl_sec"` // 0 means 86400 (R-SE13)
	// GeoIPDB is the MaxMind country DB of the policies' country rules:
	// an absolute, clean file path; "" none. Parse does no I/O: the
	// server reads the file (internal/geoip) at its start and at every
	// apply after the file changed. No error quotes it.
	GeoIPDB string `yaml:"geoip_db"`
	// The player limits of HTTP-TS, RTMP, RTSP and SRT: at least 1, or -1
	// for none (sessions.Limits). nil means the default: 256 of a served
	// name and 64 of an address on each listener, 5120 on the server, and
	// no limit on HTTP-TS.
	MaxPlayersPerStream  *int `yaml:"max_players_per_stream"`
	MaxPlayersPerAddress *int `yaml:"max_players_per_address"`
	MaxPlayers           *int `yaml:"max_players"`
}

// noPlayerLimit is the value of a player limit that limits nothing.
const noPlayerLimit = -1

// MaxTrustedProxies is the most entries trusted_proxies holds.
const MaxTrustedProxies = 64

// The ranges and defaults of the section's fields (R-SE3).
const (
	minTokenSecretBytes   = spec.MinTokenSecretBytes
	maxTokenSecretBytes   = spec.MaxTokenSecretBytes
	defaultIdleTimeoutSec = 30
	minIdleTimeoutSec     = 5
	maxIdleTimeoutSec     = 3600
	defaultMaxTokenTTLSec = 86400
	maxMaxTokenTTLSec     = 86400
)

// Resolved returns s with the defaults of idle_timeout_sec and
// max_token_ttl_sec filled in.
func (s Sessions) Resolved() Sessions {
	if s.IdleTimeoutSec == 0 {
		s.IdleTimeoutSec = defaultIdleTimeoutSec
	}
	if s.MaxTokenTTLSec == 0 {
		s.MaxTokenTTLSec = defaultMaxTokenTTLSec
	}
	return s
}

// Proxies returns trusted_proxies parsed; the section passed its checks.
// An entry that does not parse is left out.
func (s Sessions) Proxies() []netip.Prefix {
	if len(s.TrustedProxies) == 0 {
		return nil
	}
	out := make([]netip.Prefix, 0, len(s.TrustedProxies))
	for _, e := range s.TrustedProxies {
		if p, err := netip.ParsePrefix(e); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// check returns every error of the section, each naming its key (R-SE3,
// R-SE19). No error quotes the secret.
func (s Sessions) check() []error {
	var errs []error
	if s.TokenSecret != "" {
		if err := spec.CheckTokenSecret(s.TokenSecret); err != nil {
			errs = append(errs, fmt.Errorf("sessions.token_secret: %w", err))
		}
	}
	if v := s.IdleTimeoutSec; v != 0 && (v < minIdleTimeoutSec || v > maxIdleTimeoutSec) {
		errs = append(errs, fmt.Errorf("sessions.idle_timeout_sec: %d, want %d to %d", v, minIdleTimeoutSec, maxIdleTimeoutSec))
	}
	if v := s.MaxTokenTTLSec; v != 0 && (v < 1 || v > maxMaxTokenTTLSec) {
		errs = append(errs, fmt.Errorf("sessions.max_token_ttl_sec: %d, want 1 to %d", v, maxMaxTokenTTLSec))
	}
	for _, l := range []struct {
		key string
		v   *int
	}{
		{"max_players_per_stream", s.MaxPlayersPerStream},
		{"max_players_per_address", s.MaxPlayersPerAddress},
		{"max_players", s.MaxPlayers},
	} {
		if l.v != nil && *l.v < 1 && *l.v != noPlayerLimit {
			errs = append(errs, fmt.Errorf("sessions.%s: %d, want at least 1, or -1 for no limit", l.key, *l.v))
		}
	}
	if s.GeoIPDB != "" {
		if err := checkGeoIPDB(s.GeoIPDB); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", GeoIPDBKey, err))
		}
	}
	return append(errs, checkProxies(s.TrustedProxies)...)
}

// GeoIPDBKey is the key of sessions.geoip_db, as its errors name it.
const GeoIPDBKey = "sessions.geoip_db"

// checkGeoIPDB checks a geoip_db that is not empty. Its errors never
// quote it: no error may hold a host path, and a 422 shows this key's
// value nowhere (the API contract's F).
func checkGeoIPDB(p string) error {
	switch {
	case hasControl(p):
		return errors.New("holds a control byte")
	case !filepath.IsAbs(p):
		return errors.New("must be an absolute path")
	case filepath.Clean(p) != p:
		return errors.New("must be a clean absolute path (no ., .., empty segment or trailing separator)")
	}
	return nil
}

// checkProxies checks trusted_proxies (R-SE19): at most MaxTrustedProxies
// entries, each a CIDR whose address has no bit set past its length, not
// IPv4-mapped (a client address is unmapped before it is tested, so such
// an entry would never match), and no repeat.
func checkProxies(list []string) []error {
	if n := len(list); n > MaxTrustedProxies {
		// Not looked at one by one, as the users are not.
		return []error{fmt.Errorf("sessions.trusted_proxies: %d entries, at most %d", n, MaxTrustedProxies)}
	}
	var errs []error
	first := make(map[netip.Prefix]int, len(list))
	for i, e := range list {
		key := fmt.Sprintf("sessions.trusted_proxies[%d]", i)
		p, err := spec.CheckPrefix(e, false)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		if j, dup := first[p]; dup {
			errs = append(errs, fmt.Errorf("%s: %s repeats sessions.trusted_proxies[%d]", key, spec.Quote(e), j))
			continue
		}
		first[p] = i
	}
	return errs
}
