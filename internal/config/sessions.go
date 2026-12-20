package config

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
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
}

// MaxTrustedProxies is the most entries trusted_proxies holds.
const MaxTrustedProxies = 64

// The ranges and defaults of the section's fields (R-SE3).
const (
	minTokenSecretBytes   = 16
	maxTokenSecretBytes   = 256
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
		if err := checkTokenSecret(s.TokenSecret); err != nil {
			errs = append(errs, fmt.Errorf("sessions.token_secret: %w", err))
		}
	}
	if v := s.IdleTimeoutSec; v != 0 && (v < minIdleTimeoutSec || v > maxIdleTimeoutSec) {
		errs = append(errs, fmt.Errorf("sessions.idle_timeout_sec: %d, want %d to %d", v, minIdleTimeoutSec, maxIdleTimeoutSec))
	}
	if v := s.MaxTokenTTLSec; v != 0 && (v < 1 || v > maxMaxTokenTTLSec) {
		errs = append(errs, fmt.Errorf("sessions.max_token_ttl_sec: %d, want 1 to %d", v, maxMaxTokenTTLSec))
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

// placeholderPrefix starts the placeholder secrets of the example config
// and the README, in any case: such a secret is published, and anyone could
// mint play tokens with it.
const placeholderPrefix = "replace-with"

// checkTokenSecret checks the token secret (R-SE3): not the mask nor
// holding it, not a placeholder (placeholderPrefix), 16 to 256 bytes of
// 0x21 to 0x7E. Its errors never quote it.
func checkTokenSecret(s string) error {
	if strings.Contains(s, redact.Mask) {
		return errors.New(msgMask)
	}
	if len(s) >= len(placeholderPrefix) && strings.EqualFold(s[:len(placeholderPrefix)], placeholderPrefix) {
		return errors.New("is a placeholder from the documentation; make a secret with openssl rand -hex 32")
	}
	for i := range len(s) {
		if c := s[i]; c < 0x21 || c > 0x7e {
			return errors.New("holds a byte other than printable ASCII without the space (0x21 to 0x7E)")
		}
	}
	if len(s) < minTokenSecretBytes || len(s) > maxTokenSecretBytes {
		return fmt.Errorf("%d bytes, want %d to %d", len(s), minTokenSecretBytes, maxTokenSecretBytes)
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
		p, err := netip.ParsePrefix(e)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %s is no CIDR, want an address and a length, as 10.0.0.0/8", key, spec.Quote(e)))
			continue
		case p.Addr().Is4In6():
			errs = append(errs, fmt.Errorf("%s: %s is IPv4-mapped and never matches, write it as IPv4", key, spec.Quote(e)))
			continue
		case p != p.Masked():
			errs = append(errs, fmt.Errorf("%s: %s has bits set past its length, want %s", key, spec.Quote(e), spec.Quote(p.Masked().String())))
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
