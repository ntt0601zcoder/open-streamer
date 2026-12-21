package config

import (
	"errors"
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

// policiesNode returns the value of the top-level policies key when it is
// a sequence, or nil.
func policiesNode(root *yaml.Node) *yaml.Node { return sectionNode(root, "policies") }

// policyRef is how errors name policy entry i: "policies[3] (geo-vn)", the
// code quoted when it is not a valid code, or "policies[3]" when the entry
// has none.
func policyRef(i int, e *yaml.Node) string {
	ref := "policies[" + strconv.Itoa(i) + "]"
	code, ok := entryKey(e, "code")
	switch {
	case !ok:
		return ref
	case spec.ValidPolicyCode(code):
		return ref + " (" + code + ")"
	default:
		if len(code) > 64 {
			code = code[:64] + "…"
		}
		return ref + " (" + strconv.Quote(code) + ")"
	}
}

// policySet is the outcome of the policies section's checks: the policies
// kept, in the order written and by code, and the codes of every entry,
// kept or not, so that a stream naming a policy left out is told so.
type policySet struct {
	list    []spec.Policy
	byCode  map[string]spec.Policy
	written map[string]bool
}

// ref returns the error text a stream or a template naming code in its
// playback_policy gets, or "" when code is empty, a kept policy, or no
// valid code at all, which Validate refuses in its own words.
func (ps policySet) ref(code string) string {
	switch _, ok := ps.byCode[code]; {
	case code == "" || ok || !spec.ValidPolicyCode(code):
		return ""
	case ps.written[code]:
		return "playback_policy: " + code + " was left out"
	default:
		return "playback_policy: no policy named " + spec.Quote(code)
	}
}

// checkPolicies checks the policy entries of a document whose sessions
// section is ses (the API contract's C): entries holds at most
// spec.MaxPolicies of them, beyond the first of the total; the rest are
// over the limit, one error naming the first of them, and are left out.
// bad holds each entry's node-tree violations, already reported. Each
// entry is decoded strictly and validated (spec.Policy.Validate); then its
// code must be unique, a country rule needs sessions.geoip_db and
// require_token a secret, its own or the sessions one. It returns what it
// keeps and one error per failure, naming the entry ("policies[1] (geo):
// …", or "policies[1] (geo).allow_ips[0]: …" for a field). An entry with
// any failure is left out. It does no I/O: the GeoIP DB is the server's.
func checkPolicies(seq *yaml.Node, entries []*yaml.Node, bad [][]string, ses Sessions) (policySet, []error) {
	ps := policySet{byCode: make(map[string]spec.Policy, len(entries)), written: make(map[string]bool, len(entries))}
	var errs []error
	at := make(map[string]int, len(entries))
	for i, e := range entries {
		if code, ok := entryKey(e, "code"); ok {
			ps.written[code] = true
		}
		if len(bad[i]) > 0 {
			continue
		}
		ref := policyRef(i, e)
		var p spec.Policy
		if msg := decodeStrict(e, &p); msg != "" {
			errs = append(errs, fmt.Errorf("%s: %s", ref, msg))
			continue
		}
		if err := p.Validate(); err != nil {
			if errors.Is(err, spec.ErrPolicyTooLarge) {
				errs = append(errs, fmt.Errorf("%s: %w", ref, spec.ErrPolicyTooLarge))
				continue
			}
			if inner := errors.Unwrap(err); inner != nil {
				err = inner
			}
			errs = append(errs, fmt.Errorf("%s.%w", ref, err))
			continue
		}
		var mine []error
		if j, dup := at[p.Code]; dup {
			mine = append(mine, fmt.Errorf("%s.code: %q is repeated (policies[%d])", ref, p.Code, j))
		}
		if ses.GeoIPDB == "" {
			if len(p.AllowCountries) > 0 {
				mine = append(mine, fmt.Errorf("%s.allow_countries: needs %s", ref, GeoIPDBKey))
			}
			if len(p.DenyCountries) > 0 {
				mine = append(mine, fmt.Errorf("%s.deny_countries: needs %s", ref, GeoIPDBKey))
			}
		}
		if p.RequireToken && p.TokenSecret == "" && ses.TokenSecret == "" {
			mine = append(mine, fmt.Errorf("%s.require_token: needs token_secret or sessions.token_secret", ref))
		}
		if len(mine) > 0 {
			errs = append(errs, mine...)
			continue
		}
		at[p.Code] = i
		ps.list = append(ps.list, p)
		ps.byCode[p.Code] = p
	}
	if seq != nil && len(seq.Content) > len(entries) {
		over := seq.Content[len(entries):]
		for _, e := range over {
			if code, ok := entryKey(e, "code"); ok {
				ps.written[code] = true
			}
		}
		errs = append(errs, fmt.Errorf("%s: %d policies, want at most %d", policyRef(len(entries), over[0]), len(seq.Content), spec.MaxPolicies))
	}
	return ps, errs
}
