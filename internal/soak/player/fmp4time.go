package player

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/Eyevinn/mp4ff/mp4"
)

// The boxes that the players read.
const boxHeader = 8

// eachBox calls fn with every top-level box of b whose type is typ, its
// header included.
func eachBox(b []byte, typ string, fn func(box []byte) error) error {
	for len(b) > 0 {
		if len(b) < boxHeader {
			return fmt.Errorf("%w: mp4: a cut box header", errProtocol)
		}
		size := uint64(binary.BigEndian.Uint32(b))
		switch size {
		case 0: // to the end
			size = uint64(len(b))
		case 1:
			if len(b) < 2*boxHeader {
				return fmt.Errorf("%w: mp4: a cut box header", errProtocol)
			}
			size = binary.BigEndian.Uint64(b[boxHeader:])
		}
		if size < boxHeader || size > uint64(len(b)) {
			return fmt.Errorf("%w: mp4: a box beyond the end", errProtocol)
		}
		if string(b[4:8]) == typ {
			if err := fn(b[:size]); err != nil {
				return err
			}
		}
		b = b[size:]
	}
	return nil
}

// decodeBox decodes one box, turning a panic of the decoder into an error.
func decodeBox(b []byte) (box mp4.Box, err error) {
	defer func() {
		if r := recover(); r != nil {
			box, err = nil, fmt.Errorf("%w: mp4: the decoder gave up", errProtocol)
		}
	}()
	box, err = mp4.DecodeBox(0, bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%w: mp4: %w", errProtocol, err)
	}
	return box, nil
}

// initTime is what an init segment says of time.
type initTime struct {
	timescale uint32
	trex      *mp4.TrexBox // the defaults of the samples; may be nil
}

// readInit reads the timescale and the sample defaults of the one track of
// an init segment.
func readInit(b []byte) (initTime, error) {
	var in initTime
	err := eachBox(b, "moov", func(b []byte) error {
		box, err := decodeBox(b)
		if err != nil {
			return err
		}
		moov, ok := box.(*mp4.MoovBox)
		if !ok || moov.Trak == nil || moov.Trak.Mdia == nil || moov.Trak.Mdia.Mdhd == nil {
			return nil
		}
		in.timescale = moov.Trak.Mdia.Mdhd.Timescale
		if moov.Mvex != nil {
			in.trex = moov.Mvex.Trex
		}
		return nil
	})
	if err == nil && in.timescale == 0 {
		err = fmt.Errorf("%w: mp4: an init segment without a timescale", errProtocol)
	}
	return in, err
}

// segmentTime reads when a CMAF segment starts and how long it lasts, in its
// track's timescale: the tfdt of its first fragment and the durations of all
// its samples. It decodes the moof boxes only.
func segmentTime(b []byte, in initTime) (start, length uint64, err error) {
	found := false
	err = eachBox(b, "moof", func(b []byte) error {
		box, err := decodeBox(b)
		if err != nil {
			return err
		}
		moof, ok := box.(*mp4.MoofBox)
		if !ok || moof.Traf == nil || moof.Traf.Tfhd == nil || moof.Traf.Tfdt == nil {
			return fmt.Errorf("%w: mp4: a fragment without a time", errProtocol)
		}
		if !found {
			found, start = true, moof.Traf.Tfdt.BaseMediaDecodeTime()
		}
		for _, trun := range moof.Traf.Truns {
			length += trun.AddSampleDefaultValues(moof.Traf.Tfhd, in.trex)
		}
		return nil
	})
	if err == nil && !found {
		err = fmt.Errorf("%w: mp4: a segment without a fragment", errProtocol)
	}
	return start, length, err
}
