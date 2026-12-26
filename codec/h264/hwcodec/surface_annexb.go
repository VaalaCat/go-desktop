package hwcodec

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

const maxCompressedAU = 16 << 20

// Native low-latency desktop decode only accepts complete access units.
// Parameter sets are separated for VideoToolbox; compressed NALs are copied
// to AVCC framing. No decoded picture bytes are ever copied.
func surfaceAU(au []byte) (sps, pps, payload []byte, idr bool, err error) {
	if len(au) == 0 || len(au) > maxCompressedAU {
		return nil, nil, nil, false, errors.New("hwcodec: invalid compressed access unit size")
	}
	var vcl bool
	for _, nal := range annexb.Split(au) {
		if len(nal) == 0 {
			continue
		}
		switch nal[0] & 31 {
		case 7:
			if len(nal) < 4 || len(nal) > 64<<10 {
				return nil, nil, nil, false, errors.New("hwcodec: invalid SPS")
			}
			if sps != nil && !bytes.Equal(sps, nal) {
				return nil, nil, nil, false, errors.New("hwcodec: multiple SPS in native AU")
			}
			sps = bytes.Clone(nal)
		case 8:
			if len(nal) < 2 || len(nal) > 64<<10 {
				return nil, nil, nil, false, errors.New("hwcodec: invalid PPS")
			}
			if pps != nil && !bytes.Equal(pps, nal) {
				return nil, nil, nil, false, errors.New("hwcodec: multiple PPS in native AU")
			}
			pps = bytes.Clone(nal)
		case 1, 5:
			vcl = true
			idr = idr || nal[0]&31 == 5
			fallthrough
		case 6:
			if len(payload) > maxCompressedAU-len(nal)-4 {
				return nil, nil, nil, false, errors.New("hwcodec: AVCC payload too large")
			}
			payload = binary.BigEndian.AppendUint32(payload, uint32(len(nal)))
			payload = append(payload, nal...)
		}
	}
	if !vcl {
		payload = nil
	}
	return
}
