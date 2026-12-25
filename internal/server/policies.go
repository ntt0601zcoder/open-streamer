package server

import (
	"cmp"
	"context"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// lookupOf is db as the evaluator's country lookup: nil (untyped) for a
// nil db. A nil *geoip.DB passed as a geoip.Lookup would be a non-nil
// interface that knows no country, and a deny list would fail open.
func lookupOf(db *geoip.DB) geoip.Lookup {
	if db == nil {
		return nil
	}
	return db
}

// compilePolicies compiles list, the policies of a text being applied,
// with geo, as the generation after the one in force. The policies in
// force whose codes list lacks are passed as retired: a stream whose View
// still names one is judged by its rules until it takes its new spec, so
// a write that removes a policy and every reference to it refuses and
// revokes nobody on the way (the API contract's C). The next apply drops
// them: by then every stream has its new spec. The caller holds s.cfg.
func (s *Server) compilePolicies(list []spec.Policy, geo *geoip.DB) *policy.Set {
	var retired []spec.Policy
	for _, old := range *s.policies.Load() {
		if !slices.ContainsFunc(list, func(p spec.Policy) bool { return p.Code == old.Code }) {
			retired = append(retired, old)
		}
	}
	return policy.Compile(list, lookupOf(geo), s.policyGen+1, retired...)
}

// swapPolicies puts set, the policies list and the GeoIP DB geo read from
// geoPath in force, in that order: the sessions service judges by set
// from its next admission and sweep, and the routes list the policies of
// list. The caller holds s.cfg; it is an apply's commit.
func (s *Server) swapPolicies(list []spec.Policy, geoPath string, geo *geoip.DB, set *policy.Set) {
	s.sessions.SetPolicies(set)
	s.setGeo(geoPath, geo)
	s.setPolicies(list)
	s.policySet, s.policyGen = set, set.Gen()
	if s.afterPolicySwap != nil {
		s.afterPolicySwap()
	}
}

// PolicyStatus returns who uses a policy in force and what it refused:
// the configured and runtime streams whose resolved spec names it, the
// templates that name it, each sorted, and its refusals by reason. It is
// false for a code no policy in force has. It never waits for an apply.
func (s *Server) PolicyStatus(code string) (api.PolicyStatus, bool) {
	if _, ok := s.Policy(code); !ok {
		return api.PolicyStatus{}, false
	}
	// Nil while an apply that removes the code is between the swap of the
	// set and that of the list: the code is going.
	refused := s.sessions.PolicyRefused(code)
	if refused == nil {
		return api.PolicyStatus{}, false
	}
	st := api.PolicyStatus{Code: code, Streams: []string{}, Templates: []string{}, Refused: refused}
	m := s.Manager()
	for _, sp := range m.Effective() { // sorted by name
		if sp.Policy() == code {
			st.Streams = append(st.Streams, sp.Name)
		}
	}
	for name, t := range m.Templates() {
		if t.PlaybackPolicy != nil && *t.PlaybackPolicy == code {
			st.Templates = append(st.Templates, name)
		}
	}
	slices.Sort(st.Templates)
	return st, true
}

// setPolicies makes list the policies in force: New stores the ones the
// lenient start kept, and every apply those of its text. The list is
// copied and sorted by code; it is never nil.
func (s *Server) setPolicies(list []spec.Policy) {
	out := make([]spec.Policy, len(list))
	for i, p := range list {
		out[i] = p.Clone()
	}
	slices.SortFunc(out, func(x, y spec.Policy) int { return cmp.Compare(x.Code, y.Code) })
	s.policies.Store(&out)
}

// Policies returns every playback policy in force, by code, raw (the API
// redacts). Each is a copy. It never waits for an apply.
func (s *Server) Policies() []spec.Policy {
	cur := *s.policies.Load()
	out := make([]spec.Policy, len(cur))
	for i, p := range cur {
		out[i] = p.Clone()
	}
	return out
}

// Policy returns the policy in force of the code, a copy.
func (s *Server) Policy(code string) (spec.Policy, bool) {
	for _, p := range *s.policies.Load() {
		if p.Code == code {
			return p.Clone(), true
		}
	}
	return spec.Policy{}, false
}

// matchPolicy checks a per-policy If-Match, as matchStream does for a
// stream: empty passes; otherwise a policy of the code must be in force,
// and the value be * or its ETag.
func (s *Server) matchPolicy(code, ifMatch string) error {
	if ifMatch == "" {
		return nil
	}
	cur, ok := s.Policy(code)
	if !ok || ifMatch != "*" && ifMatch != cur.ETag() {
		return api.ErrPrecondition
	}
	return nil
}

// PutPolicy creates or replaces one policy: the entry of its code in the
// text in force, also one the start skipped. A token secret of the mask
// stands for the stored policy's (spec.Policy.Unmask). A policy that is
// the same as the stored one rewrites nothing, unless the text holds
// entries the start skipped (one may repeat the code, and the edit
// removes it): the text in force is applied as it is, which still tries a
// stream left stopped again. applied is "created" for a code that had no
// policy in force, else "updated", or "unchanged"; stored is the policy as
// it is stored afterwards. No stream restarts: a policy is no unit of a
// stream.
func (s *Server) PutPolicy(ctx context.Context, p spec.Policy, ifMatch string) (string, spec.Policy, error) {
	applied, stored, _, err := s.putPolicy(ctx, p, ifMatch)
	return applied, stored, err
}

// putPolicy is PutPolicy with the apply's result, for the tests.
func (s *Server) putPolicy(ctx context.Context, p spec.Policy, ifMatch string) (string, spec.Policy, api.ApplyResult, error) {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if err := s.stale(); err != nil {
		return "", spec.Policy{}, api.ApplyResult{}, err
	}
	if err := s.matchPolicy(p.Code, ifMatch); err != nil {
		return "", spec.Policy{}, api.ApplyResult{}, err
	}
	cur, had := s.Policy(p.Code)
	var old *spec.Policy
	if had {
		old = &cur
	}
	p, err := p.Unmask(old)
	if err != nil {
		return "", spec.Policy{}, api.ApplyResult{}, unmaskErrors(err)
	}
	applied, text := "unchanged", s.applied
	if !had || s.skipped || !cur.Same(p) {
		if text, err = config.SetPolicy(s.applied, p); err != nil {
			return "", spec.Policy{}, api.ApplyResult{}, err
		}
		applied = "updated"
		if !had {
			applied = "created"
		}
	}
	res, err := s.apply(ctx, text, true)
	if err != nil {
		return "", spec.Policy{}, api.ApplyResult{}, err
	}
	stored, ok := s.Policy(p.Code)
	if !ok {
		stored = p
	}
	return applied, stored, res, nil
}

// DeletePolicy removes one policy: the entries of its code in the text in
// force, also one the start skipped; config.ErrNoPolicy when the text has
// none. It is refused with *api.PolicyInUseError while a configured stream
// or a template names the code in its raw document: a runtime stream
// takes its template's, which is named.
func (s *Server) DeletePolicy(ctx context.Context, code, ifMatch string) error {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if err := s.stale(); err != nil {
		return err
	}
	if err := s.matchPolicy(code, ifMatch); err != nil {
		return err
	}
	if !spec.ValidPolicyCode(code) {
		return config.ErrNoPolicy
	}
	if streams, tmpls := s.policyUsers(code); len(streams) > 0 || len(tmpls) > 0 {
		return &api.PolicyInUseError{Streams: streams, Templates: tmpls}
	}
	text, err := config.DeletePolicy(s.applied, code)
	if err != nil {
		return err
	}
	_, err = s.apply(ctx, text, true)
	return err
}

// policyUsers returns the configured streams and the templates whose raw
// document names the policy code, each sorted. The caller holds s.cfg, so
// both are those of the text in force.
func (s *Server) policyUsers(code string) (streams, tmpls []string) {
	m := s.Manager()
	for _, sp := range m.List() {
		if sp.Policy() == code {
			streams = append(streams, sp.Name)
		}
	}
	for name, t := range m.Templates() {
		if t.PlaybackPolicy != nil && *t.PlaybackPolicy == code {
			tmpls = append(tmpls, name)
		}
	}
	slices.Sort(streams)
	slices.Sort(tmpls)
	return streams, tmpls
}
