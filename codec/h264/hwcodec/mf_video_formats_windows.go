//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"encoding/binary"
	"errors"
	"fmt"

	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfwire"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

type mfVideoSpec struct {
	codec         media.Codec
	subtype, dxva sys.GUID
	profile       uint32
	nal           bool
}

func mfSpec(c media.Codec) (mfVideoSpec, error) {
	switch c {
	case "", media.H264:
		return mfVideoSpec{media.H264, sys.MFVideoFormat_H264, sys.D3D11_DECODER_PROFILE_H264_VLD_NOFGT, sys.EAVEncH264VProfile_Base, true}, nil
	case media.H265:
		return mfVideoSpec{media.H265, sys.MFVideoFormat_HEVC, sys.D3D11_DECODER_PROFILE_HEVC_VLD_MAIN, sys.EAVEncH265VProfile_Main_420_8, true}, nil
	case media.AV1:
		return mfVideoSpec{media.AV1, sys.MFVideoFormat_AV1, sys.D3D11_DECODER_PROFILE_AV1_VLD_PROFILE0, 0, false}, nil
	default:
		return mfVideoSpec{}, video.ErrUnsupported
	}
}

const mfTimeScale = mfwire.TimeScale

func mfRescale(v, from, to int64) (int64, error) { return mfwire.Rescale(v, from, to) }

func mfCodecHeader(spec mfVideoSpec, b []byte) ([]byte, int, error) {
	switch spec.codec {
	case media.H264:
		return nativeAVCHeader(b)
	case media.H265:
		return mfwire.HEVCHeader(b)
	case media.AV1:
		p, e := mfwire.AV1Header(b)
		return p, 0, e
	default:
		return nil, 0, video.ErrUnsupported
	}
}
func mfPacketHasKey(spec mfVideoSpec, b, header []byte) (bool, error) {
	switch spec.codec {
	case media.H264:
		if !hasStartCode(b) {
			return false, errors.New("hwcodec: invalid H264 Annex-B")
		}
		key, pic := false, false
		for _, n := range annexb.Split(b) {
			if len(n) > 0 && n[0]&31 == 5 {
				key = true
				pic = true
			}
			if len(n) > 0 && n[0]&31 == 1 {
				pic = true
			}
		}
		if !pic {
			return false, errors.New("hwcodec: missing H264 picture")
		}
		return key, nil
	case media.H265:
		k, p, _, _, _, e := mfwire.HEVCShape(b)
		if e != nil || !p {
			return false, errors.New("hwcodec: invalid HEVC access unit")
		}
		return k, nil
	case media.AV1:
		return mfwire.AV1Key(b, header)
	default:
		return false, video.ErrUnsupported
	}
}
func mfNormalizePacket(spec mfVideoSpec, b, header []byte, length int, reset bool) ([]byte, error) {
	if len(b) == 0 || len(b) > maxCompressedAU {
		return nil, errors.New("hwcodec: invalid compressed output size")
	}
	if spec.codec == media.H264 {
		return nativeAVCPacket(b, header, length, reset)
	}
	if spec.codec == media.H265 {
		return mfwire.NormalizeHEVC(b, header, length, reset)
	}
	if spec.codec == media.AV1 {
		return mfwire.NormalizeAV1(b, header, reset)
	}
	return nil, video.ErrUnsupported
}
func mfCompressedInput(spec mfVideoSpec, au []byte) (data, lengths []byte, err error) {
	if spec.codec == media.H264 {
		return mfNALSample(au)
	}
	if spec.codec == media.H265 {
		_, pic, _, _, _, e := mfwire.HEVCShape(au)
		if e != nil || !pic {
			return nil, nil, errors.New("hwcodec: missing complete HEVC picture")
		}
		for _, n := range annexb.Split(au) {
			if len(data) > maxCompressedAU-4-len(n) {
				return nil, nil, errors.New("hwcodec: oversized HEVC input")
			}
			data = annexb.AppendUnit(data, n)
			lengths = binary.LittleEndian.AppendUint32(lengths, uint32(len(n)+4))
		}
		return data, lengths, nil
	}
	if spec.codec == media.AV1 {
		t, e := av1.ParseTemporalUnit(au, nil)
		if e != nil || !t.HasFrame {
			return nil, nil, fmt.Errorf("hwcodec: malformed AV1 sample: %v", e)
		}
		return av1.StripTemporalDelimiters(au, t.OBUs), nil, nil
	}
	return nil, nil, video.ErrUnsupported
}
