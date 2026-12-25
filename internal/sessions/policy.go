package sessions

import (
	"cmp"
	"net/netip"
	"slices"
	"sync/atomic"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
)

// SetPolicies puts set in force, an atomic swap: the next admission and
// the next sweep judge by it. nil means no policies, and every stream that
// names one is refused (unknown_policy). The refusal counts of a code that
// stays in set.Codes() are kept, whatever its edit; a new code counts from
// zero; a code no longer listed (a retired one included) loses its counts.
func (s *Service) SetPolicies(set *policy.Set) {
	if s == nil {
		return
	}
	codes := set.Codes()
	s.polMu.Lock()
	defer s.polMu.Unlock()
	for code := range s.polRefused {
		if !slices.Contains(codes, code) {
			delete(s.polRefused, code)
		}
	}
	for _, code := range codes {
		if _, ok := s.polRefused[code]; !ok {
			s.polRefused[code] = make([]atomic.Uint64, len(policy.Reasons))
		}
	}
	s.policies.Store(set)
}

// PolicyRefused returns the refusals of a policy in force by reason, every
// key of policy.Reasons present; nil for a code not in force. It is what
// openstreamer_policy_refused_total and the policy status route show.
func (s *Service) PolicyRefused(code string) map[string]uint64 {
	if s == nil {
		return nil
	}
	s.polMu.Lock()
	c := s.polRefused[code]
	s.polMu.Unlock()
	if c == nil {
		return nil
	}
	out := make(map[string]uint64, len(policy.Reasons))
	for i, r := range policy.Reasons {
		out[string(r)] = c[i].Load()
	}
	return out
}

// policyRefused counts a refusal of code's policy for reason. A code not
// in force (unknown or retired) and a reason not in policy.Reasons count
// nothing.
func (s *Service) policyRefused(code string, reason policy.Reason) {
	i := slices.Index(policy.Reasons, reason)
	if i < 0 {
		return
	}
	s.polMu.Lock()
	c := s.polRefused[code]
	s.polMu.Unlock()
	if c != nil {
		c[i].Add(1)
	}
}

// collectPolicies writes openstreamer_policy_refused_total: every policy
// in force, by code, with every reason.
func (s *Service) collectPolicies(w *metrics.Writer) {
	type entry struct {
		code string
		c    []atomic.Uint64
	}
	s.polMu.Lock()
	list := make([]entry, 0, len(s.polRefused))
	for code, c := range s.polRefused {
		list = append(list, entry{code, c})
	}
	s.polMu.Unlock()
	slices.SortFunc(list, func(a, b entry) int { return cmp.Compare(a.code, b.code) })
	const name = "openstreamer_policy_refused_total"
	const help = "Play requests refused by a playback policy, by policy and reason."
	for _, e := range list {
		for i, r := range policy.Reasons {
			w.Counter(name, help, float64(e.c[i].Load()), metrics.L("policy", e.code), metrics.L("reason", string(r)))
		}
	}
}

// refuse counts a's refusal of a request on out (openstreamer_play_refused_total,
// and the stream's policy's series when the policy refused) and publishes
// session.refused. Nothing is logged.
func (s *Service) refuse(a admission, out Output) {
	s.refused(out, a.reason)
	reason := a.reason
	if a.policyReason != "" {
		reason = string(a.policyReason)
		s.policyRefused(a.g.pol, a.policyReason)
	}
	s.refusedEvent(a.g, out, reason)
}

// refusedEvent publishes session.refused through its own bucket, so a
// flood of refusals never leaves out a session's events; one the bucket
// leaves out is counted in refusalSuppressed.
func (s *Service) refusedEvent(g Grant, out Output, reason string) {
	if !s.take(&s.refusals) {
		s.refusalSuppressed.Add(1)
		return
	}
	events.SessionRefused.Publish(s.bus, g.Stream, events.Refusal{
		Served: g.Served, Output: string(out), Remote: ipOf(g.Remote), Country: s.land(g.Remote.Addr().Unmap()), Timeshift: g.Timeshift,
		Reason: reason, Policy: g.pol,
	})
}

// ipOf is the unmapped IP of a, without its port; "" for none.
func ipOf(a netip.AddrPort) string {
	ip := a.Addr()
	if !ip.IsValid() {
		return ""
	}
	return ip.Unmap().String()
}

// policyVerdict re-judges the connection session x by code, its stream's
// playback policy now, when code or the set's generation changed since x
// was last judged, and on every sweep once gen, the generation of the
// server's secret that the sweep read, is past the one x's server token
// verified under (the server's secret changes without the policies). A
// generation only grows, so a set older than the one x was judged by is
// one the sweep read before x was admitted: x is left to the next sweep.
// It returns
//   - RevokePolicy when the IP and country rules refuse x's IP, or when the
//     policy requires a token and x holds none;
//   - Auth when the policy requires a token and x's, a server's or a
//     policy's, no longer verifies, and when the policy that verified x's
//     token has a new secret, which revokes every token of the old one.
//
// Looser rules keep x, as the gate would admit it: a policy that requires
// no token, one without a secret, or none at all. The user agent and the
// Referer are never kept, so their rules are judged at admission only. The
// caller holds sweepMu, which guards x.pol and x.polGen.
func policyVerdict(x *Session, code string, set *policy.Set, gen uint64) string {
	polGen := set.Gen()
	if polGen < x.polGen {
		return ""
	}
	changed := code != x.pol || polGen != x.polGen
	if !changed && (!x.authed || x.gen >= gen) {
		return ""
	}
	x.pol, x.polGen = code, polGen
	if code == "" {
		return ""
	}
	if changed && set.Reapply(code, x.g.Remote.Addr()) != "" {
		return RevokePolicy
	}
	tag := set.SecretTag(code)
	valid := (x.authed && x.gen >= gen) || (x.polTok && tag == x.polSecret)
	switch {
	case valid:
		return ""
	case set.RequiresToken(code) && !x.authorized():
		return RevokePolicy
	case set.RequiresToken(code):
		return Auth
	case x.polTok && code == x.g.pol && tag != 0:
		return Auth // the secret was replaced, not taken away
	}
	return ""
}
