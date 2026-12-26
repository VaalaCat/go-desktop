// Pure Go compressed-data preparation for VideoToolbox native surfaces.
// Portable so real HEVC/AV1 fixtures can be verified without a Darwin host.
package hwcodec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/shibukawa/hwmediacodec/mediaformat"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

const maxVTParameterSets = 32
const maxVTParameterBytes = 64 << 10

func vtAnnexCodec(c media.Codec) mediaformat.Codec {
	if c == media.H265 {
		return mediaformat.HEVC
	}
	return mediaformat.H264
}

type vtParamStore struct {
	sets [3]map[uint32][]byte
}

func (s *vtParamStore) add(format mediaformat.Codec, t int, nal []byte) (bool, error) {
	if len(nal) < 2 || len(nal) > maxVTParameterBytes {
		return false, errors.New("hwcodec: invalid native parameter size")
	}
	kind, id, ok := annexb.ParameterSetID(format, t, nal)
	if !ok || kind < 0 || kind >= len(s.sets) {
		return false, errors.New("hwcodec: invalid native parameter set")
	}
	if bytes.Equal(s.sets[kind][id], nal) {
		return false, nil
	}
	if s.sets[kind] == nil {
		s.sets[kind] = map[uint32][]byte{}
	}
	count, total := 0, 0
	for k, sets := range s.sets {
		for key, b := range sets {
			if k == kind && key == id {
				continue
			}
			count++
			total += len(b)
		}
	}
	if count >= maxVTParameterSets || total > maxCompressedAU-len(nal) {
		return false, errors.New("hwcodec: parameter store limit")
	}
	s.sets[kind][id] = bytes.Clone(nal)
	return true, nil
}
func (s *vtParamStore) complete(c media.Codec) bool {
	return len(s.sets[1]) > 0 && len(s.sets[2]) > 0 && (c != media.H265 || len(s.sets[0]) > 0)
}
func (s *vtParamStore) ordered() [][]byte {
	var out [][]byte
	for _, sets := range s.sets {
		ids := make([]uint32, 0, len(sets))
		for id := range sets {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			out = append(out, sets[id])
		}
	}
	return out
}

// parseVTAnnexB accepts precisely one coded picture with optional in-band
// parameter sets. It supplies 4-byte length-prefixed compressed data.
// Parameter-only samples can be processed independently.
func parseVTAnnexB(c media.Codec, data []byte, store *vtParamStore) (payload []byte, key, changed bool, err error) {
	if (c != media.H264 && c != media.H265) || len(data) == 0 || len(data) > maxCompressedAU {
		return nil, false, false, errors.New("hwcodec: invalid native AnnexB payload")
	}
	format := vtAnnexCodec(c)
	reader := annexb.NewReader(bytes.NewReader(data), format)
	pictures := 0
	for {
		au, e := reader.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return nil, false, false, e
		}
		hasVCL := false
		for _, nal := range annexb.Split(au) {
			t := annexb.NALUnitType(format, nal)
			if t < 0 || nal[0]&0x80 != 0 || c == media.H265 && (nal[0]&1 != 0 || nal[1]>>3 != 0 || nal[1]&7 == 0) {
				return nil, false, false, errors.New("hwcodec: invalid or multilayer native NAL")
			}
			if annexb.IsParameterSet(format, t) {
				v, e := store.add(format, t, nal)
				if e != nil {
					return nil, false, false, e
				}
				changed = changed || v
				continue
			}
			if annexb.IsVCL(format, t) {
				hasVCL = true
				key = key || annexb.IsKeyframe(format, t)
			} else if !annexb.IsSEI(format, t) {
				continue
			}
			if len(nal) > maxCompressedAU-4-len(payload) {
				return nil, false, false, errors.New("hwcodec: native AU exceeds bound")
			}
			payload = binary.BigEndian.AppendUint32(payload, uint32(len(nal)))
			payload = append(payload, nal...)
		}
		if hasVCL {
			pictures++
		}
		if pictures > 1 {
			return nil, false, false, errors.New("hwcodec: expected one native coded picture")
		}
	}
	if pictures == 0 {
		payload = nil
	}
	return
}
func validateVTStart(c media.Codec, data []byte) error {
	var store vtParamStore
	p, key, _, err := parseVTAnnexB(c, data, &store)
	if err != nil {
		return err
	}
	if len(p) == 0 || !key || !store.complete(c) {
		return errors.New("hwcodec: native reset requires complete parameter sets and key picture")
	}
	return nil
}
func nativeEncodedKey(c media.Codec, data []byte) bool {
	format := vtAnnexCodec(c)
	for _, nal := range annexb.Split(data) {
		if annexb.IsKeyframe(format, annexb.NALUnitType(format, nal)) {
			return true
		}
	}
	return false
}

// Native AV1 output is 8-bit NV12. The existing portable parser and av1C
// builder provide exact sequence configuration; no RGB path or decoder fork.
func vtAV1Config(sh *av1.SequenceHeader, payload []byte, maxPixels int) ([]byte, error) {
	if sh == nil || sh.Profile != 0 || sh.BitDepth != 8 || sh.MonoChrome || sh.SubsamplingX != 1 || sh.SubsamplingY != 1 || sh.OperatingPoints != 1 || sh.OperatingPointIdc != 0 || sh.MaxFrameWidth < 1 || sh.MaxFrameHeight < 1 || sh.MaxFrameWidth > 65535 || sh.MaxFrameHeight > 65535 || int64(sh.MaxFrameWidth)*int64(sh.MaxFrameHeight) > int64(maxPixels) || len(payload) == 0 || len(payload) > maxVTParameterBytes {
		return nil, fmt.Errorf("hwcodec: incompatible AV1 native NV12 stream")
	}
	return av1.CodecConfigurationRecord(sh, payload), nil
}
