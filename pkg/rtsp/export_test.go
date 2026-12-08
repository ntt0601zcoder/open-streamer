package rtsp

import (
	"fmt"
	"strings"
)

// Draining reports whether the client is reading its UDP sockets dry after
// its control connection ended; for the external tests.
func (c *Client) Draining() bool { return c.draining.Load() }

// AuthMemory returns, as path?query, what each connection keeps of its last
// authorized DESCRIBE for its first SETUP, leaving out the connections that
// keep nothing; for the external tests.
func (s *Server) AuthMemory() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for c := range s.conns {
		if c.authPath != "" || c.authQuery != "" {
			out = append(out, c.authPath+"?"+c.authQuery)
		}
	}
	return out
}

// UDPClaims returns how many client RTCP addresses the server's UDP pair
// matches to sessions; for the external tests.
func (s *Server) UDPClaims() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.udpPeers)
}

// TracksDump formats every set-up track of the session with %+v: what the
// session holds of each SETUP; for the external tests.
func (s *ServerSession) TracksDump() string {
	s.c.srv.mu.Lock()
	tracks := append([]*serverTrack(nil), s.tracks...)
	s.c.srv.mu.Unlock()
	s.c.wmu.Lock()
	defer s.c.wmu.Unlock()
	var b strings.Builder
	for _, t := range tracks {
		if t != nil {
			fmt.Fprintf(&b, "%+v\n", *t)
		}
	}
	return b.String()
}
