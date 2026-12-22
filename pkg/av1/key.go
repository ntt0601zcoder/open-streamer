package av1

// KeyFrame reports whether a temporal unit is a random access point: its
// first frame or frame header OBU starts a shown key frame
// (show_existing_frame 0, frame_type KEY_FRAME, show_frame 1, the first bits
// of uncompressed_header, AV1 5.9.2). With reduced_still_picture_header in
// seqHdr, the sequence header OBU in force, every frame is a key frame. A
// unit without a readable frame or frame header OBU is not a key frame, and
// so is a key frame shown later by show_existing_frame. obus may hold the
// unit's temporal delimiter and sequence header; they are passed over.
func KeyFrame(seqHdr []byte, obus []OBU) bool {
	for _, o := range obus {
		if o.Type != OBUFrame && o.Type != OBUFrameHeader {
			continue
		}
		s, err := one(o.Data)
		if err != nil || s.header == len(o.Data) {
			return false
		}
		if reducedStill(seqHdr) {
			return true
		}
		b := o.Data[s.header]
		showExisting, frameType, show := b>>7, b>>5&0x03, b>>4&0x01
		return showExisting == 0 && frameType == 0 && show == 1
	}
	return false
}

// reducedStill reports whether a sequence header OBU sets
// reduced_still_picture_header, the fifth bit of its payload after
// seq_profile (3 bits) and still_picture. Anything that is not one OBU with
// a payload reads as a full header.
func reducedStill(seqHdr []byte) bool {
	s, err := one(seqHdr)
	if err != nil || s.header == len(seqHdr) {
		return false
	}
	return seqHdr[s.header]&0x08 != 0
}
