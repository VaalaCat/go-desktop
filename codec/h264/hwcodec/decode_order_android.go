package hwcodec

import (
	avc "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/h264"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

// H264DecodeOrderAccessUnit copies a no-B-frame Annex B access unit and sets its SPS reorder bound.
func H264DecodeOrderAccessUnit(data []byte) ([]byte, error) {
	out := make([]byte, 0, len(data))
	for _, nal := range annexb.Split(data) {
		if len(nal) == 0 {
			continue
		}
		if nal[0]&31 == avc.NALSPS {
			var err error
			nal, err = avc.SPSDecodeOrder(nal)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, 0, 0, 0, 1)
		out = append(out, nal...)
	}
	if len(out) == 0 {
		return nil, avc.ErrSyntax
	}
	return out, nil
}
