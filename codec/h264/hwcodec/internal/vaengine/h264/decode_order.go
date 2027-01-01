package h264

import "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/bitstream"

// SPSDecodeOrder bounds output reordering for a stream encoded without B frames.
func SPSDecodeOrder(nal []byte) ([]byte, error) {
	var at int
	s, err := parseSPS(nal, &at)
	if err != nil {
		return nil, err
	}
	if s.PicOrderCntType == 2 || s.VUI.BitstreamRestriction && s.VUI.MaxNumReorderFrames == 0 {
		return nal, nil
	}
	r := bitstream.NewRBSP(nal[1:])
	w := bitstream.NewWriter()
	for at > 0 {
		n := min(64, at)
		b, err := r.ReadBits(n)
		if err != nil {
			return nil, err
		}
		w.WriteBits(b, n)
		at -= n
	}
	v := s.VUI
	if !v.BitstreamRestriction {
		v.MotionVectorsOverPicBoundaries = true
		v.MaxBitsPerMbDenom = 2
		v.Log2MaxMvLengthHorizontal, v.Log2MaxMvLengthVertical = 16, 16
	}
	v.BitstreamRestriction = true
	v.MaxNumReorderFrames, v.MaxDecFrameBuffering = 0, s.MaxNumRefFrames
	if !s.VUIPresent {
		w.WriteFlag(true)
		writeVUI(w, &v)
	} else {
		writeBitstreamRestrictions(w, &v)
	}
	w.Trailing()
	return NALUnit(int(nal[0]>>5), NALSPS, w.Bytes()), nil
}
