package server

import (
	"context"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

type planarProbe struct {
	picture *image.YCbCr
	reset   bool
}

func (p *planarProbe) EncodeYCbCr(_ context.Context, im *image.YCbCr, reset bool) ([]byte, error) {
	p.picture, p.reset = im, reset
	return []byte{1}, nil
}
func (*planarProbe) Close() error { return nil }

func TestAVC420FromYCbCrFullRange709(t *testing.T) {
	var probe planarProbe
	f := AVC420FromYCbCr(func(_ context.Context, size image.Point) (h264.YCbCrEncoder, error) { return &probe, nil })
	e, err := f(t.Context(), image.Pt(2, 2))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	b, _ := frame.New(2, 2, 0)
	// black, white, red, blue.
	copy(b.Pix, []byte{0, 0, 0, 255, 255, 255, 255, 255, 255, 0, 0, 255, 0, 0, 255, 255})
	if _, err = e.Encode(t.Context(), frame.Frame{Buffer: b, Sequence: 1}, true); err != nil {
		t.Fatal(err)
	}
	p := probe.picture
	if !probe.reset || p.Y[0] != 0 || p.Y[1] != 255 || p.Y[2] != 18 || p.Y[3] != 54 {
		t.Fatalf("invalid Y: %v", p.Y)
	}
	if p.Cb[0] != 152 || p.Cr[0] != 156 {
		t.Fatalf("invalid CbCr: %v %v", p.Cb, p.Cr)
	}
}
