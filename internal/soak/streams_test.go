package soak_test

import (
	"encoding/base64"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

func itNames(docs []spec.Stream) []string {
	out := make([]string, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.Name)
	}
	return out
}

// itDoc is the stream of docs with a name.
func itDoc(t *testing.T, docs []spec.Stream, name string) spec.Stream {
	t.Helper()
	i := slices.IndexFunc(docs, func(d spec.Stream) bool { return d.Name == name })
	require.GreaterOrEqual(t, i, 0, name)
	return docs[i]
}

// itHost is the host and the port of a URL.
func itHost(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u.Host
}

// itResolved are the streams of p as they run, each with its template.
func itResolved(t *testing.T, p soak.Plan, s soak.Secrets) []spec.Stream {
	t.Helper()
	docs := soak.StreamDocs(p, s)
	for i, d := range docs {
		if d.Template == "" {
			continue
		}
		at := slices.IndexFunc(soak.Templates(p), func(tpl spec.Template) bool { return tpl.Name == d.Template })
		require.GreaterOrEqual(t, at, 0, d.Name)
		docs[i] = spec.Resolve(d, &soak.Templates(p)[at])
	}
	return docs
}

// itOutputs are the outputs that are on, in the table's words.
func itOutputs(o spec.Outputs) string {
	var on []string
	for _, k := range []struct {
		name string
		on   bool
	}{
		{"hls", o.HLS},
		{"dash", o.DASH},
		{"httpts", o.HTTPTS},
		{"rtmp", o.RTMP},
		{"rtsp", o.RTSP},
		{"srt", o.SRT},
		{"play_auth", o.PlayAuth},
	} {
		if k.on {
			on = append(on, k.name)
		}
	}
	return strings.Join(on, " ")
}

func TestStreamDocsMatchTable(t *testing.T) {
	t.Parallel()
	p, s := allStreamsPlan(), itSecrets()
	docs := soak.StreamDocs(p, s)
	policy := func(d spec.Stream) string {
		if d.PlaybackPolicy == nil {
			return ""
		}
		return *d.PlaybackPolicy
	}

	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("soak-mtx:canary-read"))
	table := []struct {
		name            string
		inputs          []spec.Input
		outputs, policy string
	}{
		{"s-rtmp", []spec.Input{{URL: "rtmp://127.0.0.1:21937/ingest/s-rtmp?mode=listen"}}, "hls dash httpts rtmp rtsp srt", "soak-rules"},
		{"s-rtmps", []spec.Input{{URL: "rtmps://127.0.0.1:21936/ingest/s-rtmps?mode=listen"}}, "hls rtmp rtsp", ""},
		{"s-rtsp", []spec.Input{{URL: "rtsp://soak-mtx:canary-read@127.0.0.1:28554/soak-rtsp"}}, "dash rtsp", ""},
		{"s-hls", []spec.Input{{URL: "http://127.0.0.1:28888/soak-rtsp/index.m3u8", Headers: map[string]string{"Authorization": basic}}}, "dash", ""},
		{"s-srtl", []spec.Input{{URL: "srt://127.0.0.1:29000?mode=listener&passphrase=canary-srt-in"}}, "hls", ""},
		{"s-srtc", []spec.Input{{URL: "srt://127.0.0.1:29100?streamid=%23!::r=soak-srtc,s=canary-stream-s"}}, "httpts srt", "soak-token"},
		{"s-udp", []spec.Input{{URL: "udp://127.0.0.1:25000"}}, "hls httpts", ""},
		{"s-rtp", []spec.Input{{URL: "udp://127.0.0.1:25002"}}, "rtsp", ""},
		{"s-httpts", []spec.Input{{URL: "https+insecure://127.0.0.1:28443/live/s-udp/stream.ts"}}, "rtmp", ""},
		{"s-vod", []spec.Input{{URL: "soak://loop.mp4"}}, "hls srt", ""},
		{"s-fo", []spec.Input{{URL: "rtsp://127.0.0.1:28554/soak-fo", TimeoutSec: 5}, {URL: "copy://s-vod"}}, "hls httpts rtmp", "soak-rules"},
		{"abr-sw", []spec.Input{{URL: "srt://127.0.0.1:29001?mode=listener"}}, "hls dash play_auth", ""},
		{"abr-nv", []spec.Input{{URL: "copy://abr-sw"}}, "hls rtmp", ""},
		{"abr-churn", []spec.Input{{URL: "copy://s-rtmp"}}, "hls", ""},
		{"s-tpl", nil, "", ""},
		{"s-churn", []spec.Input{{URL: "copy://s-vod"}}, "hls", ""},
		{"abr-loop", []spec.Input{{URL: "soak://loop.mp4"}}, "hls", ""},
		{"s-av1", []spec.Input{{URL: "copy://abr-nv_240p"}}, "dash", ""},
	}
	require.Len(t, docs, len(table))
	for i, want := range table {
		d := docs[i]
		require.Equal(t, want.name, d.Name)
		require.Equal(t, want.inputs, d.Inputs, want.name)
		if d.Outputs != nil {
			require.Equal(t, want.outputs, itOutputs(*d.Outputs), want.name)
		} else {
			require.Empty(t, want.outputs, want.name)
		}
		require.Equal(t, want.policy, policy(d), want.name)
		require.False(t, d.Disabled, want.name)
		require.Equal(t, want.name == "s-fo" || want.name == "abr-loop", d.DVR != nil, want.name)
		require.Equal(t, want.name == "abr-loop", d.Live != nil, want.name)
		require.Equal(t, want.name == "s-rtmp", d.Title != "" || d.Description != "" || len(d.Tags) > 0, want.name)
		if d.Outputs != nil && len(d.Outputs.Push) > 0 {
			require.Equal(t, "s-rtsp", want.name)
		}
	}
	require.Equal(t, []spec.Push{
		{URL: "rtmp://127.0.0.1:21945/live/soak-push?user=soak-pub&pass=canary-pub", Name: "relay"},
		{URL: "rtmp://127.0.0.1:21945/live/soak-off?user=soak-pub&pass=canary-pub", Name: "spare", Disabled: true},
	}, itDoc(t, docs, "s-rtsp").Outputs.Push)
	meta := itDoc(t, docs, "s-rtmp")
	require.Equal(t, "soak-meta-a", meta.Title)
	require.NotEmpty(t, meta.Description)
	require.Len(t, meta.Tags, 2)
	require.Equal(t, s.SRTPassphrase, itDoc(t, docs, "s-srtc").Outputs.SRTPassphrase)
	require.Equal(t, "en", *itDoc(t, docs, "s-vod").AudioLanguage)
	require.Equal(t, spec.DVR{RetentionHours: 1}, *itDoc(t, docs, "s-fo").DVR)
	require.Equal(t, "soak-edit", itDoc(t, docs, "s-tpl").Template)

	t.Run("ladders", func(t *testing.T) {
		noB := -1
		sw, nv, churn := itDoc(t, docs, "abr-sw"), itDoc(t, docs, "abr-nv"), itDoc(t, docs, "abr-churn")
		require.Equal(t, []spec.Rendition{
			{Label: "480p", Encoder: "x264", Width: 640, Height: 480, ResizeMode: "pad", Profile: "main", Level: "3.1", BitrateKbps: 900},
			{Label: "360p", Codec: "h265", Encoder: "x265", Height: 360, Framerate: "25/2", BitrateKbps: 400},
		}, sw.Transcode.Renditions)
		require.Equal(t, spec.VideoOptions{KeyframeIntervalSec: 4, Deinterlace: "tff"}, *sw.Transcode.Video)
		require.True(t, sw.Transcode.Audio.Copy)
		require.NotEmpty(t, sw.Transcode.Watermark.Text)
		require.Equal(t, 10, sw.Thumbnail.IntervalSec)

		require.Equal(t, []spec.Rendition{
			{Label: "720p", Codec: "h264", Encoder: "nvenc", Height: 720, BitrateKbps: 2500, NoFallback: true},
			{Label: "360p", Codec: "h265", Encoder: "nvenc", Height: 360, BitrateKbps: 500, BFrames: &noB, NoFallback: true},
			{Label: "240p", Codec: "av1", Encoder: "svtav1", Height: 240, Framerate: "25/2", BitrateKbps: 200},
		}, nv.Transcode.Renditions)
		require.Equal(t, "mark.png", nv.Transcode.Watermark.Image)
		require.Nil(t, nv.Transcode.Video, "it keeps the keyframes of the source")

		require.Equal(t, []spec.Rendition{{Label: "240p", Encoder: "x264", Height: 240, BitrateKbps: 300}}, churn.Transcode.Renditions)
		require.True(t, churn.Transcode.Audio.Copy)
		require.Equal(t, 10, churn.Thumbnail.IntervalSec)

		loop, av1, five := itDoc(t, docs, "abr-loop"), itDoc(t, docs, "s-av1"), 5.0
		require.Equal(t, spec.Transcode{
			Renditions: []spec.Rendition{
				{Label: "240p", Encoder: "x264", Height: 240, BitrateKbps: 200},
				{Label: "144p", Encoder: "x264", Height: 144, Framerate: "25/2", BitrateKbps: 100},
			},
			Audio:     &spec.Audio{GainDB: -6, BitrateKbps: 64},
			Watermark: &spec.Watermark{Text: "soak-loop", Position: "br", MarginXPct: &five, MarginYPct: &five},
		}, *loop.Transcode)
		require.Equal(t, spec.Live{SegmentSec: 4, WindowSegments: 8}, *loop.Live)
		require.Equal(t, spec.DVR{RetentionHours: 1, Renditions: &spec.DVRRenditions{Mode: spec.RecordFirst}}, *loop.DVR)
		require.Nil(t, loop.Thumbnail)
		require.Nil(t, av1.Transcode)
		require.Nil(t, av1.Thumbnail)

		for _, d := range docs {
			for _, r := range d.Ladder() {
				fps := map[string]float64{"": 25, "25/2": 12.5}[r.Framerate]
				require.InDelta(t, fps, soak.RungFPS(d.Name, r.Label), 0, "%s %s", d.Name, r.Label)
			}
		}
	})
	t.Run("templates", func(t *testing.T) {
		templates := soak.Templates(p)
		require.Len(t, templates, 2)
		edit, rt := templates[0], templates[1]
		require.Equal(t, "soak-edit", edit.Name)
		require.Equal(t, []spec.Input{{URL: "copy://s-vod"}}, edit.Inputs)
		require.Equal(t, "hls", itOutputs(*edit.Outputs))
		require.Equal(t, 10, edit.Thumbnail.IntervalSec)
		require.Empty(t, edit.Prefixes)
		require.Equal(t, "soak-rt", rt.Name)
		require.Equal(t, []spec.Input{{URL: "publish://"}}, rt.Inputs)
		require.Equal(t, []string{"soakrt"}, rt.Prefixes)
		require.False(t, rt.PublishAuth)
		require.Equal(t, 4, rt.MaxStreams)
		require.Equal(t, "hls rtmp", itOutputs(*rt.Outputs))
		require.Equal(t, "soak-rules", *rt.PlaybackPolicy)
	})
	t.Run("players", func(t *testing.T) {
		// Every player's output is on, and asks for what the player has.
		running := itResolved(t, p, s)
		for _, pl := range soak.Players(p) {
			if pl.Output == "push" {
				push := itDoc(t, running, "s-rtsp").Outputs.Push
				require.Contains(t, push[0].URL, "/live/"+pl.Stream+"?")
				continue
			}
			d := itDoc(t, running, pl.Stream)
			require.Contains(t, strings.Fields(itOutputs(*d.Outputs)), pl.SessionOutput(), pl.Row)
			require.Equal(t, pl.Token, d.Outputs.PlayAuth, pl.Row)
			require.Equal(t, pl.PolicyToken, policy(d) == "soak-token", pl.Row)
			require.Equal(t, pl.Passphrase, d.Outputs.SRTPassphrase != "", pl.Row)
			if pl.SessionOutput() == "rtmp" { // conform.ReadRTMP reports every av01 tag
				require.False(t, slices.ContainsFunc(d.Ladder(), func(r spec.Rendition) bool { return r.Codec == "av1" }), pl.Row)
			}
		}
	})
	t.Run("without NVENC", func(t *testing.T) {
		p := allStreamsPlan()
		p.NVENC = false
		require.Equal(t, slices.DeleteFunc(itNames(docs), func(n string) bool { return n == "abr-nv" || n == "s-av1" }), itNames(soak.StreamDocs(p, s)))
		require.NotContains(t, itNames(soak.StreamDocs(without(allStreamsPlan(), "s-vod"), s)), "s-vod")
		_, err := soak.ConfigText(p, s)
		require.NoError(t, err)
	})
}

// TestNoWatermarkWithCopy: the transcoder refuses a watermark beside a copy
// rendition when it is built, which no check of the config sees.
func TestNoWatermarkWithCopy(t *testing.T) {
	marked := 0
	for _, nvenc := range []bool{false, true} {
		p := allStreamsPlan()
		p.NVENC = nvenc
		check := func(name string, tr *spec.Transcode) {
			if tr == nil || tr.Watermark == nil || tr.Watermark.Text == "" && tr.Watermark.Image == "" {
				return
			}
			marked++
			for _, r := range tr.Renditions {
				require.False(t, r.Copy, "%s %s", name, r.Label)
			}
		}
		for _, d := range soak.StreamDocs(p, itSecrets()) {
			check(d.Name, d.Transcode)
		}
		for _, tpl := range soak.Templates(p) {
			check(tpl.Name, tpl.Transcode)
		}
	}
	require.Equal(t, 5, marked, "abr-sw and abr-loop twice, and abr-nv")
}
