// Package mfwire implements portable compressed-stream/timestamp handling for
// Media Foundation. It never opens a GPU or loads native libraries.
package mfwire

import (
	"encoding/binary"
	"errors"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
	"math"
)

func hasStartCode(b []byte) bool {
	return len(b) >= 4 && b[0] == 0 && b[1] == 0 && (b[2] == 1 || b[2] == 0 && b[3] == 1)
}

// Convert with symmetric nearest-integer rounding and checked arithmetic.
// Restrict input time scales to MF's 100ns resolution so tick -> MF -> tick
// is exact for every representable presentation timestamp.
const TimeScale int64 = 10_000_000

func Rescale(v int64, from, to int64) (int64, error) {
	if from <= 0 || to <= 0 || from > TimeScale || to > TimeScale {
		return 0, errors.New("hwcodec: unsupported timestamp clock")
	}
	q, r := v/from, v%from
	if q > math.MaxInt64/to || q < math.MinInt64/to {
		return 0, errors.New("hwcodec: timestamp overflow")
	}
	out := q * to
	s := int64(1)
	if r < 0 {
		s = -1
		r = -r
	}
	frac := s * ((r*to + from/2) / from)
	if frac > 0 && out > math.MaxInt64-frac || frac < 0 && out < math.MinInt64-frac {
		return 0, errors.New("hwcodec: timestamp overflow")
	}
	return out + frac, nil
}

func hevcType(n []byte) (byte, bool) {
	if len(n) < 2 || n[0]&0x80 != 0 || n[1]&7 == 0 {
		return 0, false
	}
	return (n[0] >> 1) & 63, true
}
func HEVCShape(b []byte) (key, picture, vps, sps, pps bool, err error) {
	if !hasStartCode(b) {
		return false, false, false, false, false, errors.New("hwcodec: expected HEVC Annex-B")
	}
	nals := annexb.Split(b)
	if len(nals) == 0 || len(nals) > 4096 {
		return false, false, false, false, false, errors.New("hwcodec: invalid HEVC NAL count")
	}
	for _, n := range nals {
		t, ok := hevcType(n)
		if !ok {
			return false, false, false, false, false, errors.New("hwcodec: invalid HEVC NAL")
		}
		if t < 32 {
			picture = true
			if t >= 16 && t <= 21 {
				key = true
			}
		}
		switch t {
		case 32:
			vps = true
		case 33:
			sps = true
		case 34:
			pps = true
		}
	}
	return
}

// MF H26x sequence headers are normally Annex-B; hvcC is accepted when
// supplied by a vendor MFT. Strip only recognized parameter sets.
func HEVCHeader(b []byte) (out []byte, length int, err error) {
	length = 4
	if len(b) == 0 {
		return nil, length, nil
	}
	if len(b) > 1<<20 {
		return nil, 0, errors.New("hwcodec: oversized HEVC config")
	}
	appendParam := func(n []byte) error {
		t, ok := hevcType(n)
		if !ok {
			return errors.New("hwcodec: invalid HEVC config NAL")
		}
		if t >= 32 && t <= 34 {
			out = annexb.AppendUnit(out, n)
		}
		return nil
	}
	if hasStartCode(b) {
		out, e := HEVCParameters(b)
		return out, length, e
	}
	if len(b) < 23 || b[0] != 1 {
		return nil, 0, errors.New("hwcodec: malformed hvcC")
	}
	length = int(b[21]&3) + 1
	if length == 3 {
		return nil, 0, errors.New("hwcodec: unsupported HEVC length width")
	}
	arrays := int(b[22])
	p := b[23:]
	for i := 0; i < arrays; i++ {
		if len(p) < 3 {
			return nil, 0, errors.New("hwcodec: truncated hvcC array")
		}
		typ, count := p[0]&63, int(binary.BigEndian.Uint16(p[1:]))
		p = p[3:]
		for j := 0; j < count; j++ {
			if len(p) < 2 {
				return nil, 0, errors.New("hwcodec: truncated hvcC NAL length")
			}
			n := int(binary.BigEndian.Uint16(p))
			p = p[2:]
			if n < 2 || n > len(p) {
				return nil, 0, errors.New("hwcodec: invalid hvcC NAL length")
			}
			t, ok := hevcType(p[:n])
			if !ok || t != typ {
				return nil, 0, errors.New("hwcodec: hvcC NAL type mismatch")
			}
			if e := appendParam(p[:n]); e != nil {
				return nil, 0, e
			}
			p = p[n:]
		}
	}
	if len(p) != 0 {
		return nil, 0, errors.New("hwcodec: trailing hvcC bytes")
	}
	return out, length, nil
}

// HEVCParameters extracts only exact sequence NALs from a bounded full
// Annex-B access unit; their own storage is bounded to 1 MiB.
func HEVCParameters(b []byte) ([]byte, error) {
	if !hasStartCode(b) || len(b) > 16<<20 {
		return nil, errors.New("hwcodec: invalid HEVC packet")
	}
	var out []byte
	for _, n := range annexb.Split(b) {
		t, ok := hevcType(n)
		if !ok {
			return nil, errors.New("hwcodec: invalid HEVC NAL")
		}
		if t >= 32 && t <= 34 {
			if len(n) > 1<<20-len(out)-4 {
				return nil, errors.New("hwcodec: oversized HEVC parameters")
			}
			out = annexb.AppendUnit(out, n)
		}
	}
	return out, nil
}

func AV1Parameters(b []byte) ([]byte, error) {
	if len(b) > 16<<20 {
		return nil, errors.New("hwcodec: oversized AV1 packet")
	}
	t, e := av1.ParseTemporalUnit(b, nil)
	if e != nil {
		return nil, e
	}
	if t.SequenceHeader == nil {
		return nil, nil
	}
	if len(t.SequenceHeader.Payload) > 1<<20-16 {
		return nil, errors.New("hwcodec: oversized AV1 sequence OBU")
	}
	return AV1Header(av1.AppendOBU(nil, av1.OBUSequenceHeader, t.SequenceHeader.Payload))
}
func AV1Header(b []byte) (out []byte, err error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b) > 1<<20 {
		return nil, errors.New("hwcodec: oversized AV1 config")
	}
	if b[0] == 0x81 {
		if len(b) < 4 {
			return nil, errors.New("hwcodec: short av1C")
		}
		b = b[4:]
	}
	obus, e := av1.Split(b)
	if e != nil {
		return nil, e
	}
	for _, o := range obus {
		if o.Type == av1.OBUSequenceHeader {
			seq, e := av1.ParseSequenceHeader(o.Payload)
			if e != nil || seq.Profile != 0 || seq.BitDepth != 8 || seq.MonoChrome || seq.SubsamplingX != 1 || seq.SubsamplingY != 1 {
				return nil, errors.New("hwcodec: unsupported AV1 sequence config (requires 8-bit Main 4:2:0)")
			}
			out = av1.AppendOBU(out, av1.OBUSequenceHeader, o.Payload)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("hwcodec: AV1 config missing sequence OBU")
	}
	return out, nil
}

// AV1Key interprets low-overhead OBUs against optional explicit sequence
// config and rejects codecs other than 8-bit Main 4:2:0.
func AV1Key(b, header []byte) (bool, error) {
	var seq *av1.SequenceHeader
	if len(header) > 0 {
		t, e := av1.ParseTemporalUnit(header, nil)
		if e != nil {
			return false, e
		}
		seq = t.Sequence
	}
	t, e := av1.ParseTemporalUnit(b, seq)
	if e != nil || !t.HasFrame {
		return false, errors.New("hwcodec: invalid AV1 temporal unit")
	}
	if t.Sequence != nil {
		seq = t.Sequence
	}
	if seq == nil || seq.Profile != 0 || seq.BitDepth != 8 || seq.MonoChrome || seq.SubsamplingX != 1 || seq.SubsamplingY != 1 {
		return false, errors.New("hwcodec: unsupported AV1 picture format")
	}
	return t.Keyframe, nil
}

const maxPacketBytes = 16 << 20

// NormalizeHEVC bounds and converts one output MFT access unit.
func NormalizeHEVC(b, header []byte, length int, reset bool) ([]byte, error) {
	if len(b) == 0 || len(b) > maxPacketBytes {
		return nil, errors.New("hwcodec: invalid HEVC packet bytes")
	}
	if !hasStartCode(b) {
		var e error
		b, e = annexb.FromLengthPrefixed(nil, b, length)
		if e != nil {
			return nil, e
		}
	}
	key, p, v, s, r, e := HEVCShape(b)
	if e != nil || !p || reset && !key {
		return nil, errors.New("hwcodec: missing valid HEVC picture or requested random access point")
	}
	if key && !(v && s && r) {
		if len(header) == 0 || len(header) > maxPacketBytes-len(b) {
			return nil, errors.New("hwcodec: missing HEVC VPS/SPS/PPS")
		}
		b = append(append([]byte{}, header...), b...)
		_, _, v, s, r, e = HEVCShape(b)
		if e != nil || !(v && s && r) {
			return nil, errors.New("hwcodec: incomplete HEVC keyframe config")
		}
	}
	return b, nil
}

// NormalizeAV1 attaches verified sequence OBU to a random access packet when needed.
func NormalizeAV1(b, header []byte, reset bool) ([]byte, error) {
	if len(b) == 0 || len(b) > maxPacketBytes {
		return nil, errors.New("hwcodec: invalid AV1 packet bytes")
	}
	k, e := AV1Key(b, header)
	if e != nil || reset && !k {
		return nil, errors.New("hwcodec: invalid AV1 output or missing keyframe")
	}
	t, e := av1.ParseTemporalUnit(b, nil)
	if e != nil {
		return nil, e
	}
	if k && t.Sequence == nil {
		if len(header) == 0 || len(header) > maxPacketBytes-len(b) {
			return nil, errors.New("hwcodec: missing AV1 sequence OBU")
		}
		b = append(append([]byte{}, header...), b...)
	}
	return b, nil
}
