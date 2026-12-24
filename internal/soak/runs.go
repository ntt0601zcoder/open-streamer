package soak

// Run is one of the runs that the soak is made of: a whole soak of its own,
// with a part of the streams.
type Run struct {
	ID      string
	NVENC   bool     // InitOptions.NVENC
	Without []string // InitOptions.Without; a run without NVENC has no abr-nv either, which is not named here
	What    string   // what it is there for
}

// Runs are the two runs, in their order. Together they have every row. The
// rehearsal is no run: it has every stream. The caller owns the result.
func Runs() []Run {
	return []Run{
		{
			ID: "ladders", NVENC: true,
			Without: []string{
				"s-rtmps", "s-rtsp", "s-hls", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-fo",
				"abr-churn", "abr-loop", "s-tpl", "s-churn",
			},
			What: "the two large ladders, in software and with NVENC, the copied AV1 rendition, play tokens, thumbnails and watermarks",
		},
		{
			// Without NVENC there is no abr-nv.
			ID: "protocols", Without: []string{"s-srtl", "abr-sw", "s-av1"},
			What: "every other input and output, failover, recordings, templates, policies, and the two small ladders",
		},
	}
}

// RunByID returns the run with that ID.
func RunByID(id string) (Run, bool) {
	for _, r := range Runs() {
		if r.ID == id {
			return r, true
		}
	}
	return Run{}, false
}
