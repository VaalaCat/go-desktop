package hwcodec

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

func vtFixtureAUs(t *testing.T, c media.Codec) ([]byte, []byte) {
	t.Helper()
	path := "testdata/synthetic-2frames.h264"
	if c == media.H265 {
		path = "../../../protocol/scrcpy/testdata/source.h265"
	}
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	r := annexb.NewReader(bytes.NewReader(data), vtAnnexCodec(c))
	first, e := r.Next()
	if e != nil {
		t.Fatal(e)
	}
	second, e := r.Next()
	if e != nil {
		t.Fatal(e)
	}
	return first, second
}
func TestVTNativeAnnexBFixtures(t *testing.T) {
	for _, c := range []media.Codec{media.H264, media.H265} {
		t.Run(string(c), func(t *testing.T) {
			a, b := vtFixtureAUs(t, c)
			var store vtParamStore
			payload, key, changed, e := parseVTAnnexB(c, a, &store)
			if e != nil || !key || !changed || !store.complete(c) || len(payload) == 0 {
				t.Fatal(key, changed, len(payload), e)
			}
			if e = validateVTStart(c, a); e != nil {
				t.Fatal(e)
			}
			if !nativeEncodedKey(c, a) {
				t.Fatal("native key detection failed")
			}
			// Every length-prefixed NAL is within the bounded packet. Parameter
			// sets are supplied to CMVideoFormatDescription in ordered form.
			for len(payload) > 0 {
				if len(payload) < 4 {
					t.Fatal("truncated prefix")
				}
				n := int(binary.BigEndian.Uint32(payload))
				if n <= 0 || n > len(payload)-4 {
					t.Fatal("invalid prefix")
				}
				typ := annexb.NALUnitType(vtAnnexCodec(c), payload[4:4+n])
				if annexb.IsParameterSet(vtAnnexCodec(c), typ) {
					t.Fatal("parameter set accidentally in AVCC payload")
				}
				payload = payload[4+n:]
			}
			p, key, changed, e := parseVTAnnexB(c, b, &store)
			if e != nil || key || changed || len(p) == 0 {
				t.Fatal(key, changed, len(p), e)
			}
			if nativeEncodedKey(c, b) {
				t.Fatal("inter picture marked key")
			}
			if _, _, _, e = parseVTAnnexB(c, append(bytes.Clone(a), b...), &vtParamStore{}); e == nil {
				t.Fatal("accepted two coded pictures")
			}
			if e = validateVTStart(c, b); e == nil {
				t.Fatal("accepted inter as reset")
			}
		})
	}
}
func TestVTNativeAV1Fixture(t *testing.T) {
	b, e := os.ReadFile("../../../protocol/scrcpy/testdata/source.av1")
	if e != nil {
		t.Fatal(e)
	}
	if len(b) != 1781 {
		t.Fatal("fixture changed", len(b))
	}
	tu, e := av1.ParseTemporalUnit(b[:988], nil)
	if e != nil || !tu.Keyframe || tu.Sequence == nil || tu.SequenceHeader == nil {
		t.Fatal(e)
	}
	c, e := vtAV1Config(tu.Sequence, tu.SequenceHeader.Payload, frame.DefaultMaxPixels)
	if e != nil || len(c) < 6 || c[0] != 0x81 {
		t.Fatal(c, e)
	}
	if tu.Sequence.MaxFrameWidth != 160 || tu.Sequence.MaxFrameHeight != 96 {
		t.Fatal("fixture geometry")
	}
	next, e := av1.ParseTemporalUnit(b[988:], tu.Sequence)
	if e != nil || !next.HasFrame || next.Keyframe {
		t.Fatal(e)
	}
	wrong := *tu.Sequence
	wrong.BitDepth = 10
	if _, e = vtAV1Config(&wrong, tu.SequenceHeader.Payload, frame.DefaultMaxPixels); e == nil {
		t.Fatal("P010 advertised as NV12")
	}
	if _, e = vtAV1Config(tu.Sequence, tu.SequenceHeader.Payload, 1); e == nil {
		t.Fatal("pixel limit not enforced")
	}
}
func TestVTAV1ProbeHeader(t *testing.T) {
	payload := []byte{0x02, 0x00, 0x00, 0x05, 0x21, 0xe7, 0xfd, 0xe2, 0x57, 0xc8, 0x02}
	sh, e := av1.ParseSequenceHeader(payload)
	if e != nil {
		t.Fatal(e)
	}
	cfg, e := vtAV1Config(sh, payload, frame.DefaultMaxPixels)
	if e != nil || len(cfg) < 6 || sh.MaxFrameWidth != 320 || sh.MaxFrameHeight != 240 {
		t.Fatal(sh, e)
	}
}
