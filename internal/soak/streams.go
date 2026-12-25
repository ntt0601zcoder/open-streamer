package soak

import (
	"slices"
	"strconv"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The names that streams, templates and policies refer to each other by.
const (
	initNVENCStream   = "abr-nv" // runs only with Plan.NVENC
	initAV1Stream     = "s-av1"  // copies a rendition of abr-nv
	initEditTemplate  = "soak-edit"
	initRulesPolicy   = "soak-rules"
	initTokenPolicy   = "soak-token"
	initWatermarkFile = "mark.png"
	initMount         = "soak" // the VOD mount of Layout.MediaDir
)

// initURL is a URL of the soak: every address in it is on the loopback.
func initURL(scheme string, port int, rest string) string {
	return scheme + "://127.0.0.1:" + strconv.Itoa(port) + rest
}

// initInput is a stream's or a template's only input, a URL alone.
func initInput(url string) []spec.Input { return []spec.Input{{URL: url}} }

// initNeedsNVENC reports whether a stream runs only with NVENC.
func initNeedsNVENC(name string) bool { return name == initNVENCStream || name == initAV1Stream }

// initPull is the URL of the server's own HTTP-TS output of a stream, over
// HTTPS. The certificate there is the soak's, which the server's inputs do not
// trust.
func initPull(ports Ports, stream string) string {
	return initURL("https+insecure", ports.HTTPS, "/live/"+stream+"/stream.ts")
}

// initReads are the streams of the soak that d reads: those it copies, whole
// or one rendition, and the one it pulls from the server's own listener.
func initReads(d spec.Stream, ports Ports) []string {
	inputs := d.Inputs
	for _, t := range Templates(Plan{}) {
		if t.Name == d.Template {
			inputs = t.Inputs
		}
	}
	var out []string
	for _, in := range inputs {
		if from, ok := strings.CutPrefix(in.URL, "copy://"); ok {
			name, _, _ := strings.Cut(from, "_") // copy://<stream>_<rendition>
			out = append(out, name)
		}
		if in.URL == initPull(ports, "s-udp") {
			out = append(out, "s-udp")
		}
	}
	return out
}

// StreamDocs are the streams of p as the config holds them, in the order of
// the Streams table: abr-nv, and s-av1, which copies it, only with p.NVENC.
func StreamDocs(p Plan, s Secrets) []spec.Stream {
	return slices.DeleteFunc(initTable(p.Ports, s), func(d spec.Stream) bool {
		return !slices.Contains(p.Streams, d.Name) || initNeedsNVENC(d.Name) && !p.NVENC
	})
}

// initTable is the whole Streams table.
func initTable(ports Ports, s Secrets) []spec.Stream {
	rules, token := initRulesPolicy, initTokenPolicy
	english, noBFrames, margin := "en", -1, 5.0
	push := func(path string) string {
		return initURL("rtmp", ports.MTXRTMP, "/"+path+"?user="+initMTXPusher+"&pass="+s.MTXPubPass)
	}
	return []spec.Stream{
		{
			Name: "s-rtmp",
			// The first of the two sets that edit-meta changes between. It
			// reads the state back from the title.
			Title:          "soak-meta-a",
			Description:    "The first of the two sets of edit-meta.",
			Tags:           []string{"soak", "set-a"},
			Inputs:         initInput(initURL("rtmp", ports.RTMPListen, "/ingest/s-rtmp?mode=listen")),
			Outputs:        &spec.Outputs{HLS: true, DASH: true, HTTPTS: true, RTMP: true, RTSP: true, SRT: true},
			PlaybackPolicy: &rules,
		},
		{
			Name:    "s-rtmps",
			Inputs:  initInput(initURL("rtmps", ports.RTMPS, "/ingest/s-rtmps?mode=listen")),
			Outputs: &spec.Outputs{HLS: true, RTMP: true, RTSP: true},
		},
		{
			Name:   "s-rtsp",
			Inputs: initInput("rtsp://" + mtxReader + ":" + s.MTXReadPass + "@127.0.0.1:" + strconv.Itoa(ports.MTXRTSP) + "/" + initMTXPull),
			Outputs: &spec.Outputs{RTSP: true, DASH: true, Push: []spec.Push{
				{Name: "relay", URL: push(initMTXPush)},
				{Name: "spare", URL: push("live/soak-off"), Disabled: true}, // the server never connects to it
			}},
		},
		{
			Name: "s-hls",
			Inputs: []spec.Input{{
				URL:     initURL("http", ports.MTXHLS, "/"+initMTXPull+"/index.m3u8"),
				Headers: map[string]string{"Authorization": "Basic " + initBasic(mtxReader, s.MTXReadPass)},
			}},
			Outputs: &spec.Outputs{DASH: true},
		},
		{
			Name:    "s-srtl",
			Inputs:  initInput(initURL("srt", ports.SRTListener, "?mode=listener&passphrase="+s.SRTInPassphrase)),
			Outputs: &spec.Outputs{HLS: true},
		},
		{
			Name:           "s-srtc",
			Inputs:         initInput(initURL("srt", ports.SRTCallerTarget, "?streamid=%23!::r=soak-srtc,s="+s.SRTStreamS)),
			Outputs:        &spec.Outputs{HTTPTS: true, SRT: true, SRTPassphrase: s.SRTPassphrase},
			PlaybackPolicy: &token,
		},
		{
			Name:    "s-udp",
			Inputs:  initInput(initURL("udp", ports.UDP, "")),
			Outputs: &spec.Outputs{HLS: true, HTTPTS: true},
		},
		{
			Name:    "s-rtp",
			Inputs:  initInput(initURL("udp", ports.RTP, "")),
			Outputs: &spec.Outputs{RTSP: true},
		},
		{
			Name:    "s-httpts",
			Inputs:  initInput(initPull(ports, "s-udp")),
			Outputs: &spec.Outputs{RTMP: true},
		},
		{
			Name:          "s-vod",
			Inputs:        initInput(initMount + "://loop.mp4"),
			AudioLanguage: &english,
			Outputs:       &spec.Outputs{HLS: true, SRT: true},
		},
		{
			Name: "s-fo",
			Inputs: []spec.Input{
				{URL: initURL("rtsp", ports.MTXRTSP, "/"+initMTXFailover), TimeoutSec: 5},
				{URL: "copy://s-vod"},
			},
			DVR:            &spec.DVR{RetentionHours: 1},
			Outputs:        &spec.Outputs{HLS: true, HTTPTS: true, RTMP: true},
			PlaybackPolicy: &rules,
		},
		{
			// No copy rendition here nor in abr-nv, which copies this input:
			// the transcoder refuses one beside a watermark.
			Name:   "abr-sw",
			Inputs: initInput(initURL("srt", ports.LadderSRT, "?mode=listener")),
			Transcode: &spec.Transcode{
				Renditions: []spec.Rendition{
					{Label: "480p", Encoder: "x264", Width: 640, Height: 480, ResizeMode: "pad", Profile: "main", Level: "3.1", BitrateKbps: 900},
					{Label: "360p", Codec: "h265", Encoder: "x265", Height: 360, Framerate: "25/2", BitrateKbps: 400},
				},
				Audio:     &spec.Audio{Copy: true},
				Watermark: &spec.Watermark{Text: "soak-en"}, // edit-live changes it with the language of s-vod
				Video:     &spec.VideoOptions{KeyframeIntervalSec: 4, Deinterlace: "tff"},
			},
			Thumbnail: &spec.Thumbnail{IntervalSec: 10},
			Outputs:   &spec.Outputs{HLS: true, DASH: true, PlayAuth: true},
		},
		{
			Name:   initNVENCStream,
			Inputs: initInput("copy://abr-sw"),
			Transcode: &spec.Transcode{
				Renditions: []spec.Rendition{
					{Label: "720p", Codec: "h264", Encoder: "nvenc", Height: 720, BitrateKbps: 2500, NoFallback: true},
					{Label: "360p", Codec: "h265", Encoder: "nvenc", Height: 360, BitrateKbps: 500, BFrames: &noBFrames, NoFallback: true},
					{Label: "240p", Codec: "av1", Encoder: "svtav1", Height: 240, Framerate: "25/2", BitrateKbps: 200},
				},
				Watermark: &spec.Watermark{Image: initWatermarkFile},
			},
			Outputs: &spec.Outputs{HLS: true, RTMP: true},
		},
		{
			Name:   "abr-churn",
			Inputs: initInput("copy://s-rtmp"),
			Transcode: &spec.Transcode{
				Renditions: []spec.Rendition{{Label: "240p", Encoder: "x264", Height: 240, BitrateKbps: 300}},
				Audio:      &spec.Audio{Copy: true},
			},
			Thumbnail: &spec.Thumbnail{IntervalSec: 10},
			Outputs:   &spec.Outputs{HLS: true},
		},
		{Name: "s-tpl", Template: initEditTemplate},
		{Name: "s-churn", Inputs: initInput("copy://s-vod"), Outputs: &spec.Outputs{HLS: true}},
		{
			// A ladder on a source that starts a new epoch every 10 minutes.
			// No edit names it, so its one child lives the whole run.
			Name:   "abr-loop",
			Inputs: initInput(initMount + "://loop.mp4"),
			Transcode: &spec.Transcode{
				Renditions: []spec.Rendition{
					{Label: "240p", Encoder: "x264", Height: 240, BitrateKbps: 200},
					{Label: "144p", Encoder: "x264", Height: 144, Framerate: "25/2", BitrateKbps: 100},
				},
				Audio:     &spec.Audio{GainDB: -6, BitrateKbps: 64},
				Watermark: &spec.Watermark{Text: "soak-loop", Position: "br", MarginXPct: &margin, MarginYPct: &margin},
			},
			DVR:     &spec.DVR{RetentionHours: 1, Renditions: &spec.DVRRenditions{Mode: spec.RecordFirst}},
			Live:    &spec.Live{SegmentSec: 4, WindowSegments: 8},
			Outputs: &spec.Outputs{HLS: true},
		},
		{Name: initAV1Stream, Inputs: initInput("copy://" + initNVENCStream + "_240p"), Outputs: &spec.Outputs{DASH: true}},
	}
}

// Templates are soak-edit, which s-tpl takes everything from, and soak-rt,
// whose runtime streams the publishers of runtime-churn make.
func Templates(Plan) []spec.Template {
	rules := initRulesPolicy
	return []spec.Template{
		{
			Name:      initEditTemplate,
			Inputs:    initInput("copy://s-vod"),
			Thumbnail: &spec.Thumbnail{IntervalSec: 10},
			Outputs:   &spec.Outputs{HLS: true},
		},
		{
			Name:           "soak-rt",
			Prefixes:       []string{"soakrt"},
			MaxStreams:     4,
			Inputs:         initInput(spec.PublishURL),
			Outputs:        &spec.Outputs{HLS: true, RTMP: true},
			PlaybackPolicy: &rules,
		},
	}
}

// Policies are soak-rules, which judges by address, country and user agent,
// and soak-token, whose tokens the soak signs itself.
func Policies(_ Plan, s Secrets) []spec.Policy {
	return []spec.Policy{
		{
			Code:           initRulesPolicy,
			AllowIPs:       []string{"127.0.0.0/8"},
			DenyIPs:        []string{"127.0.0.9"},
			AllowCountries: []string{"VN"},
			DenyUserAgents: []string{"soak-denied-a"}, // edit-outputs changes it
		},
		{Code: initTokenPolicy, RequireToken: true, TokenSecret: s.PolicySecret},
	}
}
