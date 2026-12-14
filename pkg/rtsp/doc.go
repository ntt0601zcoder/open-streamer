// Package rtsp is a reusable RTSP 1.0 library: message framing, the Transport,
// Session and RTP-Info headers, Basic and Digest client authentication, SDP
// parsing, H.264/H.265/AAC depacketisation and packetisation, RTCP sender and
// receiver reports, a playing client (Dial, for rtsp:// and rtsps://) and a
// server for playing clients (NewServer; Serve, and ServeTLS for RTSPS).
//
// Without ServerConfig.SRTP an RTSPS session carries RTP interleaved on the
// TLS connection only. With it every RTSPS session carries SRTP keyed by SDES
// (pkg/srtp): DESCRIBE gives each track its own key inside TLS, the session is
// SRTP over the interleaved channel, and, when the server owns a UDP pair
// (ServerConfig.UDPHost), it may be set up over UDP. A session of Serve never
// carries SRTP. The client decrypts a media whose SDP carries a usable SDES
// key, on rtsp:// and rtsps:// alike; on rtsps:// it plays over UDP only when
// every media it sets up carries one.
//
// ServerConfig.Authorize gates play: it is asked at every DESCRIBE and at the
// SETUP that creates a session, and a refusal is answered 403. Neither a
// session nor RTP-Info keeps the query of a request URL.
//
// Besides the standard library it depends only on pion/rtp, pion/sdp and our
// own pkg/srtp, and it imports nothing from internal/. Every slice it returns
// is a fresh allocation owned by the caller.
package rtsp
