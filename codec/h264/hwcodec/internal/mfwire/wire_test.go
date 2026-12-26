package mfwire

import (
	"bytes"
	"encoding/binary"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
	"math"
	"os"
	"testing"
)

func TestMediaFoundationTimestampRoundtrip(t *testing.T) {
	for _, scale := range []int64{1, 1000, 44100, 90000, 1000000, 8999999, 10000000} {
		for _, tick := range []int64{-10000001, -999, -1, 0, 1, 23, 999, 123456789012} {
			mf, e := Rescale(tick, scale, TimeScale)
			if e != nil {
				t.Fatal(e)
			}
			got, e := Rescale(mf, TimeScale, scale)
			if e != nil || got != tick {
				t.Fatalf("scale %d tick %d to MF %d got %d %v", scale, tick, mf, got, e)
			}
		}
	}
	for _, v := range []int64{math.MinInt64, math.MaxInt64} {
		if got, e := Rescale(v, TimeScale, TimeScale); e != nil || got != v {
			t.Fatal(got, e)
		}
		if _, e := Rescale(v, 1, TimeScale); e == nil {
			t.Fatal("overflow accepted")
		}
	}
	if _, e := Rescale(1, TimeScale+1, TimeScale); e == nil {
		t.Fatal("non-representable clock accepted")
	}
}
func TestRealHEVCParameterAndKeyframe(t *testing.T) {
	b, e := os.ReadFile("../../../../../protocol/scrcpy/testdata/source.h265")
	if e != nil {
		t.Fatal(e)
	}
	a, p := b[:4619], b[4619:]
	k, pic, v, s, pps, e := HEVCShape(a)
	if e != nil || !k || !pic || !v || !s || !pps {
		t.Fatal("real HEVC random access", k, pic, v, s, pps, e)
	}
	if k, pic, _, _, _, e = HEVCShape(p); e != nil || k || !pic {
		t.Fatal("real HEVC interframe", k, pic, e)
	}
	h, e := HEVCParameters(a)
	if e != nil || len(h) == 0 {
		t.Fatal(e)
	}
	annex, ls, e := HEVCHeader(h)
	if e != nil || ls != 4 || !bytes.Equal(annex, h) {
		t.Fatal("Annex-B config", ls, e)
	}
	rec := make([]byte, 23)
	rec[0] = 1
	rec[21] = 3
	nals := annexb.Split(h)
	rec[22] = byte(len(nals))
	for _, n := range nals {
		typ, ok := hevcType(n)
		if !ok {
			t.Fatal("NAL")
		}
		rec = append(rec, typ, 0, 1)
		rec = binary.BigEndian.AppendUint16(rec, uint16(len(n)))
		rec = append(rec, n...)
	}
	config, ls, e := HEVCHeader(rec)
	if e != nil || ls != 4 || !bytes.Equal(config, h) {
		t.Fatal("hvcC exact", ls, e)
	}
	if _, _, e = HEVCHeader(rec[:len(rec)-1]); e == nil {
		t.Fatal("truncated hvcC accepted")
	}
}
func TestRealAV1SequenceConfig(t *testing.T) {
	b, e := os.ReadFile("../../../../../protocol/scrcpy/testdata/source.av1")
	if e != nil {
		t.Fatal(e)
	}
	want := b[2:14]
	h, e := AV1Parameters(b[:988])
	if e != nil || !bytes.Equal(h, want) {
		t.Fatal("AV1 sequence OBU extraction", e)
	}
	config, e := AV1Header(append([]byte{0x81, 0, 0, 0}, want...))
	if e != nil || !bytes.Equal(config, want) {
		t.Fatal("av1C sequence OBU", e)
	}
	h, e = AV1Parameters(b[988:])
	if e != nil || len(h) != 0 {
		t.Fatal("inter frame incorrectly identified as configuration", e)
	}
	if _, e = AV1Header([]byte{0x81, 0}); e == nil {
		t.Fatal("malformed av1C accepted")
	}
}

func TestNormalizeHEVCRealLengthPrefixedKey(t *testing.T) {
	b, e := os.ReadFile("../../../../../protocol/scrcpy/testdata/source.h265")
	if e != nil {
		t.Fatal(e)
	}
	header, e := HEVCParameters(b[:4619])
	if e != nil {
		t.Fatal(e)
	}
	// Simulate a vendor MFT providing length-prefixed picture NALs and a
	// separate negotiated sequence header. Real source data, not fake NALs.
	var lp []byte
	for _, n := range annexb.Split(b[:4619]) {
		typ, ok := hevcType(n)
		if !ok {
			t.Fatal("NAL")
		}
		if typ >= 32 && typ <= 34 {
			continue
		}
		lp = binary.BigEndian.AppendUint32(lp, uint32(len(n)))
		lp = append(lp, n...)
	}
	out, e := NormalizeHEVC(lp, header, 4, true)
	if e != nil {
		t.Fatal(e)
	}
	key, pic, v, s, p, e := HEVCShape(out)
	if e != nil || !key || !pic || !v || !s || !p {
		t.Fatal("invalid normalized HEVC keyframe", e)
	}
	if _, e = NormalizeHEVC(lp, nil, 4, true); e == nil {
		t.Fatal("missing parameter sets accepted")
	}
	if _, e = NormalizeHEVC(b[4619:], header, 4, true); e == nil {
		t.Fatal("interframe accepted at reset")
	}
}

func TestNormalizeAV1RealKeyAndInter(t *testing.T) {
	b, e := os.ReadFile("../../../../../protocol/scrcpy/testdata/source.av1")
	if e != nil {
		t.Fatal(e)
	}
	header := b[2:14]
	key := b[14:988]
	inter := b[988:]
	out, e := NormalizeAV1(key, header, true)
	if e != nil || !bytes.Equal(out, b[2:988]) {
		t.Fatal("AV1 config/real key packet merge", e)
	}
	if k, e := AV1Key(out, nil); e != nil || !k {
		t.Fatal("AV1 random access classification", e)
	}
	if k, e := AV1Key(inter, header); e != nil || k {
		t.Fatal("AV1 inter packet", e)
	}
	if _, e = NormalizeAV1(inter, header, true); e == nil {
		t.Fatal("AV1 interframe accepted at reset")
	}
	if _, e = NormalizeAV1(key, nil, true); e == nil {
		t.Fatal("AV1 missing sequence accepted")
	}
}
