package hwcodec

import (
	"bytes"
	"context"
	_ "embed"
	"image"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

//go:embed testdata/synthetic-2frames.h264
var surfaceFixture []byte

func TestNativeAVCCFraming(t *testing.T) {
	r := annexb.NewReader(bytes.NewReader(surfaceFixture), "h264")
	au, e := r.Next()
	if e != nil {
		t.Fatal(e)
	}
	sps, pps, payload, idr, e := surfaceAU(au)
	if e != nil || !idr || len(sps) < 4 || len(pps) < 2 || len(payload) == 0 {
		t.Fatal(len(sps), len(pps), len(payload), idr, e)
	}
	au, e = r.Next()
	if e != nil {
		t.Fatal(e)
	}
	_, _, payload, idr, e = surfaceAU(au)
	if e != nil || idr || len(payload) == 0 {
		t.Fatal(len(payload), idr, e)
	}
}

// TestSurfaceDecoder either verifies actual hardware export, or reports
// unavailable explicitly. A genuine surface must outlive decoder shutdown.
func TestSurfaceDecoder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, e := SurfaceDecoderFactory(ctx, image.Pt(320, 180))
	if e != nil {
		t.Skipf("native surface decoder unavailable: %v", e)
	}
	reader := annexb.NewReader(bytes.NewReader(surfaceFixture), "h264")
	au, e := reader.Next()
	if e != nil {
		d.Close()
		t.Fatal(e)
	}
	f, e := d.DecodeSurface(ctx, au)
	if e != nil {
		d.Close()
		t.Fatalf("native decode failed: %v", e)
	}
	defer f.Close()
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	desc, e := f.Surface.Desc()
	if e != nil || desc.Size != image.Pt(320, 180) {
		t.Fatal(desc, e)
	}
	if e = f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		t.Logf("native surface=%+v handle=%T", desc, h)
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}
