// Package fmp4 writes single-track CMAF init and media segments of H.264,
// H.265, AV1 and AAC, and reads fragmented and progressive MP4.
package fmp4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	mp4av1 "github.com/Eyevinn/mp4ff/av1"
	"github.com/Eyevinn/mp4ff/mp4"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

const (
	videoTimescale  = 90000
	defaultVideoDur = 3600
	aacFrameSamples = 1024
	trackID         = 1
)

// Timing describes a segment in track timescale units.
type Timing struct {
	BaseTime, Earliest, Duration uint64
}

// Timescale returns the track timescale: 90000 for video, the sample rate for audio.
func Timescale(c *media.TrackConfig) uint32 {
	if c.Codec.Kind() == media.KindAudio {
		return uint32(c.SampleRate)
	}
	return videoTimescale
}

// Init writes the init segment of a single track with track ID 1. An AV1
// track gets an "av01" visual sample entry whose av1C box is the
// configuration record of the config's sequence header (av1.ConfigRecord),
// that header its configOBUs.
func Init(c *media.TrackConfig) ([]byte, error) {
	init := mp4.CreateEmptyInit()
	switch c.Codec {
	case media.CodecH264, media.CodecH265:
		init.AddEmptyTrack(videoTimescale, "video", "und")
		trak := init.Moov.Trak
		if len(c.SPS) == 0 || len(c.PPS) == 0 || (c.Codec == media.CodecH265 && len(c.VPS) == 0) {
			return nil, fmt.Errorf("fmp4: init: %v config lacks parameter sets", c.Codec)
		}
		var err error
		if c.Codec == media.CodecH264 {
			err = trak.SetAVCDescriptor("avc1", c.SPS, c.PPS, true)
		} else {
			err = trak.SetHEVCDescriptor("hvc1", c.VPS, c.SPS, c.PPS, nil, true)
		}
		if err != nil {
			return nil, fmt.Errorf("fmp4: init: video descriptor: %w", err)
		}
	case media.CodecAAC:
		if c.SampleRate <= 0 || c.SampleRate > 65535 {
			return nil, fmt.Errorf("fmp4: init: sample rate %d out of range", c.SampleRate)
		}
		if c.Channels <= 0 || c.Channels > 65535 {
			return nil, fmt.Errorf("fmp4: init: channel count %d out of range", c.Channels)
		}
		init.AddEmptyTrack(uint32(c.SampleRate), "audio", "und")
		entry := mp4.CreateAudioSampleEntryBox("mp4a", uint16(c.Channels), 16, uint16(c.SampleRate), mp4.CreateEsdsBox(c.ASC))
		init.Moov.Trak.Mdia.Minf.Stbl.Stsd.AddChild(entry)
	case media.CodecAV1:
		if err := av1Entry(init, c); err != nil {
			return nil, fmt.Errorf("fmp4: init: %w", err)
		}
	default:
		return nil, fmt.Errorf("fmp4: init: unsupported codec %v", c.Codec)
	}
	var buf bytes.Buffer
	if err := init.Encode(&buf); err != nil {
		return nil, fmt.Errorf("fmp4: init: encode: %w", err)
	}
	return buf.Bytes(), nil
}

// av1Entry adds the video track of an AV1 config to init.
func av1Entry(init *mp4.InitSegment, c *media.TrackConfig) error {
	if len(c.SeqHeader) == 0 {
		return errors.New("av1 config lacks a sequence header")
	}
	if c.Width <= 0 || c.Width > 65535 || c.Height <= 0 || c.Height > 65535 {
		return fmt.Errorf("av1 picture size %dx%d out of range", c.Width, c.Height)
	}
	b, err := av1.ConfigRecord(c.SeqHeader)
	if err != nil {
		return err
	}
	rec, err := mp4av1.DecodeAV1CodecConfRec(b)
	if err != nil {
		return fmt.Errorf("av1 config record: %w", err)
	}
	init.AddEmptyTrack(videoTimescale, "video", "und")
	trak := init.Moov.Trak
	trak.Tkhd.Width = mp4.Fixed32(c.Width << 16) // the display size, as SetHEVCDescriptor sets it
	trak.Tkhd.Height = mp4.Fixed32(c.Height << 16)
	entry := mp4.CreateVisualSampleEntryBox("av01", uint16(c.Width), uint16(c.Height), &mp4.Av1CBox{CodecConfRec: rec})
	trak.Mdia.Minf.Stbl.Stsd.AddChild(entry)
	return nil
}

// Segment writes one media segment of frames in decode order. An AV1
// sample is the frame's OBUs, each Data element whole OBUs with their size
// fields, behind the config's sequence header OBU on a key frame, so every
// sync sample decodes on its own; it has no composition offset, since an
// AV1 frame has DTS == PTS.
func Segment(frames []media.Frame, c *media.TrackConfig, seq uint32) ([]byte, Timing, error) {
	if len(frames) == 0 {
		return nil, Timing{}, errors.New("fmp4: segment: no frames")
	}
	audio := c.Codec.Kind() == media.KindAudio
	switch c.Codec {
	case media.CodecAAC:
		if c.SampleRate <= 0 || c.SampleRate > 65535 {
			return nil, Timing{}, fmt.Errorf("fmp4: segment: sample rate %d out of range", c.SampleRate)
		}
	case media.CodecH264, media.CodecH265:
	case media.CodecAV1:
		for _, f := range frames {
			if f.Key && len(c.SeqHeader) == 0 {
				return nil, Timing{}, errors.New("fmp4: segment: av1 config lacks a sequence header")
			}
		}
	default:
		return nil, Timing{}, fmt.Errorf("fmp4: segment: unsupported codec %v", c.Codec)
	}
	frag, err := mp4.CreateFragment(seq, trackID)
	if err != nil {
		return nil, Timing{}, fmt.Errorf("fmp4: segment: fragment: %w", err)
	}
	decode := func(f media.Frame) int64 {
		if audio {
			return media.Rescale(f.DTS, c.SampleRate)
		}
		return f.DTS
	}
	var tm Timing
	var prevDur uint32
	for i, f := range frames {
		dt := decode(f)
		if dt < 0 {
			return nil, Timing{}, fmt.Errorf("fmp4: segment: negative decode time %d", dt)
		}
		var dur uint32
		switch {
		case i+1 < len(frames):
			next := decode(frames[i+1])
			if next <= dt {
				return nil, Timing{}, fmt.Errorf("fmp4: segment: decode time not increasing at frame %d", i)
			}
			dur = uint32(next - dt)
		case audio:
			dur = aacFrameSamples
		case prevDur != 0:
			dur = prevDur
		default:
			dur = defaultVideoDur
		}
		prevDur = dur

		var data []byte
		var cto int32
		flags := mp4.NonSyncSampleFlags
		if audio {
			if len(f.Data) != 1 {
				return nil, Timing{}, fmt.Errorf("fmp4: segment: audio frame %d has %d units", i, len(f.Data))
			}
			data = f.Data[0]
			flags = mp4.SyncSampleFlags
		} else {
			if f.Key {
				flags = mp4.SyncSampleFlags
			}
			if c.Codec == media.CodecAV1 {
				data = av1Sample(f, c)
			} else {
				cto = int32(f.PTS - f.DTS)
				data = lengthPrefixed(f.Data)
			}
		}
		frag.AddFullSample(mp4.FullSample{
			Sample:     mp4.Sample{Flags: flags, Dur: dur, Size: uint32(len(data)), CompositionTimeOffset: cto},
			DecodeTime: uint64(dt),
			Data:       data,
		})
		pt := uint64(int64(dt) + int64(cto))
		if i == 0 {
			tm.BaseTime, tm.Earliest = uint64(dt), pt
		} else {
			tm.Earliest = min(tm.Earliest, pt)
		}
		tm.Duration += uint64(dur)
	}
	seg := mp4.NewMediaSegment()
	seg.AddFragment(frag)
	var buf bytes.Buffer
	if err := seg.Encode(&buf); err != nil {
		return nil, Timing{}, fmt.Errorf("fmp4: segment: encode: %w", err)
	}
	return buf.Bytes(), tm, nil
}

// lengthPrefixed writes NAL units with 4-byte lengths.
func lengthPrefixed(nalus [][]byte) []byte {
	n := 0
	for _, u := range nalus {
		n += 4 + len(u)
	}
	data := make([]byte, 0, n)
	for _, u := range nalus {
		data = binary.BigEndian.AppendUint32(data, uint32(len(u)))
		data = append(data, u...)
	}
	return data
}

// av1Sample writes an AV1 frame's OBUs, the sequence header first on a key
// frame.
func av1Sample(f media.Frame, c *media.TrackConfig) []byte {
	n := 0
	if f.Key {
		n = len(c.SeqHeader)
	}
	for _, u := range f.Data {
		n += len(u)
	}
	data := make([]byte, 0, n)
	if f.Key {
		data = append(data, c.SeqHeader...)
	}
	for _, u := range f.Data {
		data = append(data, u...)
	}
	return data
}
