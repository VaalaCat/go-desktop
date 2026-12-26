package hwcodec

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

func TestNativeAVCHeaderAndReset(t *testing.T) {
	r := annexb.NewReader(bytes.NewReader(surfaceFixture), "h264")
	first, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	var sps, pps, idr []byte
	for _, n := range annexb.Split(first) {
		switch n[0] & 31 {
		case 7:
			sps = n
		case 8:
			pps = n
		case 5:
			idr = n
		}
	}
	if len(sps) < 4 || len(pps) == 0 || len(idr) == 0 {
		t.Fatal("fixture missing parameters")
	}
	conf := []byte{1, sps[1], sps[2], sps[3], 0xff, 0xe1}
	conf = binary.BigEndian.AppendUint16(conf, uint16(len(sps)))
	conf = append(conf, sps...)
	conf = append(conf, 1)
	conf = binary.BigEndian.AppendUint16(conf, uint16(len(pps)))
	conf = append(conf, pps...)
	header, n, err := nativeAVCHeader(conf)
	if err != nil || n != 4 {
		t.Fatal(header, n, err)
	}
	p := annexb.AppendLengthPrefixed(nil, idr)
	got, err := nativeAVCPacket(p, header, n, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = h264.ValidateStart(got); err != nil {
		t.Fatal(err)
	}
	if _, err = nativeAVCPacket(p, nil, n, true); err == nil {
		t.Fatal("IDR without config accepted")
	}
	for i := 0; i < len(conf); i++ {
		if i == 0 {
			continue
		}
		if _, _, err = nativeAVCHeader(conf[:i]); err == nil {
			t.Fatalf("truncated AVC config accepted at %d", i)
		}
	}
}
func TestNativeSurfaceHardwareRoundTrip(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_NATIVE_HW") != "1" {
		t.Skip("requires native graphics/video hardware")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	size := image.Pt(320, 180)
	d, err := SurfaceDecoderFactory(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	e, err := SurfaceEncoderFactory(Options{})(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	v, err := SurfaceDecoderFactory(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	r := annexb.NewReader(bytes.NewReader(surfaceFixture), "h264")
	for i := 0; i < 2; i++ {
		au, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		f, err := d.DecodeSurface(ctx, au)
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.EncodeSurface(ctx, f, i == 0)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err = h264.ValidateStart(p); err != nil {
				t.Fatal(err)
			}
		}
		f, err = v.DecodeSurface(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		desc, err := f.Surface.Desc()
		f.Close()
		if err != nil || desc.Size != size {
			t.Fatal(desc, err)
		}
		t.Logf("native hardware decode/encode/decode %d: %s, %d bytes", i+1, desc.Kind, len(p))
	}
}
