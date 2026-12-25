package server

import (
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
)

// rtspSrv returns the RTSP play server in force; nil when RTSP is off.
func (s *Server) rtspSrv() *rtspplay.Server {
	if u := s.live.Load().rtsp(); u != nil {
		return u.srv
	}
	return nil
}

// srtSrv returns the SRT server in force; nil when SRT is off.
func (s *Server) srtSrv() *srtout.Server {
	if u := s.live.Load().srt(); u != nil {
		return u.srv
	}
	return nil
}

// httpsTrack returns the raw connections' listener of the HTTPS listener
// in force; nil when it is off.
func (s *Server) httpsTrack() *trackListener {
	if u := s.live.Load().https(); u != nil {
		return u.track
	}
	return nil
}
