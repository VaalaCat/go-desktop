package hwcodec

import (
	"encoding/binary"
	"errors"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

// mfNALSample canonicalizes one complete Annex-B access unit to 4-byte
// start codes and emits its exact DWORD span lengths (start code included).
// MF_NALU_LENGTH_SET on the input type declares a complete primary picture;
// the matching blob describes the exact sample byte partition, so the MFT
// does not have to wait for the following access-unit boundary.
func mfNALSample(au []byte) (sample, lengths []byte, err error) {
	if len(au) == 0 || len(au) > maxCompressedAU {
		return nil, nil, errors.New("hwcodec: invalid MF AU")
	}
	nals := annexb.Split(au)
	if len(nals) == 0 || len(nals) > 4096 {
		return nil, nil, errors.New("hwcodec: invalid MF NAL count")
	}
	sample = make([]byte, 0, len(au)+len(nals))
	lengths = make([]byte, 0, len(nals)*4)
	vcl := false
	for _, nal := range nals {
		if len(nal) == 0 || len(sample) > maxCompressedAU-4-len(nal) {
			return nil, nil, errors.New("hwcodec: invalid MF NAL length")
		}
		t := nal[0] & 31
		if t == 1 || t == 5 {
			vcl = true
		}
		sample = append(sample, 0, 0, 0, 1)
		sample = append(sample, nal...)
		lengths = binary.LittleEndian.AppendUint32(lengths, uint32(len(nal)+4))
	}
	if !vcl {
		return nil, nil, errors.New("hwcodec: MF sample requires a complete picture")
	}
	return sample, lengths, nil
}
