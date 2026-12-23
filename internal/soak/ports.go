package soak

// Ports are the soak's listening ports, all on 127.0.0.1 but API, which is
// on Plan.APIHost.
type Ports struct {
	HTTP, HTTPS                  int // the server's media listener
	API, APITLS                  int
	RTMP, RTMPS                  int // the shared listeners; RTMPS also takes the input of s-rtmps
	RTSP, RTSPS                  int
	SRT                          int
	RTMPListen                   int // the listen input of s-rtmp
	LadderSRT                    int // the SRT listener input of abr-sw
	UDP                          int // the input of s-udp
	RTP, RTPRTCP                 int // the input of s-rtp, and the port ffmpeg sends its RTCP to, where nothing listens
	SRTListener, SRTCallerTarget int // where s-srtl listens, and where ffmpeg listens for s-srtc
	MTXRTSP, MTXRTMP, MTXHLS     int // MediaMTX
	Hooks                        int // the tool's webhook receiver
	Spare                        int // where listener-move puts the RTSPS listener for a minute
}

// DefaultPorts are the ports of the soak and of its rehearsal.
func DefaultPorts() Ports {
	return Ports{
		HTTP: 28080, HTTPS: 28443,
		API: 28081, APITLS: 28444,
		RTMP: 21935, RTMPS: 21936,
		RTSP: 25554, RTSPS: 25555,
		SRT:        29999,
		RTMPListen: 21937,
		LadderSRT:  29001,
		UDP:        25000,
		RTP:        25002, RTPRTCP: 25003,
		SRTListener: 29000, SRTCallerTarget: 29100,
		MTXRTSP: 28554, MTXRTMP: 21945, MTXHLS: 28888,
		Hooks: 28090,
		Spare: 25556,
	}
}

// PortUse is one port and what it is for.
type PortUse struct {
	Port  int
	Proto string // "tcp" or "udp"
	Use   string
}

// List is every port of p with its protocol and its use, in the order of
// the fields.
func (p Ports) List() []PortUse {
	return []PortUse{
		{p.HTTP, "tcp", "server.http.listen"},
		{p.HTTPS, "tcp", "server.http.tls_listen"},
		{p.API, "tcp", "server.api.listen"},
		{p.APITLS, "tcp", "server.api.tls_listen"},
		{p.RTMP, "tcp", "server.rtmp.listen"},
		{p.RTMPS, "tcp", "server.rtmp.tls_listen, and the input of s-rtmps"},
		{p.RTSP, "tcp", "server.rtsp.listen"},
		{p.RTSPS, "tcp", "server.rtsp.tls_listen"},
		{p.SRT, "udp", "server.srt.listen"},
		{p.RTMPListen, "tcp", "the input of s-rtmp"},
		{p.LadderSRT, "udp", "the input of abr-sw"},
		{p.UDP, "udp", "the input of s-udp"},
		{p.RTP, "udp", "the input of s-rtp"},
		{p.RTPRTCP, "udp", "reserved: ffmpeg sends the RTCP of s-rtp's source here"},
		{p.SRTListener, "udp", "the input of s-srtl"},
		{p.SRTCallerTarget, "udp", "the source that s-srtc calls"},
		{p.MTXRTSP, "tcp", "MediaMTX, RTSP"},
		{p.MTXRTMP, "tcp", "MediaMTX, RTMP"},
		{p.MTXHLS, "tcp", "MediaMTX, HLS"},
		{p.Hooks, "tcp", "the webhook receiver"},
		{p.Spare, "tcp", "reserved: listener-move moves server.rtsp.tls_listen here for a minute"},
	}
}

// ReservedPorts are the ports that the soak never uses: the standard media
// ports, which belong to other software of the host, and the fixed ports of
// the test suite, which runs on the same host.
func ReservedPorts() []int {
	return []int{
		554, 1935, 8554,
		11935, 15000, 15001, 18000, 18001, 18554, 19000,
		19350, 19351, 19352, 19353, 19354, 19355, 19359, 19361, 19362, 19363, 19364, 19999,
	}
}
