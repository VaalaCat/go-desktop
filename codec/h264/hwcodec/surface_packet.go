package hwcodec

import (
	"encoding/binary"
	"errors"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

func hasStartCode(b []byte) bool {
	return len(b) >= 4 && b[0] == 0 && b[1] == 0 && (b[2] == 1 || b[2] == 0 && b[3] == 1)
}

// nativeAVCHeader accepts Annex-B or AVCDecoderConfigurationRecord. It
// returns only parameter sets and the NAL length field size in the latter
// format. Hardware encoders vary in how they publish the sequence header.
func nativeAVCHeader(b []byte) (header []byte, lengthSize int, err error) {
	if len(b) == 0 {
		return nil, 4, nil
	}
	if len(b) > 1<<20 {
		return nil, 0, errors.New("hwcodec: oversized AVC configuration")
	}
	if hasStartCode(b) {
		for _, n := range annexb.Split(b) {
			if len(n) > 0 && (n[0]&31 == 7 || n[0]&31 == 8) {
				header = annexb.AppendUnit(header, n)
			}
		}
		return header, 4, nil
	}
	if len(b) < 7 || b[0] != 1 {
		return nil, 0, errors.New("hwcodec: invalid AVC configuration")
	}
	lengthSize = int(b[4]&3) + 1
	if lengthSize == 3 {
		return nil, 0, errors.New("hwcodec: invalid AVC length width")
	}
	count := int(b[5] & 31)
	b = b[6:]
	read := func(n, typ int) error {
		if n == 0 {
			return errors.New("hwcodec: missing AVC parameter sets")
		}
		for i := 0; i < n; i++ {
			if len(b) < 2 {
				return errors.New("hwcodec: truncated AVC parameter length")
			}
			size := int(binary.BigEndian.Uint16(b))
			b = b[2:]
			if size == 0 || size > len(b) || int(b[0]&31) != typ {
				return errors.New("hwcodec: invalid AVC parameter NAL")
			}
			header = annexb.AppendUnit(header, b[:size])
			b = b[size:]
		}
		return nil
	}
	if err = read(count, 7); err != nil {
		return nil, 0, err
	}
	if len(b) == 0 {
		return nil, 0, errors.New("hwcodec: missing AVC PPS count")
	}
	count = int(b[0])
	b = b[1:]
	if err = read(count, 8); err != nil {
		return nil, 0, err
	}
	return header, lengthSize, nil
}
func nativeAVCPacket(b, header []byte, lengthSize int, reset bool) ([]byte, error) {
	if len(b) == 0 || len(b) > maxCompressedAU {
		return nil, errors.New("hwcodec: invalid AVC packet size")
	}
	// Media Foundation normally produces Annex-B. When an AVC NAL length
	// width is explicitly negotiated, length-prefixed output is supported.
	if !hasStartCode(b) {
		var err error
		b, err = annexb.FromLengthPrefixed(nil, b, lengthSize)
		if err != nil {
			return nil, err
		}
	}
	hasPicture := false
	for _, n := range annexb.Split(b) {
		if len(n) > 0 && (n[0]&31 == 1 || n[0]&31 == 5) {
			hasPicture = true
			break
		}
	}
	if !hasPicture {
		return nil, errors.New("hwcodec: missing H264 picture")
	}
	if reset {
		if h264.ValidateStart(b) == nil {
			return b, nil
		}
		if len(header) == 0 || len(header) > maxCompressedAU-len(b) {
			return nil, errors.New("hwcodec: no reset SPS/PPS")
		}
		p := make([]byte, 0, len(header)+len(b))
		p = append(p, header...)
		p = append(p, b...)
		if err := h264.ValidateStart(p); err != nil {
			return nil, err
		}
		b = p
	}
	return b, nil
}
