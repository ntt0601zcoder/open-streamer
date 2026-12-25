package server

import "github.com/ntt0601zcoder/open-streamer/v2/internal/policy"

// policySetInForce is the compiled policy set the sessions service judges
// by, retired policies included.
func (s *Server) policySetInForce() *policy.Set {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	return s.policySet
}
